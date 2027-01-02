package guard

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/buildinfo"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// The sides a verdict can be decided by, recorded on the trail so a deny links to the
// policy that produced it.
const (
	decidedByBuiltin  = "builtin"
	decidedByWorktree = "worktree"
	// decidedByApproved is the approved sources' rule. HEAD is what approves today; the
	// name is the role, so a pinned approval replaces HEAD without renaming the record.
	decidedByApproved = "approved"
)

// decidedByJoin joins the sides that together reached a verdict, such as a built-in advice
// a workspace rule added to.
const decidedByJoin = "+"

// ruleCall is one side's workspace rule bound to the request it judges.
type ruleCall func(ctx context.Context) (verdict.Verdict, error)

// functionSeam names one function-valued workspace rule for what the guard tells a reader.
type functionSeam string

const (
	seamSpawn   functionSeam = "spawn"
	seamCommand functionSeam = "command"
	seamWrite   functionSeam = "write"
	seamSession functionSeam = "session"
)

func (s functionSeam) member() string { return `magus\guard.` + string(s) }

// rulesAnswer is what a workspace's function rule said about one call.
type rulesAnswer struct {
	answer verdict.Verdict
	// by is the side whose answer stands, "" when none tightened anything.
	by string
	// answered are the sides whose rule ran and answered, in the order asked.
	answered []string
	// failures are the sides that judged nothing, and why.
	failures []recorder.RuleFailure
	// lapse is the first phase that ran out of its share of the hook's deadline, nil when
	// every phase answered in time. denyLapse decides what it costs the call.
	lapse *ruleLapse
	// approvedRuleless is true when the approved side resolved in time to no rule: nothing
	// pending differs from what the working tree loaded, the approved sources register
	// none, or there is no approval authority.
	approvedRuleless bool
	// approvedDeclaresNone is the narrower answer: the approved magusfile was read and
	// evaluated, and it registers nothing on any seam.
	approvedDeclaresNone bool
	// dryRun is whether the judgment grades a call ahead of time, which words a lapse.
	dryRun bool
	// unloaded is true when the working tree failed to load and the approved side yielded
	// no rule either, so no policy was read at all. A side that loaded and then raised is
	// not unloaded: it is in raised, for denyRaised.
	unloaded bool
	// raised are the sides whose rule ran and returned an error.
	raised []recorder.RuleFailure
	// unresolved is why the approved side's rule could not be resolved, nil when it
	// resolved or ran out of time, for denyUnresolved.
	unresolved error
	// loadFailure is why the working tree did not load, for denyUnloaded to tell a binary
	// older than the tree from a typo.
	loadFailure error
	// judge is the binary judging the call, for the stale-binary deny to name and date.
	judge judgeIdentity
	// rule is the built-in rule denyUnloaded refused under, "" when the answer is the
	// workspace rule's own.
	rule denyRuleName
	// next is the command denyUnloaded's deny serves, nil for none.
	next []types.NextStep
	// log is the judgment's phase log, where denyLapse records its deny.
	log *phaseLog
}

