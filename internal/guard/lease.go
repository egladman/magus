package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/clikit/command"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

const (
	// verifyRepeatWindow is how far back a repeat is counted. Long enough to
	// cover a
	// working session, short enough that yesterday's runs say nothing about today's.
	verifyRepeatWindow = 2 * time.Hour

	// verifyRepeatMinRuns is how many runs inside the window before saying
	// anything.
	// The second is the first that could have been a narrower target.
	verifyRepeatMinRuns = 2

	// verifyRepeatMinSpent is how much those runs must COST before a word.
	// A repeat over an unchanged tree is mostly cache hits, which is the
	// cache working.
	verifyRepeatMinSpent = 5 * time.Minute
)

// The gate is the most expensive target by construction, because it runs everything
// the diff reaches, and it is the one an iterating caller reaches for out of habit.
//
// It reports rather than refuses, and deliberately does NOT judge whether a given
// run was justified. Nothing available separates a wasteful repeat from a legitimate
// re-run after a fix: the tree is dirty at the same revision either way. What is
// checkable is the accumulating cost, and stating it is what changes behavior.
//
// Read from the RUN LOG, not from forecast history. The history is user-global and
// keyed by workspace-relative project path, so every worktree records its root under
// "." in one file. This machine runs dozens, so a sibling checkout's gate would be
// counted and reported as having run "here". The run log is per-workspace, one file
// per invocation, carrying the argv and real wall clock, so the count is a fact
// rather than a reconstruction from per-spell samples.

// adviseRepeatVerify reports what the CI gate has already cost in this window,
// or "" when it has not run enough to be worth saying.
func adviseRepeatVerify(runsDir string, now time.Time) (full advice, brief string) {
	runs, spent := recentGateRuns(runsDir, now)
	if runs < verifyRepeatMinRuns || spent < verifyRepeatMinSpent {
		return advice{}, ""
	}
	return advice{
		Say: fmt.Sprintf("magus workspace: the `%s` gate has run %d times here in the last %s, about %s of wall clock; %s first.",
			types.TargetCI, runs, verifyRepeatWindow, spent.Round(time.Second), gateCadence),
		Why: gateCadenceWhy,
	}, fmt.Sprintf("magus workspace: `%s` has run %d times here, about %s of wall clock; %s.",
		types.TargetCI, runs, spent.Round(time.Second), gateCadence)
}

// denyRepeatVerify refuses a gate over a tree unchanged since the newest
// verdict. After a fail it refuses unless the targets passed alone; after a
// pass, from the third gate in the window. It reads the gate's workspace
// (placedLocation). Anything unreadable refuses nothing.
func denyRepeatVerify(ctx context.Context, deps Dependencies, _, command string) denial {
	if !commandRunsGate(command) {
		return denial{}
	}
	at := placedLocation(ctx, deps, command)
	last, ok := gateUnchanged(ctx, deps, at.workspace)
	if !ok {
		return denial{}
	}
	if last.Outcome == session.OutcomeFail {
		return denyFailedGate(ctx, at.workspace, last)
	}
	runs, _ := recentGateRuns(workspaceRunsDir(at.cacheDir), time.Now())
	if runs < verifyRepeatDenyRuns {
		return denial{}
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `%s` passed on this branch %s ago (%s) and nothing changed since: gate after your next change.",
			types.TargetCI, time.Since(last.At).Round(time.Second), gateRunRef(last)),
		Why: fmt.Sprintf("The gate has run %d times here in the last %s, and the newest verdict, a pass at %s (%s), covers the tree as it stands: no file that differs from that commit was written after it. "+
			"A gate over a tree it already passed only repeats the pass. %s.",
			runs, verifyRepeatWindow, last.Commit, gateRunRef(last), gateCadence),
	}
}

// denyFailedGate names each target red failed that no run has passed since, and the narrow
// run of each. A red run that recorded no failing target has nothing to name, so refuses
// nothing.
func denyFailedGate(ctx context.Context, workspace string, red sessions.GateRecord) denial {
	dir, err := sessions.Dir(workspace)
	if err != nil {
		return denial{}
	}
	results, err := session.FoldKind(ctx, dir, session.KindTargetResult)
	if err != nil {
		return denial{}
	}
	owed := sessions.FailuresOwed(red, results)
	if len(owed) == 0 {
		return denial{}
	}
	names := make([]string, len(owed))
	runs := make([]string, len(owed))
	for i, f := range owed {
		names[i] = fmt.Sprintf("`%s:%s`", f.Project, f.Target)
		runs[i] = fmt.Sprintf("`%s`", hint.Run.With(f.Target, f.Project))
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `%s` failed on this branch %s ago (%s) on %s, and nothing changed since: run %s until it passes, then gate.",
			types.TargetCI, time.Since(red.At).Round(time.Second), gateRunRef(red), strings.Join(names, ", "), strings.Join(runs, ", ")),
		Why: fmt.Sprintf("The newest verdict, a fail at %s (%s), covers the tree as it stands: no file that differs from that commit was written after it, and no run has passed %s since. "+
			"A gate over that tree fails again on the same targets after running everything else the branch reaches. "+
			"A change to the tree, or a pass of each target on its own, admits the next gate.",
			red.Commit, gateRunRef(red), strings.Join(names, ", ")),
	}
}

// gateRunRef names the run behind a gate verdict, the ref `magus query output` reads. A
// verdict recorded without one says so rather than naming nothing.
func gateRunRef(rec sessions.GateRecord) string {
	if rec.Inv == "" {
		return "run ref unrecorded"
	}
	return "run " + rec.Inv
}

// verifyRepeatDenyRuns is how many gate runs inside the window refuse the next
// over an
// unchanged green tree: the third run is the first refused.
const verifyRepeatDenyRuns = 2

// gateUnchanged is the newest gate verdict this branch recorded, pass or fail, when no file
// that differs from its commit was written after it. A project-scoped pass is no verdict on
// the branch (sessions.LatestGate skips it), so `magus run ci <project>` never stands in for
// the `affected ci` this refuses. A later harness install counts as a change.
func gateUnchanged(ctx context.Context, deps Dependencies, workspace string) (sessions.GateRecord, bool) {
	if workspace == "" {
		return sessions.GateRecord{}, false
	}
	res, err := vcs.Resolve(ctx, workspace, "", deps.VCS)
	if err != nil || res.VCS == nil {
		return sessions.GateRecord{}, false
	}
	ref, err := res.VCS.Ref(ctx, workspace)
	if err != nil || ref == "" {
		return sessions.GateRecord{}, false
	}
	dir, err := sessions.Dir(workspace)
	if err != nil {
		return sessions.GateRecord{}, false
	}
	fold, err := sessions.ReadGateResults(ctx, dir)
	if err != nil {
		return sessions.GateRecord{}, false
	}
	last, ok := sessions.LatestGate(fold, ref, string(types.TargetCI))
	if !ok || last.Commit == "" {
		return sessions.GateRecord{}, false
	}
	if written, err := session.FoldKind(ctx, dir, sessions.KindHarnessWrite); err == nil {
		if hw, ok := sessions.LatestHarnessWrite(written); ok && hw.At.After(last.At) {
			return sessions.GateRecord{}, false
		}
	}
	changed, err := res.VCS.ChangedFiles(ctx, workspace, last.Commit)
	if err != nil {
		return sessions.GateRecord{}, false
	}
	for _, rel := range changed {
		info, err := os.Lstat(filepath.Join(workspace, filepath.FromSlash(rel)))
		if err != nil || info.ModTime().After(last.At) {
			return sessions.GateRecord{}, false
		}
	}
	return last, true
}

// workspaceRunsDir is where this workspace logs its invocations, or "" when there is none
// to read.
//
// An unresolved cache dir answers "" rather than falling back to the literal name: that
// name is relative, and joining it against the hook PROCESS's directory is the
// cross-checkout mistake hookLocationAt exists to prevent. No runs dir means no
// count, which is the honest answer.
func workspaceRunsDir(cacheDir string) string {
	if cacheDir == "" {
		return ""
	}
	dir := filepath.Join(cacheDir, cache.RunsDir)
	if _, err := os.Stat(dir); err != nil {
		return ""
	}
	return dir
}

// recentGateRuns counts the gate's invocations inside the window and sums their wall
// clock.
//
// One log file is one invocation, so there is nothing to cluster and no way to count
// the same run twice.
func recentGateRuns(runsDir string, now time.Time) (runs int, spent time.Duration) {
	cutoff := now.Add(-verifyRepeatWindow)
	recentRunLogs(runsDir, cutoff, func(inv journal.Invocation, modified time.Time) {
		start := inv.Started
		if !isGateCommand(inv.Command.Arguments) || start.Before(cutoff) {
			return
		}
		runs++
		// The log's last write is the run's end; a run still in flight measures as
		// however far it has got, which is the honest reading of "spent so far".
		if d := modified.Sub(start); d > 0 {
			spent += d
		}
	})
	return runs, spent
}

// commandRunsGate reports whether a shell line would invoke the CI gate.
//
// Through the parser rather than a pattern, for the reason ParseCommands exists:
// it resolves quoting, peels wrappers, and hands back each command a line would
// actually run, so `mise exec -- ./magus affected ci` reads the same as the bare form
// and a `ci` inside a quoted argument reads as neither.
func commandRunsGate(command string) bool {
	cmds, ok := ParseCommands(command)
	if !ok {
		return false
	}
	for _, c := range cmds {
		if c.Name == "magus" && isGateCommand(c.Args) {
			return true
		}
	}
	return false
}

// gateReadFlags are the flags that turn a gate invocation into a REPORT about it: the
// shard plan, the affected set, why a project is in it, the command that would run.
//
// None of them runs a target, so none of them is what either caller is asking about: the
// deny exists because seven workers ran the whole pipeline at once, and the advisory
// reports accumulated wall clock. Measured by the structural breadcrumb test, which is how
// this was found: `magus affected ci --plan` is the command magus itself serves after an
// affected listing, and the deny refused magus's own suggestion to every worker.
var gateReadFlags = []string{"--plan", "--impact", "--explain", "--dry-run"}

// isGateCommand reports whether an argv RUNS the CI gate.
//
// An argv, so there is no shell quoting left to peel and no way for a trailing
// `-run ci` argument to a test command to masquerade as the gate. The two callers
// both supply one: a recorded invocation's arguments, and a parsed command line.
func isGateCommand(args []string) bool {
	return gateVerb(args) != ""
}

// isAffectedGateCommand reports whether an argv runs the gate as `affected ci`, the one
// form whose selection is every project the branch affects.
func isAffectedGateCommand(args []string) bool {
	return gateVerb(args) == "affected"
}

// gateVerb is the verb, run or affected, of an argv that runs the CI gate, or "" for one
// that does not.
func gateVerb(args []string) string {
	for i, a := range args {
		if a != "run" && a != "affected" {
			continue
		}
		if slices.ContainsFunc(args[i+1:], func(f string) bool { return slices.Contains(gateReadFlags, f) }) {
			return ""
		}
		for _, rest := range args[i+1:] {
			// Everything past `--` belongs to the underlying tool, where a bare `ci`
			// is a test filter rather than this workspace's gate.
			if rest == "--" {
				return ""
			}
			if rest == "" || rest[0] == '-' {
				continue
			}
			// Every bare word, not just the first: magus accepts flags before the
			// target, and a flag's VALUE is a bare word too (`--timeout 5m ci`).
			// ParseTarget strips the charm suffix and normalizes, so `ci:rw` and `CI`
			// both resolve; a project path or a duration simply does not match.
			if t, err := types.ParseTarget(rest); err == nil && t.Name == types.TargetCI {
				return a
			}
		}
		return ""
	}
	return ""
}

// verifyRepeatAdvice names no target but the gate itself. A workspace names
// its narrower targets freely, so the advisory points at the command that
// lists them rather than guessing.

// gateCadence names the cost, the command that sizes the risk, and leaves the trade to
// the caller.
//
// Not a threshold, and the earlier drafts that were one are the reason. A count alone
// changes nothing: this fired eight times in one session at a caller who gated ten times
// in two hours and narrowed nothing. "Once per branch, when the change is complete" fails
// the other way, since complete is a judgment nobody can check. And a hard rule -- more
// than one project, or the root -- is a refusal dressed as advice: this tier cannot
// enforce anything, and the caller knows things magus does not, like whether the change
// is load-bearing or what a red pull request costs today.
//
// What magus can contribute is the size of the blast radius, which is what --plan prints.
// The caller weighs that against the wall clock above.
var gateCadence = fmt.Sprintf("`%s` sizes the risk", hint.Affected.With(string(types.TargetCI), "--plan"))

// gateCadenceWhy is the trade --plan informs, kept behind the advisory's ref.
var gateCadenceWhy = "One project is usually answered by that project's own `" + string(types.TargetCI) +
	"`, while the root or several projects is the gate earning it."

// denyLeaseScopedGate is what a bound lease's magus runs meet: the gate refusal first, then
// worker-check-only for every other target. One entry because roleScopedCommandRules lists
// the rules it stands down by name.
func denyLeaseScopedGate(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if d := denyLeaseGate(ctx, deps, actingLease, command); d.refused() {
		return d
	}
	return denyWorkerCheckOnly(ctx, deps, actingLease, command)
}

// denyWorkerBudgetWait refuses a bound worker's run of its own row's check
// without --budget-wait 0. A claim waits 30m by default and a worker never
// waits. Every other run is the other rules' to judge. Judge asks it last, so
// a rule that refuses the run outright speaks first.
func denyWorkerBudgetWait(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if actingLease == "" {
		return denial{}
	}
	cmds, ok := ParseCommands(command)
	if !ok {
		return denial{}
	}
	me, ok := actingLiveLease(ctx, deps, actingLease)
	if !ok || actingIntegrator(ctx, deps, me, command) {
		return denial{}
	}
	checks := rowChecks(me)
	var waits *targetRun
	for _, c := range cmds {
		if r, ok := parseTargetRun(c); ok && !r.zeroBudgetWait && r.isCheck(checks) {
			waits = &r
			break
		}
	}
	if waits == nil {
		return denial{}
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `%s` may wait for the build budget; lease %s's runs carry --budget-wait 0: `%s`.", elideCommand(command), me.ID, checkCommand(checks[0])),
		Why: fmt.Sprintf("A claim waits in the broker's queue for budget_wait, 30m by default. A worker never queues for a seat, so `%s` takes `--budget-wait 0`: a full budget refuses it with MGS3009 at once, and the check is filed owed %q.", waits.target, jobs.OwedNoSeat),
	}
}

// denyLeaseGate refuses the gate to a lease that was handed a narrower check, and
// refuses nothing for everybody else.
//
// The gate runs ONCE per branch, in the orchestrator's tree, after every unit lands. A
// delegated worker's `validation` is the narrow target it was assigned, and until this
// rule the field declared that and enforced nothing: seven workers each ran the whole
// pipeline concurrently on one machine because every brief ended with it (2026-09-09).
// Gate redundancy cannot catch that, since it keys on identical tree content and seven
// worktrees are seven trees.
//
// Same seatbelt contract gradeLeasedWrite documents. A caller naming no lease, a lease
// with no live row and an unreadable ledger all pass: a boundary nobody declared is not a
// narrow one. A person running their own gate names no lease and never reaches this rule.
//
// A bound row that declares NO check is refused too. It used to pass, on the reading that
// an empty field is an undeclared boundary, but a bound worker is a worker either way and
// the gate is still the orchestrator's; the empty field says nobody wrote down what this
// unit should run, which is a reason to ask rather than a licence to run everything.
//
// A root session holding a parentless row is still the root, whose gate it is, as
// lease-vcs and the push gate read it (workerRole).
func denyLeaseGate(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if actingLease == "" || !commandRunsGate(command) {
		return denial{}
	}
	me, ok := actingLiveLease(ctx, deps, actingLease)
	if !ok || actingIntegrator(ctx, deps, me, command) || gatesInHeldCheckout(ctx, deps, me, command) || workerRole(me, deps.caller) == "" {
		return denial{}
	}
	const gated = "The checkout's integrator, " + integratorIs + ", gates once, in its own tree, after every unit lands. The holder of a row forked with `job fork --checkout` gates in that checkout too."
	if source, names := LeaseGateSource(me); names {
		return denial{
			Say: fmt.Sprintf("magus workspace: `%s` is the integrator's gate, and lease %s names it as its check; a job's check is never the gate.",
				elideCommand(command), me.ID),
			Why: fmt.Sprintf("%s Lease %s's %s names `%s`, and this caller is not the checkout's integrator. If this unit integrates the checkout, the orchestrator spawns it as `<parent>/%s %s` in that checkout; otherwise %s\n%s",
				gated, me.ID, source, types.TargetCI, integrateRole, me.ID, leaseActorClause("give this row the narrowest target covering its paths"), leaseActorWhy),
		}
	}
	checks := rowChecks(me)
	if len(checks) == 0 && me.Validation == "" {
		return denial{
			Say: fmt.Sprintf("magus workspace: `%s` is the integrator's gate, and lease %s declares no check; run the narrowest target covering your paths.",
				elideCommand(command), me.ID),
			Why: fmt.Sprintf("%s Report what that target said, and that this row names no check: %s\n%s", gated, leaseActorClause("record a check on this row"), leaseActorWhy),
		}
	}
	check := me.Validation
	if len(checks) > 0 {
		check = checkCommand(checks[0])
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `%s` is the integrator's gate; run your check: `%s`.", elideCommand(command), check),
		Why: fmt.Sprintf("%s `%s` runs the `%s` gate, and the check on lease %s's row, %q, does not name it. If the unit needs the gate, %s\n%s",
			gated, elideCommand(command), types.TargetCI, me.ID, check, leaseActorClause("widen that check"), leaseActorWhy),
	}
}

// denyRuleWorkerCheckOnly names the refusal of any target but a bound row's own check.
const denyRuleWorkerCheckOnly denyRuleName = "worker-check-only"

// denyWorkerCheckOnly refuses a bound worker every `magus run` and `magus affected` but its
// row's check, a slice of the work that check composes, a dependency install, the targets
// declaring writes in its write paths, and the generators of an output its write paths
// regenerate outside them that no other live lease holds, or refuses nothing. Two
// worktrees share no cache key, so a second run of some other target only doubles the load.
//
// A slice passes because it is the iteration the check exists to end in: `go-test . --
// -run X` under a `test .` check runs a part of the check's own work, and refusing it sent
// workers to a raw `go test` that nothing graded at all. An install passes because a fresh
// worktree can run nothing, its check included, until its dependencies are there. Every
// other run it lets through, the check included, is held to the write paths under the rw
// charm. rowJudge decides all of it, so a brief is refused exactly when its worker would be.
// A product build passes too: it links where no hook runs (ADR 0045).
//
// Silent where there is nothing to hold the run to: no lease, no live row, the checkout's
// integrator, which builds, regenerates and gates there, the gate itself for the holder of a
// `job fork --checkout` row in its own checkout, or a row declaring no check at
// all, which denyLeaseGate already answers for the gate. Every other verb, and a run that only reports (--plan,
// --dry-run, --graph, --help), passes.
func denyWorkerCheckOnly(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if actingLease == "" {
		return denial{}
	}
	cmds, ok := ParseCommands(command)
	if !ok {
		return denial{}
	}
	var runs []targetRun
	for _, c := range cmds {
		if r, ok := parseTargetRun(c); ok {
			runs = append(runs, r)
		}
	}
	if len(runs) == 0 {
		return denial{}
	}
	me, ok := actingLiveLease(ctx, deps, actingLease)
	if !ok || actingIntegrator(ctx, deps, me, command) || (commandRunsGate(command) && gatesInHeldCheckout(ctx, deps, me, command)) {
		return denial{}
	}
	checks := rowChecks(me)
	if len(checks) == 0 {
		return denial{}
	}
	at := placedLocation(ctx, deps, command)
	judge := newRowJudge(ctx, deps, me, at, lazyWorkspace(ctx, deps, at.workspace))
	for _, r := range runs {
		v := judge.verdict(r)
		switch {
		case v.unchecked != nil:
			return uncheckedDenial(v, me, checks, deps.DefaultCharms)
		case v.held != "":
			return heldDenial(v, me, knockHolder(ctx, deps, me, v.holder, fmt.Sprintf("`%s`", v.held)))
		case v.op:
			return opRewriteDenial(v, me, deps.DefaultCharms)
		case len(v.outside) > 0:
			return rewriteDenial(v, me, deps.DefaultCharms)
		case v.permitted, vetsWritePaths(v.run, me.Paths.Write, deps):
			continue
		}
		r = v.run
		commands := make([]string, len(checks))
		for i, c := range checks {
			commands[i] = fmt.Sprintf("`%s`", checkCommand(c))
		}
		if buildsProduct(judge.workspace, r) {
			continue
		}
		if buildsCheckoutBinary(judge.workspace, r) {
			return denial{
				Say: fmt.Sprintf("magus workspace: `%s` builds ./magus, the binary judging lease %s's calls; %s.", r.target, me.ID, workerBuildVerdict),
				Why: fmt.Sprintf("%s\nWhen this unit's own changes have to reach that binary, the checkout's integrator builds ./magus at this branch's commit and the orchestrator %s Until then the unit is held to %s, and a need for the new binary goes in your result's unresolved risks.%s %s",
					onePerBase, placementClause(ctx, at.workspace, me.ID), commands[0], productRemedy(judge.workspace, r), unpinnedRebuild),
			}
		}
		if readsOwnProjects(r, me) {
			continue
		}
		return denial{
			Say: fmt.Sprintf("magus workspace: `%s` is not lease %s's check; run %s.", r.target, me.ID, commands[0]),
			Why: fmt.Sprintf("Lease %s's checks: %s. The checkout's integrator, "+integratorIs+", runs every other target serially, in its own tree, after it integrates the units.\n"+
				"`%s` runs `%s`, which is neither that check nor a target declaring an output, or a formatter's update, in lease %s's write paths. A formatter is a target whose every op takes forwarded files through path_scope. Any target passes read-only over the projects holding its write or read paths or named by its checks: name it with --no-default-charms and no rw charm. Another worktree's run of it shares no cache key with this one, so it replays nothing here and holds the machine. Name the target in your result's unresolved risks if the unit needs it.",
				me.ID, strings.Join(commands, ", "), elideCommand(command), r.target, me.ID),
		}
	}
	return denial{}
}

// vetsWritePaths reports a `magus run go::go-vet` over projects holding the write paths,
// with no rw charm the op honors. Vetting compiles and writes nothing, so a worker whose
// check the machine cannot fit still has a way to know its code builds.
func vetsWritePaths(r targetRun, writePaths []string, deps Dependencies) bool {
	if r.verb != "run" || !sameTarget("go::go-vet", r.target) {
		return false
	}
	if r.rewrites(deps.DefaultCharms) && opHonorsRewrite(deps.spells(), r.target) {
		return false
	}
	return holdsWritePaths(r.selection(), writePaths)
}

// readsOwnProjects reports a `magus run` that writes nothing back, over
// projects row's paths or checks name. A moved project stays runnable.
// "/" is every project, so a check naming it owns none.
func readsOwnProjects(r targetRun, row jobtypes.Job) bool {
	if r.verb != "run" || !r.noDefaultCharms || r.rewrites(nil) {
		return false
	}
	paths := slices.Concat(row.Paths.Write, row.Paths.Read)
	checks := rowChecks(row)
	return !slices.ContainsFunc(r.selection(), func(p string) bool {
		p = path.Clean(p)
		return !holdsWritePaths([]string{p}, paths) && (p == "/" || !slices.ContainsFunc(checks, func(c types.LeaseCheck) bool { return path.Clean(c.Project) == p }))
	})
}

// holdsWritePaths reports projects that each hold one of writePaths. "/" is every project,
// most of which hold none.
func holdsWritePaths(projects, writePaths []string) bool {
	return !slices.ContainsFunc(projects, func(p string) bool {
		p = path.Clean(p)
		return p != "." && !slices.ContainsFunc(writePaths, func(w string) bool { return strings.HasPrefix(w, p+"/") })
	})
}

