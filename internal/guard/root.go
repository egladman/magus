package guard

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/diff"
)

// The cost rules judge the main thread of a session: the context every one of its calls
// re-sends, and the work it does that a subagent could do from a far smaller context. A
// session magus recorded handing its work out is judged by its role
// (orchestrator-groundwork), at any size. The root-* meters only advise: a level
// (magus\guard.profile) turns each on, and the figure it fires at comes from the level and
// the account's billing unless the workspace states one.
const (
	denyRuleOrchestratorGroundwork denyRuleName = "orchestrator-groundwork"
	denyRuleRootContextBudget      denyRuleName = "root-context-budget"
	denyRuleRootHeavyCommand       denyRuleName = "root-heavy-command"
	denyRuleRootResultCap          denyRuleName = "root-result-cap"
	denyRuleRootRepeat             denyRuleName = "root-repeat"
	denyRuleSpawnNamesModel        denyRuleName = "spawn-names-model"
	denyRuleSpawnAboveModelTier    denyRuleName = "spawn-above-model-tier"
)

// settingFigure is the figure s advises at: param when the workspace stated one, else the
// figure of the level s came from, standard's for a setting with no level. 0 is never,
// which every setting but advise is: the meters only advise.
func settingFigure(s builtin.Setting, param int, figures func(types.GuardProfile) int) int {
	switch {
	case s.Decision != builtin.Advise:
		return 0
	case param > 0:
		return param
	}
	level := s.Profile
	if level == "" || level == types.GuardProfileOff {
		level = types.GuardProfileStandard
	}
	return figures(level)
}

// budgetFigures are root-context-budget's sizes: half the window at light, and fixed sizes
// above it, higher on a quota that resets than on a per-token bill.
func budgetFigures(billing types.AgentBilling, window int64) func(types.GuardProfile) int {
	by := func(metered, quota, unknown int) int {
		switch billing {
		case types.AgentBillingMetered:
			return metered
		case types.AgentBillingQuota:
			return quota
		}
		return unknown
	}
	return func(level types.GuardProfile) int {
		switch level {
		case types.GuardProfileLight:
			return int(window / 2)
		case types.GuardProfileStandard:
			return by(250_000, 400_000, 300_000)
		case types.GuardProfileStrict:
			return by(150_000, 250_000, 200_000)
		}
		return 0
	}
}

func heavyFigures(level types.GuardProfile) int {
	if level == types.GuardProfileStrict {
		return 5
	}
	return 8
}

func resultFigures(level types.GuardProfile) int {
	switch level {
	case types.GuardProfileLight:
		return 40_000
	case types.GuardProfileStrict:
		return 10_000
	}
	return 20_000
}

// mainCall is one main-thread call as the cost rules read it.
type mainCall struct {
	// from is what the caller's main thread rests on; inferred, every refusal is said as
	// advice.
	from    types.ThreadSource
	billing types.AgentBilling
	window  int64
	// class is the call's delegable class, "" for a call no subagent would make for it.
	class types.DelegableClass
	// free is whether the call is costFree: its output is a ref or one line, so it adds
	// nothing the budget rules exist to keep out of the context.
	free bool
	line string
	// orchestration is how surely the session hands its work out, "" with no evidence.
	orchestration types.Orchestration
	// work is the groundwork the call does as an orchestrator is judged for it, "" for
	// orchestration work.
	work types.DelegableClass
	// spawnBroken is why no worker spawn would pass the spawn rules, "" when one would.
	spawnBroken string
	// root is the workspace root, "" when unknown.
	root string
	// policyNote is how the target policies the work was classed by were read, "" when
	// the knowledge store's record answered or none were read.
	policyNote string
}

// costFinding is one cost rule matching a call: a refusal, or advice said once per
// session under key.
type costFinding struct {
	rule denyRuleName
	deny bool
	say  string
	key  hint.MarkerKind
}