// askWorkspaceRules runs the approved rule and the working-tree rule and keeps the
// stricter answer. An uncommitted edit that tightens applies at once; one that loosens has
// no effect until it is approved.
//
// resolveApproved answers the approved side's rule, nil when it registers none; it is nil
// itself when the workspace has no approval authority wired. The approved side is asked on
// every call, since only it can say whether it has a rule: the working tree may have
// deleted its twin, or failed to load. It is asked first, so a working-tree rule that loops
// cannot spend the time it needs.
//
// Each phase waits until ctx's deadline less judgeReserve, or completes
// when ctx has none. One
// that runs out, a rule load deps reports lapsed, or a job store read that ran out
// (withJobStoreRows) is the answer's lapse, for denyLapse
// to judge. A rule that raises is in raised, for denyRaised. Any other failure contributes
// nothing and is reported: the built-ins still apply and the agent is not bricked by a typo
// in the magusfile. No side loading at all is reported as unloaded, for denyUnloaded.
func askWorkspaceRules(ctx context.Context, seam functionSeam, deps Dependencies, resolveApproved func(context.Context) (ruleCall, error), worktree ruleCall) rulesAnswer {
	log := judgmentPhases(ctx)
	ctx, user := withUserAnswer(ctx)
	out := rulesAnswer{loadFailure: config.WithRunningVersion(deps.LoadFailure, deps.BinaryVersion), dryRun: isDryRun(ctx), log: log}
	if deps.LoadFailure != nil {
		commit, _ := buildinfo.Commit()
		out.judge = judgeIdentity{path: deps.Binary, commit: commit}
	}
	lapsed := func(l ruleLapse) {
		out.failures = append(out.failures, recorder.RuleFailure{Side: l.side, Error: l.failure()})
		if out.lapse == nil {
			out.lapse = &l
		}
	}
	switch {
	case deps.RuleLoad.Lapsed:
		lapsed(ruleLapse{
			side: decidedByWorktree, budget: time.Duration(deps.RuleLoad.BudgetMs) * time.Millisecond,
			said: lapseWording{"loading this workspace's guard rules", "finish"}, failed: lapseWording{"the magusfile", "load"},
		})
	case deps.LoadFailure != nil:
		out.failures = append(out.failures, recorder.RuleFailure{Side: decidedByWorktree, Error: "the magusfile failed to load: " + deps.LoadFailure.Error()})
	}
	// The lease rules read the job store, and one that could not be read in time judged
	// nothing.
	if p, ok := log.lapsedPhase(phaseJobRows); ok {
		lapsed(ruleLapse{
			side: decidedByBuiltin, budget: time.Duration(p.BudgetMs) * time.Millisecond,
			said: lapseWording{"reading the job store", "finish"}, failed: lapseWording{"the job store", "answer"},
		})
	}
	ask := func(by, phase string, rule ruleCall) {
		log.begin(phase)
		budget, bounded := untilReserve(ctx)
		if out.answer.Decision == verdict.Deny {
			return
		}
		lapse := ruleLapse{side: by, budget: budget, said: lapseWording{"the " + sideName(seam, by), "answer"}, failed: lapseWording{"the rule", "answer"}}
		if bounded && budget == 0 {
			lapsed(lapse)
			return
		}
		callCtx, cancel := phaseContext(ctx, budget, bounded)
		start := time.Now()
		got, err := rule(callCtx)
		expired := err != nil && errors.Is(callCtx.Err(), context.DeadlineExceeded)
		cancel()
		log.record(timedPhase(phase, time.Since(start), budget, expired))
		if by == decidedByWorktree && user.wrapped && !user.workspace {
			return
		}
		switch {
		case expired:
			lapsed(lapse)
			return
		case err != nil:
			f := recorder.RuleFailure{Side: by, Error: "the rule failed: " + err.Error()}
			out.failures = append(out.failures, f)
			out.raised = append(out.raised, f)
			return
		}
		out.answered = append(out.answered, by)
		merged := verdict.Stricter(out.answer, got)
		if merged.Decision != out.answer.Decision {
			out.by = by
		}
		out.answer = merged
	}
	approvedLoaded := false
	if resolveApproved != nil {
		log.begin(phaseApprovedResolve)
		budget, bounded := untilReserve(ctx)
		var rule ruleCall
		var err error
		expired := bounded && budget == 0
		if !expired {
			resolveCtx, cancel := phaseContext(ctx, budget, bounded)
			start := time.Now()
			rule, err = resolveApproved(resolveCtx)
			expired = errors.Is(resolveCtx.Err(), context.DeadlineExceeded)
			cancel()
			log.record(timedPhase(phaseApprovedResolve, time.Since(start), budget, expired && (err != nil || rule == nil)))
		}
		if errors.Is(err, errApprovedRuleless) {
			err = nil
			out.approvedDeclaresNone = !expired
		}
		out.approvedRuleless = err == nil && rule == nil && !expired
		if err == nil && rule != nil {
			approvedLoaded = true
			ask(decidedByApproved, phaseApprovedRule, rule)
		} else {
			switch {
			case expired:
				// "No rule" read under an expired deadline may be a read that failed, since
				// the approved state reports an absent file and a failed read alike.
				lapsed(ruleLapse{
					side: decidedByApproved, budget: budget,
					said:   lapseWording{"resolving the " + sideName(seam, decidedByApproved), "finish"},
					failed: lapseWording{"resolving the rule", "finish"},
				})
			case err != nil:
				out.unresolved = err
				out.failures = append(out.failures, recorder.RuleFailure{Side: decidedByApproved, Error: "the rule could not be resolved: " + err.Error()})
			}
		}
	}
	if worktree != nil {
		ask(decidedByWorktree, phaseWorktreeRule, worktree)
	}
	out.mergeUser(user)
	out.unloaded = deps.LoadFailure != nil && !approvedLoaded && (worktree == nil || user.wrapped && !user.workspace)
	return out
}

