package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// judgeReserve is held back from every phase for wording the verdict and writing the trail
// row once the phases are done.
const judgeReserve = 500 * time.Millisecond

// watchdogMargin is how much sooner than its host a wiring's watchdog stops a hook.
const watchdogMargin = time.Second

// hookBudget bounds one hook judgment: the host's declared timeout less the watchdog's
// margin and judgeReserve. It bounds a rule that hangs, not a person's wait. A host that
// declares none gets dryRunBudget.
func hookBudget(limits types.Limits, known bool) time.Duration {
	if !known || limits.HookTimeoutMs <= 0 {
		return dryRunBudget
	}
	return max(time.Duration(limits.HookTimeoutMs)*time.Millisecond-watchdogMargin-judgeReserve, 0)
}

type hookBudgetKey struct{}

// withHookBudget sets the bound WithHookDeadline gives a judgment on ctx.
func withHookBudget(ctx context.Context, budget time.Duration) context.Context {
	return context.WithValue(ctx, hookBudgetKey{}, budget)
}

// judgmentBudget is the bound withHookBudget set on ctx, else dryRunBudget.
// It is the whole judgment's bound, which its phases share.
func judgmentBudget(ctx context.Context) time.Duration {
	if budget, ok := ctx.Value(hookBudgetKey{}).(time.Duration); ok {
		return budget
	}
	return dryRunBudget
}

// The phases of a judgment, as the trail row names them. phaseAnswer is the bound
// JudgeWithin holds the whole judgment to.
const (
	phaseLoadRules       = "load_rules"
	phaseApprovedResolve = "approved_resolve"
	phaseApprovedRule    = "approved_rule"
	phaseWorktreeRule    = "worktree_rule"
	phaseInspect         = "inspect"
	phaseJobRows         = "job_rows"
	phaseJudge           = "judge"
	phaseAnswer          = "answer"
	// Spans that enclose the shorter phases above, so they overlap them.
	phaseBuiltinRules = "builtin_rules"
	phaseNotices      = "notices"
)

// WithHookDeadline bounds ctx to the budget withHookBudget set on it, from now. A deadline
// ctx already carries that falls earlier stands.
func WithHookDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, judgmentBudget(ctx))
}

// HookDeadlineEnv hands a delegating magus's hook deadline to its delegate,
// in unix milliseconds.
const HookDeadlineEnv = "__MAGUS_HOOK_DEADLINE"

// delegateGrace is how long a delegating magus outlives its own deadline
// before it kills the delegate. The delegate's unjudged answer is due
// judgeReserve after that deadline and must land first.
const delegateGrace = judgeReserve + 250*time.Millisecond

// delegateWaitDelay is how long a delegate's output may stay open past its
// exit or its kill, as a grandchild holding the pipe would keep it.
const delegateWaitDelay = 250 * time.Millisecond

// DelegateEnd is how a delegate a hook call was handed to ended.
type DelegateEnd int

const (
	// DelegateExited: it ran to its own exit, whose status the error carries.
	DelegateExited DelegateEnd = iota
	// DelegateKilledUnanswered: it was killed before writing to stdout, so the
	// host has no verdict yet.
	DelegateKilledUnanswered
	// DelegateKilledAnswering: it was killed after writing to stdout. What it
	// wrote stands, and may be cut short.
	DelegateKilledAnswering
)

