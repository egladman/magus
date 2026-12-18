package lock

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/file/record"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Simulate a target that began work and then stopped reporting progress.
func stalledProgress() *cache.Progress {
	p := cache.NewProgress()
	p.Record(cache.Mark{
		Project: "docs", Target: "graph-generate", What: "executing",
		Log: "/tmp/.magus/logs/docs/abc123.log",
	})
	return p
}

func TestStallWatchdogAbortsAQuietInvocation(t *testing.T) {
	timeout := 60 * time.Millisecond
	prog := stalledProgress()

	ctx, stall := WatchForStall(t.Context(), prog, timeout, nil, nil)
	defer stall.Close()

	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the watchdog never fired on a heartbeat that stopped beating")
	}

	err := stall.Verdict(ctx.Err())
	require.Error(t, err)
	assert.True(t, errors.Is(err, types.InvocationStalled), "the abort carries MGS3012, got %v", err)
	assert.Contains(t, err.Error(), "docs:graph-generate (executing)", "it names the last step that ran")
	assert.Contains(t, err.Error(), "/tmp/.magus/logs/docs/abc123.log", "it names the captured log")
	assert.Contains(t, err.Error(), "stall window: 60ms", "it names the window it measured against")
	assert.Contains(t, err.Error(), "still admitted:", "it says what else was in flight, or that nothing was")
	assert.ErrorIs(t, err, context.Cause(ctx), "the same diagnostic is the context's cause")
	var stated interface{ ExitCode() int }
	require.ErrorAs(t, err, &stated)
	assert.Equal(t, stallExit, stated.ExitCode(), "a stall is a failure and exits like one")
}

// TestStallWatchdogLeavesAProgressingRunAlone is the test that matters. A watchdog that
// fires on healthy work is worse than none: it would abort every legitimately long target
// and teach everyone to turn it off. A run that is slow but talking must survive many
// windows untouched.
func TestStallWatchdogLeavesAProgressingRunAlone(t *testing.T) {
	const window = 500 * time.Millisecond
	timeout := window
	prog := stalledProgress()

	ctx, stall := WatchForStall(t.Context(), prog, timeout, nil, nil)
	defer stall.Close()

	// Three windows of a target that never finishes and never starts another, producing
	// only output lines. That is the single-long-target shape a naive watchdog kills.
	deadline := time.Now().Add(3 * window)
	for time.Now().Before(deadline) {
		prog.Beat()
		time.Sleep(window / 20)
		if ctx.Err() != nil {
			break
		}
	}

	require.NoError(t, ctx.Err(), "a beating heartbeat is not a stall")
	require.NoError(t, stall.Verdict(nil), "and nothing is reported")
}

func TestStallWatchdogOffDoesNotFire(t *testing.T) {
	timeout := time.Duration(-1)
	prog := stalledProgress()

	ctx, stall := WatchForStall(t.Context(), prog, timeout, nil, nil)
	defer stall.Close()

	time.Sleep(300 * time.Millisecond) // five times the window the armed test trips on
	require.NoError(t, ctx.Err(), "a disabled watchdog cancels nothing")
	require.NoError(t, stall.Verdict(nil), "and reports nothing")
}

// TestStallWatchdogDefaultsToOn keeps the net universal: an unset stall_timeout must arm
// the built-in window, not disable the watchdog the way an unset target_timeout does.
func TestStallWatchdogDefaultsToOn(t *testing.T) {
	timeout := time.Duration(0)
	ctx, stall := WatchForStall(t.Context(), cache.NewProgress(), timeout, nil, nil)
	defer stall.Close()
	require.NoError(t, ctx.Err())
	assert.NotEqual(t, t.Context(), ctx, "an armed watchdog hands back its own cancellable context")
	assert.Equal(t, time.Minute, stallPollInterval(defaultStallTimeout), "a long window is polled at the ceiling")
}

// TestStallVerdictKeepsAnOrdinaryError pins that the swap is not a blanket override: a run
// that failed on its own account must keep reporting its own failure.
func TestStallVerdictKeepsAnOrdinaryError(t *testing.T) {
	timeout := time.Hour
	_, stall := WatchForStall(t.Context(), cache.NewProgress(), timeout, nil, nil)
	defer stall.Close()

	own := errors.New("lint failed")
	assert.Same(t, own, stall.Verdict(own))
}