// mergeUser adds the person's answer as its own side, after the workspace's, so a deny
// both reach stays the workspace's.
func (a *rulesAnswer) mergeUser(u *userAnswer) {
	if !u.asked {
		return
	}
	a.answered = append(a.answered, decidedByUser)
	merged := verdict.Stricter(a.answer, u.answer)
	if merged.Decision != a.answer.Decision {
		a.by = decidedByUser
	} else {
		merged.Rule = a.answer.Rule
	}
	a.answer = merged
}

// phaseContext bounds ctx to budget for a bounded phase and leaves it as it is otherwise.
func phaseContext(ctx context.Context, budget time.Duration, bounded bool) (context.Context, context.CancelFunc) {
	if !bounded {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, budget)
}

// approvedAnswered reports whether the approved side's rule ran and answered, which also
// means none of its phases ran out of time.
func (a rulesAnswer) approvedAnswered() bool {
	return slices.Contains(a.answered, decidedByApproved)
}

// denyShort denies a call whose judgment fell short: a lapse, no side loaded, an
// unresolved approved side or a raised rule. A commit of a tree that does not load is
// denied too. Reports whether it denied.
func (a *rulesAnswer) denyShort(ctx context.Context, call func() judgedCall, at location) bool {
	call = sync.OnceValue(call)
	switch {
	case a.lapse != nil:
		return denyLapse(a, call())
	case a.unloaded:
		if denyUnloaded(ctx, a, call(), at) {
			return true
		}
	case a.unresolved != nil && denyUnresolved(ctx, a, call(), at):
		return true
	case len(a.raised) > 0:
		return denyRaised(a, call())
	}
	return a.loadFailure != nil && denyUnloadableCommit(ctx, a, call(), at)
}

// denyRaised turns asked into a deny when a command rule raised and the call is a gated
// verb or a commit, the calls that land a change, and reports whether it denied. Any other
// call, a spawn or a write included, stands on what answered, with the note naming the raise.
func denyRaised(asked *rulesAnswer, call judgedCall) bool {
	if len(asked.raised) == 0 || asked.answer.Decision == verdict.Deny || call.seam != seamCommand {
		return false
	}
	verb := cmp.Or(call.verb, commitVerb(call.command, call.dialect))
	if verb == "" {
		return false
	}
	asked.answer = verdict.Verdict{Decision: verdict.Deny, Reason: raisedDenial(verb, call.seam, asked.raised).full()}
	asked.rule, asked.by = denyRulePolicyUnloaded, decidedByBuiltin
	return true
}

// denyUnresolved denies a call that changes state while the approved side could not be
// resolved, and reports whether it did. A cherry-pick of commits is held too, since it
// moves the approved side to a tree written elsewhere.
func denyUnresolved(ctx context.Context, asked *rulesAnswer, call judgedCall, at location) bool {
	changes := call.changes || call.seam == seamCommand && picksCommits(call.command, call.dialect)
	if asked.unresolved == nil || asked.answer.Decision == verdict.Deny || !changes || call.guardSource {
		return false
	}
	if call.lease != "" {
		skew, err := judgedContract(ctx, at, call.lease, at.workspace)
		if err == nil && currentTreeAtOtherAuthority(at.workspace, skew) {
			if endsRow(call.command, call.dialect, call.lease) {
				return false
			}
			asked.answer = verdict.Verdict{Decision: verdict.Deny, Reason: authorityRecovery(ctx, at, call.lease, skew.Revision).full()}
			asked.rule, asked.by, asked.next = denyRuleStaleBinary, decidedByBuiltin, nil
			return true
		}
	}
	fix := binaryRemedy(ctx, ownSourceRoot(at.workspace), at.workspace, call.lease, call.builds)
	asked.answer = verdict.Verdict{Decision: verdict.Deny, Reason: unresolvedDenial(call, asked.unresolved, fix).full()}
	asked.rule, asked.by = denyRulePolicyUnloaded, decidedByBuiltin
	asked.next = fix.next(ctx, asked.rule)
	return true
}