// RunDelegate runs the binary at path, a hook call's delegate, and waits for
// it. ctx's deadline goes with it in HookDeadlineEnv. It is killed once ctx
// has been done for delegateGrace, which lets it answer unjudged first.
// The end is a kill only when the grace ran out and a signal ended it.
// err is the command's own.
func RunDelegate(ctx context.Context, path string, args, env []string, stdin io.Reader, stdout, stderr io.Writer) (DelegateEnd, error) {
	graced, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(delegateGrace, cancel) })
	defer stop()
	cmd := exec.CommandContext(graced, path, args...)
	cmd.Env = slices.Clone(env)
	if deadline, ok := ctx.Deadline(); ok {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", HookDeadlineEnv, deadline.UnixMilli()))
	}
	if stamps, ok := ctx.Value(hookStampsKey{}).(hookStamps); ok {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d", hookShellStartedEnv, stamps.started.UnixMilli()))
		if stamps.glue != "" {
			cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", hookStartedEnv, stamps.glue))
		}
	}
	out := &countingWriter{w: stdout}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, out, stderr
	cmd.Cancel = func() error { return cmd.Process.Kill() }
	cmd.WaitDelay = delegateWaitDelay
	err := cmd.Run()
	switch {
	case graced.Err() == nil || cmd.ProcessState == nil || cmd.ProcessState.Exited():
		return DelegateExited, err
	case out.wrote.Load():
		return DelegateKilledAnswering, err
	}
	return DelegateKilledUnanswered, err
}

// hookStartedEnv is when the hook's glue started, in unix milliseconds. `magus shell`
// inherits it from the glue.
const hookStartedEnv = "__MAGUS_HOOK_STARTED"

// hookShellStartedEnv is when a delegating `magus shell` started, in unix milliseconds,
// handed to its delegate.
const hookShellStartedEnv = "__MAGUS_HOOK_SHELL_STARTED"

// The phases a hook spends before the judging process starts, first on its trail row.
const (
	phaseHookGlue     = "hook_glue"
	phaseHookDelegate = "hook_delegate"
)

type hookStampsKey struct{}

// hookStamps is when the glue and this process started, and the phases they show were
// spent before this process judged.
type hookStamps struct {
	glue    string
	started time.Time
	before  []journal.Phase
}

// phasesBeforeJudgment times the glue up to the first `magus shell`. When a magus handed
// the call on, it also times that magus up to started. A stamp that is missing,
// unreadable or later than what follows it times nothing.
func phasesBeforeJudgment(glue, shell string, started time.Time) []journal.Phase {
	at := func(value string) (time.Time, bool) {
		ms, err := strconv.ParseInt(value, 10, 64)
		return time.UnixMilli(ms), err == nil && ms > 0
	}
	var out []journal.Phase
	glueAt, hasGlue := at(glue)
	shellAt, delegated := at(shell)
	if !delegated {
		shellAt = started
	}
	if hasGlue && !glueAt.After(shellAt) {
		out = append(out, timedPhase(phaseHookGlue, shellAt.Sub(glueAt), 0, false))
	}
	if delegated && !shellAt.After(started) {
		out = append(out, timedPhase(phaseHookDelegate, started.Sub(shellAt), 0, false))
	}
	return out
}

// countingWriter is w, noting whether any byte went through it.
type countingWriter struct {
	w     io.Writer
	wrote atomic.Bool
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		c.wrote.Store(true)
	}
	return c.w.Write(p)
}

// WithInheritedHookDeadline bounds ctx to the deadline in value, a
// HookDeadlineEnv reading. An empty value changes nothing. A value that is not
// unix milliseconds, or is already past, is an error: no delegating magus sets one.
func WithInheritedHookDeadline(ctx context.Context, value string) (context.Context, context.CancelFunc, error) {
	if value == "" {
		return ctx, func() {}, nil
	}
	ms, err := strconv.ParseInt(value, 10, 64)
	if err != nil || ms <= 0 {
		return ctx, func() {}, fmt.Errorf("%s=%q is not a deadline in unix milliseconds, so the budget of the magus that handed this call on is unknown", HookDeadlineEnv, value)
	}
	deadline := time.UnixMilli(ms)
	if left := time.Until(deadline); left <= 0 {
		return ctx, func() {}, fmt.Errorf("%s=%q passed %s ago, so the magus that handed this call on had no budget left for it", HookDeadlineEnv, value, roundBudget(-left))
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	return ctx, cancel, nil
}

// dryRunBudget bounds a dry-run judgment. No host waits on it, but a fork or a verb's own
// edit must not hang on a rule that loops.
const dryRunBudget = 2 * time.Minute

type dryRunKey struct{}

// withDryRunDeadline bounds ctx to dryRunBudget and marks it a dry run, so a lapse is worded
// as a call not graded rather than one the host would have cut off.
func withDryRunDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, dryRunBudget)
	return context.WithValue(ctx, dryRunKey{}, true), cancel
}

