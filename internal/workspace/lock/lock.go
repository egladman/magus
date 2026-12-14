package lock

import (
	"context"
	"errors"
	"fmt"
	"github.com/egladman/magus/types/daemon"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/egladman/magus/internal/file/record"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/pipe"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/report"
	"github.com/egladman/magus/internal/sys/pid"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/types"
)

// Hold owns one invocation's project locks and watches for requests to yield.
type Hold struct {
	locker *projectLocker
	paths  []string
	// unlock is the locker's release of every lock taken; stopWatchdog joins the
	// root-vanished watcher. Both run once, through release.
	unlock       func()
	stopWatchdog func()
	once         sync.Once
}

// Release unlocks every project this hold took and stops watching the root. Idempotent:
// the stall watchdog is a second caller. Without that, a watchdog release followed by
// the deferred release runs removeOwner twice. In between, another process
// can take the lock, and the finished run would delete its owner record.
func (h *Hold) Release() {
	if h.stopWatchdog != nil {
		h.stopWatchdog()
	}
	h.unlockOnce()
}

// unlockOnce is release without the join, for the root watcher itself: it runs on the
// goroutine stopWatchdog would wait for.
func (h *Hold) unlockOnce() { h.once.Do(h.unlock) }

// yieldRequested reports the first held project a later gate is asking this run to give
// up, and the gate asking. See watchForSupersede for what the caller does with it.
func (h *Hold) yieldRequested() (string, processRecord, bool) {
	for _, p := range h.paths {
		if rec, ok := h.locker.pendingYield(p); ok {
			return p, rec, true
		}
	}
	return "", processRecord{}, false
}

type Role uint8

const (
	Foreground Role = iota
	Gate
	Background
	UnderAncestor
)

type Options struct {
	Role        Role
	CacheDir    string
	Root        string
	Report      *report.Writer
	Output      io.Writer
	CommandLine []string
	Stdio       *pipe.Stdio
}

// Acquire locks projects in canonical order for the entire invocation. Call Release when the run finishes.
func Acquire(ctx context.Context, projects []*types.Project, opts Options) (*Hold, error) {
	paths := make([]string, 0, len(projects))
	for _, p := range projects {
		paths = append(paths, p.Path)
	}
	// Library callers may lack the ancestry stamp that prevents reentrant deadlocks.
	if len(types.InvocationAncestorsFromContext(ctx)) == 0 {
		ctx = types.WithInvocationAncestors(ctx, spawn.AncestorsFromEnv())
	}
	lopts := []option{withReportWriter(opts.Report), withOutput(opts.Output), withCommandLine(opts.CommandLine)}
	switch opts.Role {
	case Gate:
		lopts = append(lopts, asGate())
	case Background:
		lopts = append(lopts, asBackground())
	case UnderAncestor:
		lopts = append(lopts, underAncestorLock())
	case Foreground:
	}
	if opts.Stdio != nil {
		lopts = append(lopts, withStdio(opts.Stdio))
	}
	l := newProjectLocker(opts.CacheDir, opts.Root, lopts...)
	unlock, _, err := l.takeRunLocks(ctx, paths)
	if err != nil {
		return nil, err
	}
	hold := &Hold{locker: l, paths: paths, unlock: unlock}
	hold.stopWatchdog = watchWorkspaceRoot(ctx, opts.Root, rootWatchdogInterval, hold.unlockOnce)
	return hold, nil
}

// Wait for upstream stages before taking locks, then publish the complete set.
func (l *projectLocker) takeRunLocks(ctx context.Context, paths []string) (func(), *pipe.Spool, error) {
	sp, ups, err := l.awaitUpstream(ctx, paths)
	if err != nil {
		return nil, nil, err
	}
	if err := pipe.FailedUpstream(l.pipeDir(), ups); err != nil {
		return nil, sp, err
	}
	unlock, err := l.acquireAll(ctx, paths)
	// An upstream that has stopped writing is exiting, and the kernel closes its pipe
	// before its lock files. The flock it still holds for that instant is not contention.
	for deadline := time.Now().Add(upstreamExitGrace); err != nil && l.heldByUpstream(err, ups) && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return nil, sp, fmt.Errorf("workspace lock: gave up waiting on an exiting upstream: %w", ctx.Err())
		case <-time.After(lockPollEvery):
		}
		unlock, err = l.acquireAll(ctx, paths)
	}
	if err != nil {
		return nil, sp, err
	}
	retract := l.publishHolds(ctx, paths)
	return func() { retract(); unlock() }, sp, nil
}