// mainFindings is every cost rule matching c, given what magus recorded about its thread.
// It reads and spends nothing, so a level not in force can be asked the same question.
//
// orchestrator-groundwork judges a session by its role, and the meters only advise. The
// streak and repeat meters nudge a session toward delegating, so one already orchestrating
// skips them: its every repeat is groundwork, which the role rule judges.
func mainFindings(ctx context.Context, setting func(string) builtin.Setting, st costState, c mainCall) []costFinding {
	var out []costFinding
	if f, ok := groundworkFinding(ctx, setting(string(denyRuleOrchestratorGroundwork)), c); ok {
		out = append(out, f)
	}
	s := setting(string(denyRuleRootContextBudget))
	if at := settingFigure(s, s.Tokens, budgetFigures(c.billing, c.window)); at > 0 && st.Tokens >= int64(at) && !c.free {
		out = append(out, costFinding{rule: denyRuleRootContextBudget, key: hint.MarkerKind(fmt.Sprintf("%s-%d", denyRuleRootContextBudget, at)),
			say: fmt.Sprintf("magus workspace: this session's context is %s tokens and every call re-sends it: fork a job (`magus job fork`) and spawn a worker on it.", kTokens(st.Tokens))})
	}
	if c.class != "" && c.orchestration == "" {
		s = setting(string(denyRuleRootHeavyCommand))
		if at, n := settingFigure(s, s.Calls, heavyFigures), st.Streak+1; at > 0 && n >= at {
			out = append(out, costFinding{rule: denyRuleRootHeavyCommand, key: hint.MarkerKind(denyRuleRootHeavyCommand),
				say: fmt.Sprintf("magus workspace: %d searches, reads, diffs or runs in a row after the last spawn: a subagent does this work from a small context and returns only what matters.", n)})
		}
		s = setting(string(denyRuleRootRepeat))
		if at, n := settingFigure(s, s.Calls, func(types.GuardProfile) int { return 2 }), st.Repeats[lineDigest(c.line)]+1; at > 0 && n >= at {
			out = append(out, costFinding{rule: denyRuleRootRepeat, key: hint.MarkerKind(denyRuleRootRepeat),
				say: "magus workspace: this session ran this exact command before with no write since, and its output is still in the context."})
		}
	}
	s = setting(string(denyRuleRootResultCap))
	if at := settingFigure(s, s.Chars, resultFigures); at > 0 {
		for _, tool := range slices.Sorted(maps.Keys(st.Results)) {
			chars := st.Results[tool]
			if chars < at {
				continue
			}
			key := hint.MarkerKind(denyRuleRootResultCap)
			if s.Profile != types.GuardProfileLight {
				key += hint.MarkerKind("-" + lineDigest(tool))
			}
			out = append(out, costFinding{rule: denyRuleRootResultCap, key: key,
				say: fmt.Sprintf("magus workspace: one %s result put %d characters into this session's context, which every later call re-sends: a subagent reading it returns only what matters.", tool, chars)})
		}
	}
	return out
}

// groundworkWork names each groundwork class as orchestrator-groundwork says it.
var groundworkWork = map[types.DelegableClass]string{
	types.DelegableSearch: "a search",
	types.DelegableRead:   "a read of a file in the checkout",
	types.DelegableDiff:   "a diff read",
	types.DelegableRun:    "a run",
	types.DelegableFetch:  "a fetch",
	types.DelegableEdit:   "an edit in the checkout",
	delegableIntegrate:    "integration (a cherry-pick, a build of ./magus, a regeneration, staging or a commit)",
}

// groundworkFinding judges c by a session that has handed a row out. A deny setting
// refuses proof; anything less advises once per class. Where no spawn would
// pass, the remedy is holding a row, never a dead end.
func groundworkFinding(ctx context.Context, s builtin.Setting, c mainCall) (costFinding, bool) {
	if c.work == "" || c.orchestration == "" || (s.Decision != builtin.Advise && s.Decision != builtin.Deny) {
		return costFinding{}, false
	}
	work := cmp.Or(groundworkWork[c.work], string(c.work))
	say := fmt.Sprintf("magus workspace: this session hands out work, and %s is groundwork: fork a job for it (a read-only scout for a question) and spawn a worker on it.", work)
	if c.spawnBroken != "" {
		say = fmt.Sprintf("magus workspace: this session hands out work, and %s is groundwork, but spawning is broken: %s; take a row with `./magus job exec <row>` and do it as its holder.", work, c.spawnBroken)
	}
	if callsJobExec(c.line) {
		say += " This line takes a row and uses it at once, and a line is judged before it runs: run `./magus job exec <row>` alone on its line, then the rest."
	}
	say = withPolicyNote(fmt.Sprintf("%s%s%s", say, integrationScriptNote(ctx, c), passingRouteNote(c)), c.policyNote)
	return costFinding{
		rule: denyRuleOrchestratorGroundwork,
		deny: s.Decision == builtin.Deny && c.orchestration == types.OrchestrationProven,
		key:  hint.MarkerKind(fmt.Sprintf("%s-%s", denyRuleOrchestratorGroundwork, c.work)),
		say:  say,
	}, true
}

// callsJobExec reports a line that runs `magus job exec` in any of its commands.
func callsJobExec(line string) bool {
	cmds, _ := ParseCommands(line)
	return slices.ContainsFunc(cmds, func(inv hint.Invocation) bool {
		if !isMagusInvocation(inv) {
			return false
		}
		words := magusSubcommandWords(inv.Args)
		return len(words) >= 2 && words[0] == "job" && words[1] == "exec"
	})
}

// integrationScriptNote names the scripts the workspace declares replace the line's merge or
// cherry-pick, in the finding's first line so the once-per-session advice keeps them. A
// reset or a rebase is a root folding a worker's commits, which is the integrator's to run.
func integrationScriptNote(ctx context.Context, c mainCall) string {
	if c.work != delegableIntegrate {
		return ""
	}
	cmds, _ := ParseCommands(c.line)
	if slices.ContainsFunc(cmds, func(inv hint.Invocation) bool {
		sub, _ := vcsSubcommand(inv)
		return inv.Name == "git" && (sub == "reset" || sub == "rebase")
	}) {
		return fmt.Sprintf(" Folding a worker's commits is the integrator's: fork an integration job (`%s` with `\"integrates\": [\"<branch>\"]`) "+
			"or spawn `<root>/integrate <job>` in the job's checkout, "+
			"which runs the fold there: `git reset --soft <checkpoint>`, then one commit.", hint.JobFork.With("--stdin"))
	}
	return strings.ReplaceAll(scriptLines(servedScripts(ctx, c.root, "", cmds)), "\n", " ")
}