func isDryRun(ctx context.Context) bool {
	dry, _ := ctx.Value(dryRunKey{}).(bool)
	return dry
}

// untilReserve is what remains of ctx's deadline less judgeReserve, never
// negative. bounded is false when ctx has no deadline.
func untilReserve(ctx context.Context) (budget time.Duration, bounded bool) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0, false
	}
	return max(time.Until(deadline)-judgeReserve, 0), true
}

// phaseBudget is what a phase may spend: what remains of ctx's deadline less judgeReserve,
// or the hook's budget when ctx has no deadline. Phases share the one deadline.
func phaseBudget(ctx context.Context) time.Duration {
	if budget, bounded := untilReserve(ctx); bounded {
		return budget
	}
	return judgmentBudget(ctx)
}

// TimeRuleLoad runs load, which reads the workspace's guard rules, and times it against
// what remains of ctx's deadline. The phase is lapsed only when load failed after the
// deadline passed.
//
// load runs under ctx itself: the loaded session keeps that context, so a
// narrower one would end every rule call after it. With no deadline on ctx
// the load has no budget and never lapses.
//
// A load that does not stop at the deadline is waited for, so a late answer still spares
// what only a loaded policy can tell apart; a hook bounds the whole judgment, the load
// included, with JudgeWithin.
func TimeRuleLoad[T any](ctx context.Context, load func() (T, error)) (T, journal.Phase, error) {
	log := judgmentPhases(ctx)
	log.begin(phaseLoadRules)
	budget, _ := untilReserve(ctx)
	start := time.Now()
	got, err := load()
	log.idle()
	return got, journal.Phase{
		Name:      phaseLoadRules,
		ElapsedMs: time.Since(start).Milliseconds(),
		BudgetMs:  budget.Milliseconds(),
		Lapsed:    err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded),
	}, err
}

// awaitDeadline runs work on a goroutine of its own and waits for it until ctx is done,
// then answers ctx's error unless work answered by then. work is left running past that.
func awaitDeadline[T any](ctx context.Context, work func() (T, error)) (T, error) {
	type answer struct {
		value T
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		v, err := work()
		done <- answer{v, err}
	}()
	select {
	case a := <-done:
		return a.value, a.err
	case <-ctx.Done():
	}
	select {
	case a := <-done:
		return a.value, a.err
	default:
		if leftRunning != nil {
			leftRunning(func() { <-done })
		}
		var zero T
		return zero, ctx.Err()
	}
}

// leftRunning, when set, is handed a wait for each piece of work awaitDeadline or
// JudgeWithin stopped waiting for; the wait returns once that work has. Production leaves
// it nil. Tests set it, because lapsed work reads the XDG dirs when it runs and so writes
// under whichever test sets them next.
var leftRunning func(wait func())

// boundedPhase runs call as phase of the judgment on ctx, waiting until
// judgeReserve before ctx's deadline. A lapsed phase answers
// context.DeadlineExceeded at once to every later call.
// call runs without ctx's cancel, so a memoized answer is never cancelled.
func boundedPhase[T any](ctx context.Context, phase string, call func(context.Context) (T, error)) (T, error) {
	log := judgmentPhases(ctx)
	if log.lapsed(phase) {
		var zero T
		return zero, context.DeadlineExceeded
	}
	log.begin(phase)
	budget := phaseBudget(ctx)
	wait, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	start := time.Now()
	detached := context.WithoutCancel(ctx)
	v, err := awaitDeadline(wait, func() (T, error) { return call(detached) })
	log.record(timedPhase(phase, time.Since(start), budget, err != nil && wait.Err() != nil))
	return v, err
}