// lazyWorkspace opens the workspace at root on its first call and keeps it, or the error
// opening it. It is the only opener a judgment uses: one open costs seconds inside the
// hook's deadline.
func lazyWorkspace(ctx context.Context, deps Dependencies, root string) func() (types.WorkspaceRepository, error) {
	return sync.OnceValues(func() (types.WorkspaceRepository, error) {
		ws, err := deps.inspect(ctx, root)
		if err == nil && ws == nil {
			err = fmt.Errorf("opening the workspace at %s found none", root)
		}
		return ws, err
	})
}

// rowJudge judges the runs a row's worker would make, for the worker's own call and for a
// brief teaching them. Every lookup reads the one workspace it is handed, on first use.
type rowJudge struct {
	deps   Dependencies
	row    jobtypes.Job
	checks []types.LeaseCheck
	// root is the workspace, and dir the directory the runs are made in.
	root, dir string
	workspace func() (types.WorkspaceRepository, error)
	graph     func() (types.TargetGraphOutput, error)
	produces  lazyProducers
	composes  lazyProducers
	// others are the path holders besides row, for who else holds an output a run regenerates.
	others func() []jobtypes.Job
	// ignored asks the VCS at root which paths it ignores, for jobs.RegeneratedOutside.
	ignored func() func([]string) ([]string, error)
}

func newRowJudge(ctx context.Context, deps Dependencies, row jobtypes.Job, at location, workspace func() (types.WorkspaceRepository, error)) rowJudge {
	checks := rowChecks(row)
	graph := lazyTargetGraph(ctx, workspace)
	return rowJudge{
		deps: deps, row: row, checks: checks, root: at.workspace, dir: at.dir, workspace: workspace, graph: graph,
		others: sync.OnceValue(func() []jobtypes.Job {
			holders := jobtypes.PathHolders(actingLeaseStanding(ctx, deps, row.ID).rows)
			return slices.DeleteFunc(holders, func(r jobtypes.Job) bool { return r.ID == row.ID })
		}),
		ignored: sync.OnceValue(func() func([]string) ([]string, error) {
			return jobs.VCSIgnored(ctx, at.workspace)
		}),
		produces: sync.OnceValue(func() func(target, project string) bool {
			return leaseProducers(ctx, workspace, row.Paths.Write)
		}),
		composes: sync.OnceValue(func() func(target, project string) bool {
			return checksCompose(graph, checks)
		}),
	}
}

// lazyTargetGraph reads the workspace's static target graph on its first call and keeps
// it, or the error reading it: the graph parses every magusfile, so a judgment reads it
// once.
func lazyTargetGraph(ctx context.Context, workspace func() (types.WorkspaceRepository, error)) func() (types.TargetGraphOutput, error) {
	return sync.OnceValues(func() (types.TargetGraphOutput, error) {
		ws, err := workspace()
		if err != nil {
			return types.TargetGraphOutput{}, err
		}
		return ws.TargetGraph(ctx)
	})
}

// runVerdict is how a row's rule judges one run its worker would make.
type runVerdict struct {
	// run has the projects it selects resolved.
	run targetRun
	// permitted is the row's check, a slice of what the check composes, a target declaring
	// an output or update in the write paths, or a dependency install.
	permitted bool
	// outside are the globs a permitted run writes past the write paths under the rw charm.
	outside []string
	// narrowed is that run handed only files of the write paths. unnarrowed is why the
	// rule could build none.
	narrowed   *narrowing
	unnarrowed error
	// op is a permitted run of a spell op on its own under an rw charm the op honors: no
	// declaration says what it writes. composers are the magusfile targets calling it in
	// the projects the run selects.
	op        bool
	composers []string
	// held is an output the run regenerates that another live lease holds, and holder that
	// lease: its write paths cover the output, or it regenerates the output too and was
	// declared first.
	held   string
	holder jobtypes.Job
	// unchecked is why the run could not be judged: the workspace it is read against did
	// not load.
	unchecked error
}

// verdict judges r. An rw run is held to the write paths by its declared writes; an op
// run alone, by the files its PathScope maps, or refused. An output the row regenerates
// is inside unless another lease holds it.
func (j rowJudge) verdict(r targetRun) runVerdict {
	r, err := r.fromDir(j.root, j.dir, j.workspace)
	v := runVerdict{run: r}
	if err != nil {
		v.unchecked = err
		return v
	}
	v.permitted = r.allowed(j.checks, j.produces) || r.composedByCheck(j.composes)
	if !v.permitted && r.installs(j.deps) {
		v.permitted = true
		return v
	}
	if r.verb != "run" {
		return v
	}
	ws, err := j.workspace()
	if err != nil {
		if v.permitted && r.rewrites(j.deps.DefaultCharms) {
			v.unchecked = fmt.Errorf("reading what %s writes: %w", r.target, err)
		}
		return v
	}
	projects := r.selected(ws)
	own := r.ownOutputs(jobs.RegeneratedOutside(j.root, j.row, projects, nil))
	if !v.permitted {
		if !r.regeneratesOwn(own) && !r.checksWrittenModule(ws, j.row.Paths.Write) {
			return v
		}
		v.permitted = true
	}
	if v.held, v.holder = j.heldBy(own, projects); v.held != "" {
		return v
	}
	if !r.rewrites(j.deps.DefaultCharms) {
		return v
	}
	if r.runsOp(ws) && opHonorsRewrite(j.deps.spells(), r.target) {
		if outside, ok := r.operandsOutside(j.deps.spells(), j.root, projects, j.row.Paths.Write, j.row.Paths.Deny); ok {
			v.outside = outside
			return v
		}
		v.op, v.composers = true, r.composers(j.graph)
		return v
	}
	if v.outside, err = r.writesOutside(j.root, projects, j.row.Paths.Write, own); err != nil {
		v.unchecked = fmt.Errorf("reading what %s writes: %w", r.target, err)
		return v
	}
	if len(v.outside) > 0 {
		if n, err := r.narrowedRun(j.root, projects, j.row.Paths); err != nil {
			v.unnarrowed = err
		} else {
			v.narrowed = &n
		}
	}
	return v
}

// heldBy is the first output of own another live lease holds, and that lease. The holder's
// write paths cover it, or the holder was declared earlier and regenerates it. A lease in
// another checkout holds no output [jobs.HeldApart] frees.
func (j rowJudge) heldBy(own []jobs.RegeneratedOutput, projects []*types.Project) (string, jobtypes.Job) {
	if len(own) == 0 {
		return "", jobtypes.Job{}
	}
	committed := sync.OnceValue(func() []jobs.RegeneratedOutput {
		kept := jobs.RegeneratedOutside(j.root, j.row, projects, j.ignored())
		return slices.DeleteFunc(slices.Clone(own), func(o jobs.RegeneratedOutput) bool { return !slices.Contains(kept, o) })
	})
	for _, other := range j.others() {
		var theirs []jobs.RegeneratedOutput
		if !other.ReadOnly && (other.Created < j.row.Created || other.Created == j.row.Created && other.ID < j.row.ID) {
			theirs = jobs.RegeneratedOutside(j.root, other, projects, nil)
		}
		// An untaken holder has no copy here, so an ignored file is not shared.
		shared := own
		if j.root != "" && !samePath(jobs.WorkingCheckout(other.CheckoutRoot, other), j.root) {
			shared = committed()
		}
		for _, o := range shared {
			pattern := strings.Fields(o.Output)[0]
			// own is read from projects, so a non-empty own means the check ran.
			if apart, _ := jobs.HeldApart(j.root, other, func() ([]*types.Project, string) { return projects, "" }, o.Output); apart {
				continue
			}
			if writePathsTouch(other.Paths.Write, pattern) || slices.Contains(theirs, o) {
				return o.Output, other
			}
		}
	}
	return "", jobtypes.Job{}
}

// writePathsTouch reports whether any of writePaths can name a file pattern names.
func writePathsTouch(writePaths []string, pattern string) bool {
	return slices.ContainsFunc(writePaths, func(raw string) bool {
		file, _ := jobtypes.SplitClaim(raw)
		return jobtypes.PathsIntersect(file, pattern)
	})
}

// knockHolder files an attention row for the root of holder's tree, saying what
// the caller needs, and returns it. A holder below the caller, or an unreadable
// store, returns "" and files nothing: the caller runs `magus job reap`.
func knockHolder(ctx context.Context, deps Dependencies, me, holder jobtypes.Job, what string) string {
	at := hookLocation(ctx, deps)
	rows, err := leaseRows(ctx, at)
	if err != nil || slices.ContainsFunc(jobtypes.Ancestors(rows, holder.ID), func(a jobtypes.Job) bool { return a.ID == me.ID }) {
		return ""
	}
	root, err := jobs.NewStore(at.jobs()).TreeRoot(ctx, holder.ID)
	if err != nil {
		return ""
	}
	if !isDryRun(ctx) {
		jobs.NoteHeld(ctx, at.workspace, root, fmt.Sprintf("lease %s needs %s, which lease %s holds (%s right now): release it, end lease %s, or re-partition the plan",
			me.ID, what, holder.ID, holder.State, holder.ID))
	}
	return root
}

// knockClause says where knockHolder filed its row.
func knockClause(root string, holder jobtypes.Job) string {
	return fmt.Sprintf("magus filed an attention row for %s, the root of lease %s's job tree", root, holder.ID)
}

// heldDenial words the refusal of a regenerate whose output another live lease holds.
// root is knockHolder's answer: a caller who cannot wait on the holder is told who was
// asked instead.
func heldDenial(v runVerdict, me jobtypes.Job, root string) denial {
	wait := hint.JobReap.With(v.holder.ID)
	why := fmt.Sprintf("lease %s's write paths (%s) hold it", v.holder.ID, strings.Join(v.holder.Paths.Write, ", "))
	if !writePathsTouch(v.holder.Paths.Write, strings.Fields(v.held)[0]) {
		why = fmt.Sprintf("lease %s regenerates it from its own write paths too, and was declared before lease %s", v.holder.ID, me.ID)
	}
	next := fmt.Sprintf("run `%s`", wait)
	if root != "" {
		next = fmt.Sprintf("%s, since lease %s waits only on a job below it; leave the output and carry on", knockClause(root, v.holder), me.ID)
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `%s` regenerates `%s` held by live lease %s; %s.", v.run.target, v.held, v.holder.ID, next),
		Why: fmt.Sprintf("A lease regenerates and commits an output its own write paths regenerate, unless another live lease holds that output: %s.\n"+
			"The first holder regenerates it and the other waits, so neither silently overwrites the other's copy. Once lease %s ends, run `%s` again; if it never needs the output, the checkout's integrator, "+integratorIs+", regenerates it after integration.",
			why, v.holder.ID, v.run.target),
	}
}

// writePathsShownMax bounds the write paths a refusal lists. A wide row's
// whole list buried the paths the refusal was about.
const writePathsShownMax = 5

// opRewriteDenial words the refusal of a spell op run on its own under the rw charm. It
// names a magusfile target composing the op, whose declarations the rule judges, or the
// run without the charm when none does.
func opRewriteDenial(v runVerdict, me jobtypes.Job, defaults []string) denial {
	r, next := v.run, v.opNext(defaults)
	why := fmt.Sprintf("A rewrite is held to lease %s's write paths by what its target declares writing, and a spell op run on its own declares nothing: what `%s` rewrites is known only once MGS3001 reports it, after the write.\n", me.ID, r.target)
	if len(v.composers) > 0 {
		why += fmt.Sprintf("`%s` calls it in the projects the run selects, and that run is judged by its declarations.", strings.Join(v.composers, "`, `"))
	} else {
		why += fmt.Sprintf("No magusfile target calls it in the projects the run selects. `%s` reports the same drift without writing it; the checkout's integrator, %s, rewrites the rest after it integrates the units.", next, integratorIs)
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `%s` runs a spell op under the rw charm, and no declaration says what it writes; run `%s`.", r.target, next),
		Why: why,
	}
}

// opNext is the run a refused op run is sent to: its first composer, with the run's
// charms and projects, or the run without the rw charm when nothing composes it. The
// forwarded arguments are the op's own, so a composer's run drops them.
func (v runVerdict) opNext(defaults []string) string {
	r := v.run
	if len(v.composers) == 0 {
		return r.readOnly(defaults)
	}
	_, t, _ := r.parse()
	name := v.composers[0]
	if len(t.Charms) > 0 {
		name += ":" + strings.Join(t.Charms, ",")
	}
	args := append([]string{name}, r.projects...)
	if r.noDefaultCharms {
		args = append(args, "--no-default-charms")
	}
	return hint.Run.With(args...)
}

// uncheckedDenial words the refusal of a run the rule could not judge. It refuses rather
// than pass the run unchecked: no silent default stands in for the write paths. The next
// run is judged without the workspace: a permitted run without the rw charm, or the check,
// which names its project.
func uncheckedDenial(v runVerdict, me jobtypes.Job, checks []types.LeaseCheck, defaults []string) denial {
	next := checkCommand(checks[0])
	if v.permitted {
		next = v.run.readOnly(defaults)
	}
	why := fmt.Sprintf("Without the workspace's declarations nothing says which project `%s` selects or what it writes, so it is refused rather than run unchecked. Once the workspace loads, the run is judged as usual.", v.run.target)
	if errors.As(v.unchecked, new(unreadableFile)) {
		why = fmt.Sprintf("Nothing says whether `%s` rewrites a file it cannot read, so it is refused rather than run unchecked.", v.run.target)
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `%s` could not be judged against lease %s's write paths: %s; run `%s`.", v.run.target, me.ID, uncheckedCause(v.unchecked), next),
		Why: fmt.Sprintf("%v.\n%s", v.unchecked, why),
	}
}

// uncheckedCause names why the workspace a run is judged against was not read: an open
// that outlasted its share of the hook's budget is a slow machine, not a broken magusfile,
// and the two send the worker different ways.
func uncheckedCause(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "opening the workspace outlasted the guard's budget"
	case errors.Is(err, errNoDependency):
		return "the guard was handed no way to open the workspace"
	}
	if u := new(unreadableFile); errors.As(err, u) {
		return u.Error()
	}
	// The wraps say what the guard was reading; the innermost error says what failed.
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(err) {
		err = inner
	}
	first, _, _ := strings.Cut(err.Error(), "\n")
	return "the workspace did not load: " + first
}

// denyWorkerRawTool refuses a bound worker a raw tool a spell op covers, naming the check
// it may run instead, or refuses nothing. raw-tool only advises by default, so without this
// a worker refused a target ran the same tool raw, outside the cache, the sandbox and this
// rule, and the refusal taught the bypass. Silent where denyWorkerCheckOnly is.
func denyWorkerRawTool(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if actingLease == "" || bootstrapsOwnBinary(command) {
		return denial{}
	}
	raw, ok := firstRawToolDenied(deps, command)
	if !ok {
		return denial{}
	}
	me, ok := actingLiveLease(ctx, deps, actingLease)
	if !ok || actingIntegrator(ctx, deps, me, command) {
		return denial{}
	}
	checks := rowChecks(me)
	if len(checks) == 0 {
		return denial{}
	}
	match, _ := rawToolMatch(deps, raw)
	op := fmt.Sprintf("%s::%s", match.spell, match.operation)
	why := "A bound worker runs its work through targets, where the cache, the sandbox and the rules that hold it to its row all apply."
	project := cmp.Or(checks[0].Project, ".")
	if checksCompose(lazyTargetGraph(ctx, lazyWorkspace(ctx, deps, hookLocation(ctx, deps).workspace)), checks)(op, project) {
		why += fmt.Sprintf(" The check composes %s, so a narrower run of it passes too: `%s`, with the tool's own flags after `--`.", op, hint.Run.With(op, project))
	} else {
		why += fmt.Sprintf(" If the unit needs %s, name it in your result's unresolved risks.", op)
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `%s` runs %s outside magus; run lease %s's check: `%s`.",
			elideCommand(resolvedCommand(raw)), op, me.ID, checkCommand(checks[0])),
		Why: why,
	}
}

// bootstrapsOwnBinary reports the bootstrap line, which a worker in a fresh host worktree
// needs before any target can run there.
func bootstrapsOwnBinary(command string) bool {
	cmds, ok := ParseCommandsDialect(command, DialectBash)
	if !ok || len(cmds) != 1 {
		return false
	}
	call, isGo := readGoCall(cmds[0])
	return isGo && call.chdir == "" && freshBootstrap(command, DialectBash)
}

// targetRun is one `magus run` or `magus affected` a command line makes, read far enough to
// hold it to a row's check.
type targetRun struct {
	verb     string
	target   string
	projects []string
	// cwdProject is the project a run naming none selects from its directory, when one
	// holds that directory (see fromDir).
	cwdProject string
	// forwarded are the arguments after `--`, passed to the target's tools.
	forwarded []string
	// noDefaultCharms is --no-default-charms, which keeps the workspace's default_charms
	// off this run.
	noDefaultCharms bool
	// zeroBudgetWait is --budget-wait 0: a full budget refuses the run at once.
	zeroBudgetWait bool
}

// runReportFlags turn a run into a report about one: nothing executes, so nothing contends.
var runReportFlags = []string{"plan", "impact", "explain", "dry-run", "graph", "help", "h"}

// parseTargetRun reads a magus invocation as a target run, reporting false for any other
// verb, for a run that only reports, and for one whose target the line does not name.
//
// A flag's arity comes from the verb's own registry entry before the global set, so the
// value of `--timeout 5m` or `--skip docs` is never read as a project.
func parseTargetRun(c hint.Invocation) (targetRun, bool) {
	if path.Base(c.Name) != "magus" {
		return targetRun{}, false
	}
	var r targetRun
	skip := false
	all := false
	// The rest of the guard reads "/" as every project, the resolver's own spelling.
	done := func() (targetRun, bool) {
		if all {
			r.projects = append(r.projects, "/")
		}
		return r, r.target != ""
	}
	for i, a := range c.Args {
		switch {
		case skip:
			skip = false
		case a == "--":
			r.forwarded = c.Args[i+1:]
			return done()
		case len(a) > 1 && a[0] == '-':
			name, value, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
			if slices.Contains(runReportFlags, name) {
				return targetRun{}, false
			}
			if name == "all" && r.verb == "run" {
				all = !joined || value != "false"
			}
			if name == "no-default-charms" {
				r.noDefaultCharms = !joined || value != "false"
			}
			if name == "budget-wait" {
				if !joined && i+1 < len(c.Args) {
					value = c.Args[i+1]
				}
				r.zeroBudgetWait = zeroDuration(value)
			}
			skip = !joined && verbFlagTakesValue(r.verb, name)
		case r.verb == "":
			if a != "run" && a != "affected" {
				return targetRun{}, false
			}
			r.verb = a
		case r.target == "":
			r.target = a
		default:
			r.projects = append(r.projects, a)
		}
	}
	return done()
}

// verbFlagTakesValue reports whether a flag consumes the next word, asking verb's own flags
// in the registry the CLI parses with before magus's global set.
func verbFlagTakesValue(verb, name string) bool {
	for _, cmd := range commands.Root.Spec.Children {
		if cmd.Name != verb {
			continue
		}
		if i := slices.IndexFunc(cmd.Flags, func(f command.Flag) bool { return f.Name == name }); i >= 0 {
			return cmd.Flags[i].Kind != command.Bool
		}
	}
	takes, _ := MagusFlagTakesValue(name)
	return takes
}

// isCheck reports whether r runs one of checks over that check's project alone.
func (r targetRun) isCheck(checks []types.LeaseCheck) bool {
	projects := r.selection()
	return r.verb == "run" && slices.ContainsFunc(checks, func(c types.LeaseCheck) bool {
		return sameTarget(c.Target, r.target) && !slices.ContainsFunc(projects, func(p string) bool { return path.Clean(p) != path.Clean(c.Project) })
	})
}

// allowed reports whether a bound worker may make this run: its row's check, or a target
// declaring an output in its write paths. A rebuild of magus's own binary is never on the
// list: there is one binary per base, the integrator builds it and a copy is placed in each
// worker checkout, so a worker's own build is a second binary for the same base.
//
// `affected` is never a check: it picks its projects from the diff, and a check names one.
func (r targetRun) allowed(checks []types.LeaseCheck, produces lazyProducers) bool {
	if r.isCheck(checks) {
		return true
	}
	if r.verb != "run" {
		return false
	}
	projects := r.selection()
	writes := produces()
	return !slices.ContainsFunc(projects, func(p string) bool { return !writes(r.target, p) })
}

// selection is the projects a run selects: the ones it names, else the project fromDir
// found holding its directory, else every project, which is what `magus run` picks from
// the root or from a directory no project holds.
func (r targetRun) selection() []string {
	switch {
	case len(r.projects) > 0:
		return r.projects
	case r.cwdProject != "":
		return []string{r.cwdProject}
	}
	return []string{"/"}
}

// fromDir resolves the project a run naming none selects from dir, the innermost project
// holding it, as `magus run` does. It opens the workspace only for a dir below root, and
// errs when that open fails, since the run's projects are then unknown.
func (r targetRun) fromDir(root, dir string, workspace func() (types.WorkspaceRepository, error)) (targetRun, error) {
	if len(r.projects) > 0 || r.verb != "run" || dir == "" || filepath.Clean(dir) == filepath.Clean(root) {
		return r, nil
	}
	ws, err := workspace()
	if err != nil {
		return r, fmt.Errorf("finding the project %s selects from %s: %w", r.target, dir, err)
	}
	if p, ok := ws.Where(dir); ok {
		r.cwdProject = p.Path
	}
	return r, nil
}

// composedByCheck reports a run of a target one of the row's checks composes, on every
// project it selects: part of the check's own work, however its forwarded arguments narrow it.
func (r targetRun) composedByCheck(composes lazyProducers) bool {
	if r.verb != "run" {
		return false
	}
	composed := composes()
	return !slices.ContainsFunc(r.selection(), func(p string) bool { return !composed(r.target, p) })
}

// runsOp reports a run of a spell op rather than a magusfile target: one naming a spell
// other than the magusfile's, or a target the magusfile of a project it selects does not
// export. Over every project it is an op when no project exports it.
func (r targetRun) runsOp(ws types.WorkspaceReader) bool {
	if spell, _ := splitSpell(r.target); spell != "" && spell != types.MagusfileSpellName {
		return true
	}
	name := targetName(r.target)
	exports := func(p *types.Project) bool { return p != nil && slices.Contains(p.MagusfileTargets, name) }
	if slices.Contains(r.selection(), "/") {
		return !slices.ContainsFunc(ws.All(), exports)
	}
	return slices.ContainsFunc(r.selection(), func(p string) bool { return !exports(ws.Get(path.Clean(p))) })
}

// opHonorsRewrite reports whether the rw charm changes target's op: a catalog op declaring
// it, or an op the catalog does not hold, since nothing then says the charm is ignored. An
// op declaring no rw runs its argv unpatched, so default_charms [rw] write nothing through
// it.
func opHonorsRewrite(catalog []*spells.Spell, target string) bool {
	spell, _ := splitSpell(target)
	name := targetName(target)
	found := false
	for _, s := range catalog {
		if spell != "" && s.Name() != spell {
			continue
		}
		if _, ok := s.Op(name); !ok {
			continue
		}
		if slices.Contains(s.Charms(name), types.CharmReadWrite) {
			return true
		}
		found = true
	}
	return !found
}