// fastForwardRoute states the conditions refresh.lands holds `merge --ff-only` to, so the
// line it names is not refused again.
const fastForwardRoute = "`git merge --ff-only <commit id>`, alone on its line, passes when that commit is the origin/HEAD tip, " +
	"or a fast-forward to the revision a passed integration row was graded at, nothing is staged and no live row edits this checkout"

// passingRouteNote names the line that already passes for a refused merge or checkout, in
// the finding's first line.
func passingRouteNote(c mainCall) string {
	if c.work != delegableIntegrate {
		return ""
	}
	cmds, _ := ParseCommands(c.line)
	for _, inv := range cmds {
		if inv.Name != "git" {
			continue
		}
		sub, rest := vcsSubcommand(inv)
		switch {
		case sub == "merge" && !slices.ContainsFunc(rest, func(a string) bool {
			return a == "--ff-only" || a == "--abort" || a == "--continue" || a == "--quit"
		}):
			return " " + fastForwardRoute + "."
		case sub == "checkout" && len(rest) == 1 && rest[0] != "." && !strings.HasPrefix(rest[0], "-"):
			return fmt.Sprintf(" `git switch %s` passes as branch work; to take one commit, %s.", rest[0], fastForwardRoute)
		}
	}
	return ""
}

// spawnBroken is why a spawn by host would be refused whatever its brief: at a deny
// setting, spawn-names-model refuses every bound spawn from a harness the model-tier
// declaration maps no model for. Asked only for a finding, since the declaration opens
// the workspace.
func spawnBroken(deps Dependencies, host string) string {
	if deps.ModelTiers == nil || deps.settingLookup(string(denyRuleSpawnNamesModel)).Decision != builtin.Deny {
		return ""
	}
	set := deps.ModelTiers()
	if set == nil {
		return ""
	}
	if _, err := set.Alias(host, set.Default()); err != nil {
		return err.Error()
	}
	return ""
}

// kTokens renders a token count in thousands.
func kTokens(n int64) string { return fmt.Sprintf("%dk", n/1000) }

// applyFindings puts findings on verdict: the first refusal replaces it when the host
// reported the thread, and every other finding advises once per session, appended to
// advice already there. An inferred thread is told a refusal as advice.
func applyFindings(markers hint.Gate, judged verdict.Judgment, findings []costFinding, from types.ThreadSource) verdict.Judgment {
	for _, f := range findings {
		if f.deny && from == types.ThreadReported {
			return verdict.Judgment{APIVersion: judged.APIVersion, Decision: verdict.Deny, Reason: f.say, Rule: string(f.rule), Lease: judged.Lease, LeaseFrom: judged.LeaseFrom}
		}
	}
	if judged.Decision != verdict.Defer && judged.Decision != verdict.Advise {
		return judged
	}
	for _, f := range findings {
		say, _, _ := strings.Cut(f.say, "\n")
		held := markers.Once(f.key, say)
		if held == "" {
			continue
		}
		if judged.Decision == verdict.Advise {
			judged.Context += "\n\n" + held
			continue
		}
		judged.Decision, judged.Context, judged.Rule = verdict.Advise, held, string(f.rule)
	}
	return judged
}

// settingLookup adapts deps.setting to the lookup mainFindings takes.
func (d Dependencies) settingLookup(rule string) builtin.Setting {
	s, _ := d.setting(rule)
	return s
}

// gradeMainCommand judges a shell command of a session's unleased main thread by the cost
// rules. A served next is magus's own suggestion and is left alone.
func gradeMainCommand(ctx context.Context, deps Dependencies, judged verdict.Judgment, in commandRuleInput, who hookAttribution, at location) verdict.Judgment {
	if judged.Decision == verdict.Deny || in.preauth != "" || in.lease != "" || at.cacheDir == "" {
		return judged
	}
	thread, from := callerThread(who, in.lease)
	if thread != types.AgentThreadMain {
		return judged
	}
	gate := hint.NewGate(at.cacheDir, who.callerKey())
	if f, misdeclared := budgetPastEveryWindow(deps.settingLookup(string(denyRuleRootContextBudget)), at.modelTable); misdeclared {
		return applyFindings(gate, judged, []costFinding{f}, from)
	}
	st := sessionCostState(at, who, liveRowLookup(ctx, at), time.Now())
	call := mainCall{from: from, billing: loadAccount(at.workspace).billing, window: contextWindow(st, at), class: delegableClass(in.command, at), free: costFree(in.command, at), line: in.command,
		orchestration: orchestration(st, from), root: at.workspace}
	if call.orchestration != "" {
		call.work = mainWork(ctx, at, st, in.command)
	}
	// Checking a worker's acceptance evidence by its ref is the orchestrator's own job.
	// Refused, the root relays the ref to a worker and never sees the evidence itself.
	if call.work != "" && (readsOutputRef(in.command) || recoversOwnCheckout(in.command, at.workspace) || refreshesCheckout(ctx, in.command, at, generatedIn(ctx, deps))) {
		call.work = ""
	}
	if call.work != "" {
		call.spawnBroken = spawnBroken(deps, who.Host)
		call.policyNote = runPolicyNote(in.command, at)
	}
	return applyFindings(gate, judged, mainFindings(ctx, deps.settingLookup, st, call), from)
}