// JudgeLapsed is [Judge], and whether its deny describes the clock and not the
// call. A rule's own deny stays a deny when some other phase ran out of time.
func JudgeLapsed(ctx context.Context, deps Dependencies, req Request) (verdict.Judgment, bool) {
	log := &phaseLog{start: time.Now()}
	v := Judge(context.WithValue(ctx, phaseLogKey{}, log), deps, req)
	return v, v.Decision == verdict.Deny && log.lapseDenied()
}

// JudgeWithin runs judge for req and answers by ctx's hook deadline plus judgeReserve.
// Past that it refuses the call as not judged. A host that cuts a hook off runs the call
// unjudged and silently, so a refusal on time beats a late verdict. A dry run is judged to
// the end, and an inert tool's call passes unjudged.
func JudgeWithin(ctx context.Context, base Dependencies, req Request, judge func(context.Context) verdict.Judgment) verdict.Judgment {
	if inertCall(req) {
		return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	}
	if req.DryRun {
		return judge(ctx)
	}
	ctx, cancel := WithHookDeadline(ctx)
	defer cancel()
	if begunJudgment(ctx).path == "" {
		ctx = BeginJudgment(ctx, base.CacheDir, req)
	}
	log := &phaseLog{start: time.Now()}
	if stamps, ok := ctx.Value(hookStampsKey{}).(hookStamps); ok {
		for _, p := range stamps.before {
			log.record(p)
		}
	}
	ctx = jobs.WithCallClock(context.WithValue(ctx, phaseLogKey{}, log), log.beginCall)
	deadline, _ := ctx.Deadline()
	done := make(chan verdict.Judgment, 1)
	go func() { done <- judge(ctx) }()
	timer := time.NewTimer(time.Until(deadline) + judgeReserve)
	defer timer.Stop()
	select {
	case v := <-done:
		return v
	case <-timer.C:
		if leftRunning != nil {
			leftRunning(func() { <-done })
		}
		return unjudged(context.WithoutCancel(ctx), base, req, log)
	}
}

// writesOnlyOutside reports a line that only reads but for file redirects and tee's files,
// each placed outside root and every git checkout; a target the line does not determine is
// never outside. A lapse passes it: what stalls is the nested write judgment a heredoc
// costs, and nothing a rule guards is written.
func writesOnlyOutside(command string, d Dialect, start, root, home string) bool {
	f, err := parseFile(command, d)
	if err != nil {
		return false
	}
	dirs := stmtDirs(f, command, start, home)
	outside := func(w *syntax.Word, s *syntax.Stmt) bool {
		p, ok := placePath(placeableWord(command, w), dirs[s], home)
		if !ok || (root != "" && within(p, root)) {
			return false
		}
		_, _, inCheckout := gitCheckout(filepath.Dir(p))
		return !inCheckout
	}
	wrote, ok := false, true
	syntax.Walk(f, func(n syntax.Node) bool {
		s, isStmt := n.(*syntax.Stmt)
		if !ok || !isStmt {
			return ok
		}
		var w bool
		w, ok = stripOutsideWrites(command, s, outside)
		wrote = wrote || w
		return ok
	})
	if !ok || !wrote {
		return false
	}
	var rest strings.Builder
	if err := syntax.NewPrinter().Print(&rest, f); err != nil {
		return false
	}
	return readOnlyLine(rest.String(), d)
}