// composers are the magusfile targets, in the projects the run selects, whose body calls
// the op the run names. A graph that cannot be read names none.
func (r targetRun) composers(graph func() (types.TargetGraphOutput, error)) []string {
	g, err := graph()
	if err != nil {
		return nil
	}
	op := targetName(r.target)
	selected := r.selection()
	var names []string
	for _, p := range g.Projects {
		dir := path.Clean(cmp.Or(p.Path, "."))
		if !slices.Contains(selected, "/") && !slices.ContainsFunc(selected, func(s string) bool { return path.Clean(s) == dir }) {
			continue
		}
		for _, n := range p.Nodes {
			calls := slices.ContainsFunc(n.Spells, func(u types.TargetSpellUse) bool {
				return slices.ContainsFunc(u.Ops, func(o string) bool { return targetName(o) == op })
			})
			if name := targetName(n.Name); calls && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// parse splits the run's target into its spell filter and the target with its charms.
func (r targetRun) parse() (spell string, t types.Target, err error) {
	spell, name := splitSpell(r.target)
	t, err = types.ParseTarget(name)
	return spell, t, err
}

// rewrites reports a run under the rw charm: named on its target, or carried by defaults,
// the workspace's default_charms, on a `magus run` without --no-default-charms.
func (r targetRun) rewrites(defaults []string) bool {
	_, t, err := r.parse()
	if err != nil {
		return false
	}
	if slices.Contains(t.Charms, types.CharmReadWrite) {
		return true
	}
	return r.verb == "run" && !r.noDefaultCharms && defaultsRewrite(defaults)
}

// defaultsRewrite reports default_charms carrying the rw charm.
func defaultsRewrite(defaults []string) bool {
	return slices.ContainsFunc(defaults, func(c string) bool {
		return types.NormalizeCharm(c) == types.CharmReadWrite
	})
}

// readOnly is the run's command without the rw charm, keeping its other charms, its
// projects and its forwarded arguments. It adds --no-default-charms only when defaults
// would put rw back, so a default charm that does not write stays on.
func (r targetRun) readOnly(defaults []string) string {
	spell, t, _ := r.parse()
	name := t.Name
	if kept := slices.DeleteFunc(slices.Clone(t.Charms), func(c string) bool { return c == types.CharmReadWrite }); len(kept) > 0 {
		name += ":" + strings.Join(kept, ",")
	}
	if spell != "" {
		name = fmt.Sprintf("%s::%s", spell, name)
	}
	args := append([]string{name}, r.projects...)
	if r.noDefaultCharms || defaultsRewrite(defaults) {
		args = append(args, "--no-default-charms")
	}
	if len(r.forwarded) > 0 {
		args = append(append(args, "--"), r.forwarded...)
	}
	return hint.Run.With(args...)
}

// operandsOutside holds an op run alone under the rw charm to the operands PathScope maps
// its forwarded files to, which replace the sources walk. ok is false unless each arg is
// an existing file PathScope takes in every project.
func (r targetRun) operandsOutside(catalog []*spells.Spell, root string, projects []*types.Project, writePaths, denyPaths []string) (outside []string, ok bool) {
	op, found := catalogOp(catalog, r.target)
	if !found || len(op.PathScope) == 0 || len(r.forwarded) == 0 || len(projects) == 0 {
		return nil, false
	}
	for _, p := range projects {
		for _, arg := range r.forwarded {
			rel := path.Clean(filepath.ToSlash(arg))
			if strings.HasPrefix(arg, "-") || path.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
				return nil, false
			}
			// The runner passes a directory on unmapped, and the walk runs beside it.
			if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(p.Path), filepath.FromSlash(rel))); err != nil || !info.Mode().IsRegular() {
				return nil, false
			}
			operands, keep := op.ScopePath(rel)
			if !keep {
				return nil, false
			}
			for _, o := range operands {
				rooted := path.Join(p.Path, o)
				_, covered, errWrite := declarationCovering(writePaths, rooted)
				_, denied, errDeny := declarationCovering(denyPaths, rooted)
				if (errWrite != nil || errDeny != nil || !covered || denied) && !slices.Contains(outside, rooted) {
					outside = append(outside, rooted)
				}
			}
		}
	}
	return outside, true
}

// catalogOp is the one op catalog declares for target. A bare op name two spells declare
// names no single op.
func catalogOp(catalog []*spells.Spell, target string) (spells.Op, bool) {
	spell, _ := splitSpell(target)
	name := targetName(target)
	var found []spells.Op
	for _, s := range catalog {
		if spell != "" && s.Name() != spell {
			continue
		}
		if op, ok := s.Op(name); ok {
			found = append(found, op)
		}
	}
	if len(found) != 1 {
		return spells.Op{}, false
	}
	return found[0], true
}

// writesOutside is each rooted glob an rw run declares writing, chain updates included,
// that no write path covers and own does not regenerate. A run handed only files its
// update globs match rewrites those, so it is held to them.
func (r targetRun) writesOutside(root string, projects []*types.Project, writePaths []string, own []jobs.RegeneratedOutput) ([]string, error) {
	var outside []string
	name := targetName(r.target)
	for _, p := range projects {
		var globs []types.Glob
		for _, ref := range p.TargetOutputs[name] {
			globs = append(globs, ref.Rooted(p.Path))
		}
		// A nil lookup keeps the chain in p.
		updates := append(updateGlobs(p, name), types.ChainUpdates(p, name, nil)...)
		files, err := r.updatedFiles(root, p, updates)
		if err != nil && !errors.Is(err, errUnscoped) {
			return nil, err
		}
		// Forwarded files narrow the run only through ops that map them. Any other run
		// formats nothing it was handed, or everything its globs reach.
		if _, unscoped := fileScopedOps(p, name); err == nil && unscoped == nil {
			for _, f := range files {
				if _, covered, err := declarationCovering(writePaths, f); (err != nil || !covered) && !slices.Contains(outside, f) {
					outside = append(outside, f)
				}
			}
			continue
		}
		for _, g := range append(globs, updates...) {
			regenerated := slices.ContainsFunc(own, func(o jobs.RegeneratedOutput) bool { return o.Project() == p.Path && o.Output == g.String() })
			if !regenerated && !leaseCoversGlob(writePaths, g.Pattern) && !slices.Contains(outside, g.Pattern) {
				outside = append(outside, g.Pattern)
			}
		}
	}
	return outside, nil
}

// updateGlobs are the globs name declares updating in p, rooted at the workspace.
func updateGlobs(p *types.Project, name string) []types.Glob {
	updates := make([]types.Glob, 0, len(p.TargetUpdates[name]))
	for _, ref := range p.TargetUpdates[name] {
		updates = append(updates, ref.Rooted(p.Path))
	}
	return updates
}

// narrowing is a refused rw run handed only files of the write paths, which passes.
type narrowing struct {
	// command keeps the run's target, charms and projects.
	command string
	// left are the candidate files command leaves out, each with why.
	left []string
}

// narrowedRun is r handed only write-path files it rewrites, or why none can be. It
// narrows the files the worker forwarded and never replaces them. An op without
// path_scope keeps its sources walk, so a forwarded file can change nothing.
func (r targetRun) narrowedRun(root string, projects []*types.Project, paths jobtypes.Paths) (narrowing, error) {
	if len(projects) != 1 {
		return narrowing{}, fmt.Errorf("`%s` selects %d projects, and a forwarded file is a path in one", r.target, len(projects))
	}
	p, name := projects[0], targetName(r.target)
	ops, err := fileScopedOps(p, name)
	if err != nil {
		return narrowing{}, err
	}
	candidates, err := r.narrowable(root, p, updateGlobs(p, name), paths)
	if err != nil {
		return narrowing{}, err
	}
	var n narrowing
	var files []string
	for _, file := range candidates {
		rel := file
		if dir := path.Clean(p.Path); dir != "." {
			rel = strings.TrimPrefix(file, dir+"/")
		}
		inside, err := operandsInside(ops, p.Path, rel, paths)
		if err != nil {
			return narrowing{}, err
		}
		if !inside {
			n.left = append(n.left, file+" (no op takes it inside the write paths)")
			continue
		}
		quoted, err := syntax.Quote(rel, syntax.LangBash)
		if err != nil {
			n.left = append(n.left, fmt.Sprintf("%s (%v)", file, err))
			continue
		}
		files = append(files, quoted)
	}
	if len(files) == 0 {
		return narrowing{}, fmt.Errorf("`%s` rewrites no file of the write paths its ops take, leaving out %s", name, cmp.Or(strings.Join(n.left, ", "), "none"))
	}
	args := append([]string{r.target}, r.projects...)
	if r.noDefaultCharms {
		args = append(args, "--no-default-charms")
	}
	n.command = hint.Run.With(append(append(args, "--"), files...)...)
	return n, nil
}

// narrowable are the files a narrowed run may be handed, inside the write paths and
// outside the deny paths. They are the forwarded files, or with none forwarded the
// write-path files updates match.
func (r targetRun) narrowable(root string, p *types.Project, updates []types.Glob, paths jobtypes.Paths) ([]string, error) {
	var named []string
	if len(r.forwarded) > 0 {
		forwarded, err := r.updatedFiles(root, p, updates)
		if err != nil {
			return nil, err
		}
		named = forwarded
	} else {
		for _, w := range paths.Write {
			file, _ := jobtypes.SplitClaim(w)
			file = path.Clean(file)
			if dir := path.Clean(p.Path); dir != "." && !strings.HasPrefix(file, dir+"/") {
				continue
			}
			updated, err := updatesFile(root, file, updates)
			if err != nil {
				return nil, err
			}
			if updated {
				named = append(named, file)
			}
		}
	}
	var files []string
	for _, file := range named {
		_, covered, err := declarationCovering(paths.Write, file)
		if err != nil {
			return nil, err
		}
		_, denied, err := declarationCovering(paths.Deny, file)
		if err != nil {
			return nil, err
		}
		if covered && !denied && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	return files, nil
}

// fileScopedOps are scopedOps when a forwarded file bounds all name writes in p: it
// declares no output, and no target it needs declares an update.
func fileScopedOps(p *types.Project, name string) ([]spells.Op, error) {
	if len(p.TargetOutputs[name]) > 0 {
		return nil, fmt.Errorf("`%s` declares outputs, which no forwarded file narrows", name)
	}
	if chain := types.ChainUpdates(p, name, nil); len(chain) > 0 {
		return nil, fmt.Errorf("a target `%s` needs rewrites `%s` whatever it is handed", name, chain[0].Pattern)
	}
	return scopedOps(p, name)
}

// scopedOps are the ops name calls in p, when its forwarded args reach every one. Each
// must map a forwarded file to operands through path_scope, as go::go-fmt does.
func scopedOps(p *types.Project, name string) ([]spells.Op, error) {
	if slices.Contains(p.DynamicSpellTargets, name) {
		return nil, fmt.Errorf("`%s` calls ops its magusfile names only at run time", name)
	}
	if !slices.Contains(p.DispatchOnlyTargets, name) && !slices.Contains(p.ForwardingTargets, name) {
		return nil, fmt.Errorf("`%s` does not hand its forwarded args to the ops it calls", name)
	}
	var ops []spells.Op
	for _, use := range p.TargetSpellOps[name] {
		i := slices.IndexFunc(p.ResolvedSpells, func(s *spells.Spell) bool { return s.Name() == use.Spell })
		if i < 0 {
			return nil, fmt.Errorf("`%s` calls spell %s, which project %s does not bind", name, use.Spell, cmp.Or(p.Path, "."))
		}
		for _, opName := range use.Ops {
			op, ok := p.ResolvedSpells[i].Op(types.Normalize(opName))
			if !ok {
				return nil, fmt.Errorf("`%s` calls %s::%s, which spell %s does not declare", name, use.Spell, opName, use.Spell)
			}
			if len(op.PathScope) == 0 {
				return nil, fmt.Errorf("`%s::%s` declares no path_scope, so it keeps its sources walk and its tool may ignore a forwarded file", use.Spell, opName)
			}
			ops = append(ops, op)
		}
	}
	if len(ops) == 0 {
		return nil, fmt.Errorf("`%s` calls no spell op", name)
	}
	return ops, nil
}

// operandsInside reports every operand ops map rel to inside the write paths and outside
// the deny paths. A file no op takes is not inside: each op drops it, so it changes nothing.
func operandsInside(ops []spells.Op, dir, rel string, paths jobtypes.Paths) (bool, error) {
	taken := false
	for _, op := range ops {
		operands, keep := op.ScopePath(rel)
		if !keep {
			continue
		}
		taken = true
		for _, o := range operands {
			rooted := path.Join(dir, o)
			_, covered, err := declarationCovering(paths.Write, rooted)
			if err != nil {
				return false, err
			}
			_, denied, err := declarationCovering(paths.Deny, rooted)
			if err != nil {
				return false, err
			}
			if !covered || denied {
				return false, nil
			}
		}
	}
	return taken, nil
}

// errUnscoped marks forwarded args that do not narrow an update target to files.
var errUnscoped = errors.New("the run rewrites everything its update globs reach")

// updatedFiles is each forwarded argument rooted in p, when every one is an existing file
// inside the workspace that one of updates matches. Any other argument, or none, fails
// with errUnscoped.
func (r targetRun) updatedFiles(root string, p *types.Project, updates []types.Glob) ([]string, error) {
	if len(r.forwarded) == 0 {
		return nil, fmt.Errorf("`%s` was forwarded no file: %w", r.target, errUnscoped)
	}
	files := make([]string, 0, len(r.forwarded))
	for _, arg := range r.forwarded {
		rel := path.Clean(filepath.ToSlash(arg))
		if strings.HasPrefix(arg, "-") || path.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("forwarded `%s` names no file inside project %s: %w", arg, cmp.Or(p.Path, "."), errUnscoped)
		}
		rooted := path.Join(p.Path, rel)
		updated, err := updatesFile(root, rooted, updates)
		if err != nil {
			return nil, err
		}
		if !updated {
			return nil, fmt.Errorf("forwarded `%s` is no existing file `%s` declares updating: %w", arg, targetName(r.target), errUnscoped)
		}
		files = append(files, rooted)
	}
	return files, nil
}

// updatesFile reports rooted as an existing regular file one of updates matches. A missing
// file is not one; any other stat failure is returned, since nothing then says what it is.
func updatesFile(root, rooted string, updates []types.Glob) (bool, error) {
	if !slices.ContainsFunc(updates, func(g types.Glob) bool { return g.Match(rooted) }) {
		return false, nil
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rooted)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, unreadableFile{err}
	}
	return info.Mode().IsRegular(), nil
}

// unreadableFile is a file a run is judged by that could not be read. The workspace
// loaded, so the refusal names the file rather than a load failure.
type unreadableFile struct{ err error }

func (u unreadableFile) Error() string { return u.err.Error() }

func (u unreadableFile) Unwrap() error { return u.err }

// checksWrittenModule reports a run of a target testing or linting each project it names,
// every one owning a file of writePaths ([jobs.ModuleChecks]). Every project, `/`, is beyond
// any write set. The rw charm holds the run to them.
func (r targetRun) checksWrittenModule(ws types.WorkspaceReader, writePaths []string) bool {
	if r.verb != "run" || slices.Contains(r.selection(), "/") {
		return false
	}
	checks := jobs.ModuleChecks(ws.All(), writePaths)
	return !slices.ContainsFunc(r.selection(), func(p string) bool {
		return !slices.ContainsFunc(checks[path.Clean(p)], func(t string) bool { return sameTarget(t, r.target) })
	})
}

// selected is the projects the run selects, read from ws: every project for `/`.
func (r targetRun) selected(ws types.WorkspaceReader) []*types.Project {
	if slices.Contains(r.selection(), "/") {
		return ws.All()
	}
	var projects []*types.Project
	for _, p := range r.selection() {
		if found := ws.Get(path.Clean(p)); found != nil {
			projects = append(projects, found)
		}
	}
	return projects
}

// ownOutputs are the outputs among regenerated that the run's target produces.
func (r targetRun) ownOutputs(regenerated []jobs.RegeneratedOutput) []jobs.RegeneratedOutput {
	name := targetName(r.target)
	return slices.DeleteFunc(regenerated, func(o jobs.RegeneratedOutput) bool {
		_, target, _ := strings.Cut(o.Target, ":")
		return o.InPlace || targetName(target) != name
	})
}

// regeneratesOwn reports a run of a generator whose outputs the row's write paths
// regenerate, own, in every project it names. A run over every project needs one.
func (r targetRun) regeneratesOwn(own []jobs.RegeneratedOutput) bool {
	if len(own) == 0 {
		return false
	}
	selected := r.selection()
	if slices.Contains(selected, "/") {
		return true
	}
	return !slices.ContainsFunc(selected, func(p string) bool {
		return !slices.ContainsFunc(own, func(o jobs.RegeneratedOutput) bool { return o.Project() == path.Clean(p) })
	})
}

// leaseCoversGlob reports whether writePaths cover every path glob can match.
//
// declarationCovering matches a declaration against the glob's own text, which holds for
// `*`: a declared `docs/gen/*` matches the output `docs/gen/*.svg` and covers it. It fails
// for `**`, which a declared `docs/*` would match as one segment while the output reaches
// every depth. A glob holding `**` is covered only by a declaration spelling the same
// glob, one claiming a whole directory its literal prefix lies in, or a declared
// `<dir>/**/<tail>` whose dir holds that prefix and whose tail ends the glob.
func leaseCoversGlob(writePaths []string, glob string) bool {
	if !strings.Contains(glob, "**") {
		_, covered, _ := declarationCovering(writePaths, glob)
		return covered
	}
	var prefix []string
	for _, segment := range strings.Split(glob, "/") {
		if types.IsGlobMeta(segment) {
			break
		}
		prefix = append(prefix, segment)
	}
	literal := strings.Join(prefix, "/")
	under := func(dir string) bool { return literal == dir || strings.HasPrefix(literal, dir+"/") }
	return slices.ContainsFunc(writePaths, func(raw string) bool {
		file, _ := jobtypes.SplitClaim(raw)
		declared := path.Clean(file)
		if declared == glob || declared == "**" {
			return true
		}
		if literal == "" {
			return false
		}
		if dir, tail, ok := strings.Cut(declared, "/**/"); ok && !types.IsGlobMeta(dir) && !strings.Contains(tail, "**") {
			return under(dir) && strings.HasSuffix(glob, "/"+tail)
		}
		dir := strings.TrimSuffix(declared, "/**")
		if dir == "." || dir == "/" || types.IsGlobMeta(dir) {
			return false
		}
		return under(dir)
	})
}

// installs reports a run of a dependency install: the workspace's `install` target, or a
// spell op of the install kind, with no charm. A charm is refused because `update` is one,
// and re-resolving a lockfile writes outside every worker's paths.
func (r targetRun) installs(deps Dependencies) bool {
	spell, target := splitSpell(r.target)
	if r.verb != "run" || strings.Contains(target, ":") {
		return false
	}
	if spell == "" && targetName(target) == "install" {
		return true
	}
	for _, s := range deps.spells() {
		if spell != "" && s.Name() != spell {
			continue
		}
		if op, ok := s.Op(targetName(target)); ok && op.Kind == spells.OpKindInstall {
			return true
		}
	}
	return false
}

// checksCompose reports which targets the checks compose: every target a check's target
// reaches through ctx.needs, in its own project or another, and every spell op those
// targets call, read from the workspace's static target graph. A workspace that cannot
// be read composes nothing, which leaves each run to the check alone.
func checksCompose(targetGraph func() (types.TargetGraphOutput, error), checks []types.LeaseCheck) func(target, project string) bool {
	graph, err := targetGraph()
	if err != nil {
		return func(string, string) bool { return false }
	}
	type key struct{ target, project string }
	nodes := map[key]types.TargetGraphNode{}
	for _, p := range graph.Projects {
		for _, n := range p.Nodes {
			nodes[key{targetName(n.Name), path.Clean(cmp.Or(p.Path, "."))}] = n
		}
	}
	composed := map[key]bool{}
	var walk func(k key)
	walk = func(k key) {
		if composed[k] {
			return
		}
		composed[k] = true
		n, ok := nodes[k]
		if !ok {
			return
		}
		for _, d := range n.Dependencies {
			walk(key{targetName(d), k.project})
		}
		for _, d := range n.CrossDependencies {
			walk(key{targetName(d.Target), path.Clean(d.Project)})
		}
		for _, use := range n.Spells {
			for _, op := range use.Ops {
				composed[key{targetName(op), k.project}] = true
			}
		}
	}
	for _, c := range checks {
		walk(key{targetName(c.Target), path.Clean(cmp.Or(c.Project, "."))})
	}
	return func(target, project string) bool { return composed[key{targetName(target), path.Clean(project)}] }
}

// buildsCheckoutBinary reports a run of a target declaring that it relinks
// the binary. Its relinks policy says so: the target declares no output.
func buildsCheckoutBinary(workspace func() (types.WorkspaceRepository, error), r targetRun) bool {
	ws, err := workspace()
	if err != nil {
		return false
	}
	return runRelinks(types.IndexTargetPolicies(ws), r)
}

// buildsProduct reports a run of the target a relinking one names as the
// writer of its product path. No hook runs that binary, so a worker may.
func buildsProduct(workspace func() (types.WorkspaceRepository, error), r targetRun) bool {
	ws, err := workspace()
	if err != nil || r.verb != "run" {
		return false
	}
	ix := types.IndexTargetPolicies(ws)
	for _, project := range runProjects(r) {
		if _, ok := ix.ProductBuild(types.TargetRef{Project: project, Target: targetName(r.target)}); !ok {
			return false
		}
	}
	return true
}

// productRemedy is the sentence naming where a worker builds r's binary
// instead, "" when r's target declares no product.
func productRemedy(workspace func() (types.WorkspaceRepository, error), r targetRun) string {
	ws, err := workspace()
	if err != nil {
		return ""
	}
	pol, ok := runPolicy(types.IndexTargetPolicies(ws), r)
	if !ok || pol.Product == "" {
		return ""
	}
	return fmt.Sprintf(" To try this unit's own edits, build them at %s, which no hook runs: `magus run %s %s`.",
		pol.Product, pol.ProductTarget, pol.Project)
}

// runsOffCheck reports a run a brief may teach though no check permits it.
// A worker never relinks the binary that judges it, and builds its product.
func (j rowJudge) runsOffCheck(r targetRun) bool {
	if buildsProduct(j.workspace, r) {
		return true
	}
	return !buildsCheckoutBinary(j.workspace, r) && readsOwnProjects(r, j.row)
}

// readCheck reads the check a row or postcondition stores. The store validated it when it wrote the
// row, so an error here means a row that bypassed the store.
func readCheck(stored jobtypes.Check) (types.LeaseCheck, error) {
	var c types.LeaseCheck
	err := stored.Decode(&c)
	return c, err
}

// rowChecks are the runs a row names as its checks: the check record and every check postcondition.
// A check that cannot be read names no run, which narrows what a worker may run.
func rowChecks(row jobtypes.Job) []types.LeaseCheck {
	var out []types.LeaseCheck
	for _, g := range row.EffectivePostconditions() {
		if g.Kind != jobtypes.PostconditionKindCheck {
			continue
		}
		if c, err := readCheck(g.Check); err == nil && c.Target != "" {
			out = append(out, c)
		}
	}
	if len(out) > 0 || row.Validation == "" {
		return out
	}
	// compat: see jobs.ParseCheckCommand
	if c, err := jobs.ParseCheckCommand(row.Validation); err == nil {
		out = append(out, c)
	}
	return out
}

// sameTarget reports whether a run names a check's target. The charm is ignored, since
// `lint:rw` is the same work written back; a spell filter is compared only when both name
// one, as internal/job.ranCheck does.
func sameTarget(check, ran string) bool {
	cs, ct := splitSpell(check)
	rs, rt := splitSpell(ran)
	return targetName(ct) == targetName(rt) && (cs == "" || rs == "" || cs == rs)
}

func splitSpell(s string) (spell, target string) {
	spell, target, ok := strings.Cut(s, "::")
	if !ok {
		return "", s
	}
	return spell, target
}

// targetName is a target's normalized name, charm and spell filter dropped.
func targetName(s string) string {
	_, t := splitSpell(s)
	name, _, _ := strings.Cut(t, ":")
	return types.Normalize(name)
}