// readsOutputRef reports a line that is one `magus query output <ref>` and nothing else: no
// pipe, no second command, no `--`, and no flag but --identity, --problems or a global flag
// other than --tee, which writes a file.
func readsOutputRef(line string) bool {
	cmds, ok := ParseCommands(line)
	if !ok {
		return false
	}
	cmds = slices.DeleteFunc(cmds, isCdInvocation)
	if len(cmds) != 1 || !isMagusInvocation(cmds[0]) {
		return false
	}
	words := magusSubcommandWords(cmds[0].Args)
	if len(words) != 3 || !hint.QueryOutput.MatchedBy(words) {
		return false
	}
	for _, a := range cmds[0].Args {
		if a == "--" {
			return false
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if name == "identity" || name == "problems" {
			continue
		}
		if _, global := MagusFlagTakesValue(name); !global || name == "tee" {
			return false
		}
	}
	return true
}

// gradeMainWrite judges an unleased main thread's write inside the repository checkout by
// orchestrator-groundwork. A write midway through a merge, a cherry-pick or a rebase is
// advised, never refused: it may resolve a conflict. A notes path is never judged.
func gradeMainWrite(ctx context.Context, deps Dependencies, judged verdict.Judgment, path string, lease string, who hookAttribution, at location) verdict.Judgment {
	if judged.Decision == verdict.Deny || lease != "" || at.cacheDir == "" || notesPath(path, at) {
		return judged
	}
	thread, from := callerThread(who, lease)
	if thread != types.AgentThreadMain {
		return judged
	}
	st := sessionCostState(at, who, liveRowLookup(ctx, at), time.Now())
	call := mainCall{from: from, line: path, orchestration: orchestration(st, from), work: types.DelegableEdit}
	if call.orchestration != "" {
		call.spawnBroken = spawnBroken(deps, who.Host)
	}
	f, ok := groundworkFinding(ctx, deps.settingLookup(string(denyRuleOrchestratorGroundwork)), call)
	if !ok {
		return judged
	}
	if f.deny && integrating(path, at) {
		f.deny = false
	}
	return applyFindings(hint.NewGate(at.cacheDir, who.callerKey()), judged, []costFinding{f}, from)
}

// budgetPastEveryWindow is the refusal of a root-context-budget tokens figure above the
// largest window of the model table, which no context reaches, so the rule would never
// fire. The magusfile load cannot say so: the harness rows that make the table load after
// it. The table is read only for a stated figure, and one with no window has nothing to
// bound it by.
func budgetPastEveryWindow(s builtin.Setting, table func() model.Table) (costFinding, bool) {
	if s.Decision == builtin.Off || s.Tokens <= 0 {
		return costFinding{}, false
	}
	var largest int64
	for _, row := range table().Rows() {
		largest = max(largest, row.Window)
	}
	if largest == 0 || int64(s.Tokens) <= largest {
		return costFinding{}, false
	}
	msg := fmt.Sprintf("built-in rule %q: tokens is %d, past the largest context window in the model table (%d); give %d or less in magus\\guard.builtins, or leave it out",
		denyRuleRootContextBudget, s.Tokens, largest, largest)
	return costFinding{rule: denyRuleRootContextBudget, deny: true, key: hint.MarkerKind(denyRuleRootContextBudget) + "-misdeclared", say: "magus workspace: " + types.FormatDiagnostic(types.GuardRuleMisdeclared, msg)}, true
}

// levelSettings is every level's settings with nothing declared over them, which is what
// a shadow verdict asks each level.
var levelSettings = sync.OnceValue(func() map[types.GuardProfile]map[string]builtin.Setting {
	out := map[types.GuardProfile]map[string]builtin.Setting{}
	for _, name := range types.GuardProfile("").Values() {
		level := types.GuardProfile(name)
		expanded, err := builtin.ResolveProfile(level, nil)
		if err != nil {
			continue
		}
		if resolved, err := builtin.Resolve(expanded); err == nil {
			out[level] = resolved
		}
	}
	return out
})

// shadowVerdicts is what each level would decide for c by the main-thread cost rules,
// whichever is in force. It counts a match before the once-per-session hold, so an
// advice a session was already given still counts as one.
func shadowVerdicts(ctx context.Context, st costState, c mainCall) map[types.GuardProfile]verdict.Decision {
	out := map[types.GuardProfile]verdict.Decision{}
	for level, settings := range levelSettings() {
		decision := verdict.Defer
		for _, f := range mainFindings(ctx, func(rule string) builtin.Setting { return settings[rule] }, st, c) {
			if f.deny && c.from == types.ThreadReported {
				decision = verdict.Deny
				break
			}
			decision = verdict.Advise
		}
		out[level] = decision
	}
	return out
}

// gradeSpawnModel judges whether any spawning thread names a model, and whether a bound
// spawn stays at the model tier its row was forked at. Tiers compare by rank in the
// workspace's declaration, never by name or price; a spawn bound to no row, or to a row
// forked with no declaration, has nothing to compare.
func gradeSpawnModel(deps Dependencies, judged verdict.Judgment, env hookRequest, who hookAttribution, at location, lease string, titled spawnTitle) verdict.Judgment {
	if judged.Decision == verdict.Deny || !env.IsSpawn || at.cacheDir == "" {
		return judged
	}
	thread, from := callerThread(who, lease)
	var forked forkedTier
	bound := false
	if row, ok := titled(); ok {
		if d := unknownRowSpawnDenial(deps, row); d.refused() {
			judged.Decision, judged.Reason, judged.Rule = verdict.Deny, d.Say, string(denyRuleLeaseRowUnknown)
			return judged
		}
		forked, bound = boundModelTier(deps, row)
	}
	if bound && at.models != nil {
		forked.rows = at.models()
	}
	host := who.Host
	var findings []costFinding
	switch s := deps.settingLookup(string(denyRuleSpawnNamesModel)); {
	case s.Decision == builtin.Off:
	case env.DeclaredModel == "":
		findings = append(findings, costFinding{rule: denyRuleSpawnNamesModel, deny: s.Decision == builtin.Deny, key: hint.MarkerKind(denyRuleSpawnNamesModel),
			say: "magus workspace: this spawn names no model, so the subagent runs on this session's own: name the model the job's work needs."})
	case s.Decision == builtin.Deny && bound:
		if say := forked.refusal(host, env.DeclaredModel); say != "" {
			findings = append(findings, costFinding{rule: denyRuleSpawnNamesModel, deny: true, key: hint.MarkerKind(denyRuleSpawnNamesModel), say: say})
		}
	}
	if s := deps.settingLookup(string(denyRuleSpawnAboveModelTier)); s.Decision != builtin.Off && bound && lease == "" && thread == types.AgentThreadMain {
		if say := forked.rankedAbove(host, env.DeclaredModel); say != "" {
			findings = append(findings, costFinding{rule: denyRuleSpawnAboveModelTier, key: hint.MarkerKind(denyRuleSpawnAboveModelTier), say: say})
		}
	}
	return applyFindings(hint.NewGate(at.cacheDir, who.callerKey()), judged, findings, from)
}

// forkedTier is the model tier a job row was forked at, resolved against the workspace's
// declaration as it stands.
type forkedTier struct {
	job    string
	record tier.Assignment
	tier   tier.Tier
	set    *tier.Set
	// rows are the mgs_listModels rows: their aliases name the short model a host's spawn
	// tool takes where the declaration maps only full ids.
	rows []model.Row
}

// boundModelTier is the tier row was forked at, as tierIn finds it in the workspace's
// declaration. The declaration is asked for only once a row carries a tier, since reading
// it opens the workspace.
func boundModelTier(deps Dependencies, row jobtypes.Job) (forkedTier, bool) {
	if row.ModelTier == nil || deps.ModelTiers == nil {
		return forkedTier{}, false
	}
	return tierIn(deps.ModelTiers(), row)
}

// tierIn is the tier row was forked at in set. It is false when the row records none, set
// is nil, or set no longer has a case of that name at that rank: a row forked before its
// enum changed is graded by nothing rather than by a guess.
func tierIn(set *tier.Set, row jobtypes.Job) (forkedTier, bool) {
	if set == nil || row.ModelTier == nil {
		return forkedTier{}, false
	}
	t, ok := set.At(row.ModelTier.Rank)
	if !ok || t.Name() != row.ModelTier.Name {
		return forkedTier{}, false
	}
	return forkedTier{job: row.ID, record: *row.ModelTier, tier: t, set: set}, true
}

// line is the assignment as a verdict names it, with the alias host spawns.
// One reads `routine (rank 0) -> haiku, matrix: "two files" at a.buzz:12`.
func (f forkedTier) line(alias string) string {
	out := fmt.Sprintf("%s (rank %d) -> %s, %s", f.record.Name, f.record.Rank, alias, f.record.Source)
	if f.record.Reason != "" {
		out += fmt.Sprintf(": %q", f.record.Reason)
	}
	if f.record.Site != "" {
		out += " at " + f.record.Site
	}
	return out
}

// refusal is spawn-names-model's refusal at strict of a spawn of model from host, "" when
// model resolves to a tier of the forked rank, through the declaration or a mgs_listModels
// row's id or alias, or is the model the row itself named. A host
// the declaration maps no model for is refused too, naming the hosts entry that would map
// one.
func (f forkedTier) refusal(host, model string) string {
	if f.record.Model != "" && model == f.record.Model {
		return ""
	}
	if sameListedModel(f.rows, f.record.Model, model) {
		return ""
	}
	alias, err := f.set.Alias(host, f.tier)
	if err != nil {
		return fmt.Sprintf("magus workspace: job %s was forked at model tier %s, and %v; add a %s entry to the hosts magus\\modelTiers declares, or spawn the job from a harness it maps.",
			f.job, f.record.Name, err, host)
	}
	spawned, ok := modelTierByExactID(f.set, host, model, f.rows)
	if ok && spawned.Rank() == f.tier.Rank() {
		return ""
	}
	runs := fmt.Sprintf("%s, which harness %s maps to no model tier", model, host)
	if ok {
		runs = fmt.Sprintf("%s, model tier %s (rank %d)", model, spawned.Name(), spawned.Rank())
	}
	return fmt.Sprintf("magus workspace: this spawn runs %s, and job %s was forked at %s; spawn it on %s, or re-fork the job at the tier its work needs.",
		runs, f.job, f.line(alias), alias)
}

// sameListedModel reports whether a and b name one mgs_listModels row by exact
// id or alias. A tierless row still names a model, so another spelling matches.
func sameListedModel(rows []model.Row, a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	idx := func(m string) int {
		return slices.IndexFunc(rows, func(r model.Row) bool {
			return r.ID == m || r.Alias != "" && r.Alias == m
		})
	}
	i := idx(a)
	return i >= 0 && i == idx(b)
}

// rankedAbove is spawn-above-model-tier's advice for a spawn of model from host, "" unless
// model resolves to a tier ranking above the forked one.
func (f forkedTier) rankedAbove(host, model string) string {
	spawned, ok := modelTierByExactID(f.set, host, model, f.rows)
	if !ok {
		return ""
	}
	if above, err := spawned.Above(f.tier); err != nil || !above {
		return ""
	}
	// Resolve found the host mapped, so Alias cannot fail here.
	alias, _ := f.set.Alias(host, f.tier)
	return fmt.Sprintf("magus workspace: this spawn runs %s, model tier %s (rank %d), above job %s's %s: spawn it on %s, or set the row's tier with `magus job apply` and a changed `model`.",
		model, spawned.Name(), spawned.Rank(), f.job, f.line(alias), alias)
}

// recoversOwnCheckout reports a line that runs root's checkout.bootstrap with
// --here --recover and nothing else. Only that entry is root work; ordinary
// builds remain delegated. A workspace declaring no hook has no such line.
func readsCitedResult(tries jobtypes.Attempts, line string, at location) bool {
	paths := focusReadPaths(line, cmp.Or(at.dir, at.workspace), userHome())
	if len(paths) == 0 {
		return false
	}
	var cited []string
	for job := range tries {
		result := tries.Result(job)
		if result == nil {
			continue
		}
		cited = append(cited, result.ChangedPaths...)
		cited = append(cited, result.Unresolved.Risks...)
		cited = append(cited, result.FollowUps...)
	}
	return len(cited) > 0 && !slices.ContainsFunc(paths, func(p string) bool { return !citesPath(cited, p) })
}

func citesPath(cited []string, abs string) bool {
	p := filepath.ToSlash(abs)
	for _, text := range cited {
		for _, word := range strings.Fields(text) {
			word = strings.Trim(word, "`'\",;()[]")
			word, _, _ = strings.Cut(word, ":")
			word = strings.TrimSuffix(strings.TrimPrefix(word, "./"), ".")
			if strings.Contains(word, "/") && (p == word || strings.HasSuffix(p, "/"+word)) {
				return true
			}
		}
	}
	return false
}

// refreshesCheckout reports a line, alone, that brings at's checkout or the main checkout
// to origin/HEAD, or relinks ./magus there. A main checkout left behind judges every
// session from an old tree. generated vets a restore's paths; nil refuses every restore.
func refreshesCheckout(ctx context.Context, line string, at location, generated func(root string, rel []string) bool) bool {
	if at.workspace == "" {
		return false
	}
	call, ok := soleCall(line, DialectBash)
	if !ok || len(call.Assigns) > 0 {
		return false
	}
	words := literalWords(call.Args)
	if len(words) < 2 {
		return false
	}
	var r refresh
	switch {
	case words[0] == "git":
		r, ok = gitRefresh(words[1:], at)
	case filepath.Base(words[0]) == "magus":
		r, ok = relinkRefresh(words, at)
	default:
		return false
	}
	if !ok || (r.restore != nil && !allGenerated(generated, r.root, r.restore)) {
		return false
	}
	if r.switchTo != "" {
		dirty, ok := unstagedPaths(ctx, r.root)
		if !ok || (len(dirty) > 0 && !allGenerated(generated, r.root, dirty)) {
			return false
		}
	}
	return r.lands(ctx, at)
}

// refresh is one line refreshesCheckout lets through. ref is where the line must leave
// root, "" for a fetch, a pull, a restore or a switch. fastForward marks a move an
// integrationResult may take.
type refresh struct {
	root        string
	ref         string
	restore     []string
	switchTo    string
	main        bool
	detach      bool
	fastForward bool
}

// allGenerated asks generated about paths, false when nothing classifies.
func allGenerated(generated func(root string, rel []string) bool, root string, paths []string) bool {
	return generated != nil && generated(root, paths)
}

// unstagedPaths is the tracked files root's working tree changed, relative to root.
func unstagedPaths(ctx context.Context, root string) ([]string, bool) {
	out, err := exec.CommandContext(ctx, "git", "-C", root, "diff", "--name-only", "-z").Output()
	if err != nil {
		return nil, false
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }), true
}