// Cancellation alone leaves other runs blocked.
func TestStallWatchdogReleasesTheLocksItAborts(t *testing.T) {
	timeout := 60 * time.Millisecond
	released := make(chan struct{})
	var once sync.Once

	ctx, stall := WatchForStall(t.Context(), stalledProgress(), timeout, nil, func() {
		once.Do(func() { close(released) })
	})
	defer stall.Close()

	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the watchdog aborted the run without releasing its project locks")
	}
	assert.Error(t, ctx.Err(), "the release happens on the abort path, so the run is already cancelled")
}

// A run that makes no progress while a step waits on an upstream reports where every
// goroutine is and which steps wait on which.
func TestStallDiagnosticNamesWaitingStepsAndStacks(t *testing.T) {
	cacheDir := filepath.Join(t.TempDir(), ".magus")
	c, err := cache.Open(t.Context(), cacheDir, cache.WithLocalWrite(true))
	require.NoError(t, err)

	root := t.TempDir()
	release := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = c.RunAll(context.Background(), []cache.Step{
			{ProjectPath: "upstream", WorkspaceRoot: root},
			{ProjectPath: "dependent", WorkspaceRoot: root, DependsOn: []string{"upstream"}},
		}, func(_ context.Context, s cache.Step) error {
			if s.ProjectPath == "upstream" {
				<-release
			}
			return nil
		}, cache.WithLimiter(cache.NewLimiter(4)))
	}()
	defer func() {
		close(release)
		<-finished
	}()
	require.Eventually(t, func() bool { return len(c.WaitingSteps()) > 0 }, 5*time.Second, 5*time.Millisecond,
		"the dependent never began waiting")

	ctx, stall := WatchForStall(t.Context(), stalledProgress(), 60*time.Millisecond, c, nil)
	defer stall.Close()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the watchdog never fired")
	}

	err = stall.Verdict(ctx.Err())
	require.ErrorIs(t, err, types.InvocationStalled)
	msg := err.Error()
	assert.Contains(t, msg, "waiting on an upstream (1):")
	assert.Contains(t, msg, "dependent is waiting for upstream")
	assert.Contains(t, msg, "goroutines: ")
	assert.Contains(t, msg, "goroutine stacks, identical ones grouped:")

	dump := stackFilePath(filepath.Join(cacheDir, "logs"))
	assert.Contains(t, msg, "every goroutine's stack: "+dump)
	body, readErr := os.ReadFile(dump)
	require.NoError(t, readErr, "the full dump is on disk where CI uploads logs from")
	assert.Contains(t, string(body), "goroutine ")
}

// A late tick must not cancel a completed run.
func TestStallWatchdogDoesNotReleaseAfterClose(t *testing.T) {
	timeout := 20 * time.Millisecond
	var releases atomic.Int32

	_, stall := WatchForStall(t.Context(), cache.NewProgress(), timeout, nil, func() { releases.Add(1) })
	stall.Close()
	time.Sleep(80 * time.Millisecond)

	assert.Zero(t, releases.Load(), "a stopped watchdog must never release")
}

// gateHold builds a hold over one locked project, the shape watchForSupersede polls.
func gateHold(t *testing.T, project string, opts ...option) *Hold {
	t.Helper()
	l := newProjectLocker(t.TempDir(), testWorkspaceRoot, opts...)
	l.started = time.Now().Add(-time.Minute)
	unlock, err := l.acquire(t.Context(), project)
	require.NoError(t, err)
	return &Hold{unlock: unlock, locker: l, paths: []string{project}}
}

// Reap the process before using its PID.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	require.NoError(t, cmd.Run())
	return cmd.Process.Pid
}

// requestYield writes the request a later gate on the same tree would leave.
func requestYield(t *testing.T, hold *Hold, project string) {
	t.Helper()
	later := newProjectLocker("", testWorkspaceRoot, asGate())
	require.NoError(t, record.Write(hold.locker.yieldPath(project), later.selfRecord(t.Context(), time.Now())))
}