// leaseProducers reports which targets declare an output or update among writePaths.
//
// An unreadable workspace falls back to a `-generate` name or a charm such as `:rw`, so
// the guard blocks nothing it cannot judge. rowJudge still holds rw runs.
func leaseProducers(ctx context.Context, workspace func() (types.WorkspaceRepository, error), writePaths []string) func(target, project string) bool {
	looksGenerating := func(target, _ string) bool {
		name := targetName(target)
		_, t := splitSpell(target)
		return name == "generate" || strings.HasSuffix(name, "-generate") || strings.Contains(t, ":")
	}
	ws, err := workspace()
	if err != nil {
		return looksGenerating
	}
	paths := make([]string, 0, len(writePaths))
	for _, p := range writePaths {
		file, _ := jobtypes.SplitClaim(p)
		paths = append(paths, file)
	}
	files, err := ws.ClassifyFiles(ctx, paths)
	if err != nil {
		return looksGenerating
	}
	declared := map[[2]string]bool{}
	for _, f := range files {
		for _, c := range f.Claims {
			key := [2]string{targetName(c.Target), path.Clean(cmp.Or(c.Project, "."))}
			if c.Target != "" && (c.Role == "output" || c.Role == "update" && formats(ws, key[1], key[0])) {
				declared[key] = true
			}
		}
	}
	return func(target, project string) bool {
		return declared[[2]string{targetName(target), path.Clean(project)}]
	}
}

// formats reports target in project as formatter-shaped: each op it calls maps a
// forwarded file through path_scope. Another update target, a codemod say, rewrites
// what no write path names, so only the row's check may run it.
func formats(ws types.WorkspaceReader, project, target string) bool {
	p := ws.Get(project)
	if p == nil {
		return false
	}
	_, err := scopedOps(p, target)
	return err == nil
}

// zeroDuration reports a duration word that parses to zero, as "0" and "0s" do.
func zeroDuration(word string) bool {
	if word == "0" {
		return true
	}
	d, err := time.ParseDuration(word)
	return err == nil && d == 0
}

// WorkerCheckCommand is the check as its worker types it, for a fork to grade.
func WorkerCheckCommand(c types.LeaseCheck) string { return checkCommand(c) }

// checkCommand renders a check as the command that runs it, quoted for a shell.
// It carries --budget-wait 0 because a worker never queues for a seat. A check over
// the workspace root, project `/`, runs as --all, since `run` refuses `/`.
func checkCommand(c types.LeaseCheck) string {
	project := cmp.Or(c.Project, ".")
	if project == "/" {
		project = "--all"
	}
	args := []string{c.Target, project, "--budget-wait", "0"}
	if c.NoDefaultCharms {
		args = append(args, "--no-default-charms")
	}
	if len(c.Args) > 0 {
		args = append(args, "--")
		for _, a := range c.Args {
			if q, err := syntax.Quote(a, syntax.LangBash); err == nil {
				a = q
			}
			args = append(args, a)
		}
	}
	return hint.Run.With(args...)
}

// actingLiveLease reads the acting lease's own live row, reporting none whenever the
// ledger cannot answer. An unreadable ledger and an id nobody declared are one silence
// here: both leave nothing to judge against, and a rule the guard cannot evaluate must
// not block a tool call.
func actingLiveLease(ctx context.Context, deps Dependencies, actingLease string) (jobtypes.Job, bool) {
	standing := actingLeaseStanding(ctx, deps, actingLease)
	if !standing.declared || !standing.state.Live() {
		return jobtypes.Job{}, false
	}
	return standing.row, true
}

// leaseStanding is where the acting lease's row stands in the ledger: whether the ledger
// could be read at all, whether it declares the id, the state it recorded, and the row.
//
// Three answers, not two. "The ledger says nothing" and "the ledger could not be read" are
// the difference between an id nobody declared and a rule the guard cannot evaluate, and
// only the first is the caller's mistake.
type leaseStanding struct {
	readable bool
	declared bool
	state    jobtypes.State
	row      jobtypes.Job
	// rows is the whole store, for a rule that reads the job tree around row.
	rows []jobtypes.Job
	// endedBinding is the job the caller was bound to when its own record is a tombstone:
	// the job store ended the binding when that job's checkout was removed (see
	// job.Binding). "" for any other record.
	endedBinding string
}

// terminal reports a row that is declared and has stopped running, so its rules are inert.
func (s leaseStanding) terminal() bool {
	return s.declared && !s.state.Live()
}

// inFlight reports a row whose work is still to come: declared or running. A holder may
// take another job only once its own is not, since walking away mid-flight would leave
// its next write graded under a job nobody handed it. Exited is not in flight although it
// is live: nobody is required to ever wait on it, and a caller held to it would be stuck.
func (s leaseStanding) inFlight() bool {
	return s.declared && (s.state == jobtypes.StateDeclared || s.state == jobtypes.StateRunning)
}

// actingLeaseStanding looks the acting lease up across EVERY row, terminal ones included.
//
// Terminal ones included, because "does this id mean anything here" is what separates a
// typo from a plan that has already finished, and the two cases want opposite verdicts: a
// dead id looked exactly like a guarded session.
func actingLeaseStanding(ctx context.Context, deps Dependencies, actingLease string) leaseStanding {
	if !jobtypes.ValidID(actingLease) {
		return leaseStanding{}
	}
	location := hookLocation(ctx, deps)
	if location.cacheDir == "" {
		return leaseStanding{}
	}
	leases, err := leaseRows(ctx, location)
	if err != nil {
		return leaseStanding{}
	}
	row, declared := leaseRow(ctx, location, actingLease)
	return leaseStanding{readable: true, declared: declared, state: row.State, row: row, rows: leases}
}

// denyUndeclaredLease refuses to grade a call for an id this workspace's ledger does not
// carry, and refuses nothing whenever it does carry one or cannot say.
//
// An id that names no row buys SILENT un-enrolled treatment: every lease-scoped rule reads
// it, finds nothing, and passes, so a worker whose orchestrator typo'd the id runs
// unguarded and looks exactly like a guarded one. It denies rather than advises because the
// caller asserted a binding that does not exist.
//
// Not the INVALID-id case, which stays an advisory (adviseInvalidLease): an id magus cannot
// parse is one it cannot look up either, and blocking a tool call over unparsable metadata
// is the failure the fail-open contract is written against.
//
// It refuses WORK and never the remedy. command is the shell line for a shell-command call
// and "" for a file write, where every call is work by definition. A rule that refused
// the line it prints locked a checkout out of its own repair: the plan moved house once and
// the bound worker could not read the plan, print a schema, or bind again, because each of
// those is a command and every command was refused.
//
// A tombstoned binding is refused the same way, whatever the ledger holds: its job's row
// or checkout is gone, and reading the caller as unbound would grade it as the orchestrator.
func denyUndeclaredLease(standing leaseStanding, actingLease, command string) denial {
	if standing.endedBinding == "" && (!standing.readable || standing.declared) {
		return denial{}
	}
	if command != "" && undeclaredLeaseRepairs(command) {
		return denial{}
	}
	if standing.endedBinding != "" {
		return denial{
			Say: fmt.Sprintf("magus workspace: your binding to job %s ended when its row or its checkout was removed; `%s` binds you again.",
				standing.endedBinding, hint.JobExec.With("<job>")),
			Why: "A caller whose binding ended is refused rather than read as unbound, because an unbound caller is graded as the orchestrator, which no write path holds. " +
				"Bind from a checkout that exists.\n" +
				"Reading the tree, printing a schema or a usage line, and the job verbs themselves still run.",
		}
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: lease %s is not declared; `%s` lists the ids.", actingLease, hint.LsJobs.String()),
		Why: "Every lease-scoped rule reads that row, so a call naming a row this workspace's ledger does not carry is graded by nothing at all. That is the shape a typo'd id takes: an agent that believes it is inside a boundary, running outside every one.\n" +
			"Reading the tree, printing a schema or a usage line, and the job verbs themselves still run, so you can find the id you were handed and bind to it.",
	}
}

// denyUnauthorizedLease refuses a live row that records no Authority every
// state-changing line, passing the remedy lines denyUndeclaredLease passes.
// Without an authority nothing says which revision may judge the worker.
func denyUnauthorizedLease(standing leaseStanding, actingLease, command string) denial {
	if !standing.declared || !standing.state.Live() || standing.row.Authority != "" {
		return denial{}
	}
	if command != "" && undeclaredLeaseRepairs(command) {
		return denial{}
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: lease %s records no authority; stop and report it, as only your orchestrator can fork the job again.", actingLease),
		Why: fmt.Sprintf("The store records the revision a worker is judged from when the job is forked, and this row has none: an older magus forked it, or the root's version control named no committed revision. "+
			"Without one the guard cannot tell the root's rules from the worker's own edits, so it refuses the work rather than judge it from the worker's tree. "+
			"The orchestrator ends the job with `%s` and forks it again.\n"+
			"Reading the tree, printing a schema or a usage line, and the job verbs themselves still run.", hint.JobExit.With(actingLease)),
	}
}

// undeclaredLeaseRepairs reports a shell line that only looks at this checkout or repairs
// the binding, so an unenrolled session can find out what it is bound to and fix it.
//
// EVERY invocation on the line has to qualify. One reader chained onto a build is a build,
// and the cheap way to get work past this rule would be to put `ls &&` in front of it.
func undeclaredLeaseRepairs(command string) bool {
	cmds, ok := ParseCommands(command)
	if !ok || len(cmds) == 0 {
		return false
	}
	for _, c := range cmds {
		if !repairInvocation(c) {
			return false
		}
	}
	// A reader whose output a redirect writes into a file is a writer.
	return !slices.ContainsFunc(redirectTargets(command, 0, DialectBash), func(target string) bool { return target != os.DevNull })
}

// repairInvocation judges one invocation. magus answers for itself: a usage line or a
// schema touches no store, and the verbs that read the plan or take a job are the remedy.
// Everything else is the short reader set a person orients with, which is deliberately
// narrower than cacheDirReaders (git and magus are wholesale readers there, and `git
// commit` is not a way to find out what you are bound to). sed and find each have a
// spelling that writes, so each is read past it.
func repairInvocation(c hint.Invocation) bool {
	if path.Base(c.Name) == "magus" {
		if slices.ContainsFunc(c.Args, func(a string) bool { return a == "--schema" || a == "--help" || a == "-h" }) {
			return true
		}
		words := magusSubcommandWords(c.Args)
		return len(words) > 0 && (undeclaredLeaseVerbs[words[0]] || isServerStatus(words)) && !renamesSymbol(c.Args)
	}
	if c.Name == "git" {
		g := parseGit(c.Args)
		return g.alias == "" && gitReadVerbs[g.sub]
	}
	switch name := path.Base(c.Name); name {
	case "sed":
		return sedOnlyPrints(c.Args)
	case "find":
		return onlyReads(name, "", c.Args)
	default:
		return undeclaredLeaseReaders[name]
	}
}

// sedPrintScript is a sed script that only prints by line number: `1,5p`, `$p`, `12q`,
// `3=`, joined by `;`. It is the shape read-navigation hands out.
var sedPrintScript = regexp.MustCompile(`^\s*(?:(?:\d+|\$)(?:\s*,\s*(?:\d+|\$))?\s*[pq=]\s*(?:;\s*|$))+$`)

// sedOnlyPrints reports a sed that reads its files and only prints line ranges of them.
// Anything it cannot read that far is refused: a script file, an in-place flag, an
// unknown flag, and any script but a line-range print, since `w`, `W` and GNU's `e` write
// files and run commands from inside the script.
func sedOnlyPrints(args []string) bool {
	var scripts []string
	bare := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--expression" || len(a) > 1 && a[0] == '-' && a[len(a)-1] == 'e' && strings.Trim(a[1:len(a)-1], "nErsuz") == "":
			if i+1 >= len(args) {
				return false
			}
			i++
			scripts = append(scripts, args[i])
		case strings.HasPrefix(a, "--expression="):
			scripts = append(scripts, strings.TrimPrefix(a, "--expression="))
		case a == "--quiet" || a == "--silent" || a == "--regexp-extended" || a == "--separate":
		case len(a) > 1 && a[0] == '-' && strings.Trim(a[1:], "nErsuz") == "":
		case len(a) > 0 && a[0] == '-':
			return false
		case len(scripts) == 0 && !bare:
			bare = true
			scripts = append(scripts, a)
		}
	}
	if len(scripts) == 0 {
		return false
	}
	for _, s := range scripts {
		if !sedPrintScript.MatchString(s) {
			return false
		}
	}
	return true
}

// The three sets repairInvocation reads. The magus verbs are the ones that answer "what am
// I bound to and what does this workspace hold"; the job verbs are in it because taking a
// job is how a checkout stops being unenrolled.
var (
	undeclaredLeaseVerbs = map[string]bool{
		"ledger": true, "job": true, "session": true, "ls": true, "describe": true,
		"query": true, "explain": true, "refs": true, "where": true,
		"doctor": true, "help": true, "version": true,
	}
	gitReadVerbs = map[string]bool{
		"status": true, "log": true, "diff": true, "show": true, "branch": true, "remote": true,
	}
	undeclaredLeaseReaders = map[string]bool{
		"cat": true, "head": true, "tail": true, "ls": true, "grep": true, "rg": true,
		"stat": true, "wc": true, "pwd": true, "echo": true, "nl": true, "cut": true,
		"diff": true, "cmp": true, "basename": true, "dirname": true, "realpath": true,
		"readlink": true, "file": true, "du": true, "tree": true,
		// `cd <checkout> && magus job exec <job>` is the bind a refusal names.
		"cd": true,
	}
)

// adviseInvalidLease says that an id magus cannot parse was treated as naming no lease.
//
// Treated as absent rather than rejected: an id magus cannot parse is one it cannot look
// up either, and erroring would block the tool call over metadata. Said for EVERY kind of call,
// from Judge: it used to be produced inside gradeLeasedWrite, so a shell-command call
// under a typo'd id ran fully un-enrolled with no notice at all.
func adviseInvalidLease(actingLease string) advice {
	if actingLease == "" || jobtypes.ValidID(actingLease) {
		return advice{}
	}
	return advice{
		Say: fmt.Sprintf("magus workspace: %s=%q is not a valid lease id: fix it and re-run, as this call was graded as naming no lease.", envHookLease, actingLease),
		Why: fmt.Sprintf("A lease id is at most %d characters of A-Za-z0-9-_./:. Once it parses, the guard grades the call against your lease's declared boundary.", jobtypes.MaxIDLen),
	}
}

// adviseTerminalLease says that a declared row has stopped running, or "" for a live one.
//
// The rules keyed on the row are inert from that moment (liveLeases drops it), which is
// correct and invisible: the verdicts look identical to a session nobody leased. One line
// per session is what makes the difference readable.
func adviseTerminalLease(standing leaseStanding, actingLease string) advice {
	if !standing.terminal() {
		return advice{}
	}
	return advice{
		Say: fmt.Sprintf("magus workspace: lease %s is in state %s; its rules are inert for this session.", actingLease, standing.state),
		Why: "A terminal row has no boundary left to grade against, so the lease-scoped denials are not running. If work is still in flight under that id, the orchestrator owns reopening it.",
	}
}

// denyOverdueLease refuses a write graded under a live lease past its deadline, or returns
// "" for one with no deadline or time left. A taken row past its deadline is ended by the
// next sweep of the store, so this refuses writes under one nobody took, which only
// `magus job prune` ends, and under a taken one read before that sweep.
func denyOverdueLease(me jobtypes.Job, now int64) string {
	if !me.Overdue(now) {
		return ""
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: lease %s passed its deadline; stop writing and report what you have.", me.ID),
		Why: fmt.Sprintf("Lease %s was forked with a timeout, and its deadline %s passed %s ago, so the guard denies every write graded under it. "+
			"The row is still %s: the orchestrator ends it with `%s` or re-forks it with a new --timeout.",
			me.ID, time.Unix(me.Deadline, 0).UTC().Format(time.RFC3339),
			time.Duration(now-me.Deadline)*time.Second, me.State, hint.JobExit.With(me.ID)),
	}.full()
}

// denyLeaseScopedRebind refuses, under a bound lease, a command that rewrites who the
// caller is or what its row says. The store refuses it too; this half says why, first.
// Reads, unbound callers, children and `job reap` on descendants pass.
func denyLeaseScopedRebind(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if actingLease == "" {
		return denial{}
	}
	f, err := parseFile(command, DialectBash)
	if err != nil {
		return denial{}
	}
	// The line's magus resolves its store's actor as jobs.RunLease does. That is the
	// checkout's record, else its starting BAGGAGE: the line's own, else the session's.
	claim := cmp.Or(lineBaggageLease(f), recorder.LeaseFromEnv())
	h := holder{
		id:       actingLease,
		standing: sync.OnceValue(func() leaseStanding { return actingLeaseStanding(ctx, deps, actingLease) }),
		storeLease: func() string {
			lease, _ := jobs.ActingLease(hookLocation(ctx, deps).jobs(), claim)
			return lease
		},
	}
	var what rebind
	syntax.Walk(f, func(n syntax.Node) bool {
		st, ok := n.(*syntax.Stmt)
		if !ok || what.refuses() {
			return !what.refuses()
		}
		for _, c := range stmtCommands(st, DialectBash) {
			if what = leaseRebind(c, stdinRecord(st), h); what.refuses() {
				return false
			}
		}
		return true
	})
	if !what.refuses() {
		return denial{}
	}
	fix := what.fix
	if fix == "" {
		fix = leaseActorClause(what.ask)
	}
	why := fmt.Sprintf("This call acts under lease %s. An agent that can move the rows it is graded against is graded against a boundary nobody handed it from the next call on, which is the one thing the ledger exists to make visible.", actingLease)
	if what.why != "" {
		why = fmt.Sprintf("%s\n%s", what.why, why)
	}
	if what.fix == "" {
		why += fmt.Sprintf("\n%s", leaseActorWhy)
	}
	return denial{Say: fmt.Sprintf("magus workspace: `%s` %s; %s", elideCommand(command), what.problem, fix), Why: why}
}

// lineBaggageLease is the lease the last BAGGAGE assignment in f names, exported,
// assigned or prefixed to a command, "" when f sets none. A prefix counts for the whole
// line, not only the command it precedes: it can only make the line's store write as a
// lease, which the store then grades.
func lineBaggageLease(f *syntax.File) string {
	lease := ""
	take := func(a *syntax.Assign) {
		if a == nil || a.Name == nil || a.Name.Value != recorder.EnvBaggage || a.Value == nil {
			return
		}
		if l := recorder.LeaseFromBaggage(literalWord(a.Value.Parts)); l != "" {
			lease = l
		}
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.DeclClause:
			for _, a := range x.Args {
				take(a)
			}
		case *syntax.CallExpr:
			for _, a := range x.Assigns {
				take(a)
			}
		}
		return true
	})
	return lease
}

// rebind is what the rebind rule refuses a bound caller's command, worded as the verdict
// it ends in: "`<command>` <problem>; <fix>".
type rebind struct {
	// problem names what the command would do to the ledger.
	problem string
	// ask is what the orchestrator would do instead, for leaseActorClause.
	ask string
	// fix is the caller's own correction, when there is one; it replaces the ask.
	fix string
	// why is the detail behind this case.
	why string
}

func (r rebind) refuses() bool { return r.problem != "" }

// denyLeaseScopedHarness refuses a typed harness install from any leased caller but
// the checkout's integrator. A worker that could rewrite the skills could rewrite its
// own instructions. Under a lease the install only verifies, so the guard refuses the
// typed command.
func denyLeaseScopedHarness(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if actingLease == "" {
		return denial{}
	}
	cmds, ok := ParseCommands(command)
	if !ok {
		return denial{}
	}
	for _, c := range cmds {
		if path.Base(c.Name) != "magus" || magusFlag(c.Args, "h") || magusFlag(c.Args, "help") {
			continue
		}
		words := magusSubcommandWords(c.Args)
		if hint.AgentHarnessInstall.MatchedBy(words) {
			if me, ok := actingLiveLease(ctx, deps, actingLease); ok && actingIntegrator(ctx, deps, me, command) {
				continue
			}
			return denial{
				Say: fmt.Sprintf("magus workspace: `%s` would rewrite the skills that steer lease %s's calls; %s",
					elideCommand(command), actingLease, leaseActorClause("rewrite a harness's skills")),
				Why: leaseActorWhy,
			}
		}
	}
	return denial{}
}

// holder is what the rebind rule reads about the bound caller, each part fetched only on
// the paths that need it.
type holder struct {
	id       string
	standing func() leaseStanding
	// storeLease is the lease the job store writes as from this checkout, "" for none.
	storeLease func() string
}

// leaseRebind names what a parsed command would do to the ledger when it is one a bound
// caller may not do, or nothing for everything else. stdin is the record the command's
// statement feeds it, "" when the line carries none the guard can read.
//
// A client script's magus\job write is graded here alongside the CLI ones because it is
// the SAME write through a different transport, and a rule that held on one channel would
// move the traffic rather than stop it.
func leaseRebind(c hint.Invocation, stdin string, h holder) rebind {
	if c.Name == hint.ToolClient.String() {
		return jobToolRebind(mcpParams(c.Args), h)
	}
	if path.Base(c.Name) != "magus" {
		return rebind{}
	}
	// A usage line and a schema are reads. So `job reap --schema` stays open to the
	// caller who needs the result's shape.
	if slices.ContainsFunc(c.Args, func(a string) bool { return a == "--schema" || a == "--help" || a == "-h" }) {
		return rebind{}
	}
	words := magusSubcommandWords(c.Args)
	if len(words) < 2 {
		return rebind{}
	}
	// A holder must always be able to READ the rubric it is graded against. These print the
	// contract and touch no row, and the schema is the same for every row, so refusing them
	// protects nothing and guarantees results written from memory of another vocabulary by
	// the people most expected to file good ones.
	if words := magusSubcommandWords(c.Args); len(words) >= 2 && words[0] == "job" && (words[1] == "fork" || words[1] == "apply") && magusFlag(c.Args, "dry-run") {
		return rebind{}
	}
	if hasFlag(c.Args, 0, "schema") || hasFlag(c.Args, 0, "help") {
		return rebind{}
	}
	switch {
	// Taking the job the caller already holds is the bootstrap run twice, and records the
	// base it landed on. Taking another is the escape this rule closes, but only while the
	// held job is in flight: once it has exited or ended, or names no row at all, the next
	// exec is how the caller moves on (see bindOnExec).
	case hint.JobExec.MatchedBy(words) && len(words) > 2:
		held := h.standing()
		operand := execOperand(c.Args)
		if !held.inFlight() || operand == held.row.ID {
			return rebind{}
		}
		if operand == "" {
			return boundedExecRebind(h)
		}
		// A resumed worker moves on by ending its own row, which it may do.
		return rebind{
			problem: fmt.Sprintf("would take the lease on another job while lease %s is in flight", h.id),
			fix:     fmt.Sprintf("end it first with `%s`, then take %s", hint.JobExit.With(h.id, "--stdin"), operand),
		}
	case words[0] == hint.JobReap.Head() && words[1] == hint.JobReap.Leaf():
		if len(words) > 2 && isDescendant(h.standing(), words[2]) {
			return rebind{}
		}
		return rebind{problem: fmt.Sprintf("would verify a job outside lease %s's tree", h.id), ask: "verify it"}
	case words[0] == hint.JobFork.Head() && words[1] == hint.JobFork.Leaf():
		return childForkRebind(cliFork(c.Args, stdin), h, "declare a job", "fork it")
	}
	return rebind{}
}

// boundedExecRebind judges `job exec --timeout <d> -- <cmd>`, which takes no job: the
// command runs owned by the lease the store writes as. Under the holder's own lease it is
// the bounded run other rules send a holder to, so only another lease's is refused.
func boundedExecRebind(h holder) rebind {
	owner := h.storeLease()
	if owner == "" || owner == h.id {
		return rebind{}
	}
	return rebind{
		problem: fmt.Sprintf("would run a command owned by lease %s while lease %s is in flight", owner, h.id),
		fix:     fmt.Sprintf("set BAGGAGE=%s=%s on the line so it runs under your own lease", recorder.BaggageLease, h.id),
	}
}