// stripOutsideWrites removes s's file redirects and turns a tee into cat once outside
// accepts every file they write, so what is left of s grades as a read. ok is false at the
// first file outside refuses, and s is then left part-stripped.
func stripOutsideWrites(command string, s *syntax.Stmt, outside func(*syntax.Word, *syntax.Stmt) bool) (wrote, ok bool) {
	kept := s.Redirs[:0]
	for _, r := range s.Redirs {
		if !writesToFile(r.Op) || duplicatesDescriptor(r) || redirectWord(r) == "/dev/null" {
			kept = append(kept, r)
			continue
		}
		if !outside(r.Word, s) {
			return wrote, false
		}
		wrote = true
	}
	s.Redirs = kept
	call, isCall := s.Cmd.(*syntax.CallExpr)
	if !isCall || len(call.Args) < 2 {
		return wrote, true
	}
	if name, _ := plainWord(call.Args[0]); path.Base(name) != "tee" {
		return wrote, true
	}
	for _, w := range call.Args[1:] {
		if strings.HasPrefix(placeableWord(command, w), "-") {
			continue
		}
		if !outside(w, s) {
			return wrote, false
		}
		wrote = true
	}
	// With its files placed, tee is cat: it copies stdin to stdout.
	call.Args = []*syntax.Word{{Parts: []syntax.WordPart{&syntax.Lit{Value: "cat"}}}}
	return wrote, true
}

// unjudged answers a hook call whose judgment missed the bound. Nothing judged the call,
// so it is refused as not judged, unless a built-in rule that reads only the call refused
// it first. A call with nothing to judge defers.
func unjudged(ctx context.Context, base Dependencies, req Request, log *phaseLog) verdict.Judgment {
	elapsed := time.Since(log.start)
	budget := judgmentBudget(ctx)
	deferred := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	who := hookAttribution{Host: req.Host, Form: req.Form, Session: req.Session, Agent: req.Agent, Transcript: req.Transcript, Event: req.Event, Window: req.Window}
	input, isPath, callDir := req.Input, req.IsPath, ""
	if filepath.IsAbs(req.Dir) {
		callDir = req.Dir
		ctx = withHookContext(ctx, base, req.Dir)
	}
	env, isEnvelope := decodeHookEnvelope(req.Input, req.Tools)
	if isEnvelope {
		ctx = withHookContext(ctx, base, env.Cwd)
		if callDir == "" && filepath.IsAbs(env.Cwd) {
			callDir = env.Cwd
		}
		who.Session = cmp.Or(who.Session, env.Who.Session)
		who.Transcript = cmp.Or(who.Transcript, env.Who.Transcript)
		who.Event = cmp.Or(who.Event, env.Who.Event)
		who.Agent = cmp.Or(who.Agent, env.Who.Agent)
		input, isPath = cmp.Or(env.Read, env.Value), isPath || env.IsPath
	}
	// The host got its answer in time, so the call's judgment mark ends.
	mark := begunJudgment(ctx)
	mark.end()
	if req.Observe || req.Message || input == "" || (isEnvelope && (env.NothingToJudge || env.LoadedSkill != "")) {
		return deferred
	}
	stalled, isStalled := log.stalled()
	finished := log.finished()
	// A hook carries no flag: a worker's lease is its binding, which a lapse
	// may have beaten Judge to reading.
	lease, leaseFrom := resolveLease(who, req.Lease, boundJob(who, hookLocation(ctx, base)).Job)
	tool := hookToolCommand
	call := judgedCall{seam: seamCommand, what: "this command", lease: lease, command: input, dialect: effectiveDialect(base.ShellDialect)}
	switch {
	case isPath:
		tool = hookToolWrite
		call = judgedCall{seam: seamWrite, changes: true, what: "this file write", lease: lease, path: input}
	case env.IsSpawn:
		call = judgedCall{seam: seamSpawn, changes: true, what: "a subagent spawn", lease: lease}
	}
	judged := deferred
	judged.Lease, judged.LeaseFrom = lease, string(leaseFrom)
	builtins := lapsedRules(ctx, base, log, req, env, who, input, isPath, hookLocation(ctx, base).cacheDir, callDir)
	switch {
	case builtins.Deny != "":
		judged.Decision, judged.Reason, judged.Rule = verdict.Deny, builtins.Deny, builtins.RuleName()
	case env.IsContinue:
		// A message changes nothing magus judges, so a lapse never holds it.
	default:
		lapse := ruleLapse{budget: budget, said: lapseWording{"the guard's judgment", "finish"}, stopped: stallSite(stalled, isStalled, finished), slowest: log.slowestCall(elapsed)}
		judged.Decision, judged.Reason, judged.Rule = verdict.Deny, lapseReason(call, lapse, false), string(advisoryUnfinished)
	}
	row := &phaseLog{start: log.start, done: finished}
	if isStalled {
		row.done = append(row.done, stalled)
	}
	row.done = append(row.done, timedPhase(phaseAnswer, elapsed, budget, true))
	ctx = context.WithValue(ctx, phaseLogKey{}, row)
	appendHookActivity(ctx, hookLocation(ctx, base), input, who, tool, lease, "", "", "", judged, workspaceRuleRecord{}, base.judging(callDir))
	return judged
}