func TestSupersedeWatchCancelsAndKeepsTheLocks(t *testing.T) {
	quickSupersede(t, 5*time.Second)
	hold := gateHold(t, "app", asGate())
	defer hold.Release()

	ctx, watch := WatchForSupersede(t.Context(), hold)
	defer watch.Close()
	requestYield(t, hold, "app")

	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the watch never cancelled the run")
	}
	assert.ErrorIs(t, context.Cause(ctx), types.GateSuperseded, "the cause is what tells the run apart from a Ctrl-C")
	assert.ErrorIs(t, watch.Verdict(nil), types.GateSuperseded)
	var stated interface{ ExitCode() int }
	require.ErrorAs(t, watch.Verdict(nil), &stated)
	assert.Equal(t, supersedeExit, stated.ExitCode())

	assert.True(t, lockIsHeld(hold.locker.lockPath("app")),
		"the lock is still held: the watch cancelled and released nothing")
}

// A background holder stops for any run on its tree, gate or not.
func TestSupersedeWatchStopsBackgroundWorkForAnyRun(t *testing.T) {
	quickSupersede(t, 5*time.Second)
	hold := gateHold(t, "app", asBackground())
	defer hold.Release()

	ctx, watch := WatchForSupersede(t.Context(), hold)
	defer watch.Close()
	later := newProjectLocker("", testWorkspaceRoot)
	rec := later.selfRecord(t.Context(), time.Now())
	rec.Command = "magus run go-test ."
	require.NoError(t, record.Write(hold.locker.yieldPath("app"), rec))

	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the refresh never stopped for the run")
	}
	verdict := watch.Verdict(nil)
	assert.ErrorIs(t, verdict, types.GateSuperseded)
	assert.ErrorContains(t, verdict, "magus run go-test .")
	var stated interface{ ExitCode() int }
	require.ErrorAs(t, verdict, &stated)
	assert.Equal(t, ContendedExit, stated.ExitCode(), "a refresh that gave way is no failed index")
}

func TestSupersedeWatchIgnoresANonGate(t *testing.T) {
	quickSupersede(t, 5*time.Second)
	hold := gateHold(t, "app")
	defer hold.Release()

	ctx, watch := WatchForSupersede(t.Context(), hold)
	defer watch.Close()
	requestYield(t, hold, "app")
	time.Sleep(100 * time.Millisecond)

	require.NoError(t, ctx.Err(), "a non-gate holder is never aborted by a marker")
	require.NoError(t, watch.Verdict(nil))
}

func TestSupersedeWatchIgnoresADeadRequester(t *testing.T) {
	quickSupersede(t, 5*time.Second)
	hold := gateHold(t, "app", asGate())
	defer hold.Release()

	later := newProjectLocker("", testWorkspaceRoot, asGate())
	rec := later.selfRecord(t.Context(), time.Now())
	rec.PID = deadPID(t)
	require.NoError(t, record.Write(hold.locker.yieldPath("app"), rec))

	ctx, watch := WatchForSupersede(t.Context(), hold)
	defer watch.Close()
	time.Sleep(100 * time.Millisecond)

	require.NoError(t, ctx.Err(), "a request nobody is waiting on stops nothing")
	_, err := os.Stat(hold.locker.yieldPath("app"))
	assert.True(t, os.IsNotExist(err), "and is swept, so the next holder does not read it either")
}

// A run that finished on its own must not be cancelled by a tick that raced its own
// stop. Same hazard as the stall watchdog's, same guard.
func TestSupersedeWatchDoesNotCancelAfterClose(t *testing.T) {
	quickSupersede(t, 5*time.Second)
	hold := gateHold(t, "app", asGate())
	defer hold.Release()

	ctx, watch := WatchForSupersede(t.Context(), hold)
	watch.Close()
	requestYield(t, hold, "app")
	time.Sleep(80 * time.Millisecond)

	require.NoError(t, watch.Verdict(nil), "a stopped watch must never trip")
	assert.ErrorIs(t, context.Cause(ctx), context.Canceled, "close cancels plainly, never with a verdict")
}