// Bound the wait for an upstream process to release its locks.
const upstreamExitGrace = 2 * time.Second

// heldByUpstream reports a refusal whose holder is one of this run's proven upstream
// stages.
func (l *projectLocker) heldByUpstream(err error, ups []pipe.Stage) bool {
	var c *contendedError
	if !errors.As(err, &c) {
		return false
	}
	holder := l.readOwner(c.Project).PID
	return holder != 0 && slices.ContainsFunc(ups, func(u pipe.Stage) bool { return u.PID == holder })
}

const rootWatchdogInterval = 30 * time.Second

// Release locks if the workspace disappears while the run is active.
func watchWorkspaceRoot(ctx context.Context, root string, every time.Duration, release func()) func() {
	if root == "" || every <= 0 {
		return func() {}
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	var once sync.Once
	// Join before a new holder can publish its record.
	stop := func() {
		once.Do(func() { close(done) })
		<-stopped
	}
	go func() {
		defer close(stopped)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				// A tick and shutdown can race.
				select {
				case <-done:
					return
				default:
				}
				// Transient stat failures do not prove the root disappeared.
				if _, err := os.Stat(root); err == nil || !errors.Is(err, fs.ErrNotExist) {
					continue
				}
				slog.WarnContext(ctx, "lock.root_vanished",
					slog.String("root", root),
					slog.String("action", "released this run's locks so peers are not blocked behind a tree that no longer exists"))
				release()
				// Returning is the whole shutdown: the deferred close(stopped) below
				// unblocks any later stop(). Calling stop() here would wait on the
				// channel this goroutine has not closed yet, and deadlock.
				return
			}
		}
	}()
	return stop
}

// Each locker coordinates one invocation with other processes and local goroutines.
type projectLocker struct {
	dir  string
	root string
	// started is when this invocation began taking its locks. Both sides of a supersede
	// read it off the same clock, so "later" is a comparison and never a guess.
	started time.Time
	// gate marks this invocation the whole ci target. Only a gate supersedes, and only a
	// gate is superseded.
	gate bool
	// background marks index work nobody waits on.
	// Any run that wants its locks stops it.
	background bool
	// underAncestor marks work that writes no tree, such as an index op.
	// A lock its ancestor holds covers it, so it takes none of its own.
	underAncestor bool
	// Output carries human-readable lock decisions.
	out io.Writer
	// Record mode sends lock decisions to the run's writer.
	rw *report.Writer
	// stdio is the invocation's own standard streams, set only when it runs in this
	// process. See pipe.Stdio.
	stdio *pipe.Stdio
	// commandLine is what the owner and wait records name as this process's command.
	commandLine []string
}

const lockPollEvery = 100 * time.Millisecond

// Bound the wait for a holder that ignores a supersede request.
var supersedeYieldBound = 30 * time.Second

// option configures a projectLocker.
type option func(*projectLocker)

// asGate marks this invocation the workspace's gate. See projectLocker.gate.
func asGate() option { return func(l *projectLocker) { l.gate = true } }

// asBackground marks background work. See projectLocker.background.
func asBackground() option { return func(l *projectLocker) { l.background = true } }

// underAncestorLock marks work that runs under its ancestor's lock. See
// projectLocker.underAncestor.
func underAncestorLock() option { return func(l *projectLocker) { l.underAncestor = true } }

// withReportWriter records the supersede decisions on w instead of printing them. nil is
// a no-op, so callers can pass the run's writer unconditionally.
func withReportWriter(w *report.Writer) option {
	return func(l *projectLocker) { l.rw = w }
}

// withOutput sends the lock's decision lines to w.
func withOutput(w io.Writer) option { return func(l *projectLocker) { l.out = w } }