// stallSite words where a lapsed judgment stopped: in the phase underway, else after the
// last one it finished.
func stallSite(stalled journal.Phase, isStalled bool, finished []journal.Phase) string {
	switch {
	case isStalled:
		return fmt.Sprintf("in its %s phase, %s in", stalled.Name, roundBudget(time.Duration(stalled.ElapsedMs)*time.Millisecond))
	case len(finished) > 0:
		return fmt.Sprintf("after its %s phase", finished[len(finished)-1].Name)
	}
	return "before its first phase"
}

// phaseLog collects the phases of one judgment for its trail row, the one underway, and the
// dependencies it loaded, which a lapse grades the built-in rules by. The judgment writes
// it while JudgeWithin may read it to word a lapse, hence the lock. Every method is a no-op,
// or answers zero, on a nil log.
type phaseLog struct {
	start time.Time

	mu      sync.Mutex
	done    []journal.Phase
	running string
	since   time.Time
	// span is the open enclosing phase, named by a lapse between shorter ones.
	span      string
	spanSince time.Time
	// deps is what the judgment loaded, nil until it has.
	deps *Dependencies
	// denied is whether denyLapse refused the call for the clock.
	denied bool
	// unread is whether an unverified read did not finish, whether or not its own phase
	// lapsed.
	unread bool
	calls  []*openedCall
}

// openedCall is a timed call as the log holds it; took is set once it ends.
type openedCall struct {
	name  string
	start time.Time
	took  time.Duration
	ended bool
}

// beginCall times one call from now and returns its end: a jobs.CallClock.
func (l *phaseLog) beginCall(name string) (end func()) {
	if l == nil {
		return func() {}
	}
	c := &openedCall{name: name, start: time.Now()}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, c)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		c.took, c.ended = time.Since(c.start), true
		l.done = append(l.done, timedPhase(c.name, c.took, 0, false))
	}
}