// refreshTarget is the checkout dir names, or the call's own when dir is "". Only at's
// checkout and its repository's main checkout qualify.
func refreshTarget(dir string, at location) (root string, main, ok bool) {
	own := canonicalPath(at.workspace)
	if dir == "" {
		if at.dir != "" && !within(at.dir, at.workspace) {
			return "", false, false
		}
		return own, false, true
	}
	named := canonicalPath(resolvePath(cmp.Or(at.dir, at.workspace), dir))
	if found, _, ok := gitCheckout(named); !ok || found != named {
		return "", false, false
	}
	if named == own {
		return own, false, true
	}
	isMain := named == repositoryMainCheckout(at.workspace)
	return named, isMain, isMain
}

// repositoryMainCheckout is the main checkout of the repository holding root, "" for a bare
// repository or a root in none.
func repositoryMainCheckout(root string) string {
	_, common, ok := gitCheckout(root)
	if !ok || filepath.Base(common) != ".git" {
		return ""
	}
	return filepath.Dir(common)
}

// gitRefresh reads `git [-C <checkout>]` running `fetch [origin]`, `pull --ff-only`,
// `merge --ff-only <ref>`, `checkout --detach <ref>` or `restore [--] <path>...`. The main
// checkout may also run `switch <branch>`.
func gitRefresh(args []string, at location) (refresh, bool) {
	dir := ""
	if len(args) >= 3 && args[0] == "-C" {
		if dir = args[1]; dir == "" {
			return refresh{}, false
		}
		args = args[2:]
	}
	root, main, ok := refreshTarget(dir, at)
	if !ok || len(args) == 0 {
		return refresh{}, false
	}
	r := refresh{root: root, main: main}
	switch sub, rest := args[0], args[1:]; {
	case sub == "fetch" && (len(rest) == 0 || slices.Equal(rest, []string{"origin"})):
		return r, true
	case sub == "pull" && slices.Equal(rest, []string{"--ff-only"}):
		return r, true
	case sub == "restore":
		r.restore = restorePaths(rest)
		return r, r.restore != nil
	case sub == "switch":
		if len(rest) != 1 || rest[0] == "" || strings.HasPrefix(rest[0], "-") {
			return refresh{}, false
		}
		r.switchTo = rest[0]
		return r, main
	default:
		ref, ok := movesToRef(sub, rest)
		r.ref, r.detach, r.fastForward = ref, sub == "checkout", ok
		return r, ok
	}
}

