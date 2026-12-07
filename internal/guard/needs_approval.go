package guard

import (
	"context"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/config"
	configgen "github.com/egladman/magus/internal/config/gen"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// denyRuleNeedsApproval names the verdict on a run reaching a target the workspace declares
// needs_approval.
const denyRuleNeedsApproval denyRuleName = "needs-approval"

// needsApprovalPair is one needs_approval target a run reaches.
type needsApprovalPair struct {
	project, target, reason string
	skipCache               bool

	// composed is a target some run reaches through another target's ctx.needs chain
	// rather than by naming it.
	composed bool
	// unread is a target an unreadable run may reach: an MCP client script that computes
	// its magus\run argv, or does not parse.
	unread bool
}

func (p needsApprovalPair) ref() string { return fmt.Sprintf("%s:%s", p.project, p.target) }

// gradeNeedsApproval is the verdict on command's magus runs. It denies a chain reaching a
// needs_approval target and a leased worker naming one. It asks for an unbound session
// naming one. lapsed marks a deny from a timed-out policy read.
func gradeNeedsApproval(ctx context.Context, deps Dependencies, actingLease, command string) (decision verdict.Decision, reason string, lapsed bool) {
	cmds, ok := ParseCommands(command)
	if !ok {
		return "", "", false
	}
	var runs []targetRun
	for _, c := range cmds {
		if r, ok := parseTargetRun(c); ok {
			runs = append(runs, r)
		}
	}
	if len(runs) == 0 {
		return "", "", false
	}
	at := hookLocation(ctx, deps)
	pairs, note := needsApprovalReach(ctx, deps, at.workspace, lazyWorkspace(ctx, deps, at.workspace), runs)
	if len(pairs) == 0 {
		// Reaching nothing is not an answer when the read ran out of time.
		if log := judgmentPhases(ctx); note == policyUnreadNote && (log.lapsed(phaseTargetPolicies) || log.lapsed(phaseInspect)) {
			call := judgedCall{what: fmt.Sprintf("`%s`", elideCommand(command)), command: command}
			lapse := ruleLapse{budget: judgmentBudget(ctx), said: lapseWording{"reading this workspace's target policies", "finish"}}
			log.markLapseDenied()
			return verdict.Deny, lapseReason(call, lapse, isDryRun(ctx)), true
		}
		return "", "", false
	}
	decision, reason = gradeNeedsApprovalPairs(ctx, deps, actingLease, command, at.workspace, runs, pairs)
	if note != "" {
		reason += "\n" + note
	}
	return decision, reason, false
}

// gradeNeedsApprovalPairs is gradeNeedsApproval's verdict once it knows the needs_approval targets
// the runs reach.
func gradeNeedsApprovalPairs(ctx context.Context, deps Dependencies, actingLease, command, root string, runs []targetRun, pairs []needsApprovalPair) (decision verdict.Decision, reason string) {
	line := elideCommand(command)
	var composed, unread []needsApprovalPair
	for _, p := range pairs {
		switch {
		case p.unread:
			unread = append(unread, p)
		case p.composed:
			composed = append(composed, p)
		}
	}
	if len(unread) > 0 {
		var b strings.Builder
		b.WriteString("a magus client script whose runs the guard cannot read may run a target that needs approval; pass magus\\run its argv as literals.\n")
		for _, p := range unread {
			fmt.Fprintf(&b, "- %s: %s\n", p.ref(), p.reason)
		}
		b.WriteString("An argv the script computes, or a script that does not parse, could name any of these, so the call is refused rather than asked about.")
		return verdict.Deny, b.String()
	}
	if len(composed) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "`%s` reaches targets that need approval through a ctx.needs chain; run the targets it composes that do not.\n", line)
		for _, p := range composed {
			fmt.Fprintf(&b, "- %s: %s\n", p.ref(), p.reason)
		}
		b.WriteString("A run that skipped them and reported green would be a pass the push gate trusts, so the whole line is refused.")
		return verdict.Deny, b.String()
	}
	var facts strings.Builder
	reasons := make([]string, 0, len(pairs))
	for _, p := range pairs {
		reason := strings.TrimRight(p.reason, ".")
		reasons = append(reasons, reason)
		fmt.Fprintf(&facts, "`%s` needs approval: %s. %s\n", needsApprovalRun(p, runs), reason, needsApprovalHistory(ctx, root, p))
	}
	// The worker test push-unverified uses: an unreadable row stays a worker. The declared
	// reasons ride the first line, which a fork quotes when it refuses the check.
	if me, ok := actingLiveLease(ctx, deps, actingLease); actingLease != "" && (!ok || workerRole(me, deps.caller) != "") {
		return verdict.Deny, fmt.Sprintf("`%s` runs a target that needs approval (%s), and this session is bound to job %s; name the run in your result's unresolved risks.\nWorkers do not spend for the orchestrator.\n%s", line, strings.Join(reasons, "; "), actingLease, facts.String())
	}
	return verdict.Ask, fmt.Sprintf("%sTo run it yourself: %s", facts.String(), line)
}