// unresolvedDenial is the deny while the committed guard policy does not load with this
// binary. It is resolved again on every call, so an error that passes holds no later call.
func unresolvedDenial(call judgedCall, err error, fix binaryFix) denial {
	if call.seam == seamCommand && call.verb == "" {
		call.what = cmp.Or(commitVerb(call.command, call.dialect), call.what)
	}
	var why strings.Builder
	fmt.Fprintf(&why, "%s changes state, and the committed guard policy that would judge it could not be resolved:\n  %s: %s", call.what, decidedByApproved, err)
	why.WriteString("\nThe working tree's policy cannot loosen what the committed one holds, so commits, pushes, cherry-picks of commits and every other call that changes state wait for it. " +
		"The guard resolves the committed policy again on every call, so an error that passes holds no later call." +
		"\nAn agent still has these repairs: the checkout.bootstrap script, when this binary is older than the committed policy; " +
		"`git revert` or `git reset --keep` of the unpushed commit that broke it; `git reset --keep` to a job's checkpoint; " +
		"and `--abort` of a stopped cherry-pick, merge or rebase. Reads, `git status`, edits to the policy's own sources and writes outside any workspace also run." +
		"\nA new fix to a committed policy is a person's commit: committing it moves the approved side, so the guard holds it for an agent.")
	if fix.why != "" {
		why.WriteString("\n" + fix.why)
	}
	return denial{
		Say: fmt.Sprintf("%s waits until the committed guard policy loads with this binary; %s.", call.what, fix.say),
		Why: why.String(),
	}
}

// commitVerb names, in backticks, the first program on the line that records a commit,
// "" for none.
func commitVerb(command string, d Dialect) string {
	cmds, ok := ParseCommandsDialect(command, d)
	if !ok {
		return ""
	}
	for _, c := range cmds {
		if recordsCommit(c) {
			sub, _ := vcsSubcommand(c)
			return fmt.Sprintf("`%s %s`", c.Name, sub)
		}
	}
	return ""
}

// raisedDenial is the deny for a gated call while a rule of seam raises: the rule judged
// nothing, so the built-ins alone would pass the call it exists to judge.
func raisedDenial(verb string, seam functionSeam, raised []recorder.RuleFailure) denial {
	lines := failureLines(raised)
	var why strings.Builder
	fmt.Fprintf(&why, "The workspace %s rule raised, so it judged nothing:", seam.member())
	for _, l := range lines {
		why.WriteString("\n  " + l)
	}
	held := gatedCalls(seam)
	if seam == seamCommand {
		held = "commits, " + held
	}
	fmt.Fprintf(&why, "\nThat rule judges %s, so these wait until it answers; every other call runs on the built-in rules with a note.", held)
	return denial{
		Say: fmt.Sprintf("%s waits until the workspace %s rule stops raising; fix the error it names: %s", verb, seam.member(), lines[0]),
		Why: why.String(),
	}
}

// denyLapse turns asked into a not-judged refusal when a phase of the judgment ran out of
// time, and reports whether it did. A rule's own deny stands.
func denyLapse(asked *rulesAnswer, call judgedCall) bool {
	if asked.lapse == nil || asked.answer.Decision == verdict.Deny {
		return false
	}
	if asked.log != nil {
		asked.lapse.slowest = asked.log.slowestCall(time.Since(asked.log.start))
	}
	asked.answer = verdict.Verdict{Decision: verdict.Deny, Reason: lapseReason(call, *asked.lapse, asked.dryRun)}
	asked.by = asked.lapse.side
	asked.log.markLapseDenied()
	return true
}

// judgedCall is one call whose policy did not load, as the three seams describe it.
type judgedCall struct {
	seam functionSeam
	// verb names, in backticks, the call the last loaded policy held back: a push, a merge,
	// a magus verb that writes shared state. "" for one the rule's absence may pass.
	verb string
	// changes is whether the call changes state: a file write, a spawn, or a shell line
	// that neither reads only nor is the fix.
	changes bool
	// what names the call in the deny.
	what string
	// lease is the acting lease, "" for the orchestrator or a person.
	lease string
	// builds is whether the caller builds this checkout's binary: the root, or the
	// checkout's integrator.
	builds bool
	// command and dialect are a command call's shell line, for loadRestore.
	command string
	dialect Dialect
	// path is a write call's target, for loadRestore.
	path string
	// guardSource is a write to a file the policy load reads, the fix for a policy that
	// fails on its own error.
	guardSource bool
	// policyNote says how a command call's target policies were read when the knowledge
	// store's record could not answer, "" when it did or the line runs no target.
	policyNote string
	// judge is the binary judging the call, zero when the caller does not know it.
	judge judgeIdentity
}

// judgeIdentity is the running magus: its path and the commit it was built from,
// "unknown" when nothing stamped one.
type judgeIdentity struct{ path, commit string }