// withCommandLine is the command line the locker's records name as this process's.
func withCommandLine(args []string) option {
	return func(l *projectLocker) { l.commandLine = args }
}

func newProjectLocker(cacheDir, workspaceRoot string, opts ...option) *projectLocker {
	l := &projectLocker{
		dir:     workspace.LocksDir(cacheDir, workspaceRoot),
		root:    resolvedRoot(workspaceRoot),
		started: time.Now(),
		out:     io.Discard,
	}
	for _, o := range opts {
		o(l)
	}
	return l
}

// An ancestor cannot finish until this invocation returns.
func (l *projectLocker) reentrantError(ctx context.Context, projectPath string) error {
	if !l.ancestorHolds(ctx, projectPath) {
		return nil
	}
	p := projectPath
	if p == "" {
		p = "."
	}
	return types.DiagnosticErrorf(types.ProjectLockHeldByAncestor,
		"project %s is locked by the magus run this one is nested inside (%s), which cannot finish until this one does."+
			" Waiting would never end, so it is refused instead."+
			" Either target a project the outer run does not hold, or express the dependency with ctx.needs(<target>)"+
			" so one invocation runs both.", p, l.describeOwner(projectPath))
}

// ancestorHolds reports whether one of this invocation's ancestors holds
// projectPath's lock. See reentrantError.
func (l *projectLocker) ancestorHolds(ctx context.Context, projectPath string) bool {
	rec := l.readOwner(projectPath)
	if !types.HasInvocationAncestor(ctx, rec.PID, rec.Inv) {
		return false
	}
	// An owner record outlives a killed holder, and another process may hold
	// the flock since. Believing it would blame an ancestor that is gone.
	return lockIsHeld(l.lockPath(projectPath))
}

// contendedError is returned when a magus process outside this invocation's own run
// holds the project's lock. It is the fail-fast signal: magus never waits on another
// magus invocation.
type contendedError struct {
	Project string
	Owner   string // describeOwner's rendering of the holder, "" when the owner record says nothing
}

// ContendedExit distinguishes contention from a failed target.
const ContendedExit = 75

func (e *contendedError) ExitCode() int { return ContendedExit }

func (e *contendedError) Error() string {
	p := e.Project
	if p == "" {
		p = "."
	}
	// Named because a fail-fast that cannot say who won leaves the caller nothing to
	// act on.
	return fmt.Sprintf("project %s is locked by another magus process%s, not waiting: this command succeeds once that run ends, and a backgrounded run announces its end", p, heldBy(e.Owner))
}

// heldBy renders a describeOwner string as a parenthetical, or "" when there is nothing
// trustworthy to say.
func heldBy(owner string) string {
	if owner == "" {
		return ""
	}
	return fmt.Sprintf(" (held by %s)", owner)
}

// Local siblings queue. Unrelated processes normally fail fast.
func (l *projectLocker) acquire(ctx context.Context, projectPath string) (func(), error) {
	if l.underAncestor && l.ancestorHolds(ctx, projectPath) {
		return func() {}, nil
	}
	path := l.lockPath(projectPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("workspace lock: create lock dir for %s: %w", projectPath, err)
	}
	local := processLocks.join(path)
	if err := l.takeLocal(ctx, projectPath, local); err != nil {
		processLocks.leave(path, local)
		return nil, err
	}

	fl := flock.New(path)
	got, err := fl.TryLock()
	switch {
	case err != nil:
		err = fmt.Errorf("workspace lock: lock %s: %w", projectPath, err)
	case !got:
		got, err = l.contend(ctx, projectPath, fl)
		if err == nil && !got {
			err = &contendedError{Project: projectPath, Owner: l.describeOwner(projectPath)}
		}
	}
	if err != nil {
		local.give()
		processLocks.leave(path, local)
		return nil, err
	}
	l.recordOwner(ctx, projectPath)
	return func() {
		l.removeOwner(projectPath)
		releaseFlock(fl)
		local.give()
		processLocks.leave(path, local)
	}, nil
}

