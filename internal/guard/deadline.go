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
	jobstore "github.com/egladman/magus/internal/job"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// hookBudget bounds one hook judgment, from the moment magus starts judging to its verdict.
// It answers well inside the ten seconds a shipped wiring waits on a hook: the rest is
// process start and exit.
const hookBudget = 7 * time.Second

// judgeReserve is held back from every phase for wording the verdict and writing the trail
// row once the phases are done.
const judgeReserve = 500 * time.Millisecond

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

// WithHookDeadline bounds ctx to the hook's budget from now, seven seconds against the
// host's ten. A deadline ctx already carries that falls earlier stands.
func WithHookDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, hookBudget)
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
			cmd.Env = append(cmd.Env, HookStartedEnv+"="+stamps.glue)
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

// HookStartedEnv is when the hook's glue started, in unix milliseconds. `magus shell`
// inherits it from the glue.
const HookStartedEnv = "__MAGUS_HOOK_STARTED"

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
// unix milliseconds, is already past, or lies beyond hookBudget from now is an
// error: no delegating magus sets one.
func WithInheritedHookDeadline(ctx context.Context, value string) (context.Context, context.CancelFunc, error) {
	if value == "" {
		return ctx, func() {}, nil
	}
	ms, err := strconv.ParseInt(value, 10, 64)
	if err != nil || ms <= 0 {
		return ctx, func() {}, fmt.Errorf("%s=%q is not a deadline in unix milliseconds, so the budget of the magus that handed this call on is unknown", HookDeadlineEnv, value)
	}
	deadline := time.UnixMilli(ms)
	switch left := time.Until(deadline); {
	case left <= 0:
		return ctx, func() {}, fmt.Errorf("%s=%q passed %s ago, so the magus that handed this call on had no budget left for it", HookDeadlineEnv, value, roundBudget(-left))
	case left > hookBudget:
		return ctx, func() {}, fmt.Errorf("%s=%q is %s away, past the hook's %s budget, so no magus handing this call on set it", HookDeadlineEnv, value, roundBudget(left), hookBudget)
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
	budget, bounded := untilReserve(ctx)
	if !bounded {
		budget = hookBudget
	}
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

// JudgeWithin runs judge, a hook judgment for req, and answers by the hook's deadline on
// ctx plus judgeReserve whether or not judge has: past that it answers unjudged, recorded
// on the trail with the judgment lapsed, and leaves judge running for the process exit to
// reclaim. A dry run has no host waiting on it and is judged to the end.
//
// Judge bounds each workspace rule phase, but not everything else on its path: a rule that
// opens the workspace, the host's hook timeout read off its harness, a lock held by another
// process. A host that cuts a hook off runs the call with no rule applied and tells the
// agent nothing, so a late verdict is worth less than an unjudged one on time.
//
// base resolves the trail's location, names the judging binary and carries the spell
// catalog when judge has not answered; judge loads the rest itself, inside the bound.
//
// A call to a tool the host's tool rows call inert, carrying nothing a rule reads, passes
// without judge running at all: every tool reaches the guard, and loading the workspace's
// rules for a todo list costs the host a hook's worth of waiting.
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
	ctx = jobstore.WithCallClock(context.WithValue(ctx, phaseLogKey{}, log), log.beginCall)
	deadline, _ := ctx.Deadline()
	done := make(chan verdict.Judgment, 1)
	go func() { done <- judge(ctx) }()
	timer := time.NewTimer(time.Until(deadline) + judgeReserve)
	defer timer.Stop()
	select {
	case v := <-done:
		begunJudgment(ctx).answeredInTime()
		return v
	case <-timer.C:
		if leftRunning != nil {
			leftRunning(func() { <-done })
		}
		return unjudged(context.WithoutCancel(ctx), base, req, log)
	}
}

// lapsesBeforeDegrade is how many judgments in a row a session's calls that change state are
// denied for lapsing. Past it they pass with a notice until one answers in time.
// A guard always late would otherwise deny every edit and spawn.
const lapsesBeforeDegrade = 2

// lapseStage is where a session stands after some judgments in a row ran out of time.
type lapseStage int

const (
	// lapseDenies: a call that changes state is denied.
	lapseDenies lapseStage = iota
	// lapseDegrades: the first call past lapsesBeforeDegrade passes with a notice naming
	// the cause and what to check.
	lapseDegrades
	// lapseStillDegraded: later calls pass with a notice saying only that the guard is
	// still not judging.
	lapseStillDegraded
)

// stageAtLapses is the stage inARow lapses in a row put a session at, this one included. Zero,
// a session whose lapses are not counted, denies.
func stageAtLapses(inARow int) lapseStage {
	switch {
	case inARow <= lapsesBeforeDegrade:
		return lapseDenies
	case inARow == lapsesBeforeDegrade+1:
		return lapseDegrades
	}
	return lapseStillDegraded
}

// unjudgedNote tells a session that one of its calls went through with no rule judging it.
func unjudgedNote() string {
	return fmt.Sprintf("This guard check did not finish within %s, so no rule judged this call; it ran because it only reads.", hookBudget)
}

// unjudgedOutsideNote tells a session that a call went through with no rule judging it
// because it writes only outside every checkout and the workspace.
func unjudgedOutsideNote() string {
	return fmt.Sprintf("This guard check did not finish within %s, so no rule judged this call; it ran because it writes only outside every checkout and this workspace.", hookBudget)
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

// unjudged is the verdict for a hook call whose judgment did not answer within the bound,
// in the stance a lapsed workspace rule phase takes: a call that changes state is denied
// and one that only reads defers with a note. A call with nothing to judge defers as it
// would have. It ends the call's judgment mark, since the host got its answer in time.
//
// The built-in rules that read only the call run first (lapsedRules), and what they refuse
// is refused however the call is graded below.
//
// Past lapsesBeforeDegrade lapses in a row in the session, a call that changes state passes
// too, with a notice naming the phase that stalled, unless it pushes; the first such notice
// says why and what to check, the rest say only that the guard is still not judging. The
// trail row records log's finished phases, the one underway, and the bound.
//
// A bound worker's command, and a subagent's write or command reaching a live
// job's checkout, are never degraded.
func unjudged(ctx context.Context, base Dependencies, req Request, log *phaseLog) verdict.Judgment {
	elapsed := time.Since(log.start)
	deferred := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Defer}
	who := hookAttribution{Host: req.Host, Form: req.Form, Session: req.Session, Agent: req.Agent, Transcript: req.Transcript, Event: req.Event, Window: req.Window}
	input, isPath, callDir := req.Input, req.IsPath, ""
	if filepath.IsAbs(req.Dir) {
		callDir = req.Dir
		ctx = hookContextAt(ctx, base, req.Dir)
	}
	call := judgedCall{seam: seamCommand, what: "this command", lease: req.Lease}
	readOnly := false
	env, isEnvelope := decodeHookEnvelope(req.Input, req.Tools)
	if isEnvelope {
		ctx = hookContextAt(ctx, base, env.Cwd)
		if callDir == "" && filepath.IsAbs(env.Cwd) {
			callDir = env.Cwd
		}
		who.Session = cmp.Or(who.Session, env.Who.Session)
		who.Transcript = cmp.Or(who.Transcript, env.Who.Transcript)
		who.Event = cmp.Or(who.Event, env.Who.Event)
		who.Agent = cmp.Or(who.Agent, env.Who.Agent)
		input, isPath, readOnly = cmp.Or(env.Read, env.Value), isPath || env.IsPath, env.ReadOnlyTool
	}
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
	call.lease = lease
	tool := hookToolCommand
	pushes, writesOutside := false, false
	switch {
	case isPath:
		tool = hookToolWrite
		call = judgedCall{seam: seamWrite, changes: true, what: "this file write", lease: lease}
	case env.IsContinue:
		// A message changes nothing magus judges, so a lapse never holds it.
		call = judgedCall{seam: seamSpawn, what: "a message", lease: lease}
	case env.IsSpawn:
		call = judgedCall{seam: seamSpawn, changes: true, what: "a subagent spawn", lease: lease}
	default:
		d := effectiveDialect(base.ShellDialect)
		call.changes = !readOnly && !readOnlyLine(input, d) && !recoveryLine(ctx, input, d, req.Lease, req.Lease == "", hookLocation(ctx, base))
		cmds, _ := ParseCommandsDialect(input, d)
		pushes = slices.ContainsFunc(cmds, isPush)
		writesOutside = call.changes && !pushes && writesOnlyOutside(input, d, callDir, hookLocation(ctx, base).workspace, userHome())
	}
	judged := deferred
	judged.Lease, judged.LeaseFrom = lease, string(leaseFrom)
	inARow := mark.recordLapse()
	builtins := lapsedRules(ctx, base, log, req, env, who, input, isPath, hookLocation(ctx, base).cacheDir, callDir)
	switch {
	case builtins.Deny != "":
		judged.Decision, judged.Reason, judged.Rule = verdict.Deny, builtins.Deny, builtins.RuleName()
	case writesOutside:
		judged = applyRuleFailureNote(judged, unjudgedOutsideNote(), advisoryUnfinished)
	case call.changes && (stageAtLapses(inARow) == lapseDenies || pushes ||
		!isPath && lapsedPersonOnly(ctx, base, log, hookLocation(ctx, base).workspace, input) ||
		lapsedInJobCheckout(ctx, base, who, lease, isPath, input, callDir, effectiveDialect(base.ShellDialect))):
		// A push is never degraded: the gate it needs proven is in the run log, which only
		// a judgment that finishes reads.
		lapse := ruleLapse{budget: hookBudget, said: lapseWording{"the guard's judgment", "finish"}, slowest: log.slowestCall(elapsed)}
		judged.Decision, judged.Reason, judged.Rule = verdict.Deny, lapseReason(call, lapse, false), string(advisoryUnfinished)
	case call.changes:
		where := stallSite(stalled, isStalled, finished)
		judged = applyRuleFailureNote(judged, degradedNote(call, where, inARow), advisoryUnfinished)
	default:
		judged = applyRuleFailureNote(judged, unjudgedNote(), advisoryUnfinished)
	}
	row := &phaseLog{start: log.start, done: finished}
	if isStalled {
		row.done = append(row.done, stalled)
	}
	row.done = append(row.done, timedPhase(phaseAnswer, elapsed, hookBudget, true))
	ctx = context.WithValue(ctx, phaseLogKey{}, row)
	appendHookActivity(ctx, hookLocation(ctx, base), input, who, tool, lease, "", "", "", judged, workspaceRuleRecord{}, base.judging(callDir))
	return judged
}

// lapsedInJobCheckout reports a call a lease boundary exists to grade: a bound
// worker's command, or a subagent reaching a live job's checkout. A subagent's
// host cwd stays the session's, so the line's own cds and paths decide.
func lapsedInJobCheckout(ctx context.Context, base Dependencies, who hookAttribution, lease string, isPath bool, input, callDir string, d Dialect) bool {
	if who.Agent == "" {
		return false
	}
	rows, err := leaseRows(ctx, hookLocation(ctx, base))
	if err != nil {
		return false
	}
	live := slices.DeleteFunc(slices.Clone(rows), func(row job.Job) bool { return !row.State.Live() })
	if !isPath && slices.ContainsFunc(live, func(row job.Job) bool { return row.ID == lease }) {
		return true
	}
	wheres := []string{input}
	if !isPath {
		wheres = lineReach(input, d, callDir)
	}
	return slices.ContainsFunc(live, func(row job.Job) bool {
		root := row.CheckoutRoot
		if row.Worktree.Standing() {
			root = row.Worktree.Root
		}
		return root != "" && slices.ContainsFunc(wheres, func(where string) bool {
			_, in := workspaceRelative(root, where)
			return in
		})
	})
}

// lineReach is where a line acts: start, each directory its cds reach, and each
// path it may write.
func lineReach(line string, d Dialect, start string) []string {
	out := []string{start}
	f, err := parseFile(line, d)
	if err != nil {
		return out
	}
	home := userHome()
	for _, dir := range stmtDirs(f, line, start, home) {
		out = append(out, dir)
	}
	for _, w := range placedWriteCandidates(line, d, start, home) {
		if p, ok := w.place(home); ok {
			out = append(out, p)
		}
	}
	return out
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

// degradedNote tells a session that a call that changes state went through unjudged, the
// inARow-th judgment in a row to run out of time, which stopped where. Only the first past
// lapsesBeforeDegrade says where to look.
// It names no cause: nothing on this path measured one.
func degradedNote(call judgedCall, where string, inARow int) string {
	if stageAtLapses(inARow) == lapseStillDegraded {
		return fmt.Sprintf("The guard is still not finishing in time (%d judgments in a row), so %s ran unjudged, as the notice before said.", inARow, call.what)
	}
	return fmt.Sprintf("The guard has run out of its %s budget on %d judgments in a row in this session, so %s ran with no rule judging it, and so will every call "+
		"until a judgment finishes in time. This one stalled %s. Nothing measured why: this call's trail row "+
		"times each phase, and `magus status` shows what is running.", hookBudget, inARow, call.what, where)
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
	calls  []*openedCall
}

// openedCall is a timed call as the log holds it; took is set once it ends.
type openedCall struct {
	name  string
	start time.Time
	took  time.Duration
	ended bool
}

// beginCall times one call from now and returns its end: a job.CallClock.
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
}

// timedCall is one call a judgment timed. took is how long it ran, or has
// run so far while open, of the phase's time spent.
type timedCall struct {
	name     string
	took, of time.Duration
	open     bool
}

// holdsMost reports a call that took over half the phase. Then no retry gets
// lucky: that call is the cost.
func (c timedCall) holdsMost() bool {
	return c.name != "" && c.of > 0 && 2*c.took > c.of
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

// lapseReason is the deny for a call that changes state when a phase of its judgment ran out
// of time. dryRun words it for a person grading the call ahead of time: not graded.
func lapseReason(call judgedCall, l ruleLapse, dryRun bool) string {
	if dryRun {
		return fmt.Sprintf("magus did not finish grading %s: %s, so it is not graded. "+
			"A dry run is bounded at %s and a hook at %s, so a hook would deny the call as well.",
			call.what, l.what(), dryRunBudget, hookBudget)
	}
	retry := "A retry passes only if judging costs less this time, such as on a less loaded machine; if it lapses twice, report it rather than repeat it. "
	if l.slowest.holdsMost() {
		still := ""
		if l.slowest.open {
			still = ", still running"
		}
		retry = fmt.Sprintf("Its slowest host call, %s, took %s of the %s spent%s, so a retry will not help: report it rather than repeat it. ",
			l.slowest.name, roundBudget(l.slowest.took), roundBudget(l.slowest.of), still)
	}
	return fmt.Sprintf("magus ran out of time judging %s: %s. "+
		"A call that changes state is denied rather than let through unjudged. "+
		"%sThe guard answers within %s, inside the host's hook timeout, "+
		"because a hook the host cuts off is a call it runs with no rule applied.",
		call.what, l.what(), retry, hookBudget)
}
