package lock

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/types"
)

// defaultStallTimeout is how long an invocation may hold its locks with nothing moving
// before the watchdog aborts it (MGS3012). A working run can be silent for over an hour:
// one test package prints nothing until it ends.
const defaultStallTimeout = 3 * time.Hour

// Watch supervises one invocation until Close returns.
type Watch struct {
	stop    func()
	done    chan struct{}
	tripped atomic.Pointer[types.DiagnosticError]
	// exit is the process status a tripped verdict carries. A stall is a failure and
	// exits like one; a supersede is not, and says so with 75.
	exit int
}

// stallExit is the process status a stalled run carries: a plain failure.
const stallExit = 1

// Verdict returns the watchdog diagnosis when it caused cancellation.
func (w *Watch) Verdict(err error) error {
	if e := w.tripped.Load(); e != nil {
		return types.ExitError{Err: e, Code: w.exit}
	}
	return err
}

// Close stops the poller and waits for it to exit.
func (w *Watch) Close() {
	w.stop()
	<-w.done
}

// WatchForStall cancels an invocation that stops making progress while holding locks.
func WatchForStall(ctx context.Context, prog *cache.Progress, window time.Duration, c *cache.Cache, release func()) (context.Context, *Watch) {
	if window == 0 {
		window = defaultStallTimeout
	}
	if release == nil {
		release = func() {}
	}
	w := &Watch{done: make(chan struct{}), exit: stallExit}
	if window < 0 {
		w.stop = func() {}
		close(w.done)
		return ctx, w
	}

	ctx, cancel := context.WithCancelCause(ctx)
	pollCtx, stopPoll := context.WithCancel(ctx)
	w.stop = func() {
		stopPoll()
		cancel(context.Canceled)
	}
	// Captured, not closed over: executeStages reassigns ctx many times after this
	// returns, and the poller logs for the whole run.
	logCtx := ctx
	go func() {
		defer close(w.done)
		tick := time.NewTicker(stallPollInterval(window))
		defer tick.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-tick.C:
				// A tick and shutdown can race.
				select {
				case <-pollCtx.Done():
					return
				default:
				}
				idle := prog.Idle()
				if idle < window {
					continue
				}
				err := stallDiagnostic(prog.Last(), idle, window, c.RunningTargets(), gatherStallEvidence(c))
				w.tripped.Store(err)
				// Log before unwinding hides the stalled step.
				slog.ErrorContext(logCtx, "run stalled; aborting it", attr.Error(err))
				cancel(err)
				// Cancel before freeing locks so the holder is already unwinding.
				release()
				return
			}
		}
	}()
	return ctx, w
}

var supersedePollInterval = time.Second

const supersedeExit = 75

// WatchForSupersede cancels an eligible holder when a later invocation requests its locks.
func WatchForSupersede(ctx context.Context, hold *Hold) (context.Context, *Watch) {
	w := &Watch{done: make(chan struct{}), exit: supersedeExit}
	if hold == nil || hold.locker == nil || (!hold.locker.gate && !hold.locker.background) || len(hold.paths) == 0 {
		w.stop = func() {}
		close(w.done)
		return ctx, w
	}
	ctx, cancel := context.WithCancelCause(ctx)
	pollCtx, stopPoll := context.WithCancel(ctx)
	w.stop = func() {
		stopPoll()
		cancel(context.Canceled)
	}
	// Captured, not closed over: executeStages reassigns ctx many times after this
	// returns, and the poller logs for the whole run.
	logCtx := ctx
	go func() {
		defer close(w.done)
		tick := time.NewTicker(supersedePollInterval)
		defer tick.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-tick.C:
				// A tick and shutdown can race.
				select {
				case <-pollCtx.Done():
					return
				default:
				}
				project, by, ok := hold.yieldRequested()
				if !ok {
					continue
				}
				err := supersededDiagnostic(project, by)
				if hold.locker.background {
					err = refreshYieldedDiagnostic(project, by)
				}
				w.tripped.Store(err)
				// Report the decision while the waiting run can still observe it.
				slog.WarnContext(logCtx, "yielding project locks to a later run", attr.Error(err))
				cancel(err)
				return
			}
		}
	}()
	return ctx, w
}

// supersededDiagnostic renders MGS3014: who took over, when they started and what they
// ran, so a reader can tell this from a failure without opening anything.
func supersededDiagnostic(projectPath string, by processRecord) *types.DiagnosticError {
	p := projectPath
	if p == "" {
		p = "."
	}
	return types.DiagnosticErrorf(types.GateSuperseded,
		"this gate was superseded by a later gate on the same tree (pid %d, started %s, %s);"+
			" its verdict would have described a tree that has since changed; nothing here was wrong.\n"+
			"  yielded: project %s, along with every other project this run had locked\n"+
			"  the later gate is running now, so there is nothing to rerun here",
		by.PID, by.Started.UTC().Format(time.RFC3339), by.Command, p)
}

// refreshYieldedDiagnostic is MGS3014 for background work.
// A later read reports it, so it names the run that wanted the lock.
func refreshYieldedDiagnostic(projectPath string, by processRecord) *types.DiagnosticError {
	p := projectPath
	if p == "" {
		p = "."
	}
	return types.DiagnosticErrorf(types.GateSuperseded,
		"this background refresh gave project %s to pid %d (%s); nothing here was wrong, and the next read starts it again",
		p, by.PID, by.Command)
}

// stallPollInterval samples often enough that the reported quiet time is close to the
// window, without waking a goroutine every second through a long build.
func stallPollInterval(window time.Duration) time.Duration {
	d := window / 4
	if d > time.Minute {
		d = time.Minute
	}
	if d < 10*time.Millisecond {
		d = 10 * time.Millisecond
	}
	return d
}

func stallDiagnostic(last cache.Mark, idle, window time.Duration, running []string, ev stallEvidence) *types.DiagnosticError {
	what := "none; no target had started"
	if last.Target != "" {
		what = fmt.Sprintf("%s:%s (%s)", last.Project, last.Target, last.What)
	}
	inFlight := "nothing; every admitted step had already handed its seat back"
	if len(running) > 0 {
		inFlight = strings.Join(running, ", ")
	}
	msg := fmt.Sprintf("aborting a stalled run: nothing has started, finished or printed a line for %s, "+
		"and every selected project's lock is still held.\n  last step: %s\n  still admitted: %s\n  stall window: %s",
		idle.Round(time.Second), what, inFlight, window)
	msg += ev.render()
	if last.Log != "" {
		msg += "\n  captured log: " + last.Log
	}
	return types.DiagnosticErrorf(types.InvocationStalled,
		"%s\n  override: set stall_timeout (MAGUS_STALL_TIMEOUT, --stall-timeout) higher, or negative to turn the watchdog off", msg)
}