// restorePaths is the paths of `git restore [--] <path>...`, nil when any is a flag, a
// glob, absolute or climbs out of the checkout.
func restorePaths(args []string) []string {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil
	}
	for _, p := range args {
		if strings.HasPrefix(p, "-") || strings.ContainsAny(p, "*?[") || !filepath.IsLocal(p) {
			return nil
		}
	}
	return slices.Clone(args)
}

// relinkRefresh reads `./magus run <relink> .` in at's checkout, or `<main>/magus --root
// <main> run <relink> <main or .>`: the main checkout's own binary, rooted there.
func relinkRefresh(words []string, at location) (refresh, bool) {
	r, ok := parseTargetRun(hint.Invocation{Name: "magus", Args: words[1:]})
	if !ok {
		return refresh{}, false
	}
	named, flagged := magusFlagValue(words[1:], "root")
	if !flagged {
		root, _, ok := refreshTarget("", at)
		return refresh{root: root, ref: "HEAD"}, ok && runRelinks(at.declared().ix, r)
	}
	root, main, ok := refreshTarget(named, at)
	if !ok || !main || len(r.projects) == 0 || canonicalPath(resolvePath(cmp.Or(at.dir, at.workspace), words[0])) != filepath.Join(root, "magus") {
		return refresh{}, false
	}
	// --root anchors a project path at the main checkout, so its root project is ".".
	for i, p := range r.projects {
		if p != "." && canonicalPath(p) != root {
			return refresh{}, false
		}
		r.projects[i] = "."
	}
	return refresh{root: root, ref: "HEAD", main: true}, runRelinks(at.declared().ix, r)
}