// isDescendant reports whether id sits below the held row in the parent chain.
func isDescendant(held leaseStanding, id string) bool {
	return held.declared && held.state.Live() &&
		slices.ContainsFunc(jobtypes.Descendants(held.rows, held.row.ID), func(r jobtypes.Job) bool { return r.ID == id })
}

// rootHeld reports an integrate row with no parent lease: the root took it with
// `job exec` because no one else may merge for it. It still forks sibling rows.
func rootHeld(s leaseStanding) bool {
	return s.row.Parent == "" && s.row.Integrating()
}

// childFork is the row a fork declares, as far as childForkRebind reads it.
type childFork struct {
	id, parent string
	readOnly   bool
	writePaths bool
	// bounded is any declaration beyond lineage, prose and read_only: paths, a target
	// check, gates, a state, each graded against the parent. A script-only check grants
	// nothing, yet would let a scout pass `job reap`.
	bounded bool
}

// childForkRebind names what a bound caller's fork would do when the guard refuses it, or
// nothing for a new child of its own lease that is left to the store. verb names the
// write in the refusal, and ask is what the orchestrator would do instead.
//
// The store grades the child's boundary against the parent's (internal/job/authorize.go
// authorizeChild), but only when it writes AS that lease, which it learns from this
// checkout's record. A worker the hook identified in a checkout bound to nobody writes to
// an unbound store that grades nothing, so there only a read-only child declaring no
// boundary, at most a script check, passes: it can widen nothing.
//
// A child that is neither read-only nor handed write paths is refused on both paths: an
// empty write set scopes nothing (gradeAgainstOwnLease), and the store's subset test
// passes it.
func childForkRebind(f childFork, h holder, verb, ask string) rebind {
	held := h.standing()
	switch {
	case !held.declared || !held.state.Live():
		return rebind{problem: fmt.Sprintf("would %s, and lease %s is not live to hand one out", verb, h.id), ask: ask}
	case f.id == "":
		return rebind{problem: fmt.Sprintf("would %s the guard cannot read", verb), fix: fmt.Sprintf("give the child an id and --parent %s, or its record in a quoted heredoc.", h.id)}
	case f.id == h.id:
		return rebind{problem: "would rewrite the job it holds", ask: "change it"}
	case f.parent == "" && rootHeld(held) && !slices.ContainsFunc(held.rows, func(r jobtypes.Job) bool { return r.ID == f.id }):
		return rebind{}
	case f.parent != h.id:
		return rebind{problem: fmt.Sprintf("is outside lease %s's tree", h.id), ask: ask,
			why: fmt.Sprintf("It would %s outside its own tree: a row a worker creates must name %s as its parent, and this one names %q.", verb, h.id, f.parent)}
	case slices.ContainsFunc(held.rows, func(r jobtypes.Job) bool { return r.ID == f.id }):
		return rebind{problem: fmt.Sprintf("would %s over %s, which already exists", verb, f.id), ask: "change it",
			why: "A worker writes no row but its own and the children it hands out."}
	case !f.readOnly && !f.writePaths && (held.row.ReadOnly || len(held.row.Paths.Write) > 0):
		return rebind{problem: fmt.Sprintf("would %s that can write anywhere", verb), fix: "fork it --read-only or with --write-paths inside your own.",
			why: "A child that is not read-only and names no write paths is scoped by nothing."}
	case (!f.readOnly || f.bounded) && h.storeLease() != h.id:
		return rebind{problem: fmt.Sprintf("would %s nothing would grade", verb), fix: "fork it --read-only, declaring no paths or gates, and at most a script check.",
			why: fmt.Sprintf("This checkout's job store writes as %q, not as %s, so it checks no child against your row.", h.storeLease(), h.id)}
	}
	return rebind{}
}

// forkFlagsUnbounded are the `job fork` flags, and the magus\job.put opts, that declare no
// boundary: the lineage, the prose, the timing, read_only and the checkout the child works in.
var forkFlagsUnbounded = map[string]bool{
	"parent": true, "instructions": true, "new-worker": true, "agent": true, "model": true, "timeout": true, "checkpoint": true, "checkout": true,
	"read-only": true, "read_only": true, "depends-on": true, "depends_on": true,
	"stdin": true, "op": true, "id": true,
}

// cliFork reads the child a `magus job fork` argv declares. Under --stdin the flags are
// ignored and the row is the record, which the guard reads only from a heredoc or a
// here-string on the same statement; a record it cannot read declares no id.
func cliFork(args []string, stdin string) childFork {
	operands, flags := verbArgv(args, hint.JobFork)
	if flags["stdin"] != "" && flags["stdin"] != "false" {
		row, _, err := jobs.DecodeStdinDeclaration(strings.NewReader(stdin))
		if err != nil {
			return childFork{}
		}
		hasCheck := !row.Check.IsZero()
		// A check that cannot be read is not script-only, so the child counts as bounded.
		declared, err := readCheck(row.Check)
		scriptOnly := hasCheck && err == nil && declared.Target == "" && declared.Script != ""
		return childFork{
			id: row.ID, parent: row.Parent, readOnly: row.ReadOnly, writePaths: len(row.Paths.Write) > 0,
			bounded: len(row.Paths.Write)+len(row.Paths.Read)+len(row.Paths.Deny)+len(row.Postconditions) > 0 ||
				(hasCheck && !scriptOnly) || (row.State != "" && row.State != jobtypes.StateDeclared),
		}
	}
	f := childFork{parent: flags["parent"], writePaths: flags["write-paths"] != ""}
	if len(operands) == 1 {
		f.id = operands[0]
	}
	if v, ok := flags["read-only"]; ok {
		f.readOnly = v != "false"
	}
	for name := range flags {
		if _, own := verbFlag(hint.JobFork, name); own && !forkFlagsUnbounded[name] {
			f.bounded = true
		}
	}
	return f
}

// verbArgv splits a magus argv into the operands after its two-word verb and the flags it
// carries, a bool flag reading "true". Arity comes from the registry the CLI parses with;
// a flag it does not know takes no value, and the CLI refuses that argv anyway.
func verbArgv(args []string, verb hint.Command) (operands []string, flags map[string]string) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			operands = append(operands, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			operands = append(operands, a)
			continue
		}
		name, value, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
		takes, _ := MagusFlagTakesValue(name)
		if own, ok := verbFlag(verb, name); ok {
			takes = own.Kind != command.Bool
		}
		switch {
		case joined:
		case takes && i+1 < len(args):
			i++
			value = args[i]
		default:
			value = "true"
		}
		flags[name] = value
	}
	return operands[min(2, len(operands)):], flags
}

// verbFlag looks name up among verb's own flags in the registry the CLI parses with.
func verbFlag(verb hint.Command, name string) (command.Flag, bool) {
	for _, group := range commands.Root.Spec.Children {
		if group.Name != verb.Head() {
			continue
		}
		for _, sub := range group.Children {
			if sub.Name != verb.Leaf() {
				continue
			}
			if i := slices.IndexFunc(sub.Flags, func(f command.Flag) bool { return f.Name == name }); i >= 0 {
				return sub.Flags[i], true
			}
		}
	}
	return command.Flag{}, false
}

// stdinRecord is the text a statement feeds its command from a heredoc or a here-string,
// or "" when it feeds none or the text holds an expansion only the shell can resolve.
func stdinRecord(st *syntax.Stmt) string {
	for _, r := range st.Redirs {
		w := r.Hdoc
		if r.Op == syntax.WordHdoc {
			w = r.Word
		}
		if w == nil {
			continue
		}
		if !literalParts(w.Parts) {
			return ""
		}
		return literalWord(w.Parts)
	}
	return ""
}

// literalParts reports whether a word holds only text the shell passes through unchanged.
func literalParts(parts []syntax.WordPart) bool {
	for _, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit, *syntax.SglQuoted:
		case *syntax.DblQuoted:
			if !literalParts(p.Parts) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// jobToolRebind judges one magus\job write from a client script against the job the
// caller holds, naming what the call would do when it is something a holder may not.
//
// Four carve-outs, and each is somebody else's job rather than a hole:
//
//   - `register` on the caller's OWN job records the base it landed on. That is the
//     holder's own procedure, demanded by the checkpoint denial in gradeAgainstOwnLease,
//     and denying it here would leave a holder unable to write anywhere at all. On
//     another job it is refused only while the held one is in flight, as the CLI form is.
//   - `put` on the caller's own job that only SHRINKS its write paths gives ground
//     back. It passes to the store, which owns whether a given shrink is legitimate; the
//     guard's job is the direction, and giving up a path cannot widen a role.
//   - `put` of a new row naming the caller's job as `parent` is a child, graded by
//     the store against its parent (childForkRebind).
//   - a read (list, and every member that writes nothing) is not a write.
//
// Shrinking is verbatim membership, not glob containment: every declaration in the call
// must already be one the job carries, and there must be fewer of them. A cleverer pattern
// that happens to cover less is not something this rule will try to prove.
func jobToolRebind(params map[string]string, h holder) rebind {
	op, id := params["op"], params["id"]
	if op == jobOpClear {
		return rebind{problem: "would drop every job", ask: "clear the plan"}
	}
	if op != jobOpPut && op != jobOpRegister && op != jobOpUnread {
		return rebind{}
	}
	standing := h.standing()
	if !standing.readable || standing.terminal() {
		// The store could not answer, or the job has already finished and every rule
		// keyed on it is inert. Naming somebody else's job here would be a reason the
		// caller can check and find false, in the same verdict that tells them these
		// rules are not running.
		return rebind{}
	}
	if op == jobOpUnread {
		return rebind{problem: "would run a client script the guard cannot read, which may write any job", ask: "run it"}
	}
	if op == jobOpRegister && (id == standing.row.ID || !standing.inFlight()) {
		return rebind{}
	}
	if _, entering := params["enter"]; entering && op == jobOpPut {
		// The store refuses anything but an entry beside `enter`, and grades the rest.
		if id != standing.row.ID && mayHandOut(standing.rows, standing.row.ID, id) {
			return rebind{}
		}
		return rebind{problem: "would enter a job not forked beneath the one it holds", ask: "enter it"}
	}
	if op == jobOpPut && id != standing.row.ID {
		return childForkRebind(mcpFork(params), h, "write another job", "write it")
	}
	if id == "" || id != standing.row.ID {
		return rebind{problem: "would write another job", ask: "write it"}
	}
	row := standing.row
	if shrinksWritePaths(params, row) {
		return rebind{}
	}
	return rebind{problem: "would rewrite the job it holds", ask: "change it"}
}

// mcpFork reads the child a magus\job.put declares.
func mcpFork(params map[string]string) childFork {
	f := childFork{
		id: strings.TrimSpace(params["id"]), parent: strings.TrimSpace(params["parent"]),
		readOnly:   params["read_only"] == "true",
		writePaths: params[writePathsParam] != "",
	}
	for key := range params {
		f.bounded = f.bounded || !forkFlagsUnbounded[key]
	}
	return f
}

// shrinksWritePaths reports whether a put changes nothing but the row's write paths, and
// only by removing entries it already carries.
//
// An ALLOWLIST over what the call carried, not a scan of the keys the guard happens to
// know: a key outside the three below is a rewrite of something else on the row whatever
// it holds. Reading a list of known keys instead would clear every key added to the
// ledger's merge until somebody remembered to add it in two places.
func shrinksWritePaths(params map[string]string, row jobtypes.Job) bool {
	declared, present := "", false
	for key, value := range params {
		switch key {
		case "op", "id":
		case writePathsParam:
			declared, present = value, true
		default:
			return false
		}
	}
	proposed := strings.Split(declared, ",")
	if !present || len(proposed) >= len(row.Paths.Write) {
		return false
	}
	for _, decl := range proposed {
		if !slices.Contains(row.Paths.Write, strings.TrimSpace(decl)) {
			return false
		}
	}
	return true
}

// integrateRole is the spawn-title role of the worker that integrates its checkout.
const integrateRole = "integrate"

// integratorIs names the checkout's integrator in a verdict.
const integratorIs = "the subagent spawned `<parent>/" + integrateRole + " <job>` for a row taken in that checkout"

// integrates reports whether a caller spawned as spawned, acting under row, integrates the
// checkout at workspace: the title is `<parent>/integrate <job>` naming row, row is live,
// and row was taken in that checkout. The integrator builds, regenerates and gates there;
// the root has no spawn title and a worker spawned under a change role in its own worktree
// has another role, so neither does.
//
// The role, not the row's check: a job's check is never the gate, so the check cannot say
// who integrates. One build at a time per checkout is the project lock's, which refuses a
// second run of a project the checkout is already running and names its holder.
//
// An integration row needs no such title: a continue never rewrites one.
// A resumed integrator still carries its first job's title.
func integrates(row jobtypes.Job, spawned, workspace string) bool {
	if spawned == "" || !row.State.Live() || row.CheckoutRoot == "" || workspace == "" || !samePath(row.CheckoutRoot, workspace) {
		return false
	}
	if row.Integrating() {
		return true
	}
	head, _, ok := strings.Cut(spawned, " ")
	if !ok || path.Base(head) != integrateRole {
		return false
	}
	titled, ok := spawnTitleRow([]jobtypes.Job{row}, spawned)
	return ok && titled.ID == row.ID
}

// holdsCheckout reports whether row is a live row taken with `magus job fork --checkout` in
// the checkout at workspace. Its holder gates there under any title. It is not integrates:
// that role also lets the integrator build and bootstrap, which a holder of a change role
// may not.
func holdsCheckout(row jobtypes.Job, workspace string) bool {
	return row.State.Live() && row.Worktree != nil && row.CheckoutRoot != "" && workspace != "" && samePath(row.CheckoutRoot, workspace)
}

// gatesInHeldCheckout reports whether every gate call on command runs in the checkout row
// holds, judged where the call runs (a leading cd, then its -C or --root) rather than where
// the envelope started. False when a call's directory cannot be read without running it.
func gatesInHeldCheckout(ctx context.Context, deps Dependencies, row jobtypes.Job, command string) bool {
	calls, ok := placeMagusCalls(ctx, deps, command, isGateInvocation)
	if !ok || len(calls) == 0 {
		return false
	}
	return !slices.ContainsFunc(calls, func(c placedCall) bool { return !holdsCheckout(row, c.root) })
}

func isGateInvocation(c hint.Invocation) bool {
	return c.Name == "magus" && isGateCommand(c.Args)
}

// placedCall is a magus call on a line and the workspace root it runs in, "" when that
// cannot be read without running the line.
type placedCall struct {
	inv  hint.Invocation
	root string
}

// placeMagusCalls places every call on command that match accepts, in line order. False
// when the line does not parse. It is not magusCdTargets: a call it cannot follow stays
// unplaced, since a guessed checkout would judge the wrong tree.
func placeMagusCalls(ctx context.Context, deps Dependencies, command string, match func(hint.Invocation) bool) ([]placedCall, bool) {
	at := hookLocation(ctx, deps)
	cwd := cmp.Or(deps.callDir, at.dir, at.workspace)
	calls, ok := locateCalls(command, effectiveDialect(deps.ShellDialect), cwd, match, false)
	if !ok {
		return nil, false
	}
	placed := make([]placedCall, len(calls))
	for i, c := range calls {
		placed[i] = placedCall{inv: c.inv}
		if dir, ok := magusCallDir(c); ok {
			placed[i].root = workspaceHolding(at, dir)
		}
	}
	return placed, true
}

// placedLocation is the hook's location moved to the workspace the line's magus calls run
// in, or the hook's own when the calls disagree or one cannot be placed.
func placedLocation(ctx context.Context, deps Dependencies, command string) location {
	at := hookLocation(ctx, deps)
	calls, ok := placeMagusCalls(ctx, deps, command, isMagusInvocation)
	if !ok || len(calls) == 0 {
		return at
	}
	root := calls[0].root
	if slices.ContainsFunc(calls, func(c placedCall) bool { return c.root == "" || !samePath(c.root, root) }) || samePath(root, at.workspace) {
		return at
	}
	if there := hookLocationAt(deps, root); there.cacheDir != "" {
		return there
	}
	at.workspace, at.dir = root, root
	return at
}

// workspaceHolding takes the hook's own workspace for a dir inside it, so a pinned location
// needs no marker on disk, and the nearest root above dir otherwise.
func workspaceHolding(at location, dir string) string {
	if at.workspace != "" && (dir == at.workspace || strings.HasPrefix(dir, at.workspace+string(filepath.Separator))) {
		return at.workspace
	}
	root, err := workspace.FindRoot(dir)
	if err != nil {
		return ""
	}
	return root
}

// magusCallDir is where a located magus call runs: the line's directory moved by the
// call's -C and --root in order.
func magusCallDir(c locatedCall) (string, bool) {
	if c.unfollowed || !c.at.known || !filepath.IsAbs(c.at.dir) {
		return "", false
	}
	dir := c.at.dir
	args := c.inv.Args
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		var to string
		switch {
		case (args[i] == "-C" || args[i] == "--root") && i+1 < len(args):
			i++
			to = args[i]
		case strings.HasPrefix(args[i], "--root="):
			to = strings.TrimPrefix(args[i], "--root=")
		default:
			continue
		}
		if to == "" || strings.HasPrefix(to, "~") || strings.ContainsAny(to, "$`*?[{") {
			return "", false
		}
		if !filepath.IsAbs(to) {
			to = filepath.Join(dir, to)
		}
		dir = filepath.Clean(to)
	}
	return dir, true
}

// actingIntegrator reports whether the caller of this judgment, acting under me, integrates
// the checkout command's magus calls run in, or the host's when the line places none.
func actingIntegrator(ctx context.Context, deps Dependencies, me jobtypes.Job, command string) bool {
	return integrates(me, spawnedAs(deps.facts, deps.caller.Agent), placedLocation(ctx, deps, command).workspace)
}

const denyRuleLeaseCheckout denyRuleName = "lease-checkout"

// reportsOnly reports magus args that run nothing, such as a describe or help.
func reportsOnly(args []string) bool {
	if kept := withoutRelocation(args); len(kept) > 0 && kept[0] == "describe" {
		return true
	}
	return magusHelpRequest(args) || slices.ContainsFunc(args, func(a string) bool {
		return slices.Contains([]string{"--plan", "--dry-run", "--graph", "--help", "-h"}, a)
	})
}

// withoutRelocation is args with each -C and --root left out, for a call re-aimed at a
// checkout by the caller's own -C.
func withoutRelocation(args []string) []string {
	var kept []string
	for i := 0; i < len(args); i++ {
		switch {
		case (args[i] == "-C" || args[i] == "--root") && i+1 < len(args):
			i++
		case strings.HasPrefix(args[i], "--root="):
		default:
			kept = append(kept, args[i])
		}
	}
	return kept
}

// LeaseGateSource reports which of a row's declarations names the gate, so a refusal can
// quote the offending one, and false for a row naming none.
//
// It exists because the refusal quoted row.Validation whatever had actually matched, and a
// row can now name the gate from any of several places: told that its check `go-test api`
// names `ci`, a reader goes looking for a bug in a line that is fine while the postcondition that
// really did it goes unmentioned.
func LeaseGateSource(row jobtypes.Job) (string, bool) {
	// EVERY postcondition is asked, and the primary check no longer answers for the row. Returning
	// on row.Check alone meant a job whose check was some narrow target stopped the walk
	// before its postconditions were read, so a narrow check beside a `ci` check postcondition took the gate
	// through the door the check rule holds shut.
	for _, gate := range row.EffectivePostconditions() {
		if gate.Kind != jobtypes.PostconditionKindCheck {
			continue
		}
		check, err := readCheck(gate.Check)
		if err != nil {
			continue
		}
		t, err := types.ParseTarget(check.Target)
		if err == nil && t.Name == types.TargetCI {
			if gate.ID == jobtypes.PrimaryPostconditionID {
				return jobs.CheckCommand(check), true
			}
			return fmt.Sprintf("postcondition %q (%s)", gate.ID, jobs.CheckCommand(check)), true
		}
	}
	if validationNamesGate(row.Validation) {
		return row.Validation, true
	}
	return "", false
}

// compat(until: no ledger row is written without a check record): rows predating
// types.LeaseCheck carry only the rendered validation line, so it is read as words. `ci`,
// `magus run ci` and `affected ci` are all things a person writes there, and a stray `ci`
// elsewhere in the field reads as ownership and clears the deny, which is the direction
// this rule fails in on purpose. Observe it is safe to drop when every row
// `magus ledger list -o json` prints carries a `check` object.
func validationNamesGate(validation string) bool {
	for _, word := range strings.Fields(validation) {
		if t, err := types.ParseTarget(word); err == nil && t.Name == types.TargetCI {
			return true
		}
	}
	return false
}

// denyLeaseScopedVCS refuses a worker lease the version-control operations the
// orchestrator owns. The orchestrator lands every unit from the worker's tree, so a
// worker that pushes, stashes, reverts or rewrites history edits the state it is being
// integrated from, and a whole-tree revert destroys a sibling's uncommitted work. A commit,
// a cherry-pick or an applied patch is the exception (see workerLands): one on the worker's
// own branch, in the checkout its lease was taken in, adds to that tree without moving
// anything the orchestrator reads. So is an init that creates a repository outside the
// checkout, and the verbs after it on the same line inside that repository.
func denyLeaseScopedVCS(ctx context.Context, deps Dependencies, actingLease, command string) string {
	return leaseVCSDenial(ctx, deps, actingLease, command).full()
}

func leaseVCSDenial(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	if actingLease == "" || helpOnlyLine(command, DialectBash) {
		return denial{}
	}
	if reason := denyLeaseScriptVCS(ctx, deps, actingLease, command, 0); reason.Say != "" {
		return reason
	}
	return denyLeaseLineVCS(ctx, deps, actingLease, command)
}

// denyLeaseLineVCS judges the verbs typed on the line, a script's body being
// one such line. It parses before reading the ledger: every call under a bound
// lease reaches this rule, and most are not version control.
func denyLeaseLineVCS(ctx context.Context, deps Dependencies, actingLease, command string) denial {
	cmds, ok := ParseCommands(command)
	if !ok || !slices.ContainsFunc(cmds, func(c hint.Invocation) bool { return workerVCSOp(c) != "" || workerVCSMovesRefs(c) }) {
		return denial{}
	}
	me, ok := actingLiveLease(ctx, deps, actingLease)
	if !ok {
		return denial{}
	}
	role := workerRole(me, deps.caller)
	if role == "" {
		return denial{}
	}
	integrator := integrates(me, spawnedAs(deps.facts, deps.caller.Agent), me.CheckoutRoot)
	lands := func(c hint.Invocation) bool { return workerLands(c) || isRebase(c) || integrator && integratorLands(c) }
	placed := lands
	if refMoveRoot(me) != "" {
		placed = func(c hint.Invocation) bool { return lands(c) || workerVCSMovesRefs(c) && workerVCSOp(c) == "" }
	}
	// Rendered words drop a loop's variable; the located call has it bound.
	placedByWords := movesNamedPaths
	// A line that creates a repository is located call by call, whatever else it runs:
	// the verbs after the init may belong to the repository it made.
	creates := slices.ContainsFunc(cmds, isInit)
	if !creates {
		for _, c := range cmds {
			if op := workerVCSOp(c); op != "" && !lands(c) && !integrationMerge(c, me) && !placedByWords(c) {
				cwd, _ := deps.workingDir()
				if isWorktreeRemove(c) && removesOwnCheckout(command, cwd, me) {
					continue
				}
				if addsCheckout(c) {
					if addsScratchCheckout(command, cwd) {
						continue
					}
					return denial{Say: fmt.Sprintf("magus workspace: %s makes a checkout by hand, and lease %s is %s: `%s` makes a job's checkout, and removes it once the job ends",
						fmt.Sprintf("`%s`", command), me.ID, role, hint.JobFork.With("<job>", "--checkout", "<dir>"))}
				}
				return workerVCSDecision(fmt.Sprintf("`%s`", command), vcsRefusal{op: op, kind: vcsOpOrchestrated}, me, role)
			}
		}
	}
	matches := func(c hint.Invocation) bool { return placed(c) || placedByWords(c) }
	if creates {
		matches = func(c hint.Invocation) bool { return workerVCSOp(c) != "" || placed(c) || placedByWords(c) }
	}
	d := effectiveDialect(deps.ShellDialect)
	calls, ok := locateCallsAt(command, d, deps.callShellDir(), matches, false)
	if !ok {
		unparsed := vcsRefusal{op: "commit", kind: vcsOpLands, why: "The line does not parse, so where it commits cannot be read."}
		return workerVCSDecision(fmt.Sprintf("`%s`", command), unparsed, me, role)
	}
	envDir, envWhy := gitDirAssigned(command, d)
	var fresh []string
	for _, c := range calls {
		site, unlocated := shellCommitSite(c)
		if isInit(c.inv) && unlocated == "" {
			unlocated = nonLiteralInit(c)
		}
		if placedByWords(c.inv) && unlocated == "" {
			unlocated = nonLiteralWords(c)
		}
		if c.inv.Name == "git" && unlocated == "" {
			switch {
			case envWhy != "":
				unlocated = envWhy
			case envDir != "" && filepath.IsAbs(envDir):
				site.gitDir = envDir
			case envDir != "":
				site.gitDir = filepath.Join(site.dir, envDir)
			}
		}
		if inFreshRepository(c.inv, site, unlocated, fresh) {
			continue
		}
		if c.inv.Name == "git" && recordsCommit(c.inv) && unlocated == "" {
			site.stagedOnLine, site.stagedUnread = lineStagedPaths(ctx, cmds, cmp.Or(site.dir, me.CheckoutRoot))
		}
		if _, picks := pickOperands(c.inv); picks || recordsCommit(c.inv) {
			site.regenerated = rowRegenerates(ctx, deps, me)
		}
		r := workerVCSRefusal(ctx, deps.VCS, me, c.inv, site, unlocated, integrator)
		if r.refused() {
			return workerVCSDecision(fmt.Sprintf("`%s`", command), r, me, role)
		}
		if r.kind == vcsOpInit {
			fresh = append(fresh, r.dest)
		}
	}
	return denial{}
}

