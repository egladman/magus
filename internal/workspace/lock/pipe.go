package lock

import (
	"context"
	"fmt"
	"github.com/egladman/magus/types/daemon"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"

	"github.com/egladman/magus/internal/file/record"
	"github.com/egladman/magus/internal/pipe"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/report"
	"github.com/egladman/magus/internal/sys/pid"
)

// withStdio hands the locker its invocation's standard streams. See pipe.Stdio.
func withStdio(s *pipe.Stdio) option { return func(l *projectLocker) { l.stdio = s } }

const (
	holdsSuffix    = ".holds"
	pipeWaitSuffix = ".wait"
	// pipeWaitQuietFor is how long a wait on an upstream that has not yet settled its
	// lock set goes unannounced.
	pipeWaitQuietFor = time.Second
)

// Publish only complete sets. The flock distinguishes live stages from stale records.
type holdsRecord struct {
	PID      int    `record:"pid"`
	Inv      string `record:"invocation,omitempty"`
	Projects string `record:"projects"` // newline-separated, "." for the root
}

// pipeWaitRecord names a run waiting on its upstream, for status to show.
type pipeWaitRecord struct {
	PID             int       `record:"pid"`
	Command         string    `record:"command"`
	Dir             string    `record:"dir"`
	UpstreamPID     int       `record:"upstream_pid"`
	UpstreamCommand string    `record:"upstream_command,omitempty"`
	Started         time.Time `record:"started"`
}

var holdsSeq atomic.Int64

func (l *projectLocker) pipeDir() string { return filepath.Join(l.dir, pipe.DirName) }

// publishHolds records paths as this invocation's complete lock set, when its stdout is
// a pipe another stage may be reading, and returns the retraction. Best-effort: a stage
// downstream that cannot read the record waits for this one to finish instead.
func (l *projectLocker) publishHolds(ctx context.Context, paths []string) func() {
	if l.stdio == nil || !pipe.IsPipe(l.stdio.Stdout) {
		return func() {}
	}
	dir := l.pipeDir()
	if os.MkdirAll(dir, 0o755) != nil {
		return func() {}
	}
	base := filepath.Join(dir, fmt.Sprintf("%d-%d%s", os.Getpid(), holdsSeq.Add(1), holdsSuffix))
	fl := flock.New(base + ".lock")
	if got, err := fl.TryLock(); err != nil || !got {
		return func() {}
	}
	rec := holdsRecord{PID: os.Getpid(), Inv: recorder.InvocationIDFromContext(ctx), Projects: strings.Join(canonicalProjects(paths), "\n")}
	if record.Write(base, rec) != nil {
		releaseFlock(fl)
		_ = os.Remove(base + ".lock") // Readers ignore unlocked markers.
		return func() {}
	}
	// The record goes before the flock, so no reader ever sees a live publisher's record
	// with its flock free.
	return func() {
		_ = record.Remove(base) // Readers verify the flock before trusting the record.
		releaseFlock(fl)
		_ = os.Remove(base + ".lock") // Readers ignore unlocked markers.
	}
}

// An unsettled stage may still claim any project.
func (l *projectLocker) settledProjects(procID int) ([]string, bool) {
	matches, _ := filepath.Glob(filepath.Join(l.pipeDir(), fmt.Sprintf("%s-*%s", strconv.Itoa(procID), holdsSuffix)))
	var out []string
	settled := false
	for _, path := range matches {
		var rec holdsRecord
		if record.Read(path, &rec) != nil || rec.PID != procID {
			continue
		}
		if !lockIsHeld(path + ".lock") {
			_ = record.Remove(path)       // Unlocked records are already ignored.
			_ = os.Remove(path + ".lock") // A stale marker cannot claim a project.
			continue
		}
		settled = true
		out = append(out, strings.Split(rec.Projects, "\n")...)
	}
	return out, settled
}

// Waiting after acquisition could block the stage that must finish first.
func (l *projectLocker) awaitUpstream(ctx context.Context, paths []string) (*pipe.Spool, []pipe.Stage, error) {
	if l.stdio == nil || l.stdio.Stdin == nil {
		return nil, nil, nil
	}
	ups, err := l.stdio.Upstream(ctx)
	if err != nil {
		return nil, nil, err
	}
	blocking := l.blocking(ups, paths)
	if len(blocking) == 0 {
		return nil, ups, nil
	}
	sp, err := l.waitOut(ctx, ups, blocking, paths)
	if sp != nil {
		l.stdio.KeepSpool(sp)
	}
	return sp, ups, err
}

// waitOut drains stdin while any upstream stage still blocks paths, starting from
// blocking, then relays it.
func (l *projectLocker) waitOut(ctx context.Context, ups []pipe.Stage, blocking []upstreamBlock, paths []string) (*pipe.Spool, error) {
	if l.stdio.ReadsRecords() {
		return nil, l.waitBlocking(ctx, ups, blocking, paths, nil)
	}
	sp, err := pipe.StartSpool(l.stdio.Stdin, l.pipeDir())
	if err != nil {
		return nil, fmt.Errorf("workspace lock: drain stdin while waiting on pid %d: %w", blocking[0].stage.PID, err)
	}
	if err := l.waitBlocking(ctx, ups, blocking, paths, sp); err != nil {
		sp.Abandon()
		return nil, err
	}
	if err := sp.HandOff(l.stdio.Stdin); err != nil {
		sp.Abandon()
		return nil, fmt.Errorf("workspace lock: restore stdin: %w", err)
	}
	return sp, nil
}