// slowestCall is the longest call so far, an open one timed to now, of a
// phase that has spent of.
func (l *phaseLog) slowestCall(of time.Duration) timedCall {
	if l == nil {
		return timedCall{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var slowest timedCall
	for _, c := range l.calls {
		took := c.took
		if !c.ended {
			took = time.Since(c.start)
		}
		if took > slowest.took {
			slowest = timedCall{name: c.name, took: took, of: of, open: !c.ended}
		}
	}
	return slowest
}

type phaseLogKey struct{}

// withPhaseLog starts timing a judgment, with the rule load its caller timed, if any, as
// the first phase. A log JudgeWithin already put on ctx is the one used, so a lapse can
// name what the judgment had reached.
func withPhaseLog(ctx context.Context, load journal.Phase) context.Context {
	l := judgmentPhases(ctx)
	if l == nil {
		l = &phaseLog{start: time.Now()}
		ctx = context.WithValue(ctx, phaseLogKey{}, l)
	}
	if load.Name != "" {
		l.record(load)
	}
	return ctx
}

// judgmentPhases is the judgment's phase log, nil outside Judge and JudgeWithin.
func judgmentPhases(ctx context.Context) *phaseLog {
	l, _ := ctx.Value(phaseLogKey{}).(*phaseLog)
	return l
}

// begin notes that phase started now.
func (l *phaseLog) begin(phase string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running, l.since = phase, time.Now()
}

// enclose closes any open span and opens phase, recording the closed one.
func (l *phaseLog) enclose(phase string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.span != "" {
		l.done = append(l.done, timedPhase(l.span, time.Since(l.spanSince), 0, false))
	}
	l.span, l.spanSince = phase, time.Now()
}

// idle notes that no phase is running.
func (l *phaseLog) idle() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running = ""
}

// record adds one finished phase, ending it as the one underway.
func (l *phaseLog) record(p journal.Phase) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.done = append(l.done, p)
	if l.running == p.Name {
		l.running = ""
	}
}

// finished is a copy of the recorded phases.
func (l *phaseLog) finished() []journal.Phase {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.done)
}

// lapsed reports whether a recorded phase named name ran out of time.
func (l *phaseLog) lapsed(name string) bool {
	_, ok := l.lapsedPhase(name)
	return ok
}

// lapsedPhase is the first recorded phase named name that ran out of time.
func (l *phaseLog) lapsedPhase(name string) (journal.Phase, bool) {
	if l == nil {
		return journal.Phase{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.done, func(p journal.Phase) bool { return p.Name == name && p.Lapsed })
	if i < 0 {
		return journal.Phase{}, false
	}
	return l.done[i], true
}

// markLapseDenied records that the judgment's deny describes the clock.
func (l *phaseLog) markLapseDenied() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.denied = true
}

// lapseDenied reports what markLapseDenied recorded.
func (l *phaseLog) lapseDenied() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.denied
}

// markUnread records that an unverified read did not finish.
func (l *phaseLog) markUnread() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.unread = true
}

// wentUnread reports what markUnread recorded.
func (l *phaseLog) wentUnread() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.unread
}

// settle records the dependencies the judgment loaded, for a lapse to grade the call by.
func (l *phaseLog) settle(deps Dependencies) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deps = &deps
}

