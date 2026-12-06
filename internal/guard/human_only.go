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

// denyRuleHumanOnly names the verdict on a run reaching a target the workspace declares
// human_only.
const denyRuleHumanOnly denyRuleName = "human-only"

// humanOnlyPair is one human_only target a run reaches.
type humanOnlyPair struct {
	project, target, reason string
	skipCache               bool

	// composed is a target some run reaches through another target's ctx.needs chain
	// rather than by naming it.
	composed bool
	// unread is a target a run the guard could not read may reach: an MCP client script
	// whose magus\run argv it computes, or that does not parse.
	unread bool
}

func (p humanOnlyPair) ref() string { return fmt.Sprintf("%s:%s", p.project, p.target) }

// gradeHumanOnly is the verdict on command's magus runs: "deny" when any reaches a
// human_only target through a chain, or when a leased worker names one; "ask" when a
// session no lease binds names one; "" when none does or the workspace cannot be read.
// lapsed marks a deny that judged nothing: the policy read ran out of time.
func gradeHumanOnly(ctx context.Context, deps Dependencies, actingLease, command string) (decision verdict.Decision, reason string, lapsed bool) {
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
	pairs, note := humanOnlyReach(ctx, deps, at.workspace, lazyWorkspace(ctx, deps, at.workspace), runs)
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
	decision, reason = gradeHumanOnlyPairs(ctx, deps, actingLease, command, at.workspace, runs, pairs)
	if note != "" {
		reason += "\n" + note
	}
	return decision, reason, false
}

// gradeHumanOnlyPairs is gradeHumanOnly's verdict once it knows the human_only targets
// the runs reach.
func gradeHumanOnlyPairs(ctx context.Context, deps Dependencies, actingLease, command, root string, runs []targetRun, pairs []humanOnlyPair) (decision verdict.Decision, reason string) {
	line := elideCommand(command)
	var composed, unread []humanOnlyPair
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
		b.WriteString("a magus client script whose runs the guard cannot read may run a target a person runs; pass magus\\run its argv as literals.\n")
		for _, p := range unread {
			fmt.Fprintf(&b, "- %s: %s\n", p.ref(), p.reason)
		}
		b.WriteString("An argv the script computes, or a script that does not parse, could name any of these, so the call is refused rather than asked about.")
		return verdict.Deny, b.String()
	}
	if len(composed) > 0 {
		var b strings.Builder
		fmt.Fprintf(&b, "`%s` reaches targets a person runs through a ctx.needs chain; run the targets it composes that are not human-only.\n", line)
		for _, p := range composed {
			fmt.Fprintf(&b, "- %s: %s\n", p.ref(), p.reason)
		}
		b.WriteString("A run that skipped them and reported green would be a pass the push gate trusts, so the whole line is refused; the person may run it from their own terminal.")
		return verdict.Deny, b.String()
	}
	var facts strings.Builder
	reasons := make([]string, 0, len(pairs))
	for _, p := range pairs {
		reason := strings.TrimRight(p.reason, ".")
		reasons = append(reasons, reason)
		fmt.Fprintf(&facts, "`%s` is run by a person: %s. %s\n", humanOnlyRun(p, runs), reason, humanOnlyHistory(ctx, root, p))
	}
	// The worker test push-unverified uses: a row that cannot be read stays a
	// worker. The
	// declared reasons ride the first line, the one a fork quotes when it refuses the check.
	if me, ok := actingLiveLease(ctx, deps, actingLease); actingLease != "" && (!ok || workerRole(me, deps.caller) != "") {
		return verdict.Deny, fmt.Sprintf("`%s` runs a target a person runs (%s), and this session is bound to job %s; name the run in your result's unresolved risks.\nWorkers do not spend for the orchestrator.\n%s", line, strings.Join(reasons, "; "), actingLease, facts.String())
	}
	return verdict.Ask, fmt.Sprintf("%sTo run it yourself: %s", facts.String(), line)
}

// humanOnlyRun renders the run that names p, for the line the reason opens with.
func humanOnlyRun(p humanOnlyPair, runs []targetRun) string {
	for _, r := range runs {
		if targetName(r.target) == p.target {
			return strings.Join(append([]string{"magus", r.verb, r.target}, r.projects...), " ")
		}
	}
	return fmt.Sprintf("magus run %s %s", p.target, p.project)
}

// humanOnlyReach is every human_only target runs reach in the workspace at root, each
// once, and the note declaredPolicies gives for how it read them. A workspace that cannot
// be read reaches none.
func humanOnlyReach(ctx context.Context, deps Dependencies, root string, workspace func() (types.WorkspaceRepository, error), runs []targetRun) ([]humanOnlyPair, string) {
	ix, note, ok := declaredPolicies(ctx, deps, root, workspace)
	if !ok {
		return nil, note
	}
	return reachHumanOnly(indexedHumanOnly{ix}, runs), note
}

// reachHumanOnly is humanOnlyReach over decls, what the workspace declares.
func reachHumanOnly(decls indexedHumanOnly, runs []targetRun) []humanOnlyPair {
	var out []humanOnlyPair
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

func compareHumanOnlyPairs(a, b humanOnlyPair) int {
	return types.TargetRef{Project: a.project, Target: a.target}.Compare(types.TargetRef{Project: b.project, Target: b.target})
}

// indexedHumanOnly answers what a workspace declares human_only from its index: the record
// the knowledge store keeps of it, or the one types.IndexTargetPolicies builds from it opened.
// Both are the same index, so the verdict cannot depend on which one answered.
type indexedHumanOnly struct{ ix types.TargetPolicyIndex }

func (d indexedHumanOnly) declared() []humanOnlyPair {
	out := make([]humanOnlyPair, 0, len(d.ix.HumanOnly()))
	for _, t := range d.ix.HumanOnly() {
		out = append(out, recordedPair(t, false))
	}
	slices.SortFunc(out, compareHumanOnlyPairs)
	return out
}

func (d indexedHumanOnly) projects(r targetRun) []string {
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

func (d indexedHumanOnly) reached(project, target string) []humanOnlyPair {
	run := types.TargetRef{Project: project, Target: target}
	var out []humanOnlyPair
	for _, t := range d.ix.HumanOnly() {
		if t.TargetRef == run {
			return []humanOnlyPair{recordedPair(t, false)}
		}
		if slices.Contains(t.ReachedBy, run) {
			out = append(out, recordedPair(t, true))
		}
	}
	slices.SortFunc(out, compareHumanOnlyPairs)
	return out
}

func recordedPair(t types.TargetPolicy, composed bool) humanOnlyPair {
	return humanOnlyPair{project: t.Project, target: t.Target, reason: t.Reason, skipCache: t.SkipCache, composed: composed}
}

// humanOnlyHistory states what the run history says of p and whether a run of it replays,
// as one sentence.
func humanOnlyHistory(ctx context.Context, root string, p humanOnlyPair) string {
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