// takeLocal takes this process's slot for a lock, queueing behind whichever invocation
// of this process holds it. The exceptions mirror contend's: an ancestor holder is
// refused, and an earlier gate is asked to yield before the wait.
func (l *projectLocker) takeLocal(ctx context.Context, projectPath string, local *localLock) error {
	if local.tryTake() {
		return nil
	}
	if err := l.reentrantError(ctx, projectPath); err != nil {
		return err
	}
	holder, superseding := l.supersedes(projectPath)
	waitCtx := ctx
	if superseding {
		defer l.askHolderToYield(ctx, projectPath)()
	}
	if superseding && holder.Background {
		l.emitYieldWait(projectPath, holder)
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, supersedeYieldBound)
		defer cancel()
	}
	if err := local.take(waitCtx); err != nil {
		if ctx.Err() == nil {
			l.emitSupersedeRefused(projectPath, holder)
			return &contendedError{Project: projectPath, Owner: l.describeOwner(projectPath)}
		}
		return fmt.Errorf("workspace lock: gave up waiting for %s: %w", projectPath, err)
	}
	if superseding {
		l.emitSuperseded(ctx, projectPath, holder)
	}
	return nil
}

// contend decides a lock another process holds, and reports whether this acquire now
// has it. false with a nil error is ordinary contention, which the caller refuses.
func (l *projectLocker) contend(ctx context.Context, projectPath string, fl *flock.Flock) (bool, error) {
	// Waiting on an ancestor would deadlock.
	if err := l.reentrantError(ctx, projectPath); err != nil {
		return false, err
	}
	// A later gate asks the earlier gate to yield.
	if holder, ok := l.supersedes(projectPath); ok {
		return l.takeBySuperseding(ctx, projectPath, fl, holder)
	}
	if !l.sameRun(ctx, projectPath) {
		return false, nil
	}
	// TODO: Nested siblings can deadlock when each waits on the other's lock. Neither records its wait.
	got, err := fl.TryLockContext(ctx, lockPollEvery)
	if err != nil {
		return false, fmt.Errorf("workspace lock: gave up waiting for %s: %w", projectPath, err)
	}
	return got, nil
}

// sameRun reports a holder that belongs to this invocation's own run: another
// invocation under the same root, such as a sibling step's nested magus.
func (l *projectLocker) sameRun(ctx context.Context, projectPath string) bool {
	run := types.InvocationRoot(ctx)
	return run != "" && l.readOwner(projectPath).Run == run
}

// File locks alone cannot coordinate goroutines in this process.
var processLocks = localLocks{byPath: map[string]*localLock{}}

type localLocks struct {
	mu     sync.Mutex
	byPath map[string]*localLock
}

// A localLock is one lock file's slot within this process.
type localLock struct {
	slot chan struct{} // capacity 1; full while an invocation of this process holds the lock
	refs int           // holders and waiters, guarded by localLocks.mu
}

// join returns path's slot, counting the caller until it calls leave.
func (ls *localLocks) join(path string) *localLock {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	e := ls.byPath[path]
	if e == nil {
		e = &localLock{slot: make(chan struct{}, 1)}
		ls.byPath[path] = e
	}
	e.refs++
	return e
}

// Keep the slot until the last waiter leaves.
func (ls *localLocks) leave(path string, e *localLock) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	e.refs--
	if e.refs == 0 {
		delete(ls.byPath, path)
	}
}

func (e *localLock) tryTake() bool {
	select {
	case e.slot <- struct{}{}:
		return true
	default:
		return false
	}
}

func (e *localLock) take(ctx context.Context) error {
	select {
	case e.slot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *localLock) give() { <-e.slot }

// Sorting prevents two runs taking the same locks in opposite orders.
func (l *projectLocker) acquireAll(ctx context.Context, projectPaths []string) (func(), error) {
	sorted := slices.Clone(projectPaths)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)

	releases := make([]func(), 0, len(sorted))
	releaseAll := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	for _, p := range sorted {
		rel, err := l.acquire(ctx, p)
		if err != nil {
			releaseAll()
			return nil, err
		}
		releases = append(releases, rel)
	}
	return releaseAll, nil
}