// denyUnloaded turns asked into a deny when no side of the policy loaded, and reports
// whether it denied.
//
// Misconfiguration is an error: the rules that judge these calls are not running. Three
// cases deny; reads and the fix still pass on the built-ins, so the fix stays runnable.
//
// The binary judging the call cannot read the tree (older than it, or the checkout has no
// ./magus): every call that changes state is denied, and it needs no record of an earlier
// load, because a fresh worktree has none and is where this happens. The magusfile visibly
// registering a guard rule is enough. A call that puts back a file the load error names
// (loadRestore) is advised instead, since the load cannot recover otherwise.
//
// Otherwise every call that changes state is denied, whether or not a rule is
// on record. A gated verb gets unloadedDenial and the rest brokenPolicyDenial.
// An edit of a policy source passes, as that is the fix.
func denyUnloaded(ctx context.Context, asked *rulesAnswer, call judgedCall, at location) bool {
	if !asked.unloaded || asked.answer.Decision == verdict.Deny {
		return false
	}
	if passesRuleless(ctx, asked, call, at) {
		return false
	}
	own := ownSourceRoot(at.workspace)
	recorded := recordedRule(at.cacheDir, call.seam)
	unknown := !policyRecorded(at.cacheDir)
	cause := unloadCause(ctx, asked.loadFailure, at, call.lease)
	guarded := call.changes
	holds := guarded && cause != unloadNone
	// passesRuleless has refused this repair, so being a policy source does not pass it.
	repair := isLoadRepair(ctx)
	broken := guarded && cause == unloadNone && (repair || !call.guardSource)
	if holds || broken {
		if why := loadRestore(call, asked.loadFailure, at); why != "" {
			asked.answer = verdict.Verdict{Decision: verdict.Advise, Reason: why}
			asked.rule, asked.by = denyRuleStaleBinary, decidedByBuiltin
			return false
		}
	}
	var d denial
	switch {
	case holds:
		if cause == unloadStale && call.lease != "" {
			skew, err := judgedContract(ctx, at, call.lease, at.workspace)
			if err == nil && currentTreeAtOtherAuthority(at.workspace, skew) {
				if endsRow(call.command, call.dialect, call.lease) {
					return false
				}
				d = authorityRecovery(ctx, at, call.lease, skew.Revision)
				asked.answer = verdict.Verdict{Decision: verdict.Deny, Reason: d.full()}
				asked.rule, asked.by, asked.next = denyRuleStaleBinary, decidedByBuiltin, nil
				return true
			}
		}
		call.judge = asked.judge
		d, asked.rule = staleBinaryDenial(ctx, call, cause, failureLines(asked.failures), own, at.workspace), denyRuleStaleBinary
	case call.verb != "" && (recorded || unknown):
		broken = false
		d, asked.rule = unloadedDenial(ctx, call, asked.failures, own, recorded, at.workspace), denyRulePolicyUnloaded
	case broken && repair:
		asked.rule = denyRulePolicyUnloaded
		d = denial{
			Say: fmt.Sprintf("splice cannot repair a guard policy that may hold an uncommitted rule; a person fixes this: %s", loadFix(asked.loadFailure, at.workspace)),
			Why: fmt.Sprintf("Splice repairs a policy when a committed write rule loads to judge the edit, or when the policy declared no rule both in the commit and when it last loaded here:\n  %s",
				strings.Join(failureLines(asked.failures), "\n  ")),
		}
	case broken:
		d, asked.rule = brokenPolicyDenial(call, loadFix(asked.loadFailure, at.workspace), failureLines(asked.failures)), denyRulePolicyUnloaded
	default:
		return false
	}
	// One string, verdict first: verdictParts splits it again when the deny is worded.
	asked.answer = verdict.Verdict{Decision: verdict.Deny, Reason: d.full()}
	if !broken {
		asked.next = binaryRemedy(ctx, own, at.workspace, call.lease, call.builds).next(ctx, asked.rule)
	}
	asked.by = decidedByBuiltin
	return true
}

// passesRuleless passes the repair of a broken tree that hides no policy: neither the
// approved magusfile nor the last one loaded declares a rule. Any other call waits, since
// built-in rules that open the workspace are silent now.
func passesRuleless(ctx context.Context, asked *rulesAnswer, call judgedCall, at location) bool {
	// A dry run's at holds a copy of the session's state, without the policy record.
	if live, ok := ctx.Value(locationKey{}).(location); ok {
		at = live
	}
	if !asked.approvedDeclaresNone || !recordedRuleless(at) {
		return false
	}
	if call.seam == seamWrite {
		return isLoadRepair(ctx)
	}
	// EditGrader grades a script's writes, but no process it starts. Only programs no
	// commit reviewed are read for one, and not the modules they import.
	if call.seam != seamCommand || len(measureBuzz(call.command, call.dialect, at, cmp.Or(at.dir, at.workspace)).spawns) > 0 {
		return false
	}
	return lineWithin(call.command, call.dialect, func(args []string) bool {
		words := magusSubcommandWords(args)
		return magusReadOnly(args) || len(words) > 0 && words[0] == "buzz"
	})
}