// settled is what settle recorded, false before the judgment loaded anything.
func (l *phaseLog) settled() (Dependencies, bool) {
	if l == nil {
		return Dependencies{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deps == nil {
		return Dependencies{}, false
	}
	return *l.deps, true
}

// stalled is the phase underway, lapsed and timed from its start; false when none is.
func (l *phaseLog) stalled() (journal.Phase, bool) {
	if l == nil {
		return journal.Phase{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.running != "":
		return journal.Phase{Name: l.running, ElapsedMs: time.Since(l.since).Milliseconds(), Lapsed: true}, true
	case l.span != "":
		return journal.Phase{Name: l.span, ElapsedMs: time.Since(l.spanSince).Milliseconds(), Lapsed: true}, true
	}
	return journal.Phase{}, false
}

// phases is every recorded phase, then the whole judgment so far.
func (l *phaseLog) phases() []journal.Phase {
	if l == nil {
		return nil
	}
	return append(l.finished(), journal.Phase{Name: phaseJudge, ElapsedMs: time.Since(l.start).Milliseconds()})
}

// timedPhase is one phase's trail entry.
func timedPhase(name string, elapsed, budget time.Duration, lapsed bool) journal.Phase {
	return journal.Phase{Name: name, ElapsedMs: elapsed.Milliseconds(), BudgetMs: budget.Milliseconds(), Lapsed: lapsed}
}

// ruleLapse is a phase of a judgment that ran out of its share of the deadline.
type ruleLapse struct {
	// side is the side the phase belongs to, as Event.DecidedBy names it.
	side   string
	budget time.Duration
	// said words the phase for a reader who has not been told the side: "the approved
	// magus\guard.command rule" did not "answer". failed words it under the side's own
	// failure line: "the rule" did not "answer".
	said, failed lapseWording
	// slowest is the phase's longest timed call, zero when it timed none.
	slowest timedCall
	// stopped says where the judgment stopped, "" when unknown.
	stopped string
}

// timedCall is one call a judgment timed. took is how long it ran, or has
// run so far while open, of the phase's time spent.
type timedCall struct {
	name     string
	took, of time.Duration
	open     bool
}

// lapseWording is a phase as one sentence names it: subject did not verb within the budget.
type lapseWording struct {
	subject, verb string
}

// clause words the phase against budget, or as having had none left at all.
func (w lapseWording) clause(budget time.Duration) string {
	if budget <= 0 {
		return w.subject + " had no time left before the guard's deadline"
	}
	return fmt.Sprintf("%s did not %s within %s", w.subject, w.verb, roundBudget(budget).String())
}

// what says what ran out, and of how much: "the approved magus\guard.command rule did not
// answer within 2.1s".
func (l ruleLapse) what() string { return l.said.clause(l.budget) }

// failure is the side's failure line: "the rule did not answer within 2.1s".
func (l ruleLapse) failure() string { return l.failed.clause(l.budget) }

// roundBudget rounds a budget for a reader: tenths of a second from one second up.
func roundBudget(d time.Duration) time.Duration {
	if d >= time.Second {
		return d.Round(100 * time.Millisecond)
	}
	return d.Round(time.Millisecond)
}

// lapseReason refuses a call whose judgment ran out of time. It says the call was not
// judged, which is no verdict, and names the dry run that finishes the judgment off the
// hook. dryRun words it for that dry run.
func lapseReason(call judgedCall, l ruleLapse, dryRun bool) string {
	stopped := l.what()
	if l.stopped != "" {
		stopped += ", stopping " + l.stopped
	}
	if l.slowest.name != "" {
		stopped += fmt.Sprintf("; its slowest host call, %s, took %s", l.slowest.name, roundBudget(l.slowest.took))
		if l.slowest.open {
			stopped += " and was still running"
		}
	}
	if dryRun {
		return fmt.Sprintf("Not judged: magus did not finish judging %s: %s. "+
			"A dry run is bounded at %s, and a rule that outlasts it is a rule that hangs: report it.",
			call.what, stopped, dryRunBudget)
	}
	return fmt.Sprintf("Not judged: magus did not finish judging %s: %s. "+
		"Nothing ran, and this is no verdict on the call. "+
		"Finish the same judgment off the hook, bounded at %s, then retry the call:\n  %s",
		call.what, stopped, dryRunBudget, dryRunLine(call))
}

// dryRunLine is the command that judges call to the end, off the hook.
func dryRunLine(call judgedCall) string {
	switch {
	case call.path != "":
		return dryRunShell("--path", shellQuoted(call.path))
	case call.command != "":
		return dryRunShell(shellQuoted(call.command))
	}
	return dryRunShell() + ", with the same call on stdin"
}

// dryRunShell is the dry-run judgment of args, spelled as this binary was invoked so
// the line runs the binary that printed it. --dry-run is global: it precedes the command.
func dryRunShell(args ...string) string {
	return strings.Join(append([]string{hint.BinaryName(), "--dry-run", hint.Shell.Leaf()}, args...), " ")
}

// shellQuoted is s as one POSIX shell word. Only a NUL byte fails syntax.Quote, and that
// word is single-quoted as is.
func shellQuoted(s string) string {
	if q, err := syntax.Quote(s, syntax.LangPOSIX); err == nil {
		return q
	}
	return fmt.Sprintf("'%s'", strings.ReplaceAll(s, "'", `'\''`))
}