// needsApprovalRun renders the run that names p, for the line the reason opens with.
func needsApprovalRun(p needsApprovalPair, runs []targetRun) string {
	for _, r := range runs {
		if targetName(r.target) == p.target {
			return strings.Join(append([]string{"magus", r.verb, r.target}, r.projects...), " ")
		}
	}
	return fmt.Sprintf("magus run %s %s", p.target, p.project)
}

// needsApprovalReach is every needs_approval target runs reach in the workspace at root, each
// once, and the note declaredPolicies gives for how it read them. A workspace that cannot
// be read reaches none.
func needsApprovalReach(ctx context.Context, deps Dependencies, root string, workspace func() (types.WorkspaceRepository, error), runs []targetRun) ([]needsApprovalPair, string) {
	ix, note, ok := declaredPolicies(ctx, deps, root, workspace)
	if !ok {
		return nil, note
	}
	return reachNeedsApproval(indexedNeedsApproval{ix}, runs), note
}

// reachNeedsApproval is needsApprovalReach over decls, what the workspace declares.
func reachNeedsApproval(decls indexedNeedsApproval, runs []targetRun) []needsApprovalPair {
	var out []needsApprovalPair
	index := map[string]int{}
	unreadSeen := false
	for _, r := range runs {
		if r.target == unreadValue || slices.Contains(r.projects, unreadValue) {
			if unreadSeen {
				continue
			}
			unreadSeen = true
			for _, p := range decls.declared() {
				p.skipCache, p.unread = false, true
				out = append(out, p)
			}
			continue
		}
		name := targetName(r.target)
		for _, project := range decls.projects(r) {
			for _, p := range decls.reached(project, name) {
				if i, ok := index[p.ref()]; ok {
					out[i].composed = out[i].composed || p.composed
					continue
				}
				index[p.ref()] = len(out)
				out = append(out, p)
			}
		}
	}
	return out
}

func compareNeedsApprovalPairs(a, b needsApprovalPair) int {
	return types.TargetRef{Project: a.project, Target: a.target}.Compare(types.TargetRef{Project: b.project, Target: b.target})
}

// indexedNeedsApproval answers what a workspace declares needs_approval from its index.
// That is the store's record, or the one types.IndexTargetPolicies builds from it opened.
// Both are the same index, so the verdict cannot depend on which one answered.
type indexedNeedsApproval struct{ ix types.TargetPolicyIndex }

func (d indexedNeedsApproval) declared() []needsApprovalPair {
	out := make([]needsApprovalPair, 0, len(d.ix.NeedsApproval()))
	for _, t := range d.ix.NeedsApproval() {
		out = append(out, recordedPair(t, false))
	}
	slices.SortFunc(out, compareNeedsApprovalPairs)
	return out
}

func (d indexedNeedsApproval) projects(r targetRun) []string {
	if r.verb != "run" || len(r.projects) == 0 {
		return d.ix.Projects
	}
	var out []string
	for _, ref := range r.projects {
		p := path.Clean(ref)
		if !slices.Contains(d.ix.Projects, p) {
			return d.ix.Projects
		}
		out = append(out, p)
	}
	return out
}

func (d indexedNeedsApproval) reached(project, target string) []needsApprovalPair {
	run := types.TargetRef{Project: project, Target: target}
	var out []needsApprovalPair
	for _, t := range d.ix.NeedsApproval() {
		if t.TargetRef == run {
			return []needsApprovalPair{recordedPair(t, false)}
		}
		if slices.Contains(t.ReachedBy, run) {
			out = append(out, recordedPair(t, true))
		}
	}
	slices.SortFunc(out, compareNeedsApprovalPairs)
	return out
}

func recordedPair(t types.TargetPolicy, composed bool) needsApprovalPair {
	return needsApprovalPair{project: t.Project, target: t.Target, reason: t.Reason, skipCache: t.SkipCache, composed: composed}
}

// needsApprovalHistory states what the run history says of p and whether a run of it replays,
// as one sentence.
func needsApprovalHistory(ctx context.Context, root string, p needsApprovalPair) string {
	cached := "cached, so an unchanged tree replays the last run"
	if p.skipCache {
		cached = "never cached (skip_cache)"
	}
	cfg, err := config.LoadWithRoot("", root)
	cfg, err = skipUnknownKeys(ctx, cfg, err)
	if err != nil || configgen.ApplyEnv(&cfg, os.Getenv) != nil || cfg.HistoryPath == "" {
		return fmt.Sprintf("Run history unread; %s.", cached)
	}
	var h forecast.History
	if h.Load(ctx, cfg.HistoryPath) != nil {
		return fmt.Sprintf("Run history unread; %s.", cached)
	}
	st, ok := h.FoldTargetHistories(p.project, p.target)
	if !ok || st.Samples == 0 || st.P75Ms <= 0 {
		return fmt.Sprintf("No run recorded; %s.", cached)
	}
	p75 := (time.Duration(st.P75Ms) * time.Millisecond).Round(time.Second)
	return fmt.Sprintf("Recorded: p75 %s over %d runs; %s.", p75, st.Samples, cached)
}