// Resolve symlinks so aliases share a lock namespace.
func resolvedRoot(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	return filepath.Clean(abs)
}

// lockPath maps a workspace-relative project path to its lock file, mirroring the
// project tree. The root project ("." or "") locks <dir>/lock.
func (l *projectLocker) lockPath(projectPath string) string {
	p := strings.TrimSpace(projectPath)
	if p == "" || p == "." {
		return filepath.Join(l.dir, lockFileName)
	}
	return filepath.Join(l.dir, filepath.FromSlash(p), lockFileName)
}

// Owner records explain contention. The file lock decides ownership.
type processRecord struct {
	PID     int       `record:"pid"`
	Command string    `record:"command"`
	Dir     string    `record:"dir"`
	Started time.Time `record:"started,omitempty"`
	// Record the invocation that acquired the lock, even for nested runs.
	Inv string `record:"invocation,omitempty"`
	// Run is the outermost invocation the holder runs underneath (types.InvocationRoot).
	// A holder with the same Run as the acquirer is a sibling in the same run, and is
	// waited for rather than refused. Empty when the holder carried no ancestry, which
	// matches nothing.
	Run  string `record:"run,omitempty"`
	Root string `record:"root,omitempty"`
	Gate bool   `record:"gate,omitempty"`
	// Background says any run on the same tree may stop this holder.
	Background bool `record:"background,omitempty"`
}

// role names the holder in a lock decision.
func (o processRecord) role() string {
	if o.Background {
		return "the background refresh"
	}
	return "the earlier gate"
}

// Keep the owner record layout shared by readers and writers.
const (
	lockFileName = "lock"
	ownerSuffix  = ".owner"
	yieldSuffix  = ".yield"
)

// ownerPath is the owner record beside the lock file itself, so it inherits the same
// per-project directory layout and is removed with it.
func (l *projectLocker) ownerPath(projectPath string) string {
	return l.lockPath(projectPath) + ownerSuffix
}

// recordOwner writes the owner record after a successful acquire. Every failure is
// swallowed: not being able to say who holds a lock must never fail a run that
// already holds it.
func (l *projectLocker) recordOwner(ctx context.Context, projectPath string) {
	// Measure age from acquisition.
	_ = record.Write(l.ownerPath(projectPath), l.selfRecord(ctx, l.started)) // The flock owns exclusion even without a diagnostic record.
	l.clearStaleYield(projectPath)
}

// selfRecord builds this invocation's identity, the payload both the owner and
// yield records carry. Stored as one cattable file, so a stuck run is diagnosable
// with cat alone:
//
//	$ cat .magus/locks/*/lock.owner
//	command	magus run ci .
//	gate	true
//	pid	41221
func (l *projectLocker) selfRecord(ctx context.Context, started time.Time) processRecord {
	// The working directory is the process's, as the pid is: what the record identifies.
	dir, _ := os.Getwd()
	// An ancestor's ID would make siblings look reentrant.
	return processRecord{
		PID:        os.Getpid(),
		Command:    strings.Join(l.commandLine, " "),
		Dir:        dir,
		Started:    started,
		Inv:        recorder.InvocationIDFromContext(ctx),
		Run:        types.InvocationRoot(ctx),
		Root:       l.root,
		Gate:       l.gate,
		Background: l.background,
	}
}

func (l *projectLocker) describeOwner(projectPath string) string {
	return l.readOwner(projectPath).describe()
}

// describe is describeOwner's rendering, over a record the caller already read. One
// holder reads one way whether the reader is a fail-fast or a supersede.
func (o processRecord) describe() string {
	if o.PID == 0 {
		return ""
	}
	desc := fmt.Sprintf("pid %d", o.PID)
	if o.Command != "" {
		desc += fmt.Sprintf(" (%s)", o.Command)
	}
	if !o.Started.IsZero() {
		desc += fmt.Sprintf(", running %s", time.Since(o.Started).Round(time.Second))
	}
	if o.Dir != "" {
		desc += fmt.Sprintf(", in %s", o.Dir)
	}
	return desc
}

const lockStaleAfter = 10 * time.Minute