// waitBlocking polls until no upstream stage blocks paths. sp, when set, is the spool
// draining stdin meanwhile.
func (l *projectLocker) waitBlocking(ctx context.Context, ups []pipe.Stage, blocking []upstreamBlock, paths []string, sp *pipe.Spool) error {
	retract := func() {}
	defer func() { retract() }()
	announced := false
	start := time.Now()

	t := time.NewTicker(lockPollEvery)
	defer t.Stop()
	for len(blocking) > 0 {
		// Give the upstream stage time to publish its lock set.
		if !announced && (blocking[0].conflict || time.Since(start) >= pipeWaitQuietFor) {
			l.emitPipeWait(ctx, blocking[0].stage)
			retract = l.writePipeWait(ctx, blocking[0].stage)
			announced = true
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("workspace lock: gave up waiting on pid %d upstream of this run: %w", blocking[0].stage.PID, ctx.Err())
		case <-t.C:
		}
		if sp != nil {
			if err := sp.Failed(); err != nil {
				return fmt.Errorf("workspace lock: drain stdin while waiting on pid %d: %w", blocking[0].stage.PID, err)
			}
		}
		blocking = l.blocking(ups, paths)
	}
	return nil
}

// upstreamBlock is an upstream stage this run still waits for. conflict is set when the
// stage holds a project this run needs, rather than having yet to settle its set.
type upstreamBlock struct {
	stage    pipe.Stage
	conflict bool
}

// blocking returns the upstream stages this run must still wait for,
// conflicts first. Each may take locks, still writes its pipe, and has not
// settled a lock set disjoint from paths.
func (l *projectLocker) blocking(ups []pipe.Stage, paths []string) []upstreamBlock {
	want := canonicalProjects(paths)
	var out []upstreamBlock
	for _, u := range ups {
		if !u.TakesLocks || !u.Writes.WrittenBy(u.PID) {
			continue
		}
		held, settled := l.settledProjects(u.PID)
		conflict := slices.ContainsFunc(held, func(p string) bool { return slices.Contains(want, p) })
		if settled && !conflict {
			continue
		}
		out = append(out, upstreamBlock{stage: u, conflict: conflict})
	}
	slices.SortStableFunc(out, func(a, b upstreamBlock) int {
		switch {
		case a.conflict == b.conflict:
			return 0
		case a.conflict:
			return -1
		default:
			return 1
		}
	})
	return out
}

// canonicalProjects spells the root one way, so two runs compare project sets exactly.
func canonicalProjects(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			p = "."
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// emitPipeWait states the decision, once: a run that sits silently before taking a lock
// looks hung.
func (l *projectLocker) emitPipeWait(ctx context.Context, up pipe.Stage) {
	if l.rw != nil {
		_ = report.Record(l.rw, report.LockPipeWait{UpstreamPID: up.PID, Command: up.Command()}) // Reporting cannot change the wait decision.
		return
	}
	fmt.Fprintf(l.out, "magus: waiting for pid %d (%s), upstream of this run in a pipe, to finish with the projects this run needs before taking their locks.\n",
		up.PID, up.Command())
	slog.InfoContext(ctx, "lock.pipe_wait", slog.Int("upstream_pid", up.PID), slog.String("upstream_command", up.Command()))
}

// writePipeWait publishes the wait for status and returns its retraction.
func (l *projectLocker) writePipeWait(ctx context.Context, up pipe.Stage) func() {
	dir := l.pipeDir()
	if os.MkdirAll(dir, 0o755) != nil {
		return func() {}
	}
	self := l.selfRecord(ctx, time.Now())
	path := filepath.Join(dir, strconv.Itoa(self.PID)+pipeWaitSuffix)
	rec := pipeWaitRecord{
		PID: self.PID, Command: self.Command, Dir: self.Dir,
		UpstreamPID: up.PID, UpstreamCommand: up.Command(), Started: self.Started,
	}
	if record.Write(path, rec) != nil {
		return func() {}
	}
	return func() { _ = record.Remove(path) } // The next reader sweeps abandoned wait records.
}

func PipeWaits(cacheDir, workspaceRoot string) []daemon.PipeWait {
	matches, _ := filepath.Glob(filepath.Join(pipe.Dir(cacheDir, workspaceRoot), "*"+pipeWaitSuffix))
	var out []daemon.PipeWait
	for _, path := range matches {
		var rec pipeWaitRecord
		if record.Read(path, &rec) != nil || rec.PID == 0 {
			continue
		}
		if !pid.Alive(rec.PID) {
			_ = record.Remove(path) // Unlocked records are already ignored.
			continue
		}
		out = append(out, daemon.PipeWait{
			PID: rec.PID, Command: rec.Command, Dir: rec.Dir,
			UpstreamPID: rec.UpstreamPID, UpstreamCommand: rec.UpstreamCommand, WaitTime: rec.Started,
		})
	}
	slices.SortFunc(out, func(a, b daemon.PipeWait) int { return a.PID - b.PID })
	return out
}