// magusFlagValue is the value of the global flag name before the subcommand, spelled
// `--name v` or `--name=v`.
func magusFlagValue(args []string, name string) (string, bool) {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			return "", false
		}
		flag, value, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch {
		case flag != name:
			continue
		case joined:
			return value, true
		case i+1 < len(args):
			return args[i+1], true
		}
		return "", false
	}
	return "", false
}

// lands reports r carrying no one's work: its ref is the tip or an integrationResult,
// nothing is staged, no live row edits root. A main checkout moves only on the base
// branch and switches only onto it.
func (r refresh) lands(ctx context.Context, at location) bool {
	tip, ok := gitCommit(ctx, r.root, "refs/remotes/origin/HEAD")
	if !ok {
		return false
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return false
	}
	if r.ref != "" {
		moved, found := gitCommit(ctx, r.root, r.ref)
		if !found || (moved != tip && !r.integrationResult(ctx, rows, moved)) {
			return false
		}
	}
	switch {
	case !r.main || r.restore != nil:
	case r.switchTo != "":
		if base, ok := baseBranch(ctx, r.root); !ok || r.switchTo != base {
			return false
		}
	case r.detach || !onBaseBranch(ctx, r.root):
		return false
	}
	if exec.CommandContext(ctx, "git", "-C", r.root, "diff", "--cached", "--quiet").Run() != nil {
		return false
	}
	return !isHeld(rows, r.root)
}