// isLoadRepair reports a write EditGrader marked with loadRepairKey.
func isLoadRepair(ctx context.Context) bool {
	repair, _ := ctx.Value(loadRepairKey{}).(bool)
	return repair
}

// brokenPolicyDenial is the deny for a call that changes state while the guard policy
// fails on its own error, which no other binary fixes. fix is what loadFix says to repair.
func brokenPolicyDenial(call judgedCall, fix string, failures []string) denial {
	say := fmt.Sprintf("this workspace's guard policy does not load, so %s waits until it does; fix this with splice: %s", call.what, fix)
	var why strings.Builder
	why.WriteString("The guard policy that judges this call failed to load:")
	for _, f := range failures {
		why.WriteString("\n  " + f)
	}
	why.WriteString("\nThe built-in rules alone are not the policy this workspace declared, so state-changing calls wait for it. " +
		"Reads, `git status`, edits to the files the policy load reads, writes outside any workspace, " +
		"VCS recovery (`--abort` or `--continue`) and a rebuild of ./magus still run.")
	return denial{Say: say, Why: why.String()}
}

// failureLines renders each failure as the side and the head of its error. An error
// annotated as stale carries the generic fix after a blank line, and the deny states the
// fix for the caller itself.
func failureLines(failures []recorder.RuleFailure) []string {
	out := make([]string, len(failures))
	for i, f := range failures {
		head, _, _ := strings.Cut(f.Error, "\n\n")
		out[i] = fmt.Sprintf("%s: %s", f.Side, head)
	}
	return out
}

// unloadedDenial is the deny for a gated verb while the policy does not load. recorded is
// whether the last policy that loaded registered seam's rule; false means no policy is on
// record here. own is a checkout of magus itself, where the fix is a rebuild of ./magus.
func unloadedDenial(ctx context.Context, call judgedCall, failures []recorder.RuleFailure, own, recorded bool, root string) denial {
	hasBinary := hasMagusBinary(root)
	fix := binaryRemedy(ctx, own, root, call.lease, call.builds)
	var why strings.Builder
	if recorded {
		fmt.Fprintf(&why, "This workspace registered a %s rule the last time it loaded, and now neither the working tree nor its approved copy loads:", call.seam.member())
	} else {
		fmt.Fprintf(&why, "No policy of this workspace is on record as loading here, so nothing says it has no %s rule, and neither the working tree nor its approved copy loads:", call.seam.member())
	}
	for _, f := range failures {
		fmt.Fprintf(&why, "\n  %s: %s", f.Side, f.Error)
	}
	fmt.Fprintf(&why, "\nThat rule judges %s, so these wait until it loads; every other call still runs on the built-in rules.", gatedCalls(call.seam))
	switch {
	case call.lease == "" && own && hasBinary:
		why.WriteString("\nThe likeliest cause is a ./magus older than the tree.")
	case call.lease == "" && !own:
		why.WriteString("\nThe likeliest cause is a magus older than this workspace's magusfile, or an error in it.")
	}
	if fix.why != "" {
		why.WriteString("\n" + fix.why)
	}
	return denial{Say: fmt.Sprintf("%s waits for this workspace's guard policy to load; %s.", call.verb, fix.say), Why: why.String()}
}

// policyRecorded reports whether this cache holds a record of any policy loading.
func policyRecorded(cacheDir string) bool {
	if cacheDir == "" {
		return false
	}
	_, ok := readPolicyMarker(filepath.Join(cacheDir, policyMarkerFile))
	return ok
}

// gatedCalls words what denyUnloaded holds back on seam.
func gatedCalls(seam functionSeam) string {
	if seam == seamSpawn {
		return "subagent spawns"
	}
	return "pushes, pull request merges and magus verbs that write shared state"
}