// yieldPath is the supersede request beside the lock file: one marker per project, naming
// the later gate that wants it.
func (l *projectLocker) yieldPath(projectPath string) string {
	return l.lockPath(projectPath) + yieldSuffix
}

// Only eligible holders can yield to a later invocation.
func (l *projectLocker) supersedes(projectPath string) (processRecord, bool) {
	if l.root == "" {
		return processRecord{}, false
	}
	rec := l.readOwner(projectPath)
	if rec.PID == 0 || rec.Root != l.root {
		return processRecord{}, false
	}
	if rec.Background {
		return rec, !l.background
	}
	if !l.gate || !rec.Gate {
		return processRecord{}, false
	}
	if rec.Started.IsZero() || !rec.Started.Before(l.started) {
		return processRecord{}, false
	}
	return rec, true
}

// A dead requester cannot supersede a live holder.
func (l *projectLocker) pendingYield(projectPath string) (processRecord, bool) {
	if (!l.gate && !l.background) || l.root == "" {
		return processRecord{}, false
	}
	rec := readRecord(l.yieldPath(projectPath))
	if rec.PID == 0 || rec.Root != l.root {
		return processRecord{}, false
	}
	// Background work answers any live requester, whichever began first.
	if !l.background && (!rec.Gate || !l.started.Before(rec.Started)) {
		return processRecord{}, false
	}
	if !pid.Alive(rec.PID) {
		_ = record.Remove(l.yieldPath(projectPath)) // Readers reject stale requests.
		return processRecord{}, false
	}
	return rec, true
}

// Remove the request when the caller stops waiting.
func (l *projectLocker) askHolderToYield(ctx context.Context, projectPath string) func() {
	path := l.yieldPath(projectPath)
	if record.Write(path, l.selfRecord(ctx, l.started)) != nil {
		return func() {}
	}
	return func() { _ = record.Remove(path) } // The requester is checked for liveness.
}

// Discard requests from a previous holder.
func (l *projectLocker) clearStaleYield(projectPath string) {
	rec := readRecord(l.yieldPath(projectPath))
	if rec.PID != 0 && l.started.Before(rec.Started) {
		return
	}
	_ = record.Remove(l.yieldPath(projectPath)) // Readers reject stale requests.
}

// Refuse contention if the holder does not yield in time.
func (l *projectLocker) takeBySuperseding(ctx context.Context, projectPath string, fl *flock.Flock, holder processRecord) (bool, error) {
	retract := l.askHolderToYield(ctx, projectPath)
	l.emitYieldWait(projectPath, holder)
	waitCtx, cancel := context.WithTimeout(ctx, supersedeYieldBound)
	defer cancel()
	got, err := fl.TryLockContext(waitCtx, lockPollEvery)
	retract()
	if err != nil || !got {
		if ctx.Err() != nil {
			return false, fmt.Errorf("workspace lock: gave up waiting for %s: %w", projectPath, ctx.Err())
		}
		l.emitSupersedeRefused(projectPath, holder)
		return false, nil
	}
	l.emitSuperseded(ctx, projectPath, holder)
	return true, nil
}

// emitYieldWait says what this run waits on and for how long, before it waits.
func (l *projectLocker) emitYieldWait(projectPath string, holder processRecord) {
	p := projectPath
	if p == "" {
		p = "."
	}
	msg := fmt.Sprintf("magus: asked %s on project %s to stop%s; waiting at most %s for it.", holder.role(), p, heldBy(holder.describe()), supersedeYieldBound)
	if l.rw != nil {
		_ = report.Record(l.rw, report.Notice{Level: slog.LevelInfo, Message: msg}) // A closed report stream cannot change the lock decision.
		return
	}
	fmt.Fprintln(l.out, msg)
}

// emitSupersedeRefused says the holder did not stop within the bound.
// This run is refused: a record of its own, because nothing was superseded.
func (l *projectLocker) emitSupersedeRefused(projectPath string, holder processRecord) {
	p := projectPath
	if p == "" {
		p = "."
	}
	if l.rw != nil {
		_ = report.Record(l.rw, report.LockSupersedeRefused{
			Project: p, HolderPID: holder.PID, Command: holder.Command, BoundMs: supersedeYieldBound.Milliseconds(),
		}) // The caller still receives the refusal.
		return
	}
	fmt.Fprintf(l.out, "magus: %s on project %s did not stop within %s; refusing instead of waiting for it.\n", holder.role(), p, supersedeYieldBound)
}