// nonLiteralInit says why a shell line's init cannot be placed, "" when every word of it is
// literal. The directory operand and the options that move the repository are read off
// those words, so one the shell expands, or an init reached through a wrapper whose
// arguments arrive as rendered text, could create the repository anywhere.
func nonLiteralInit(c locatedCall) string {
	if c.args == nil {
		return "It runs through a wrapper, so where it commits cannot be read."
	}
	for _, w := range c.args {
		lit, ok := literalArg(w.Parts)
		if !ok || strings.ContainsAny(lit, "*?[{") {
			return "A word of it is not one literal string, so where it commits cannot be read."
		}
	}
	return ""
}

func init() { std.RegisterVCSLeaseGate(vcsCommandRefusal) } //nolint:gochecknoinits // std cannot import guard; every binary that links the guard registers the vcs lease gate

// vcsCommandRefusal is lease-vcs for vcs\cmd, which a Buzz process runs under row in dir with
// env, the environment the child starts with. The process knows no session or subagent, so
// row is graded as a worker: the answer the shell rule gives a caller that names neither.
func vcsCommandRefusal(ctx context.Context, row jobtypes.Job, backend string, args []string, dir string, env []string) error {
	inv := hint.Invocation{Name: backend, Args: args}
	site, unlocated := argvSite(inv, dir)
	relocated := false
	if backend == "git" && unlocated == "" {
		site, unlocated, relocated = gitEnvSite(site, env, row.CheckoutRoot)
	}
	if unlocated == "" && !relocated && backend == "git" && !isInit(inv) &&
		(repositoryLocal(inv) || otherRepositoryWorktreeAdd(ctx, row, inv, site)) &&
		inOtherRepository(site, row.CheckoutRoot) && workTreeAt(ctx, site.dir, row.CheckoutRoot) {
		return nil
	}
	if unlocated == "" && !relocated && integrationScratchCall(ctx, row, inv, site) {
		return nil
	}
	r := workerVCSRefusal(ctx, types.VCSOptions{}, row, inv, site, unlocated, false)
	if !r.refused() {
		return nil
	}
	return errors.New(workerVCSDecision(fmt.Sprintf("`vcs\\cmd(%q)`", args), r, row, workerRole(row, jobs.Caller{})).full())
}

// gitLocationVars are the environment variables that move git's repository, work tree or
// index off the directory it runs in.
var gitLocationVars = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE"}

// gitEnvSite applies env, the environment git starts with, to site. GIT_DIR names the git
// directory as --git-dir does, unless the arguments already named one; any other of
// gitLocationVars leaves the commit unplaced. relocated reports that env set any of them,
// which rules out the scratch-repository exemption: that exemption reads the repository
// off the directory alone. A GIT_INDEX_FILE is the exception when both it and site lie
// outside checkout and its git directory: a scratch index there moves no file of the job's.
func gitEnvSite(site vcsSite, env []string, checkout string) (_ vcsSite, unlocated string, relocated bool) {
	for _, name := range gitLocationVars {
		value, ok := envValue(env, name)
		if !ok {
			continue
		}
		if name == "GIT_INDEX_FILE" && scratchIndex(site.dir, value, checkout) {
			continue
		}
		relocated = true
		switch {
		case name != "GIT_DIR":
			return vcsSite{}, fmt.Sprintf("Its environment sets %s, so where it commits cannot be read.", name), true
		case site.gitDir != "":
		case value == "" || strings.HasPrefix(value, "~"):
			return vcsSite{}, "The GIT_DIR its environment sets is not one literal path, so where it commits cannot be read.", true
		case filepath.IsAbs(value):
			site.gitDir = value
		default:
			site.gitDir = filepath.Join(site.dir, value)
		}
	}
	return site, "", relocated
}

// scratchIndex reports whether index, a GIT_INDEX_FILE value, names a literal path that,
// like dir, lies outside checkout and outside the git directory its checkouts share.
// False when checkout is unset or its git directory cannot be read.
func scratchIndex(dir, index, checkout string) bool {
	if checkout == "" || index == "" || strings.HasPrefix(index, "~") {
		return false
	}
	if !filepath.IsAbs(index) {
		index = filepath.Join(dir, index)
	}
	if within(dir, checkout) || within(index, checkout) {
		return false
	}
	_, common, ok := gitCheckout(checkout)
	return ok && !within(index, common)
}

// envValue is name's value in env as exec hands it to a child: the last entry wins, and
// Windows matches names without regard to case.
func envValue(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		k, v, ok := strings.Cut(env[i], "=")
		if ok && (k == name || runtime.GOOS == "windows" && strings.EqualFold(k, name)) {
			return v, true
		}
	}
	return "", false
}

// inOtherRepository reports whether a git call at site stands wholly outside checkout, in a
// repository of its own, such as a script's scratch repository. A site inside checkout
// never does, whatever repository it names: a submodule or nested repository there holds
// the job's files. With a git directory named, git takes the current directory as the
// work tree, so that directory must be the git directory's own checkout. False when either
// side cannot be read, so the refusal decides.
func inOtherRepository(site vcsSite, checkout string) bool {
	if checkout == "" || within(site.dir, checkout) {
		return false
	}
	if site.gitDir != "" {
		root, ok := gitDirCheckout(site.gitDir)
		if !ok || !samePath(site.dir, root) {
			return false
		}
	}
	_, common, ok := gitCheckout(site.dir)
	if !ok {
		return false
	}
	_, own, ok := gitCheckout(checkout)
	return ok && !samePath(common, own)
}

// repositoryLocal reports whether a git argv touches only its own repository.
// A push writes to a remote, which may be the job's repository.
// Inline config can move the work tree, or alias anything.
// A worktree call names a path anywhere; see otherRepositoryWorktreeAdd.
func repositoryLocal(inv hint.Invocation) bool {
	g := parseGit(inv.Args)
	return g.at >= 0 && g.sub != "push" && g.sub != "worktree" && !g.configured
}

// workTreeAt reports whether git, run in dir, takes dir's own checkout as its work tree
// and that work tree lies outside checkout. git is asked rather than the directory read:
// the repository's config, or one it includes, can set core.worktree to the job's checkout.
func workTreeAt(ctx context.Context, dir, checkout string) bool {
	root, _, ok := gitCheckout(dir)
	if !ok {
		return false
	}
	res, err := vcs.Resolve(ctx, dir, "", types.VCSOptions{Name: "git"})
	if err != nil || res.VCS == nil {
		return false
	}
	top, err := res.VCS.Root(ctx, dir)
	return err == nil && samePath(top, root) && !within(top, checkout)
}

// workerRole says why row, acted under by caller, is a worker rather than the root, ""
// for the root. A row with a parent is some job's descendant; a subagent's session holds
// a worker's lease whatever its row says; and a caller that names no session cannot show
// it is the orchestrator, so it is graded as a worker. Only an identified root session
// holding a parentless row is the root.
func workerRole(row jobtypes.Job, caller jobs.Caller) string {
	switch {
	case row.Parent != "":
		return fmt.Sprintf("a worker under %s in this workspace's ledger", row.Parent)
	case caller.Agent != "":
		return "held by a subagent, which makes it a worker"
	case !caller.Identified():
		return "held by a caller that names no session, which is graded as a worker"
	}
	return ""
}

// workerVCSDenial words a lease-vcs refusal. what is the refused call as the reader typed
// it.
func workerVCSDenial(what string, r vcsRefusal, row jobtypes.Job, role string) string {
	checkout := cmp.Or(row.CheckoutRoot, "the checkout its lease was taken in")
	switch r.kind {
	case vcsOpInit:
		return fmt.Sprintf("magus workspace: a worker creates a repository only outside its checkout, %s.\n%s runs `%s`, and lease %s is %s. %s %s",
			checkout, what, r.op, row.ID, role, r.why, leaseActorClause("create it"))
	case vcsOpLands:
		return landDenial(what, r.op, row, role, fmt.Sprintf("magus workspace: a worker commits only on its own branch in its own checkout, %s.", checkout), r.why)
	case vcsOpOutside:
		return landDenial(what, r.op, row, role, fmt.Sprintf("magus workspace: this commit carries paths outside lease %s's write paths.", row.ID), r.why)
	case vcsOpMoves:
		return landDenial(what, r.op, row, role, fmt.Sprintf("magus workspace: a worker moves only paths its line spells out, in its own checkout, %s.", checkout), r.why)
	}
	return landDenial(what, r.op, row, role,
		fmt.Sprintf("magus workspace: `%s` stays with the orchestrator, not a worker; report your worktree path, branch and `git status --short`.", r.op),
		"The orchestrator lands the work from there. "+
			"A worker reads the repository, stages, switches or creates a branch, fetches, and merges its base into its own branch; every other version-control verb stays with the orchestrator.")
}

// landDenial is workerVCSDenial for every call but an init: lead, then why, then what a
// worker may land and where.
func landDenial(what, op string, row jobtypes.Job, role, lead, why string) string {
	checkout := cmp.Or(row.CheckoutRoot, "the checkout its lease was taken in")
	return fmt.Sprintf("%s\n%s runs `%s`, and lease %s is %s. %s A worker may commit, with any backend, cherry-pick, revert, apply a patch or merge its base, on its own branch in %s; every other version-control mutation changes the tree the orchestrator integrates from, and a whole-tree revert destroys a sibling's uncommitted work. %s",
		lead, what, op, row.ID, role, why, checkout, leaseActorClause("land it"))
}

// vcsOpKind is how lease-vcs grades and words a version-control mutation.
type vcsOpKind int

const (
	// vcsOpOrchestrated is a mutation that stays with the orchestrator, refused with no why.
	vcsOpOrchestrated vcsOpKind = iota
	// vcsOpLands is a commit, a git cherry-pick or a git apply (see workerLands), refused
	// with a why unless it lands on the worker's own branch in its own checkout.
	vcsOpLands
	// vcsOpOutside is a commit carrying a path its lease lacks.
	vcsOpOutside
	// vcsOpInit creates a repository, refused with a why unless it lies wholly outside the
	// worker's checkout.
	vcsOpInit
	// vcsOpMoves is a call movesNamedPaths reports, refused with a why unless
	// it spells out every path and runs in the worker's own checkout.
	vcsOpMoves
)

// vcsRefusal is lease-vcs's answer for one call.
type vcsRefusal struct {
	preparation jobs.CheckoutPreparation
	// op names the mutation as the deny words it, "" for a call that mutates nothing.
	op   string
	kind vcsOpKind
	// why is the reason a call that lands or an init is refused, "" when it is not.
	why string
	// dest is the work tree an init that is not refused creates.
	dest string
}

func (r vcsRefusal) refused() bool {
	return r.op != "" && (r.kind == vcsOpOrchestrated || r.why != "")
}

// vcsSite is where a version-control call acts: the directory it runs in once every
// relocation it names is applied, or, when it names its repository by a git directory,
// that directory.
type vcsSite struct {
	dir    string
	gitDir string
	// stagedOnLine is what an earlier `git add` on the shell line stages.
	stagedOnLine []string
	// stagedUnread is why such an add cannot be read before the line runs.
	stagedUnread string
	// regenerated opens the workspace naming what an integrating row
	// regenerates.
	regenerated func() (func(path string) bool, error)
}

// workerVCSRefusal is the one decision behind lease-vcs, shared by the shell rule and
// vcs\cmd so the two cannot disagree: whether a worker lease may run inv at site.
// unlocated is why site could not be read, which refuses a commit, since a commit that
// cannot be placed cannot be shown to be in the worker's own checkout.
// integrator says the caller integrates row's checkout; see integratorLands.
func workerVCSRefusal(ctx context.Context, opts types.VCSOptions, row jobtypes.Job, inv hint.Invocation, site vcsSite, unlocated string, integrator bool) vcsRefusal {
	if movesNamedPaths(inv) {
		return moveRefusal(ctx, opts, row, inv, site, unlocated)
	}
	op := workerVCSOp(inv)
	if root := refMoveRoot(row); op == "" && root != "" && workerVCSMovesRefs(inv) {
		return refMoveRefusal(ctx, opts, root, inv, site, unlocated)
	}
	switch {
	case op == "" || integrationMerge(inv, row):
		return vcsRefusal{}
	case isInit(inv):
		return initRefusal(row, inv, site, unlocated)
	case !workerLands(inv) && !isRebase(inv) && (!integrator || !integratorLands(inv)):
		return vcsRefusal{op: op, kind: vcsOpOrchestrated}
	case unlocated != "":
		return vcsRefusal{op: op, kind: vcsOpLands, why: unlocated}
	}
	why, base, prep := commitRefusal(ctx, opts, row, inv.Name, site)
	if operand, merge := workerMerge(inv); why == "" && merge && operand != "" && !mergesBase(operand, base, row) {
		why = mergeRefusal(operand, base, row)
	}
	if merged, merge := workerMerge(inv); why == "" && merge && row.Integrating() && squashes(inv) {
		why = squashRefusal(merged)
	}
	operand, rebase := rebaseCall(inv)
	if why == "" && rebase && !integrator {
		why = ownBranchRefusal(ctx, opts, row, inv.Name, site)
	}
	if why == "" && rebase && operand != "" && !mergesBase(operand, base, row) {
		why = rebaseRefusal(operand, base, row)
	}
	if upstream := rebaseUpstream(inv); why == "" && rebase && !integrator && upstream != "" {
		why = pushedRebaseRefusal(ctx, opts, inv.Name, site, upstream)
	}
	// An integrator lands other rows' commits, and a rebase replays the job's own, so neither
	// is graded by its write paths.
	if why == "" && (rebase || integrator && integratorLands(inv)) {
		return vcsRefusal{}
	}
	if why == "" {
		why = site.stagedUnread
	}
	if why == "" {
		return vcsRefusal{op: op, kind: vcsOpOutside, why: commitPathsRefusal(ctx, opts, row, inv, site)}
	}
	return vcsRefusal{op: op, kind: vcsOpLands, why: why, preparation: prep}
}

// rowRegenerates reports what a row may commit beyond its write paths. An
// integrating row gets every declared output. Any other gets those of targets
// reading a source it wrote. The workspace opens once, on first need.
func rowRegenerates(ctx context.Context, deps Dependencies, row jobtypes.Job) func() (func(string) bool, error) {
	return sync.OnceValues(func() (func(string) bool, error) {
		ws, err := deps.inspect(ctx, row.CheckoutRoot)
		if err != nil {
			return nil, err
		}
		if len(row.Integrates) > 0 {
			return func(p string) bool {
				return slices.ContainsFunc(ws.All(), func(project *types.Project) bool {
					return project != nil && (declaresOutput(project, p) || declaresUpdate(project, p))
				})
			}, nil
		}
		return ownRegeneration(jobs.RegeneratedOutside(row.CheckoutRoot, row, ws.All(), nil), ws.All()), nil
	})
}

func ownRegeneration(regenerated []jobs.RegeneratedOutput, projects []*types.Project) func(string) bool {
	targets := make(map[string]bool, len(regenerated))
	for _, r := range regenerated {
		targets[r.Target] = true
	}
	return func(p string) bool {
		return slices.ContainsFunc(projects, func(project *types.Project) bool {
			return project != nil && declaresTargetOutput(project, targets, p)
		})
	}
}

func declaresTargetOutput(project *types.Project, targets map[string]bool, p string) bool {
	for name, refs := range project.TargetOutputs {
		if targets[fmt.Sprintf("%s:%s", project.Path, name)] && slices.ContainsFunc(refs, func(r types.OutputRef) bool { return r.Rooted(project.Path).Match(p) }) {
			return true
		}
	}
	return false
}

func declaresOutput(project *types.Project, p string) bool {
	for _, refs := range project.TargetOutputs {
		if slices.ContainsFunc(refs, func(r types.OutputRef) bool { return r.Rooted(project.Path).Match(p) }) {
			return true
		}
	}
	return false
}

func declaresUpdate(project *types.Project, p string) bool {
	for _, refs := range project.TargetUpdates {
		if slices.ContainsFunc(refs, func(r types.UpdateRef) bool { return r.Rooted(project.Path).Match(p) }) {
			return true
		}
	}
	return false
}

// relocateFlag is the option each backend takes to run in another directory.
var relocateFlag = map[string]string{"git": "-C", "hg": "--cwd", "sl": "--cwd", "jj": "-R"}

// commitPathsRefusal grades what a commit carries against row's write paths.
// A write is judged as it happens, and a generator run writes past them.
// A merge's commit is exempt: it carries the base it merged.
func commitPathsRefusal(ctx context.Context, opts types.VCSOptions, row jobtypes.Job, inv hint.Invocation, site vcsSite) string {
	if revs, picks := pickOperands(inv); picks {
		return pickPathsRefusal(ctx, row, inv, revs, site)
	}
	sub, rest := vcsSubcommand(inv)
	if sub != "commit" && sub != "ci" {
		return ""
	}
	root := row.CheckoutRoot
	opts.Name = inv.Name
	res, err := vcs.Resolve(ctx, root, "", opts)
	if err != nil || res.VCS == nil {
		return fmt.Sprintf("Version control is disabled or unresolvable for %s, so what it commits cannot be read.", root)
	}
	if op, err := res.VCS.OperationInProgress(ctx, root); err == nil && op == types.OperationMerge {
		return ""
	}
	paths, err := committedPaths(ctx, inv.Name, rest, cmp.Or(site.dir, root))
	if err != nil {
		return fmt.Sprintf("What it commits cannot be read: %v.", err)
	}
	outside, err := pathsOutsideLease(row, slices.Concat(paths, site.stagedOnLine), site)
	if err != nil {
		return regeneratedUnread(outside, err)
	}
	if len(outside) == 0 {
		return ""
	}
	list := strings.Join(outside, " ")
	return fmt.Sprintf("It commits %s, outside the lease's write paths (%s). Unstage them with `git restore --staged -- %s` and file them owed: you may commit an output a target declares when you wrote a source it reads (the target ran, so its output is yours), and your orchestrator widens the row for anything else.",
		list, strings.Join(row.Paths.Write, ", "), list)
}

// pathsOutsideLease is the sorted paths row may not commit: outside its write
// paths, not one magus maintains, and not one the row regenerates.
// An error says that last part could not be read, for the paths it returns.
func pathsOutsideLease(row jobtypes.Job, paths []string, site vcsSite) ([]string, error) {
	var outside []string
	for _, p := range paths {
		if _, held, _ := declarationCovering(row.Paths.Write, p); !held && !types.IsMagusMaintained(p) && !slices.Contains(outside, p) {
			outside = append(outside, p)
		}
	}
	slices.Sort(outside)
	if len(outside) == 0 || site.regenerated == nil {
		return outside, nil
	}
	regenerates, err := site.regenerated()
	if err != nil {
		return outside, err
	}
	return slices.DeleteFunc(outside, regenerates), nil
}

// regeneratedUnread refuses a row's paths beyond its write paths
// when the workspace naming the regenerated ones did not open.
func regeneratedUnread(outside []string, err error) string {
	return fmt.Sprintf("It writes %s beyond the lease's write paths, and which of them a target regenerates cannot be read: %v.", strings.Join(outside, " "), err)
}

// pickPathsRefusal grades a cherry-pick's commits as a commit's paths are
// graded, for vcs\cmd too, which lease-write never sees. A revision git
// cannot read lands nothing; on a shell line lease-write refuses it.
func pickPathsRefusal(ctx context.Context, row jobtypes.Job, inv hint.Invocation, revs []string, site vcsSite) string {
	_, rest := vcsSubcommand(inv)
	if anyFlag(rest, "", "--stdin") {
		return "It reads its commits from standard input, which cannot be listed before it runs. Name each commit in the call."
	}
	if len(revs) == 0 {
		return ""
	}
	paths, err := pickedPaths(ctx, cmp.Or(site.dir, row.CheckoutRoot), revs)
	if err != nil {
		return ""
	}
	outside, err := pathsOutsideLease(row, paths, site)
	if err != nil {
		return regeneratedUnread(outside, err)
	}
	if len(outside) == 0 {
		return ""
	}
	return fmt.Sprintf("It picks commits writing %s, outside the lease's write paths (%s). Take only the paths you hold with `git checkout <commit> -- <path>` and commit them, or file the rest owed: you may commit an output a target declares when you wrote a source it reads, and your orchestrator widens the row for anything else.",
		strings.Join(outside, " "), strings.Join(row.Paths.Write, ", "))
}

// denyLeaseScriptVCS judges each shell script the line runs by its lines, since
// a script hides every verb from a rule reading the line. A script that cannot
// be read, or that nests past the bound, is refused: scripts calling each other
// never reach a last line to judge.
func denyLeaseScriptVCS(ctx context.Context, deps Dependencies, lease, command string, depth int) denial {
	d := effectiveDialect(deps.ShellDialect)
	runs := scriptRuns(command, d)
	if len(runs) == 0 {
		return denial{}
	}
	if _, live := actingLiveLease(ctx, deps, lease); !live {
		return denial{}
	}
	if depth > writeScanDepth {
		return denial{Say: fmt.Sprintf("magus workspace: these scripts nest deeper than %d calls, or call each other, so what they run cannot be read. Run the innermost one in a call of its own.", writeScanDepth)}
	}
	start := deps.callShellDir()
	judged := map[scriptRun]bool{}
	for _, run := range runs {
		if judged[run] {
			continue
		}
		judged[run] = true
		for _, at := range scriptRunDirs(command, d, start, run) {
			if reason := denyScriptRunVCS(ctx, deps, lease, run, at, depth); reason.Say != "" {
				return reason
			}
		}
	}
	return denial{}
}