// applyWorkspaceAnswer merges a workspace rule's answer into the built-in verdict, which
// decided names the side of. Strengthen only: a deny replaces whatever stood, an ask
// replaces anything short of a deny, an advise fills a defer or is added to a built-in
// advice, and a defer changes nothing. An answer's hint follows its reason. An advise on a built-in ask is dropped, as every
// notice is on an ask. A deny denyUnloaded made is
// filed under its own built-in rule, with its next left unserved for the caller's shapeDeny
// to grade.
//
// seamRule is what an unnamed answer reports under; a named one reports as
// workspace:<name>, the id magus\guard.shell rules already carry.
func applyWorkspaceAnswer(judged verdict.Judgment, decided string, asked rulesAnswer, seamRule string) (verdict.Judgment, string) {
	answer := asked.answer
	rule := seamRule
	switch {
	case asked.rule != "":
		rule = string(asked.rule)
	case strings.HasPrefix(answer.Rule, userRulePrefix):
		rule = answer.Rule
	case answer.Rule != "":
		rule = workspaceShellPrefix + answer.Rule
	}
	switch {
	case answer.Decision == verdict.Deny:
		return verdict.Judgment{APIVersion: judged.APIVersion, Decision: verdict.Deny, Reason: withHint(answer.Reason, answer.Hint), Rule: rule, Lease: judged.Lease, NextSteps: remedies(asked.next)}, asked.by
	case answer.Decision == verdict.Ask && judged.Decision != verdict.Deny:
		return verdict.Judgment{APIVersion: judged.APIVersion, Decision: verdict.Ask, Reason: withHint(answer.Reason, answer.Hint), Rule: rule, Lease: judged.Lease}, asked.by
	case answer.Decision == verdict.Advise && judged.Decision == verdict.Defer:
		return verdict.Judgment{APIVersion: judged.APIVersion, Decision: verdict.Advise, Context: withHint(answer.Reason, answer.Hint), Rule: rule, Lease: judged.Lease}, asked.by
	case answer.Decision == verdict.Advise && judged.Decision == verdict.Advise:
		// The built-in advice keeps its rule; the workspace's is added, never dropped.
		judged.Context += "\n\n" + withHint(answer.Reason, answer.Hint)
		return judged, fmt.Sprintf("%s%s%s", decided, decidedByJoin, asked.by)
	}
	return judged, decided
}

// withHint is a workspace rule's text with its hint, the fix, as its own paragraph.
func withHint(text, hint string) string {
	if hint == "" {
		return text
	}
	return fmt.Sprintf("%s\n\n%s", text, hint)
}

// applyRuleFailureNote adds the note that a workspace rule judged nothing to every
// verdict: a deny or an ask reached with a rule missing must say it was judged short.
func applyRuleFailureNote(judged verdict.Judgment, note string, kind hint.MarkerKind) verdict.Judgment {
	switch {
	case note == "":
	case judged.Decision == verdict.Deny || judged.Decision == verdict.Ask:
		judged.Reason += "\n\n" + note
	case judged.Decision == verdict.Advise:
		judged.Context += "\n\n" + note
	default:
		judged.Decision, judged.Context, judged.Rule = verdict.Advise, note, string(kind)
	}
	return judged
}

// sideName words one side of a seam for a reader.
func sideName(seam functionSeam, side string) string {
	switch side {
	case decidedByApproved:
		return fmt.Sprintf("approved %s rule", seam.member())
	case decidedByUser:
		return fmt.Sprintf("%s rule of your own %s", seam.member(), userPolicyKey)
	default:
		return fmt.Sprintf("working tree's %s rule", seam.member())
	}
}

// ruleFailureReport is what ruleFailureNote tells: the rules of one seam that could not judge a
// call, and the ones that did.
type ruleFailureReport struct {
	gate       hint.Gate
	seam       functionSeam
	failures   []recorder.RuleFailure
	answered   []string
	toldInFull bool
	host       string
	// judging builds the line naming the magus that judged the call. It is read only when a
	// rule failed, since it stats the checkout.
	judging func() string
	// lead names a failure outside either policy copy, which must be repeated while a rule
	// is degraded so the reader knows how to repair it.
	lead string
}

// ruleFailureNote names the rules that ran. A failure is told in full once per session for
// each judging binary and error. A repeat is one line and a ref to the first.
func ruleFailureNote(ctx context.Context, r ruleFailureReport) string {
	if len(r.failures) == 0 {
		return ""
	}
	lead := r.lead
	if lead != "" {
		lead += "\n\n"
	}
	applied := []string{"the built-in rules"}
	for _, by := range r.answered {
		applied = append(applied, "the "+sideName(r.seam, by))
	}
	appliedNames := strings.Join(applied, " and ")
	body := failureSentences(r.seam, r.failures)
	if r.judging != nil {
		if judged := r.judging(); judged != "" {
			body += "\n\n" + judged
		}
	}
	full := fmt.Sprintf("%s%s\n\nOnly %s applied to this %s.", lead, body, appliedNames, string(r.seam))
	if lead != "" || r.toldInFull || r.gate.CacheDir() == "" {
		return full
	}
	sum := sha256.Sum256([]byte(body))
	if !r.gate.MarkFired(hint.MarkerKind("load-notice-" + hex.EncodeToString(sum[:8]))) {
		return full
	}
	repeat := fmt.Sprintf("Judged nothing again, for the reason and by the magus the first notice this session gave. Only %s applied to this %s.", appliedNames, string(r.seam))
	if ref := storeVerdict(ctx, r.gate.CacheDir(), full); ref != "" {
		next := hint.NextForDenial(ref)
		hint.AppendServedNext(r.gate.CacheDir(), []types.NextStep{next})
		repeat += "\ndetails: " + next.Run
	}
	return repeat
}