func (l *projectLocker) emitSuperseded(ctx context.Context, projectPath string, holder processRecord) {
	p := projectPath
	if p == "" {
		p = "."
	}
	if l.rw != nil {
		_ = report.Record(l.rw, report.LockSuperseded{Project: p, HolderPID: holder.PID, Command: holder.Command}) // The hold has already changed hands.
		return
	}
	if holder.Background {
		fmt.Fprintf(l.out, "magus: stopped the background refresh on project %s%s; the next read starts it again.\n",
			p, heldBy(holder.describe()))
	} else {
		fmt.Fprintf(l.out, "magus: superseded the earlier gate on project %s%s; its verdict would have described a tree that has since changed.\n",
			p, heldBy(holder.describe()))
	}
	slog.InfoContext(ctx, "lock.superseded",
		slog.String("project", p),
		slog.Int("holder_pid", holder.PID),
		slog.String("holder_command", holder.Command))
}

// removeOwner clears the owner record on release so a later reader never attributes a
// lock to a process that has finished. Best-effort, like the write.
func (l *projectLocker) removeOwner(projectPath string) {
	_ = record.Remove(l.ownerPath(projectPath)) // Readers verify ownership against the flock.
}

// Held reports active project locks with readable owner records.
func Held(cacheDir, workspaceRoot string) []daemon.Lock {
	dir := workspace.LocksDir(cacheDir, workspaceRoot)
	var out []daemon.Lock
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, lockFileName+ownerSuffix) {
			return nil //nolint:nilerr // a walk error on one entry must not abort the report
		}
		o := readRecord(path)
		if o.PID == 0 {
			return nil // unreadable or malformed: skipped, not fatal to the report
		}
		rel, rerr := filepath.Rel(dir, filepath.Dir(path))
		if rerr != nil {
			return nil //nolint:nilerr // an unrelatable path is skipped, not fatal to the report
		}
		project := filepath.ToSlash(rel)
		if project == "." || project == "" {
			project = "."
		}
		// A killed process can leave a record behind.
		if !lockIsHeld(strings.TrimSuffix(path, ownerSuffix)) {
			return nil
		}
		lock := daemon.Lock{
			Project: project, PID: o.PID, Command: o.Command, Dir: o.Dir,
			StaleAfterSeconds: int(lockStaleAfter / time.Second),
			AcquireTime:       o.Started,
		}
		out = append(out, lock)
		return nil
	}) // Report only holders with readable records.
	slices.SortFunc(out, func(a, b daemon.Lock) int { return strings.Compare(a.Project, b.Project) })
	return out
}

// readOwner decodes the owner record, or returns a zero record when there is nothing
// trustworthy to read. The structured form both the stderr line and the sticky region
// are built from, so neither has to parse the other's text.
func (l *projectLocker) readOwner(projectPath string) processRecord {
	return readRecord(l.ownerPath(projectPath))
}

// Unreadable records carry no evidence of ownership.
func readRecord(dir string) processRecord {
	var rec processRecord
	if err := record.Read(dir, &rec); err != nil {
		return processRecord{}
	}
	return rec
}

func releaseFlock(fl *flock.Flock) {
	if err := fl.Unlock(); err != nil {
		slog.WarnContext(context.Background(), "lock.release", attr.Error(err))
	}
}

// Probe the file lock because a stale record can outlive its owner.
func lockIsHeld(path string) bool {
	local := processLocks.join(path)
	defer processLocks.leave(path, local)
	if !local.tryTake() {
		return true
	}
	defer local.give()
	fl := flock.New(path)
	got, err := fl.TryLock()
	if err != nil {
		return true // cannot tell; assume held rather than erase a real holder
	}
	if got {
		releaseFlock(fl)
		return false
	}
	return true
}