// denyScriptRunVCS judges one script run from at, the directory its relative
// paths and its own lines resolve against.
func denyScriptRunVCS(ctx context.Context, deps Dependencies, lease string, run scriptRun, at shellDir, depth int) denial {
	file := run.path
	if !filepath.IsAbs(file) {
		if !at.known {
			if run.lang != scriptNone && run.lang != scriptShell {
				return denial{}
			}
			return denial{Say: fmt.Sprintf("magus workspace: this line runs %s from a directory only running the line can reveal. Name the script by its absolute path, or cd to a literal path.", run.path)}
		}
		if at.dir == "" {
			return denial{}
		}
		file = filepath.Join(at.dir, file)
	}
	body, read := readScript(file)
	lang := run.lang
	if lang == scriptNone {
		lang = detectScriptLang(file, body)
	}
	if lang != scriptShell {
		return denial{}
	}
	if !read {
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			return denial{}
		}
		return denial{Say: fmt.Sprintf("magus workspace: this line runs %s, not on disk yet, so it cannot be read. Write the script first, then run it in a call of its own.", run.path)}
	}
	if helpOnlyLine(body, DialectBash) {
		return denial{}
	}
	deps.callDir, deps.callDirUnread = at.dir, !at.known
	reason := denyLeaseScriptVCS(ctx, deps, lease, body, depth+1)
	if reason.Say == "" {
		reason = denyLeaseLineVCS(ctx, deps, lease, body)
	}
	if reason.Say == "" {
		return denial{}
	}
	reason.Say = fmt.Sprintf("`%s`: %s\nJudged from the content of %s, which this line runs: a script gets the verdict its lines would get typed.", run.path, reason.Say, run.path)
	return reason
}

// scriptRunDirs are the directories the line runs run from, in order. A call
// the walk cannot reach, as in a command substitution, runs from start only on
// a line that never moves.
func scriptRunDirs(command string, d Dialect, start shellDir, run scriptRun) []shellDir {
	calls, ok := locateCallsAt(command, d, start, func(c hint.Invocation) bool {
		if c.Name == path.Base(run.path) {
			return true
		}
		named, ok := parseScriptRun(slices.Concat([]string{c.Name}, c.Args))
		return ok && named.path == run.path
	}, false)
	var dirs []shellDir
	for _, c := range calls {
		// A wrapped call names no program word, so its name match stands.
		if c.inv.Name == path.Base(run.path) && c.program != "" && c.program != run.path {
			continue
		}
		dirs = append(dirs, c.at)
	}
	if ok && len(dirs) > 0 {
		return dirs
	}
	cmds, _ := ParseCommandsDialect(command, d)
	return []shellDir{{dir: start.dir, known: start.known && !slices.ContainsFunc(cmds, changesDir)}}
}

// committedPaths lists what a commit with these arguments records, from dir.
// git reads its index unless the arguments select otherwise. hg, sl and jj
// have no index, so a commit limited by paths over-reports.
func committedPaths(ctx context.Context, backend string, args []string, dir string) ([]string, error) {
	var argv []string
	switch backend {
	case "git":
		all, named := gitCommitSelection(args)
		switch {
		case len(named) > 0:
			argv = append([]string{"diff", "--name-only", "--no-renames", "-z", "HEAD", "--"}, named...)
		case all:
			argv = []string{"diff", "--name-only", "--no-renames", "-z", "HEAD"}
		default:
			argv = []string{"diff", "--cached", "--name-only", "--no-renames", "-z"}
		}
	case "jj":
		argv = []string{"diff", "--name-only"}
	default:
		argv = []string{"status", "-mar", "-n"}
	}
	cmd := exec.CommandContext(ctx, backend, argv...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", backend, strings.Join(argv, " "), err)
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 || r == '\n' }), nil
}

// gitCommitValued are the options of `git commit` that take the next word.
var gitCommitValued = []string{
	"--message", "--file", "--reuse-message", "--reedit-message", "--fixup", "--squash",
	"--author", "--date", "--cleanup", "--template", "--trailer",
}

// gitCommitSelection reads which paths a `git commit` takes beyond its index:
// all tracked changes, or the paths it names. A `--pathspec-from-file` list
// reads as all, since a hook cannot read a list arriving on a pipe.
func gitCommitSelection(args []string) (all bool, named []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return all, append(named, args[i+1:]...)
		case a == "--pathspec-from-file":
			all = true
			i++
		case a == "--all", strings.HasPrefix(a, "--pathspec-from-file="):
			all = true
		case slices.Contains(gitCommitValued, a):
			i++
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j, flag := range a[1:] {
				if flag == 'a' {
					all = true
				}
				if strings.ContainsRune("mFCct", flag) {
					if j == len(a)-2 {
						i++
					}
					break
				}
			}
		default:
			named = append(named, a)
		}
	}
	return all, named
}

// lineStagedPaths is what the line's own `git add` calls stage, read with a
// dry run from dir, since a hook runs before they do. An add that would fail
// stages nothing. unread says why a pathspec list cannot be read: it arrives on
// a pipe, or the line writes it first.
func lineStagedPaths(ctx context.Context, cmds []hint.Invocation, dir string) (out []string, unread string) {
	for _, c := range cmds {
		sub, rest := vcsSubcommand(c)
		if c.Name != "git" || sub != "add" {
			continue
		}
		listed := anyFlag(rest, "", "--pathspec-from-file")
		if listed && (slices.Contains(rest, "--pathspec-from-file=-") || slices.Contains(rest, "-")) {
			return out, stagedListUnread
		}
		cmd := exec.CommandContext(ctx, "git", append([]string{"add", "--dry-run"}, rest...)...)
		cmd.Dir = dir
		stdout, err := cmd.Output()
		if err != nil {
			if listed {
				return out, stagedListUnread
			}
			continue
		}
		for _, line := range strings.Split(string(stdout), "\n") {
			if _, quoted, ok := strings.Cut(line, " '"); ok {
				out = append(out, strings.TrimSuffix(quoted, "'"))
			}
		}
	}
	return out, ""
}

// stagedListUnread refuses a commit beside an add reading a pathspec list.
var stagedListUnread = fmt.Sprintf("The `git add --pathspec-from-file` on this line reads a list that cannot be read before the line runs, so what the commit carries cannot be graded. Stage in one call (`%s | git add --pathspec-from-file=-`), then commit in the next, where the index can be read.",
	hint.VCSLsFiles.With("-o", "name"))

// refMoveRefusal places a call that moves HEAD, a ref or the index like a commit: in another
// checkout of the repository it moves that checkout's state, and a repository of its own
// holds none of the job's.
func refMoveRefusal(ctx context.Context, opts types.VCSOptions, root string, inv hint.Invocation, site vcsSite, unlocated string) vcsRefusal {
	sub, rest := vcsSubcommand(inv)
	moves := fmt.Sprintf("%s %s", inv.Name, sub)
	if unlocated != "" {
		return vcsRefusal{op: moves, kind: vcsOpLands, why: unlocated}
	}
	if site.gitDir == "" && inOtherRepository(site, root) {
		return vcsRefusal{}
	}
	checkout, ok := siteCheckout(ctx, opts, inv.Name, site)
	if ok && samePath(checkout, root) {
		return vcsRefusal{}
	}
	where := "a checkout that cannot be read"
	if ok {
		where = checkout
	}
	remedy := strings.Join(slices.Concat([]string{inv.Name, relocateFlag[inv.Name], root, sub}, rest), " ")
	return vcsRefusal{op: moves, kind: vcsOpLands, why: fmt.Sprintf(
		"It moves a branch, HEAD or the index in %s, outside %s, the checkout the job's fork made; run `%s` instead.", where, root, remedy)}
}

// squashes reports a merge that carries --squash.
func squashes(inv hint.Invocation) bool {
	_, rest := vcsSubcommand(inv)
	return slices.Contains(rest, "--squash")
}

// squashRefusal is why an integrating row may not squash operand. A squash leaves no merge
// commit, so the history cannot show the branch was integrated.
func squashRefusal(operand string) string {
	if operand == "" {
		operand = "<branch>"
	}
	return fmt.Sprintf("It squashes %s, which leaves no merge commit. Merge it with `git merge --no-ff --no-edit %s`.", operand, operand)
}

// mergeRefusal is why a worker may not merge operand, naming every revision mergesBase
// accepts so the refusal serves the merge that would pass.
func mergeRefusal(operand, base string, row jobtypes.Job) string {
	why := fmt.Sprintf("It merges %s, and a worker merges only its base into its branch: ", operand)
	var accepts []string
	if base == "" {
		why += "this checkout resolves no base branch, so only "
	} else {
		accepts = append(accepts, "origin/"+path.Base(base))
	}
	accepts = append(accepts, "the revision its job was handed")
	if deps := slices.DeleteFunc(slices.Clone(row.DependsOn), func(d string) bool { return d == "" }); len(deps) > 0 {
		accepts = append(accepts, "a depends_on branch: "+strings.Join(deps, ", "))
	}
	if row.Integrating() {
		accepts = append(accepts, "a branch it integrates, merged as <b>, origin/<b>, refs/heads/<b> or refs/remotes/origin/<b>: "+strings.Join(row.Integrates, ", "))
	}
	const moves = " To move this checkout to any other commit, run `git merge --ff-only <commit id>`."
	switch len(accepts) {
	case 1:
		return fmt.Sprintf("%s%s.%s", why, accepts[0], moves)
	case 2:
		return fmt.Sprintf("%s%s, or %s.%s", why, accepts[0], accepts[1], moves)
	}
	return fmt.Sprintf("%s%s, or %s.%s", why, strings.Join(accepts[:len(accepts)-1], ", "), accepts[len(accepts)-1], moves)
}

// workerLands reports a call that lands work on the branch its checkout is on: a commit, a
// git cherry-pick, a git apply, or a merge workerMerge reads. All are graded where the
// commit is, its own branch in its own checkout, because a cherry-pick and `git diff | git
// apply -3 && git commit -C` land the same change, and a rule that answered them
// differently taught whichever spelling it let through.
func workerLands(inv hint.Invocation) bool {
	if recordsCommit(inv) {
		return true
	}
	if _, ok := workerMerge(inv); ok {
		return true
	}
	sub, _ := vcsSubcommand(inv)
	return inv.Name == "git" && (sub == "cherry-pick" || sub == "revert" || sub == "apply")
}

// rebaseRefusal is why an integrator may not rebase onto operand, naming
// each revision mergesBase accepts.
func rebaseRefusal(operand, base string, row jobtypes.Job) string {
	var accepts []string
	if base != "" {
		accepts = append(accepts, "origin/"+path.Base(base))
	}
	accepts = append(accepts, "the revision its job was handed")
	accepts = append(accepts, slices.DeleteFunc(slices.Clone(row.DependsOn), func(d string) bool { return d == "" })...)
	accepts = append(accepts, row.Integrates...)
	return fmt.Sprintf("It rebases onto %s, and a job rebases its branch only onto %s.", operand, strings.Join(accepts, ", "))
}

// initArgs returns the words after an init's subcommand and reports whether inv is one:
// git, hg and sl `init`, and `jj git init`.
func initArgs(inv hint.Invocation) (args []string, ok bool) {
	sub, rest := vcsSubcommand(inv)
	switch inv.Name {
	case "git", "hg", "sl":
		return rest, sub == "init"
	case "jj":
		if sub != "git" {
			return nil, false
		}
		nested, nestedRest := vcsSubcommand(hint.Invocation{Name: inv.Name, Args: rest})
		return nestedRest, nested == "init"
	}
	return nil, false
}

func isInit(inv hint.Invocation) bool {
	_, ok := initArgs(inv)
	return ok
}

// initOp names an init as workerVCSDenial words it.
func initOp(inv hint.Invocation) string {
	if inv.Name == "jj" {
		return "jj git init"
	}
	return inv.Name + " init"
}

// initOption describes one option of an init: whether it takes a value, as the next word
// or after `=`, and whether that value is a directory the repository's files land in.
type initOption struct{ valued, dir bool }

// vcsBackend names a version-control program as a command line runs it.
type vcsBackend string

const (
	backendGit vcsBackend = "git"
	backendHg  vcsBackend = "hg"
	backendSl  vcsBackend = "sl"
	backendJJ  vcsBackend = "jj"
)

// initOptions are the options each backend's init takes. One outside the table refuses
// the init: git reads unique prefixes of its long options, so an unlisted spelling may be
// one that relocates the repository.
var initOptions = map[vcsBackend]map[string]initOption{
	backendGit: {
		"-q": {}, "--quiet": {}, "--bare": {}, "--shared": {}, "--template": {valued: true},
		"-b": {valued: true}, "--initial-branch": {valued: true}, "--object-format": {valued: true},
		"--ref-format": {valued: true}, "--separate-git-dir": {valued: true, dir: true},
	},
	backendHg: {"--git": {}, "--no-git": {}},
	backendSl: {"--git": {}, "--no-git": {}},
	backendJJ: {"--colocate": {}, "--no-colocate": {}, "--git-repo": {valued: true, dir: true}},
}

// initOperands reads an init's words into the one directory operand it names, "" for none,
// and the directories its options point the repository's files at. unread is why the words
// cannot be read, worded for the deny; "" when they were.
func initOperands(backend vcsBackend, args []string) (operand string, dirs []string, unread string) {
	var operands []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			operands = append(operands, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			operands = append(operands, a)
			continue
		}
		name, value, joined := strings.Cut(a, "=")
		opt, known := initOptions[backend][name]
		if !known {
			return "", nil, fmt.Sprintf("Its option %s is not one init is known to take, so where it creates the repository cannot be read.", name)
		}
		if opt.valued && !joined {
			if i++; i >= len(args) {
				return "", nil, fmt.Sprintf("Its option %s has no value.", name)
			}
			value = args[i]
		}
		if opt.dir {
			dirs = append(dirs, value)
		}
	}
	if len(operands) > 1 {
		return "", nil, "It names more than one directory."
	}
	if len(operands) == 1 {
		operand = operands[0]
	}
	return operand, dirs, ""
}

// initRefusal is lease-vcs's answer for a worker's init: refused with why unless it creates
// its repository wholly outside the lease's checkout, in a directory no checkout of the
// job's repository holds, and then dest is that repository's work tree. unlocated is why
// site could not be read.
//
// Everything that decides where the files land is read: the directory operand, -C, a git
// directory named by --git-dir, GIT_DIR or --separate-git-dir, and jj's --git-repo. One that
// cannot be read refuses the init, as does any that points back into the checkout.
func initRefusal(row jobtypes.Job, inv hint.Invocation, site vcsSite, unlocated string) vcsRefusal {
	refuse := func(why string) vcsRefusal { return vcsRefusal{op: initOp(inv), kind: vcsOpInit, why: why} }
	if unlocated != "" {
		return refuse(strings.ReplaceAll(unlocated, "commits", "initializes"))
	}
	if row.CheckoutRoot == "" {
		return refuse("The lease records no checkout_root, so it cannot be shown that the repository lies outside the worker's checkout; `magus job exec` stamps one.")
	}
	if inv.Name == "git" {
		if parseGit(inv.Args).configured {
			return refuse("It sets inline config, which can move where the repository lands.")
		}
	} else {
		if slices.ContainsFunc(inv.Args, func(a string) bool { return relocatesDir(inv.Name, a) }) {
			return refuse("It names another directory to run in, so where it creates the repository cannot be read.")
		}
		if parseVCS(inv.Name, inv.Args).alias != "" {
			return refuse("It defines an alias or loads config, which can change what init does.")
		}
	}
	args, _ := initArgs(inv)
	operand, dirs, unread := initOperands(vcsBackend(inv.Name), args)
	if unread != "" {
		return refuse(unread)
	}
	dest := site.dir
	if operand != "" {
		if strings.HasPrefix(operand, "~") || strings.Contains(operand, "://") {
			return refuse("The directory it names is not one local literal path, so where it creates the repository cannot be read.")
		}
		dest = resolvePath(site.dir, operand)
	}
	dirs = append(dirs, canonicalPath(dest))
	if site.gitDir != "" {
		dirs = append(dirs, site.gitDir)
	}
	for _, d := range dirs {
		if !filepath.IsAbs(d) || strings.HasPrefix(d, "~") {
			return refuse("A directory it names is not an absolute literal path, so where it creates the repository cannot be read.")
		}
		if why := checkoutOverlap(row.CheckoutRoot, d); why != "" {
			return refuse(why)
		}
	}
	return vcsRefusal{op: initOp(inv), kind: vcsOpInit, dest: dest}
}

// relocatesDir reports whether arg is hg, sl or jj's option moving the program off its
// working directory, or an abbreviation hg and sl accept of one.
func relocatesDir(backend, arg string) bool {
	name, _, _ := strings.Cut(arg, "=")
	return slices.ContainsFunc(relocatingFlags[backend], func(flag string) bool {
		switch {
		case len(flag) == 2:
			return strings.HasPrefix(arg, flag)
		case backend == "jj":
			return name == flag
		}
		return name == flag || strings.HasPrefix(name, "--") && len(name) > 3 && strings.HasPrefix(flag, name)
	})
}

// checkoutOverlap says why dir may not hold a repository a worker creates: it lies in the
// lease's checkout, holds it, or belongs to a checkout of the same repository, one that
// shares the checkout's common git directory. "" when dir is clear of all three.
func checkoutOverlap(checkout, dir string) (why string) {
	switch {
	case within(dir, checkout):
		return fmt.Sprintf("%s lies in the lease's checkout, %s.", dir, checkout)
	case within(checkout, dir):
		return fmt.Sprintf("%s holds the lease's checkout, %s.", dir, checkout)
	}
	if _, common, ok := gitCheckout(dir); ok {
		if _, own, ok := gitCheckout(checkout); ok && samePath(common, own) {
			return fmt.Sprintf("%s lies in a checkout of the repository the lease works in.", dir)
		}
	}
	return ""
}

// inFreshRepository reports whether a worker may run inv at site because site is inside a
// repository an earlier init on the same line created, listed in fresh. The call must act
// in that repository alone: not push, not name config the worker could point at the
// checkout, and not be a verb that writes to a path its operands name.
func inFreshRepository(inv hint.Invocation, site vcsSite, unlocated string, fresh []string) bool {
	if unlocated != "" || !slices.ContainsFunc(fresh, func(f string) bool {
		return within(site.dir, f) && (site.gitDir == "" || within(site.gitDir, f))
	}) || isPush(inv) || isInit(inv) {
		return false
	}
	if inv.Name != "git" {
		return parseVCS(inv.Name, inv.Args).alias == ""
	}
	g := parseGit(inv.Args)
	switch {
	case g.configured:
		return false
	case slices.Contains([]string{"clone", "worktree", "archive", "format-patch", "bundle", "submodule", "checkout-index"}, g.sub):
		return false
	case g.sub == "config":
		return !slices.ContainsFunc(g.rest, func(a string) bool {
			a = strings.ToLower(a)
			return strings.Contains(a, "worktree") || strings.HasPrefix(a, "--file") || strings.HasPrefix(a, "--blob") ||
				a == "--global" || a == "--system" || a == "-f"
		})
	}
	return !slices.ContainsFunc(g.rest, func(a string) bool { return strings.HasPrefix(a, "--output") })
}

// commitRefusal says why a worker's commit at site is refused, "" when it is in the
// lease's own checkout, a secondary one, on a named branch other than the base. base is
// the base branch that checkout resolves, read only when why is "".
func commitRefusal(ctx context.Context, opts types.VCSOptions, row jobtypes.Job, backend string, site vcsSite) (why, base string, prep jobs.CheckoutPreparation) {
	if row.CheckoutRoot == "" {
		// A fork records the checkout; job exec binds it and
		// records the base.
		if own := row.Worktree; own.Standing() {
			return fmt.Sprintf("The lease records no checkout_root until its holder takes the job in %s, the checkout its fork made or adopted: run `cd %s && %s`, then commit there.",
				own.Root, own.Root, hint.JobExec.With(row.ID)), "", prep
		}
		return "The lease records no checkout_root, so no checkout is the worker's own; `magus job exec` stamps one.", "", prep
	}
	root, ok := siteCheckout(ctx, opts, backend, site)
	if !ok {
		return "Which checkout it commits in cannot be read.", "", prep
	}
	if !samePath(root, row.CheckoutRoot) {
		why = fmt.Sprintf("It commits in %s, and the lease was taken in %s%s.", root, row.CheckoutRoot, removedCheckout(row))
		if removedCheckout(row) == "" && primaryCheckout(ctx, opts, backend, root) && !primaryCheckout(ctx, opts, backend, row.CheckoutRoot) {
			why += fmt.Sprintf(" %s is the repository's primary checkout: commit or merge in %s, the job's own, and report the commit id.", root, row.CheckoutRoot)
		}
		return why, "", prep
	}
	opts.Name = backend
	res, err := vcs.Resolve(ctx, root, "", opts)
	if err != nil || res.VCS == nil {
		return fmt.Sprintf("Version control is disabled or unresolvable for %s, so its branch cannot be read.", root), "", prep
	}
	if !res.VCS.IsSecondaryCheckout(root) {
		return fmt.Sprintf("%s is the repository's primary checkout, the one the orchestrator integrates in. "+
			"Commit or merge in a checkout of the job's own and report the commit id; the root makes one with `%s`.",
			root, hint.JobFork.With("<job>", "--checkout", "<dir>")), "", prep
	}
	ref, err := res.VCS.Ref(ctx, root)
	if err == nil && ref == "" && backend == "git" {
		ref = pausedRebaseBranch(root)
	}
	switch {
	case err != nil:
		return fmt.Sprintf("Cannot read the branch in %s: %v.", root, err), "", prep
	case ref == "":
		if backend == "git" {
			prep = jobs.GitCheckoutPreparation(ctx, row, root, res.VCS)
			if prep.Reason != "" {
				return prep.Reason, "", prep
			}
		}
		return fmt.Sprintf("%s has no branch checked out.", root), "", prep
	case isBaseBranch(ref, res.Base):
		return fmt.Sprintf("%s is on %s, the base branch.", root, ref), "", prep
	}
	return "", res.Base, prep
}

// primaryCheckout reports root as its repository's primary checkout, false when it cannot
// be read.
func primaryCheckout(ctx context.Context, opts types.VCSOptions, backend, root string) bool {
	opts.Name = backend
	res, err := vcs.Resolve(ctx, root, "", opts)
	return err == nil && res.VCS != nil && !res.VCS.IsSecondaryCheckout(root)
}

// removedCheckout is the words that end a refusal naming the lease's checkout once that
// directory is gone, "" while it exists.
func removedCheckout(row jobtypes.Job) string {
	if _, err := os.Stat(row.CheckoutRoot); !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	return fmt.Sprintf(", which was removed; run `%s` in the checkout to take it in to rebind the lease", hint.JobExec.With(row.ID))
}

// pausedRebaseBranch is the branch a git rebase paused in root returns to, "" when none is
// paused or it runs detached. A paused rebase leaves HEAD detached; git records the branch
// in head-name.
func pausedRebaseBranch(root string) string {
	gitDir, ok := checkoutGitDir(root)
	if !ok {
		return ""
	}
	for _, state := range []string{"rebase-merge", "rebase-apply"} {
		data, err := os.ReadFile(filepath.Join(gitDir, state, "head-name"))
		if err != nil {
			continue
		}
		if branch, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "refs/heads/"); ok {
			return branch
		}
	}
	return ""
}

// isBaseBranch reports whether ref names the branch base tracks: base itself, or its last
// segment for a remote-tracking base such as origin/main.
func isBaseBranch(ref, base string) bool {
	return ref == base || ref == path.Base(base)
}

// siteCheckout resolves site to the root of the checkout it stands in.
func siteCheckout(ctx context.Context, opts types.VCSOptions, backend string, site vcsSite) (string, bool) {
	if site.gitDir != "" {
		return gitDirCheckout(site.gitDir)
	}
	if backend == "git" {
		root, _, ok := gitCheckout(site.dir)
		return root, ok
	}
	opts.Name = backend
	res, err := vcs.Resolve(ctx, site.dir, "", opts)
	if err != nil || res.VCS == nil {
		return "", false
	}
	root, err := res.VCS.Root(ctx, site.dir)
	return root, err == nil && root != ""
}