// failureSentences says what failed. Sides that failed with one error are named together
// and the error is printed once.
func failureSentences(seam functionSeam, failures []recorder.RuleFailure) string {
	shared := sharedErrorTail(failures)
	if shared == "" {
		out := make([]string, len(failures))
		for i, f := range failures {
			out[i] = fmt.Sprintf("The %s judged nothing: %s", sideName(seam, f.Side), f.Error)
		}
		return strings.Join(out, "\n\n")
	}
	out := []string{fmt.Sprintf("The %s judged nothing: %s", sideName(seam, failures[0].Side), shared)}
	for _, f := range failures[1:] {
		out = append(out, fmt.Sprintf("The %s judged nothing: the same error.", sideName(seam, f.Side)))
	}
	return strings.Join(out, "\n\n")
}

// minSharedError keeps two failures that only end alike from being folded into one.
const minSharedError = 40

// sharedErrorTail is the error every failure ends with, from a word boundary. It is ""
// for a single failure or for failures sharing under minSharedError bytes.
func sharedErrorTail(failures []recorder.RuleFailure) string {
	if len(failures) < 2 {
		return ""
	}
	tail := strings.TrimSpace(failures[0].Error)
	for _, f := range failures[1:] {
		e := strings.TrimSpace(f.Error)
		n := 0
		for n < len(tail) && n < len(e) && tail[len(tail)-1-n] == e[len(e)-1-n] {
			n++
		}
		tail = tail[len(tail)-n:]
	}
	if i := strings.IndexAny(tail, " \n"); i > 0 {
		tail = tail[i:]
	}
	tail = strings.TrimLeft(tail, ": \n")
	if len(tail) < minSharedError {
		return ""
	}
	return tail
}

// judgingBinary is what is known about the magus that judged a call, told by String.
type judgingBinary struct {
	path, version string
	// root is the checkout's workspace root, "" when the call is outside one.
	root      string
	hasBinary bool
	// same reports that path is the checkout's own ./magus.
	same bool
	// stale is a failed load under another contract; fix is then the remedy.
	stale bool
	fix   string
}

// judgingBinaryNote names the magus that judged the call and how it relates to the
// checkout's own ./magus, with the fix when the load failure is the binary being older than
// the tree. "" when the judge's path is unknown, which a caller outside the CLI leaves unset.
func judgingBinaryNote(ctx context.Context, deps Dependencies, at location, loadFailure error, lease string) string {
	if deps.Binary == "" {
		return ""
	}
	j := judgingBinary{path: deps.Binary, version: deps.BinaryVersion, root: at.workspace}
	if j.root != "" {
		j.hasBinary = hasMagusBinary(j.root)
		if j.hasBinary {
			a, errA := os.Stat(deps.Binary)
			b, errB := os.Stat(filepath.Join(j.root, "magus"))
			j.same = errA == nil && errB == nil && os.SameFile(a, b)
		}
		if unloadCause(ctx, loadFailure, at, lease) == unloadStale {
			j.stale = true
			j.fix = binaryRemedy(ctx, ownSourceRoot(j.root), j.root, lease, false).say
		}
	}
	return j.String()
}

func (j judgingBinary) String() string {
	who := "Judged by " + j.path
	if j.version != "" {
		who += fmt.Sprintf(" (%s)", j.version)
	}
	if j.root == "" {
		return who + "."
	}
	switch {
	case !j.hasBinary:
		who += "; this checkout has no ./magus."
	case j.same:
		who += ", this checkout's ./magus."
	default:
		who += ", which is not this checkout's ./magus."
	}
	switch {
	case !j.stale && j.hasBinary && j.same:
		return who + " It is current: the working tree's magusfile does not load, and the error is the magusfile's own."
	case !j.stale:
		return who
	case j.hasBinary && !j.same:
		return fmt.Sprintf("%s It was built from another contract than the tree carries: the hook uses ./magus when the call runs inside this checkout and ./magus is executable. Otherwise %s.", who, j.fix)
	}
	return fmt.Sprintf("%s It was built from another contract than the tree carries. Fix: %s.", who, j.fix)
}