// integrationResult reports moved, a full commit, as a fast-forward of root's HEAD to the
// revision a passed integration row was graded at. Only the session's own checkout takes
// one; the main checkout's base branch follows origin/HEAD.
func (r refresh) integrationResult(ctx context.Context, rows []jobtypes.Job, moved string) bool {
	if !r.fastForward || r.main {
		return false
	}
	if exec.CommandContext(ctx, "git", "-C", r.root, "merge-base", "--is-ancestor", "HEAD", moved).Run() != nil {
		return false
	}
	return slices.ContainsFunc(rows, func(row jobtypes.Job) bool {
		graded, ok := gradedRevision(row)
		if !ok {
			return false
		}
		full, ok := gitCommit(ctx, r.root, graded)
		return ok && full == moved
	})
}

// gradedRevision is the revision every run of a passed integration row read cleanly. A
// failed, dirty, disagreeing or missing run names none, as does a check postcondition with
// no run. Attempt runs the one matching the row's Check.
func gradedRevision(row jobtypes.Job) (string, bool) {
	if row.State != jobtypes.StatePass || !row.Integrating() || row.Attempt == nil || !row.Attempt.Found {
		return "", false
	}
	runs := []jobtypes.CapturedRun{*row.Attempt}
	recorded := make(map[string]bool, len(row.PostconditionAttempts))
	for _, p := range row.PostconditionAttempts {
		if !p.Attempt.Found {
			return "", false
		}
		runs = append(runs, p.Attempt)
		recorded[p.PostconditionID] = true
	}
	for _, p := range row.EffectivePostconditions() {
		if p.Resolve().Kind != jobtypes.PostconditionKindCheck || recorded[p.ID] {
			continue
		}
		if row.Check.IsZero() || p.Check.String() != row.Check.String() {
			return "", false
		}
	}
	revision := row.Attempt.Revision
	for _, run := range runs {
		if run.Failed || run.Dirty || run.Revision != revision {
			return "", false
		}
	}
	return revision, revision != ""
}

// onBaseBranch reports root checked out on the branch origin/HEAD names.
func onBaseBranch(ctx context.Context, root string) bool {
	base, ok := baseBranch(ctx, root)
	if !ok {
		return false
	}
	head, err := exec.CommandContext(ctx, "git", "-C", root, "symbolic-ref", "-q", "HEAD").Output()
	return err == nil && strings.TrimSpace(string(head)) == "refs/heads/"+base
}

// baseBranch is the branch origin/HEAD names in root's repository.
func baseBranch(ctx context.Context, root string) (string, bool) {
	out, err := exec.CommandContext(ctx, "git", "-C", root, "symbolic-ref", "-q", "refs/remotes/origin/HEAD").Output()
	if err != nil {
		return "", false
	}
	return strings.CutPrefix(strings.TrimSpace(string(out)), "refs/remotes/origin/")
}

// isHeld reports a live row editing the checkout at root, a canonical path. A row records
// its checkout as spelled, so it is resolved before it compares.
func isHeld(rows []jobtypes.Job, root string) bool {
	return slices.ContainsFunc(rows, func(row jobtypes.Job) bool {
		return row.CheckoutRoot != "" && canonicalPath(row.CheckoutRoot) == root && len(jobs.HeldIn([]jobtypes.Job{row}, row.CheckoutRoot)) > 0
	})
}

// generatedIn reports every path a declared output of the workspace deps opens at root.
// A workspace that does not open classifies nothing.
func generatedIn(ctx context.Context, deps Dependencies) func(root string, rel []string) bool {
	return func(root string, rel []string) bool {
		ws, err := deps.inspect(ctx, root)
		if err != nil || ws == nil {
			return false
		}
		files, err := ws.ClassifyFiles(ctx, rel)
		return err == nil && len(files) == len(rel) &&
			!slices.ContainsFunc(files, func(f types.FileEntry) bool { return f.Role != diff.RoleOutput })
	}
}

// movesToRef is the ref of `merge --ff-only <ref>` or `checkout --detach <ref>`, flag on
// either side, false for any other subcommand or shape.
func movesToRef(sub string, args []string) (string, bool) {
	flag := map[string]string{"merge": "--ff-only", "checkout": "--detach"}[sub]
	i := slices.Index(args, flag)
	if flag == "" || len(args) != 2 || i < 0 {
		return "", false
	}
	ref := args[1-i]
	if ref == "" || strings.HasPrefix(ref, "-") {
		return "", false
	}
	return ref, true
}

// gitCommit is the commit ref names in root, false when it names none.
func gitCommit(ctx context.Context, root, ref string) (string, bool) {
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

func recoversOwnCheckout(line, root string) bool {
	cmds, ok := ParseCommands(line)
	if !ok || len(cmds) != 1 || !isMagusInvocation(cmds[0]) {
		return false
	}
	args := cmds[0].Args
	words := magusSubcommandWords(args)
	dash := slices.Index(args, "--")
	return len(words) == 2 && words[0] == "buzz" && jobs.RunsCheckoutHook(words[1], checkoutHook(root)) &&
		dash >= 0 && slices.Equal(args[dash+1:], []string{"--recover"})
}