// gitDirCheckout is the checkout a git directory belongs to: the parent of a `.git`
// directory, or the checkout a linked worktree's administrative directory names in its
// gitdir file. False for any other directory, such as a bare repository, which has no
// checkout to be the worker's.
func gitDirCheckout(gitDir string) (string, bool) {
	gitDir = canonicalPath(gitDir)
	if filepath.Base(gitDir) == ".git" {
		if info, err := os.Stat(gitDir); err == nil && info.IsDir() {
			return filepath.Dir(gitDir), true
		}
		return "", false
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil {
		return "", false
	}
	p := strings.TrimSpace(string(data))
	if !filepath.IsAbs(p) || filepath.Base(p) != ".git" {
		return "", false
	}
	return filepath.Dir(p), true
}

// shellCommitSite places a commit a shell line runs, or says why it cannot be placed.
func shellCommitSite(c locatedCall) (vcsSite, string) {
	switch {
	case c.unfollowed:
		return vcsSite{}, "It runs inside a conditional, a loop or a function, so where it commits cannot be read without running it. A for loop is read only when its list is literal words, such as `for b in a b; do ...; done`."
	case !c.at.known:
		return vcsSite{}, "A cd before it does not name one literal directory, so where it commits cannot be read."
	case c.args == nil:
		// Reached through a wrapper, whose arguments arrive only as rendered text: a
		// variable renders empty there, so a relocation cannot be read off them.
		if vcsRelocates(c.inv.Name, c.inv.Args) {
			return vcsSite{}, "It runs through a wrapper and names another repository, so where it commits cannot be read."
		}
		return vcsSite{dir: c.at.dir}, ""
	}
	if c.inv.Name == "git" {
		lits := make([]string, 0, len(c.args))
		for _, w := range c.args {
			lit, ok := literalArg(w.Parts)
			if !ok {
				break
			}
			lits = append(lits, lit)
		}
		if g := parseGit(lits); g.at < 0 {
			return vcsSite{}, "A word git reads before its subcommand is not literal, so where it commits cannot be read."
		}
		return argvSite(hint.Invocation{Name: c.inv.Name, Args: lits}, c.at.dir)
	}
	site, ok := parsePush(c.inv.Name, c.args, c.at)
	if !ok {
		return vcsSite{}, "The repository it names is not one literal path, so where it commits cannot be read."
	}
	return vcsSite{dir: site.dir}, ""
}

// argvSite places a version-control argv that starts in dir, following git's -C chain and
// --git-dir, and the relocating options of hg, sl and jj. A relocation spelled with `~`,
// left empty, or made by git's --work-tree cannot be placed.
func argvSite(inv hint.Invocation, dir string) (vcsSite, string) {
	move := func(target string) bool {
		if target == "" || strings.HasPrefix(target, "~") {
			return false
		}
		if filepath.IsAbs(target) {
			dir = filepath.Clean(target)
		} else {
			dir = filepath.Join(dir, target)
		}
		return true
	}
	const unplaced = "The directory it names is not one literal path, so where it commits cannot be read."
	if inv.Name != "git" {
		for i := 0; i < len(inv.Args); i++ {
			name, value, joined := strings.Cut(inv.Args[i], "=")
			if !slices.Contains(relocatingFlags[inv.Name], name) {
				continue
			}
			if !joined {
				if i++; i >= len(inv.Args) {
					return vcsSite{}, unplaced
				}
				value = inv.Args[i]
			}
			if !move(value) {
				return vcsSite{}, unplaced
			}
		}
		return vcsSite{dir: dir}, ""
	}
	g := parseGit(inv.Args)
	if g.at < 0 {
		return vcsSite{}, "It names no subcommand."
	}
	gitDir := ""
	for i := 0; i < g.at; i++ {
		name, value, joined := strings.Cut(inv.Args[i], "=")
		if joined && (name == "-C" || name == "-c") {
			// git reads these two only in the separate form.
			continue
		}
		if !joined && gitValuedGlobals[name] && i+1 < g.at {
			i++
			value = inv.Args[i]
		}
		switch name {
		case "-C":
			if value != "" && !move(value) {
				return vcsSite{}, unplaced
			}
		case "--work-tree":
			return vcsSite{}, "It names a work tree with --work-tree, which need not be any checkout's directory."
		case "--git-dir":
			if value == "" || strings.HasPrefix(value, "~") {
				return vcsSite{}, unplaced
			}
			gitDir = value
		}
	}
	if gitDir == "" {
		return vcsSite{dir: dir}, ""
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	return vcsSite{dir: dir, gitDir: gitDir}, ""
}

// gitDirAssigned reads the git directory a line's environment names: a GIT_DIR assignment
// as a command prefix, an export, or an `env` word, as written: a relative one resolves
// where git runs. why says the line names a repository in a way that cannot be placed:
// any other of gitLocationVars, a value that is not literal, or more than one.
func gitDirAssigned(command string, d Dialect) (gitDir, why string) {
	f, err := parseFile(command, d)
	if err != nil {
		return "", ""
	}
	var values []string
	unplaced := false
	note := func(name, value string, literal bool) {
		switch name {
		case "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE":
			unplaced = true
		case "GIT_DIR":
			values = append(values, value)
			unplaced = unplaced || !literal
		}
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Assign:
			if n.Name == nil {
				return true
			}
			value, literal := "", n.Value == nil
			if n.Value != nil {
				value, literal = literalArg(n.Value.Parts)
			}
			note(n.Name.Value, value, literal)
		case *syntax.CallExpr:
			// env's assignments lead its arguments; the first word without `=` is the command.
			if len(n.Args) == 0 || path.Base(literalWord(n.Args[0].Parts)) != "env" {
				return true
			}
			for _, w := range n.Args[1:] {
				lit, ok := literalArg(w.Parts)
				if ok && strings.HasPrefix(lit, "-") {
					continue
				}
				name, value, found := strings.Cut(lit, "=")
				if !ok || !found {
					break
				}
				note(name, value, true)
			}
		}
		return true
	})
	switch {
	case unplaced || len(values) > 1:
		return "", fmt.Sprintf("The line names its repository through %s in a way that cannot be read as one checkout.", strings.Join(gitLocationVars, ", "))
	case len(values) == 0:
		return "", ""
	case values[0] == "" || strings.HasPrefix(values[0], "~"):
		return "", "The GIT_DIR it names is not one literal path, so where it commits cannot be read."
	}
	return values[0], ""
}

// isPush reports whether a parsed command publishes: git push, hg push, sl push (with or
// without --to) or jj git push, relocated or not. `gh pr create` counts: it pushes nothing
// itself but opens review on the pushed head, so the push gate grades it at the same commit.
func isPush(c hint.Invocation) bool {
	return strings.HasSuffix(vcsMutation(c), " push") || isPRCreate(c)
}

// isPRCreate reports whether c is `gh pr create`, past gh's own flags.
func isPRCreate(c hint.Invocation) bool {
	return ghPullRequestVerb(c) == "create"
}

// ghPullRequestVerb is the word after `pr` in a gh call, past gh's own flags, and "" for a
// call that is not `gh pr <verb>`.
func ghPullRequestVerb(c hint.Invocation) string {
	if filepath.Base(c.Name) != "gh" {
		return ""
	}
	var words []string
	for _, a := range c.Args {
		if !strings.HasPrefix(a, "-") {
			words = append(words, a)
		}
	}
	if i := slices.Index(words, "pr"); i >= 0 && i+1 < len(words) {
		return words[i+1]
	}
	return ""
}

// vcsSubcommand splits a VCS invocation at its subcommand, past the global options before it.
func vcsSubcommand(c hint.Invocation) (sub string, rest []string) {
	if c.Name == "git" {
		g := parseGit(c.Args)
		return g.sub, g.rest
	}
	v := parseVCS(c.Name, c.Args)
	return v.sub, v.rest
}

// vcsMutation names the version-control operation a parsed command performs when it is one
// lease-vcs judges, or "" for anything else. Global options before the subcommand (git -C
// <dir>, hg -R <repo>, jj -R <repo>) are skipped so a relocated commit is still a commit.
//
// Every backend's PUSH and COMMIT are read: the push gate keys on the push, and a push it
// cannot see publishes without the person being asked; a worker's commit is placed against
// its checkout whichever backend records it. The other mutations are git's alone: the
// Mercurial, Sapling and Jujutsu arms of the guard grade their destructive verbs in
// nonGitVCSGuard, and a name here that promised more would be a rule nothing enforces.
//
// `git stash list` and `git stash show` read the stash rather than moving work onto
// it, so they pass; every other stash form is a mutation.
func vcsMutation(c hint.Invocation) string {
	sub, rest := vcsSubcommand(c)
	// The word an inline alias defines can run any verb, push included.
	if _, other := vcsGlobals[c.Name]; other {
		if v := parseVCS(c.Name, c.Args); v.alias != "" {
			return fmt.Sprintf("%s %s", c.Name, aliasFlag(v.alias))
		}
	}
	switch c.Name {
	case "hg", "sl":
		switch sub {
		case "push":
			return c.Name + " push"
		case "commit", "ci":
			return c.Name + " commit"
		}
		return ""
	case "jj":
		// `git` is a command group, so its own subcommand is read past jj's global options
		// the same way.
		if nested, _ := vcsSubcommand(hint.Invocation{Name: c.Name, Args: rest}); sub == "git" && nested == "push" {
			return "jj git push"
		}
		switch sub {
		case "commit":
			return "jj commit"
		case "describe", "desc":
			return "jj describe"
		}
		return ""
	case "git":
		// The word an inline alias defines can run any of the verbs below.
		if g := parseGit(c.Args); g.alias != "" {
			return "git -c " + g.alias
		}
	default:
		return ""
	}
	switch sub {
	case "commit", "push", "reset", "clean", "revert", "rebase", "merge", "cherry-pick":
		return "git " + sub
	case "stash":
		if len(rest) > 0 && (rest[0] == "list" || rest[0] == "show") {
			return ""
		}
		return "git stash"
	case "worktree":
		if slices.Contains(rest, "remove") {
			return "git worktree remove"
		}
	case "checkout", "restore":
		if slices.Contains(rest, ".") {
			return fmt.Sprintf("git %s .", sub)
		}
	}
	return ""
}

// denyWriteOutsideLease refuses a shell line that writes outside the acting lease's
// write paths, in the words the file-write rules would have used for the same file.
//
// A shell line is graded because a host reports no PATH for one: without this, a bound
// worker that redirects, tees, sed -i's or cp's into a sibling's tree passes while the
// identical editor-tool write is denied.
//
// It calls the file-write rules' own grader rather than deciding anything itself, so the two
// cannot drift about who owns a path or how the refusal reads, and the extraction that
// finds the written words is the cache-dir rule's, shared for the same reason.
//
// A candidate the acting lease or an editing one DECLARED is graded, and so is an
// undeclared one inside the checkout that reads as a file. The extraction offers every word
// a non-reader command was pointed at, which is the safe direction for a boundary as
// specific as the cache dir but not for one as ordinary as a path: grading every word would
// refuse `echo hi` for writing outside the boundary.
//
// With no acting lease, only an agent's write into a job's checkout is refused
// ([denyUnboundShellWrite]); a person and the root session write anywhere.
func denyWriteOutsideLease(ctx context.Context, deps Dependencies, actingLease, command string) string {
	if actingLease == "" {
		if deps.caller.Agent == "" {
			return ""
		}
		return denyUnboundShellWrite(ctx, deps, command)
	}
	location := hookLocation(ctx, deps)
	if location.workspace == "" {
		return ""
	}
	rows, err := leaseRows(ctx, location)
	if err != nil {
		return ""
	}
	me, enrolled := leaseRow(ctx, location, actingLease)
	enrolled = enrolled && me.State.Live()
	declaring := jobtypes.PathHolders(rows)
	if enrolled && !me.State.Editing() {
		declaring = append(declaring, me)
	}
	if len(declaring) == 0 {
		return ""
	}
	dialect := effectiveDialect(deps.ShellDialect)
	redirects := redirectTargets(command, 0, dialect)
	// A relative word names a path under the directory the call runs in, which for a
	// command run from a subdirectory is not the checkout's root, and the line's cds move it.
	checkout := leaseCheckout(ctx, location, actingLease)
	start, home := cmp.Or(deps.callDir, checkout), userHome()
	removed := append(removedOrMovedOperands(command, 0, dialect, start, home), boundPathOperands(command, dialect, start)...)
	destinations := destinationOperands(command, dialect, start, home)
	candidates := placedWriteCandidates(command, dialect, start, home)
	// Read only for a refused write: it can open the workspace.
	products := sync.OnceValue(func() []string {
		ix, _, _ := declaredPolicies(ctx, deps, checkout, lazyWorkspace(ctx, deps, checkout))
		return ix.Products()
	})
	for _, w := range slices.Concat(candidates, destinations, removed) {
		if target, placed := w.place(home); placed {
			if g := denyOwnBinaryWrite(actingLease, target); g.Decision == verdict.Deny {
				return g.Reason
			}
		}
	}
	for _, candidate := range candidates {
		// A flag (`-p`, `-c`) or stdin's `-` names no file; a file spelled that way is
		// written `./-p`, which still resolves.
		if strings.HasPrefix(candidate.word, "-") {
			continue
		}
		target, placed := candidate.place(home)
		if !placed {
			continue
		}
		rel, inside := workspaceRelative(checkout, target)
		if !inside {
			// Outside, the file-write rules refuse magus's own
			// directories and any other checkout, parent or nested.
			if g := gradeLeasedWrite(ctx, deps, actingLease, target); g.Decision == verdict.Deny {
				return g.Reason
			}
			continue
		}
		redirected := slices.Contains(redirects, candidate.word) || slices.ContainsFunc(destinations, func(o placedWord) bool {
			t, ok := o.place(home)
			return ok && t == target
		})
		declared, byCatchAll := declaredPath(declaring, rel)
		switch {
		case !declared:
			// No lease declares it, so the acting lease's own write paths decide, as for the
			// editor tool. Only a redirect target or an existing file counts: sed's `s/a/b`
			// is spelled like a path. A remove or move is graded below, holder-made files kept.
			if !enrolled || len(me.Paths.Write) == 0 || slices.ContainsFunc(removed, func(o placedWord) bool {
				t, ok := o.place(home)
				return ok && t == target
			}) {
				continue
			}
			// A destination counts too, and Stat follows a symlink.
			if info, err := os.Stat(target); !redirected && (err != nil || !info.Mode().IsRegular()) {
				continue
			}
		case byCatchAll && !redirected && !pathShaped(checkout, rel):
			// A catch-all covers every word, `print(1)` included.
			continue
		}
		// A worker builds its own magus at a product path; no hook runs it.
		if g := gradeLeasedWrite(ctx, deps, actingLease, target); g.Decision == verdict.Deny && !slices.Contains(products(), rel) {
			return g.Reason
		}
	}
	if !enrolled || len(me.Paths.Write) == 0 {
		return ""
	}
	if unread := unreadHandedScripts(command, dialect); len(unread) > 0 {
		return denial{
			Say: fmt.Sprintf("magus workspace: the guard cannot read the script handed to %s; spell it as a literal, as in `sh <<'EOF'`.",
				strings.Join(unread, ", ")),
			Why: fmt.Sprintf("lease-write reads a script a shell or an interpreter runs the way it reads `sh -c '<script>'`, a quoted heredoc included. A script decoded, expanded or computed as the line runs cannot be read before it runs, so it could write anything. `%s` shows what the job holds.", hint.DescribeJob.With(me.ID)),
		}.full()
	}
	if reason := denyPatchOutsideLease(ctx, deps, me, command, dialect, start, home); reason != "" {
		return reason
	}
	if reason := denyPickOutsideLease(ctx, deps, me, command, dialect, start, home); reason != "" {
		return reason
	}
	// A file the holder made since its checkpoint stays its own to remove after a narrowing
	// drops it from the write paths. Ignored files are excluded: a fresh checkout never made one.
	madeByHolder := func(rel string) bool {
		info, err := os.Lstat(filepath.Join(checkout, filepath.FromSlash(rel)))
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
		if _, denied, err := declarationCovering(me.Paths.Deny, rel); err != nil || denied {
			return false
		}
		revision, _ := types.ParseCheckpointToken(cmp.Or(me.Checkpoint, me.ReportedBase))
		res, err := vcs.Resolve(ctx, checkout, "", deps.VCS)
		if revision == "" || err != nil || res.VCS == nil {
			return false
		}
		if ignored, err := res.VCS.IgnoredFiles(ctx, checkout, []string{rel}); err != nil || len(ignored) > 0 {
			return false
		}
		if _, err := res.VCS.FindCommit(ctx, checkout, revision); err != nil {
			return false
		}
		_, err = res.VCS.ReadRevisionFile(ctx, checkout, revision, rel)
		return err != nil
	}
	landings := directoryLandings(command, dialect, start, home, checkout, me)
	for _, operand := range removed {
		target, placed := operand.place(home)
		if !placed {
			continue
		}
		rel, inside := workspaceRelative(checkout, target)
		if !inside {
			continue
		}
		outside, landing := landings[target]
		if !landing {
			outside = reachOutside(checkout, me, rel)
		}
		if outside != "" && (outside != rel || !madeByHolder(rel)) {
			what := outside + " is"
			if outside != rel {
				what = fmt.Sprintf("%s holds %s, which is", rel, outside)
			}
			return denial{
				Say: fmt.Sprintf("magus workspace: %s outside the paths lease %s was given (%s); "+leaseActorClause("widen these write paths"),
					what, me.ID, strings.Join(me.Paths.Write, ", ")),
				Why: fmt.Sprintf("A remove or move writes each path it names, and a directory with everything in it, so every one of them must be inside the write paths lease %s (%s) declared and outside its deny paths. "+
					"`%s` shows what the job holds.\n"+leaseActorWhy,
					me.ID, criteriaLine(me), hint.DescribeJob.With(me.ID)),
			}.full()
		}
	}
	return ""
}

// denyPatchOutsideLease grades each file the line's git apply and patch calls
// write. An unreadable patch is refused: it could write anything. Applying a
// patch file instead costs one call.
func denyPatchOutsideLease(ctx context.Context, deps Dependencies, me jobtypes.Job, command string, d Dialect, start, home string) string {
	writes, unread := patchWrites(command, 0, d, start, home)
	if len(unread) > 0 {
		return denial{
			Say: fmt.Sprintf("magus workspace: the guard cannot read a patch from %s: write the patch to a file, then apply that file in a call of its own.",
				strings.Join(unread, ", ")),
			Why: fmt.Sprintf("The files a patch writes are named only inside it, so lease-write reads it. A pipe from another command, a word the shell expands, and a file the line itself creates cannot be read before the line runs. `%s` shows what the job holds.", hint.DescribeJob.With(me.ID)),
		}.full()
	}
	for _, w := range writes {
		target, placed := w.place(home)
		if !placed {
			continue
		}
		if g := gradeLeasedWrite(ctx, deps, me.ID, target); g.Decision == verdict.Deny {
			return g.Reason
		}
	}
	return ""
}

// denyPickOutsideLease grades each file the line's git cherry-pick calls write,
// so a pick cannot land what the same edit would be refused. A pick it cannot
// list is refused: it could write anything.
func denyPickOutsideLease(ctx context.Context, deps Dependencies, me jobtypes.Job, command string, d Dialect, start, home string) string {
	writes, unread := pickWrites(ctx, command, d, start, home)
	if len(unread) > 0 {
		return denial{
			Say: fmt.Sprintf("magus workspace: the guard cannot list a cherry-pick from %s: make the commit exist first, then pick it by name in a call of its own.",
				strings.Join(unread, ", ")),
			Why: fmt.Sprintf("The files a commit writes are named only by the commit, so lease-write asks git for them before the line runs. A word the shell expands, a commit the line itself makes, and a revision git cannot read cannot be listed then. `%s` shows what the job holds.", hint.DescribeJob.With(me.ID)),
		}.full()
	}
	for _, w := range writes {
		target, placed := w.place(home)
		if !placed {
			continue
		}
		if g := gradeLeasedWrite(ctx, deps, me.ID, target); g.Decision == verdict.Deny {
			return g.Reason
		}
	}
	return ""
}

// reachOutside is the first path at or in rel that me may not write: one outside its write
// paths, or inside its deny paths. "" when every path there is me's. Of a directory only
// the subdirectories that lead to a write path are walked, and a pattern that cannot be
// read ends the walk silently, as every uncertainty here does.
func reachOutside(checkout string, me jobtypes.Job, rel string) string {
	root := filepath.Join(checkout, filepath.FromSlash(rel))
	// Lstat: a remove of a link to a directory removes the link.
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		_, denied, errDeny := declarationCovering(me.Paths.Deny, rel)
		_, mine, errMine := declarationCovering(me.Paths.Write, rel)
		if errDeny != nil || errMine != nil || mine && !denied {
			return ""
		}
		return rel
	}
	outside := ""
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			// WalkDir reports an error only for a directory it could not list.
			return filepath.SkipDir
		}
		under, err := filepath.Rel(root, p)
		if err != nil {
			return filepath.SkipAll
		}
		r := path.Join(rel, filepath.ToSlash(under))
		_, denied, errDeny := declarationCovering(me.Paths.Deny, r)
		_, mine, errMine := declarationCovering(me.Paths.Write, r)
		switch {
		case errDeny != nil || errMine != nil:
			return filepath.SkipAll
		case denied:
		case mine && d.IsDir() && !holdsDeclaredPath(me.Paths.Deny, r):
			return filepath.SkipDir
		case mine:
			return nil
		case d.IsDir() && holdsDeclaredPath(me.Paths.Write, r):
			return nil
		}
		outside = r
		return filepath.SkipAll
	})
	return outside
}

// holdsDeclaredPath reports whether the directory dir holds a path one of decls could name: it is an
// ancestor of a declaration's literal part, or a declaration starts with a pattern.
func holdsDeclaredPath(decls []string, dir string) bool {
	for _, raw := range decls {
		file, _ := jobtypes.SplitClaim(raw)
		var literal []string
		for _, seg := range strings.Split(path.Clean(file), "/") {
			if strings.ContainsAny(seg, "*?[{") {
				break
			}
			literal = append(literal, seg)
		}
		prefix := strings.Join(literal, "/")
		if prefix == "" || dir == "." || strings.HasPrefix(prefix+"/", dir+"/") {
			return true
		}
	}
	return false
}

// declaredPath reports whether any live lease named rel in a boundary, as a path it owns
// or a path it was refused, and whether only a catch-all (`**`) did. A word no plan
// mentions is not treated as a path at all.
func declaredPath(live []jobtypes.Job, rel string) (declared, byCatchAll bool) {
	for _, u := range live {
		for _, decls := range [][]string{u.Paths.Write, u.Paths.Deny} {
			decl, ok, _ := declarationCovering(decls, rel)
			if !ok {
				continue
			}
			if !catchAll(decl) {
				return true, false
			}
			declared = true
		}
	}
	return declared, declared
}

// catchAll reports a declaration that covers every path in the workspace.
func catchAll(decl string) bool {
	file, _ := jobtypes.SplitClaim(decl)
	d := path.Clean(file)
	for {
		trimmed := strings.TrimSuffix(strings.TrimSuffix(d, "/**"), "/*")
		if trimmed == d {
			break
		}
		d = trimmed
	}
	return d == "**" || d == "*"
}

// pathShaped reports a word that reads as a file: one that exists, or one spelled in
// file-name characters with a separator or an extension. `hello`, `600` and `print(1)`
// are not; `notes.txt` and `out/log` are. A new bare name (`touch build`) is missed,
// failing open like every other uncertainty here.
func pathShaped(workspace, rel string) bool {
	if _, err := os.Lstat(filepath.Join(workspace, filepath.FromSlash(rel))); err == nil {
		return true
	}
	if !strings.ContainsAny(rel, "./") || strings.Trim(rel, "0123456789.") == "" {
		return false
	}
	return !strings.ContainsFunc(rel, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("._-/~@+,%:", r)
	})
}
