package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/agent/model"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/ward"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

func TestSettingFigure(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 5, settingFigure(builtin.Setting{Decision: builtin.Advise, Profile: types.GuardProfileStrict}, 0, heavyFigures))
	assert.Equal(t, 8, settingFigure(builtin.Setting{Decision: builtin.Advise, Profile: types.GuardProfileStandard}, 0, heavyFigures))
	assert.Equal(t, 6, settingFigure(builtin.Setting{Decision: builtin.Advise, Calls: 6, Profile: types.GuardProfileStrict}, 6, heavyFigures),
		"a stated figure replaces the level's")
	assert.Equal(t, 8, settingFigure(builtin.Setting{Decision: builtin.Advise}, 0, heavyFigures), "an advise with no level reads standard's")
	assert.Zero(t, settingFigure(builtin.Setting{Decision: builtin.Off, Profile: types.GuardProfileStrict}, 0, heavyFigures))
	assert.Zero(t, settingFigure(builtin.Setting{Decision: builtin.Deny, Profile: types.GuardProfileStrict}, 0, heavyFigures),
		"a meter only advises, and Resolve refuses a deny declared for one")
}

func TestBudgetFiguresFollowBilling(t *testing.T) {
	t.Parallel()
	for billing, want := range map[types.AgentBilling][2]int{
		types.AgentBillingMetered: {250_000, 150_000},
		types.AgentBillingQuota:   {400_000, 250_000},
		"":                        {300_000, 200_000},
	} {
		figures := budgetFigures(billing, 1_000_000)
		assert.Equal(t, want[0], figures(types.GuardProfileStandard), billing)
		assert.Equal(t, want[1], figures(types.GuardProfileStrict), billing)
		assert.Equal(t, 500_000, figures(types.GuardProfileLight), "half the window")
	}
	assert.Zero(t, budgetFigures("", 0)(types.GuardProfileLight), "no window, no window-relative figure")
}

// levelSetting is each level's resolved settings, as a workspace that declared only the
// level gets them.
func levelSetting(level types.GuardProfile) func(string) builtin.Setting {
	settings := levelSettings()[level]
	return func(rule string) builtin.Setting { return settings[rule] }
}

func denyByRule(findings []costFinding) map[denyRuleName]bool {
	out := map[denyRuleName]bool{}
	for _, f := range findings {
		out[f.rule] = f.deny
	}
	return out
}

func TestMainFindingsByLevel(t *testing.T) {
	t.Parallel()
	diff := mainCall{from: types.ThreadReported, window: 1_000_000, class: types.DelegableDiff, line: "git diff"}
	quiet := mainCall{from: types.ThreadReported, window: 1_000_000, line: "git status --short"}

	st := costState{Tokens: 520_000, Streak: 7, Repeats: map[string]int{lineDigest("git diff"): 2}, Results: map[string]int{"Bash": 45_000}}
	assert.Equal(t, map[denyRuleName]bool{}, denyByRule(mainFindings(t.Context(), levelSetting(types.GuardProfileOff), st, diff)))
	assert.Equal(t, map[denyRuleName]bool{
		denyRuleRootContextBudget: false,
		denyRuleRootResultCap:     false,
	}, denyByRule(mainFindings(t.Context(), levelSetting(types.GuardProfileLight), st, diff)))
	assert.Equal(t, map[denyRuleName]bool{
		denyRuleRootContextBudget: false,
		denyRuleRootHeavyCommand:  false,
		denyRuleRootRepeat:        false,
		denyRuleRootResultCap:     false,
	}, denyByRule(mainFindings(t.Context(), levelSetting(types.GuardProfileStandard), st, diff)))
	assert.Equal(t, map[denyRuleName]bool{
		denyRuleRootContextBudget: false,
		denyRuleRootHeavyCommand:  false,
		denyRuleRootRepeat:        false,
		denyRuleRootResultCap:     false,
	}, denyByRule(mainFindings(t.Context(), levelSetting(types.GuardProfileStrict), st, diff)), "a strict session with no record of orchestrating is only advised")

	assert.Equal(t, map[denyRuleName]bool{
		denyRuleRootContextBudget: false,
		denyRuleRootResultCap:     false,
	}, denyByRule(mainFindings(t.Context(), levelSetting(types.GuardProfileStrict), st, quiet)), "a call no subagent would make is never counted or refused")

	small := costState{Tokens: 90_000, Streak: 3, Results: map[string]int{"Bash": 5_000}}
	assert.Empty(t, mainFindings(t.Context(), levelSetting(types.GuardProfileStrict), small, diff))
}

// A main thread past its budget and its streak is neither refused nor advised for a call
// that prints a ref or one line, at any level, and is refused for the calls that read.
func TestFreeCallsEscapeTheBudgetRules(t *testing.T) {
	t.Parallel()
	st := costState{Tokens: 900_000, Streak: 20, Repeats: map[string]int{}}
	call := func(line string) mainCall {
		return mainCall{from: types.ThreadReported, window: 1_000_000, class: delegableClass(line, magusRepoAt), free: costFree(line, magusRepoAt), line: line}
	}
	for _, level := range []types.GuardProfile{types.GuardProfileLight, types.GuardProfileStandard, types.GuardProfileStrict} {
		for _, line := range costFreeLines {
			rules := denyByRule(mainFindings(t.Context(), levelSetting(level), st, call(line)))
			assert.NotContains(t, rules, denyRuleRootContextBudget, "%s at %s", line, level)
			assert.NotContains(t, rules, denyRuleRootHeavyCommand, "%s at %s", line, level)
		}
	}
	for line := range costBoundLines {
		if delegableClass(line, magusRepoAt) == "" {
			continue
		}
		rules := denyByRule(mainFindings(t.Context(), levelSetting(types.GuardProfileStrict), st, call(line)))
		assert.Contains(t, rules, denyRuleRootContextBudget, line)
		assert.Contains(t, rules, denyRuleRootHeavyCommand, line)
	}
	for _, line := range []string{"./magus describe job a1 -o json", "git status"} {
		rules := denyByRule(mainFindings(t.Context(), levelSetting(types.GuardProfileStandard), st, call(line)))
		assert.Contains(t, rules, denyRuleRootContextBudget, "a call that is not free is still advised: %s", line)
	}
}

// A worker may not build ./magus, so the main thread past its budget must still be able to.
// Judged whole, the quiet calls pass the budget rules and the reads are advised, never
// refused: size alone refuses nothing.
func TestMainThreadPastTheBudgetStillBuilds(t *testing.T) {
	ctx, cache := spawnFixture(t)
	deps := strictDeps(t)
	who := hookAttribution{Host: "claude-code", Session: "s"}
	who.Transcript = reportedMainTranscript(t, who.Session)
	budgetRule := func(v verdict.Judgment) bool {
		return v.Rule == string(denyRuleRootContextBudget) || v.Rule == string(denyRuleRootHeavyCommand)
	}
	judge := func(line string) verdict.Judgment {
		writeCostState(hint.NewGate(cache, who.factsKey()), costState{Tokens: 900_000, Streak: 20})
		return Judge(ctx, deps, Request{Input: line, Host: who.Host, Session: who.Session, Transcript: who.Transcript})
	}

	for _, line := range []string{"./magus run go-build . -s", "git status --short", "./magus job reap a1", "./magus describe job a1 -o name"} {
		assert.False(t, budgetRule(judge(line)), line)
	}
	v := judge("git diff")
	assert.Equal(t, verdict.Advise, v.Decision)
	assert.Contains(t, v.Context, "magus workspace: this session's context is 900k tokens")
	assert.NotEqual(t, verdict.Deny, judge("git show HEAD").Decision)
}

// Handing work to a subagent is what the budget rules ask for, so a spawn is never refused
// or advised by them however large the context.
func TestSpawnsEscapeTheBudgetRules(t *testing.T) {
	ctx, cache := spawnFixture(t)
	deps := strictDeps(t)
	who := hookAttribution{Host: "claude-code", Session: "s"}
	who.Transcript = reportedMainTranscript(t, who.Session)
	writeCostState(hint.NewGate(cache, who.factsKey()), costState{Tokens: 900_000, Streak: 20})

	v := Judge(ctx, deps, Request{Host: "claude-code", Transcript: who.Transcript, Input: hookJSON(t, map[string]any{
		"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "Agent",
		"tool_input": map[string]any{"description": "orchestrator/scout scout", "prompt": "Read internal/job and report.", "model": "haiku"},
	})})
	assert.NotEqual(t, string(denyRuleRootContextBudget), v.Rule)
	assert.NotEqual(t, string(denyRuleRootHeavyCommand), v.Rule)
}

// A result past the size is said once a session at light, and once per tool above it.
func TestResultCapKeys(t *testing.T) {
	t.Parallel()
	st := costState{Results: map[string]int{"Bash": 50_000, "Read": 60_000}}
	keys := func(level types.GuardProfile) []hint.MarkerKind {
		var out []hint.MarkerKind
		for _, f := range mainFindings(t.Context(), levelSetting(level), st, mainCall{}) {
			out = append(out, f.key)
		}
		return out
	}
	light := keys(types.GuardProfileLight)
	require.Len(t, light, 2)
	assert.Equal(t, light[0], light[1])
	standard := keys(types.GuardProfileStandard)
	require.Len(t, standard, 2)
	assert.NotEqual(t, standard[0], standard[1])
}

func TestApplyFindingsSaysAnInferredRefusalAsAdvice(t *testing.T) {
	t.Parallel()
	markers := hint.NewGate(t.TempDir(), "s")
	refusal := []costFinding{{rule: denyRuleOrchestratorGroundwork, deny: true, key: "k", say: "first line.\nwhy."}}
	pass := verdict.Judgment{Decision: verdict.Defer}

	assert.Equal(t, verdict.Judgment{
		Decision: verdict.Deny, Reason: "first line.\nwhy.", Rule: string(denyRuleOrchestratorGroundwork),
	}, applyFindings(markers, pass, refusal, types.ThreadReported))

	assert.Equal(t, verdict.Judgment{
		Decision: verdict.Advise, Rule: string(denyRuleOrchestratorGroundwork),
		Context: "first line.", // advice carries the verdict line
	}, applyFindings(markers, pass, refusal, types.ThreadInferred))
	assert.Equal(t, verdict.Defer, applyFindings(markers, pass, refusal, types.ThreadInferred).Decision, "once a session")

	advised := verdict.Judgment{Decision: verdict.Advise, Context: "earlier", Rule: "graph-stale"}
	assert.Equal(t, verdict.Judgment{
		Decision: verdict.Advise, Rule: "graph-stale",
		Context: "earlier\n\nagain.", // added to the advice already there
	}, applyFindings(hint.NewGate(t.TempDir(), "s"), advised, []costFinding{{rule: denyRuleRootRepeat, key: "r", say: "again."}}, types.ThreadReported))
}

func TestShadowVerdicts(t *testing.T) {
	t.Parallel()
	st := costState{Tokens: 400_000, Streak: 9}
	call := mainCall{from: types.ThreadReported, window: 1_000_000, class: types.DelegableSearch, line: "rg x", work: types.DelegableSearch}
	assert.Equal(t, map[types.GuardProfile]verdict.Decision{
		types.GuardProfileOff:      verdict.Defer,
		types.GuardProfileLight:    verdict.Defer,
		types.GuardProfileStandard: verdict.Advise,
		types.GuardProfileStrict:   verdict.Advise,
	}, shadowVerdicts(t.Context(), st, call), "with no record of orchestrating, no level refuses")

	call.orchestration = types.OrchestrationProven
	assert.Equal(t, map[types.GuardProfile]verdict.Decision{
		types.GuardProfileOff:      verdict.Deny,
		types.GuardProfileLight:    verdict.Deny,
		types.GuardProfileStandard: verdict.Deny,
		types.GuardProfileStrict:   verdict.Deny,
	}, shadowVerdicts(t.Context(), st, call), "orchestrator-groundwork refuses proof at every level, off included")

	call.from, call.orchestration = types.ThreadInferred, types.OrchestrationInferred
	for level, decision := range shadowVerdicts(t.Context(), st, call) {
		assert.Equal(t, verdict.Advise, decision, "an inferred thread is never refused, at %s", level)
	}
}

// A proven orchestrator at strict passes every orchestration call and is refused every
// piece of groundwork; a strict session with no record of orchestrating is only advised.
func TestOrchestratorGroundworkByRole(t *testing.T) {
	t.Parallel()
	at, notes := orchestratorFixture(t)
	st := costState{Tokens: 900_000, Streak: 20}
	call := func(line string, o types.Orchestration) mainCall {
		return mainCall{from: types.ThreadReported, window: 1_000_000, class: delegableClass(line, magusRepoAt), free: costFree(line, magusRepoAt), line: line,
			orchestration: o, work: rootWorkClass(line, at)}
	}
	strict := levelSetting(types.GuardProfileStrict)
	refuses := func(findings []costFinding) bool {
		return slices.ContainsFunc(findings, func(f costFinding) bool { return f.deny })
	}
	for _, line := range orchestrationLines(notes) {
		findings := mainFindings(t.Context(), strict, st, call(line, types.OrchestrationProven))
		assert.NotContains(t, denyByRule(findings), denyRuleOrchestratorGroundwork, line)
		assert.False(t, refuses(findings), line)
	}
	for _, g := range groundworkLines {
		rules := denyByRule(mainFindings(t.Context(), strict, st, call(g.line, types.OrchestrationProven)))
		assert.True(t, rules[denyRuleOrchestratorGroundwork], g.line)
		assert.NotContains(t, rules, denyRuleRootHeavyCommand, "an orchestrator is past the nudge: %s", g.line)
		assert.NotContains(t, rules, denyRuleRootRepeat, g.line)

		rules = denyByRule(mainFindings(t.Context(), levelSetting(types.GuardProfileOff), costState{}, call(g.line, types.OrchestrationProven)))
		assert.True(t, rules[denyRuleOrchestratorGroundwork], "at any size and level, off included: %s", g.line)

		findings := mainFindings(t.Context(), strict, st, call(g.line, types.OrchestrationInferred))
		assert.Contains(t, denyByRule(findings), denyRuleOrchestratorGroundwork, g.line)
		assert.False(t, refuses(findings), "an inferred record is only advised: %s", g.line)

		findings = mainFindings(t.Context(), strict, st, call(g.line, ""))
		assert.NotContains(t, denyByRule(findings), denyRuleOrchestratorGroundwork, g.line)
		assert.False(t, refuses(findings), "a strict session with no record is only advised: %s", g.line)
	}

	advise := builtin.Setting{Decision: builtin.Advise}
	f, ok := groundworkFinding(t.Context(), advise, call("git diff", types.OrchestrationProven))
	require.True(t, ok)
	assert.False(t, f.deny, "a workspace that sets the rule to advise is advised")
	_, ok = groundworkFinding(t.Context(), builtin.Setting{Decision: builtin.Off}, call("git diff", types.OrchestrationProven))
	assert.False(t, ok)
	inferred, _ := groundworkFinding(t.Context(), advise, call("git diff", types.OrchestrationInferred))
	search, _ := groundworkFinding(t.Context(), advise, call("rg x", types.OrchestrationInferred))
	assert.NotEqual(t, inferred.key, search.key, "advised once per kind of work")
}

// TestGroundworkNamesTheMergeScript: a merge or cherry-pick of job branches names, in the
// finding's first line, each script the workspace declares replaces it, and none where no
// script declares so.
func TestGroundworkNamesTheMergeScript(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	servesScript(t, root, "hack/dev/merge-job-branches.buzz", "merge job branches", "replaces:git merge", "replaces:git cherry-pick")
	servesScript(t, root, "hack/dev/merge-base-into-branches.buzz", "bring the base into each branch", "replaces:git merge")
	deny := builtin.Setting{Decision: builtin.Deny}
	call := func(line, workspace string) mainCall {
		return mainCall{from: types.ThreadReported, orchestration: types.OrchestrationProven, work: delegableIntegrate, line: line, root: workspace}
	}
	named := "This workspace's script for it, to merge job branches: `magus buzz hack/dev/merge-job-branches.buzz`"
	base := "This workspace's script for it, to bring the base into each branch: `magus buzz hack/dev/merge-base-into-branches.buzz`"
	for line, wantBase := range map[string]bool{"git cherry-pick abc123": false, "git merge job-branch": true, "git merge origin/main": true} {
		f, ok := groundworkFinding(t.Context(), deny, call(line, root))
		require.True(t, ok)
		assert.True(t, f.deny, line)
		assert.Equal(t, 1, strings.Count(f.say, named), line)
		first, _, _ := strings.Cut(f.say, "\n")
		assert.Contains(t, first, named, "advice keeps only the first line")
		if wantBase {
			assert.Contains(t, first, base, line)
		} else {
			assert.NotContains(t, f.say, "merge-base-into-branches", line)
		}

		f, _ = groundworkFinding(t.Context(), deny, call(line, t.TempDir()))
		assert.NotContains(t, f.say, "hack/", "%q in a workspace without the script", line)
	}
	f, _ := groundworkFinding(t.Context(), deny, call("git commit -m x", root))
	assert.NotContains(t, f.say, "hack/", "a commit is not a branch merge")
}

// A root folding a worker's commits with a reset or a rebase is refused, and the first line
// names the integrator's path: an integration job or an integrate spawn in the job's
// checkout, and the fold it runs there.
func TestGroundworkNamesTheIntegratorForAReset(t *testing.T) {
	t.Parallel()
	deny := builtin.Setting{Decision: builtin.Deny}
	call := func(line string) mainCall {
		return mainCall{from: types.ThreadReported, orchestration: types.OrchestrationProven, work: delegableIntegrate, line: line, root: t.TempDir()}
	}
	for _, line := range []string{"git reset --soft abc123", "git -C ../w reset HEAD~3", "git rebase -i origin/main"} {
		f, ok := groundworkFinding(t.Context(), deny, call(line))
		require.True(t, ok, line)
		assert.True(t, f.deny, line)
		first, _, _ := strings.Cut(f.say, "\n")
		assert.Contains(t, first, `"integrates": ["<branch>"]`, line)
		assert.Contains(t, first, "`<root>/integrate <job>`", line)
		assert.Contains(t, first, "`git reset --soft <checkpoint>`, then one commit", line)
	}
	for _, line := range []string{"git commit -m x", "git merge job-branch"} {
		f, _ := groundworkFinding(t.Context(), deny, call(line))
		assert.NotContains(t, f.say, "<root>/integrate", line)
	}
}

// Proof is the session's from its first bound spawn: its groundwork is refused from the
// next call, its graph reads pass, and a subagent of the same session is never judged.
func TestOrchestratorGroundworkAfterABoundSpawn(t *testing.T) {
	ctx, _ := fleetFixture(t, jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared})
	deps := levelDeps(t, types.GuardProfileLight)
	transcript := reportedMainTranscript(t, "s")
	judge := func(line, agent string) verdict.Judgment {
		return Judge(ctx, deps, Request{Input: line, Host: "claude-code", Session: "s", Agent: agent, Transcript: transcript})
	}

	require.NotEqual(t, string(denyRuleOrchestratorGroundwork), judge("git diff", "").Rule, "no record yet")
	require.NotEqual(t, verdict.Deny, judgeSpawn(ctx, t, deps, "haiku").Decision)

	v := judge("git show HEAD", "")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleOrchestratorGroundwork)}, judgedAs(v))
	assert.NotEqual(t, string(denyRuleOrchestratorGroundwork), judge("./magus explain internal/guard", "").Rule)
	assert.NotEqual(t, string(denyRuleOrchestratorGroundwork), judge("git show HEAD", "a1").Rule, "a subagent's diff is its job")
}

// The role is the session's: a root that handed a row out in one checkout is refused
// groundwork in another checkout of the same repository.
func TestOrchestratorGroundworkAcrossCheckouts(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	main := t.TempDir()
	commitCheckout(t, main)
	worker := linkedWorktree(t, main)
	forkedIn := location{cacheDir: t.TempDir(), workspace: main, dir: main}
	runIn := location{cacheDir: t.TempDir(), workspace: worker, dir: worker, policies: magusRepoAt.policies}
	who := hookAttribution{Host: "claude-code", Session: "s"}
	who.Transcript = reportedMainTranscript(t, who.Session)
	who = who.withTranscriptCaller(true)
	deps := strictDeps(t)
	judge := func() verdict.Judgment {
		return gradeMainCommand(t.Context(), deps, verdict.Judgment{Decision: verdict.Defer}, commandRuleInput{command: "./magus run lint docs"}, who, runIn)
	}

	require.NotEqual(t, string(denyRuleOrchestratorGroundwork), judge().Rule, "no row handed out yet")
	noteMainSpawn(forkedIn, who, "", "a1")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleOrchestratorGroundwork)}, judgedAs(judge()))
}

// A proven orchestrator's write inside a checkout is refused, but advised while the
// checkout is midway through a cherry-pick; notes, a leased caller and a session with no
// record are never judged. A handed-out row establishes proof on a host-reported thread.
func TestGradeMainWrite(t *testing.T) {
	deps := strictDeps(t)
	who := hookAttribution{Host: "claude-code", Session: "s"}
	grade := func(orchestrates types.Orchestration, path, lease string, prepare func(at location)) verdict.Judgment {
		at := handedOutFixture(t, jobtypes.Job{ID: "a1", State: jobtypes.StateRunning})
		who := who
		if orchestrates == types.OrchestrationProven {
			who.Transcript = reportedMainTranscript(t, who.Session)
			who = who.withTranscriptCaller(true)
		}
		if orchestrates != "" {
			writeCostState(hint.NewGate(at.cacheDir, who.factsKey()), costState{Forked: []string{"a1"}})
		}
		if prepare != nil {
			prepare(at)
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(at.workspace, path)
		}
		return gradeMainWrite(t.Context(), deps, verdict.Judgment{Decision: verdict.Defer}, path, lease, who, at)
	}

	v := grade(types.OrchestrationProven, "internal/a.go", "", nil)
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleOrchestratorGroundwork)}, judgedAs(v))

	v = grade(types.OrchestrationProven, "internal/a.go", "", func(at location) {
		require.NoError(t, os.WriteFile(filepath.Join(at.workspace, ".git", "CHERRY_PICK_HEAD"), []byte("abc\n"), 0o644))
	})
	assert.Equal(t, verdict.Advise, v.Decision, "resolving a conflict is integration")

	assert.Equal(t, verdict.Advise, grade(types.OrchestrationInferred, "internal/a.go", "", nil).Decision)
	assert.Equal(t, verdict.Defer, grade(types.OrchestrationProven, "AGENTS.md", "", nil).Decision)
	assert.Equal(t, verdict.Defer, grade(types.OrchestrationProven, filepath.Join(t.TempDir(), "plan.md"), "", nil).Decision)
	assert.Equal(t, verdict.Defer, grade(types.OrchestrationProven, "internal/a.go", "job-a", nil).Decision)
	assert.Equal(t, verdict.Defer, grade("", "internal/a.go", "", nil).Decision)
}

// PassingRouteSuite judges a delegating root in a checkout one commit behind
// origin/main: each line a refusal names is judged again and must pass.
type PassingRouteSuite struct {
	suite.Suite
	at   location
	deps Dependencies
	who  hookAttribution
	tip  string
}

func TestPassingRouteSuite(t *testing.T) { suite.Run(t, new(PassingRouteSuite)) }

func (s *PassingRouteSuite) SetupTest() {
	t := s.T()
	s.at = handedOutFixture(t, jobtypes.Job{ID: "a1", State: jobtypes.StateRunning})
	s.Require().NoError(os.RemoveAll(filepath.Join(s.at.workspace, ".git")))
	base := commitCheckout(t, s.at.workspace)
	s.tip = commitCheckout(t, s.at.workspace)
	fixtureGit(t, s.at.workspace, "update-ref", "refs/remotes/origin/main", s.tip)
	fixtureGit(t, s.at.workspace, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	fixtureGit(t, s.at.workspace, "checkout", "-q", "--detach", base)
	s.deps = strictDeps(t)
	s.who = hookAttribution{Host: "claude-code", Session: "s"}
	s.who.Transcript = reportedMainTranscript(t, s.who.Session)
	s.who = s.who.withTranscriptCaller(true)
	writeCostState(hint.NewGate(s.at.cacheDir, s.who.factsKey()), costState{Orchestrates: types.OrchestrationProven})
}

func (s *PassingRouteSuite) judge(line string) verdict.Judgment {
	return gradeMainCommand(s.T().Context(), s.deps, verdict.Judgment{Decision: verdict.Defer}, commandRuleInput{command: line}, s.who, s.at)
}

func (s *PassingRouteSuite) refused(line string) string {
	v := s.judge(line)
	s.Require().Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleOrchestratorGroundwork)}, judgedAs(v), line)
	return v.Reason
}

func (s *PassingRouteSuite) TestARefusedMergeNamesTheFastForwardThatPasses() {
	s.Contains(s.refused("git merge --no-ff feature"), "`git merge --ff-only <commit id>`")
	s.Equal(verdict.Defer, s.judge("git merge --ff-only "+s.tip).Decision)
}

func (s *PassingRouteSuite) TestARefusedCheckoutNamesTheSwitchThatPasses() {
	reason := s.refused("git checkout feature")
	s.Contains(reason, "`git switch feature`")
	s.Contains(reason, "`git merge --ff-only <commit id>`")
	s.Equal(verdict.Defer, s.judge("git switch feature").Decision)
}

func (s *PassingRouteSuite) TestNoRouteIsNamedForAnotherRefusedLine() {
	for _, line := range []string{"git merge --abort", "git checkout -b feature", "git commit -m x"} {
		s.NotContains(s.refused(line), "--ff-only", line)
	}
}

// handedOutFixture is orchestratorFixture over a job store holding rows.
func handedOutFixture(t *testing.T, rows ...jobtypes.Job) location {
	t.Helper()
	root, cacheDir := fixture.SeedLeases(t, rows...)
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
	return location{cacheDir: cacheDir, workspace: root, dir: root}
}

// The role persists once a session hands out work, including after its rows are reaped.
func TestReportedHostsRetainCoordinatorRoleAfterReap(t *testing.T) {
	for _, host := range []string{"claude-code", "codex"} {
		t.Run(host, func(t *testing.T) {
			at := handedOutFixture(t)
			var transcript string
			if host == "claude-code" {
				transcript = reportedMainTranscript(t, "parent")
			} else {
				home := t.TempDir()
				t.Setenv("CODEX_HOME", home)
				require.NoError(t, os.MkdirAll(filepath.Join(home, "sessions"), 0o700))
				transcript = filepath.Join(home, "sessions", "rollout.jsonl")
				require.NoError(t, os.WriteFile(transcript, []byte(`{"type":"session_meta","payload":{"id":"parent","source":"vscode","thread_source":"user"}}`+"\n"), 0o600))
			}
			who := (hookAttribution{Host: host, Session: "parent", Transcript: transcript}).withTranscriptCaller(false)
			thread, from := callerThread(who, "")
			require.Equal(t, types.AgentThreadMain, thread)
			require.Equal(t, types.ThreadReported, from)
			facts := hint.NewGate(at.cacheDir, who.factsKey())
			now := time.Now()
			st := costState{Forks: map[string]int64{"worker": now.UnixNano()}}
			confirmForks(&st, func(id string) (jobtypes.Job, bool) {
				return jobtypes.Job{ID: id, Created: now.Unix()}, true
			}, now)
			require.Equal(t, types.OrchestrationProven, st.Orchestrates)
			writeCostState(facts, st)
			for range 3 {
				role := callerOrchestration(at, who, thread, from, "")
				require.Equal(t, types.OrchestrationProven, role)
				for _, work := range []types.DelegableClass{types.DelegableRead, types.DelegableEdit} {
					f, ok := groundworkFinding(t.Context(), builtin.Setting{Decision: builtin.Deny}, mainCall{orchestration: role, work: work})
					require.True(t, ok)
					assert.True(t, f.deny)
				}
			}
			other := who
			other.Session = "other"
			assert.Empty(t, callerOrchestration(at, other, thread, from, ""))
			worker := who
			worker.Agent = "worker"
			workerThread, workerFrom := callerThread(worker, "lease")
			assert.Empty(t, callerOrchestration(at, worker, workerThread, workerFrom, "lease"))
		})
	}
}

// A record naming handed-out rows but holding no proof yet is judged by which rows are
// live. Once proven, the role stays whatever the rows do.
func TestOrchestrationFollowsTheLiveRows(t *testing.T) {
	who := hookAttribution{Host: "claude-code", Session: "s"}
	role := func(at location) types.Orchestration {
		return orchestration(sessionCostState(at, who, liveRowLookup(t.Context(), at), time.Now()), types.ThreadReported)
	}
	for _, tc := range []struct {
		name  string
		state jobtypes.State
		want  types.Orchestration
	}{
		{"a fork still declared", jobtypes.StateDeclared, types.OrchestrationProven},
		{"a worker running", jobtypes.StateRunning, types.OrchestrationProven},
		{"a worker that exited, awaiting its wait", jobtypes.StateExited, types.OrchestrationProven},
		{"every row passed", jobtypes.StatePass, ""},
		{"every row failed", jobtypes.StateFail, ""},
	} {
		at := handedOutFixture(t, jobtypes.Job{ID: "a1", State: tc.state}, jobtypes.Job{ID: "a2", State: jobtypes.StatePass})
		writeCostState(hint.NewGate(at.cacheDir, who.factsKey()), costState{Forked: []string{"a1", "a2"}})
		assert.Equal(t, tc.want, role(at), tc.name)
	}

	judged := time.Now()
	at := handedOutFixture(t, jobtypes.Job{ID: "own", State: jobtypes.StateRunning})
	facts := hint.NewGate(at.cacheDir, who.factsKey())
	writeCostState(facts, costState{Forked: []string{"own"}, Forks: map[string]int64{"own": judged.UnixNano()}})
	require.Equal(t, types.OrchestrationProven, role(at))
	fixtureGit(t, at.workspace, "init", "-q", "-b", "main")
	commitCheckout(t, at.workspace)
	bindOnExec(t.Context(), at, who, "./magus job exec own")
	assert.Empty(t, readCostState(facts).Forked, "a row the session takes itself is no longer handed out")
	st := sessionCostState(at, who, func(string) (jobtypes.Job, bool) { return jobtypes.Job{}, false }, time.Now())
	assert.Equal(t, types.OrchestrationProven, orchestration(st, types.ThreadReported))
	assert.Equal(t, types.OrchestrationInferred, orchestration(st, types.ThreadInferred))
	assert.Empty(t, readCostState(facts).Forks)
	assert.Equal(t, []string{"own"}, readCostState(facts).Held, "it runs the row's check as its holder")
	releaseOnEnd(at, who, "./magus job exit own --stdin")
	_, err := jobs.NewStore(at.jobs()).Update(t.Context(), "own", func(cur *jobtypes.Job) { cur.State = jobtypes.StateExited })
	require.NoError(t, err)
	assert.Equal(t, types.OrchestrationProven, role(at), "the session retains its coordinator role after its row exits")
}

// Where no spawn would pass, groundwork names the row to hold rather than the spawn it
// cannot make.
func TestGroundworkNamesJobExecWhenSpawningIsBroken(t *testing.T) {
	t.Parallel()
	call := mainCall{from: types.ThreadReported, orchestration: types.OrchestrationProven, work: types.DelegableRead}
	f, ok := groundworkFinding(t.Context(), builtin.Setting{Decision: builtin.Deny}, call)
	require.True(t, ok)
	assert.Contains(t, f.say, "spawn a worker")

	call.spawnBroken = "harness claude-code maps no model"
	f, ok = groundworkFinding(t.Context(), builtin.Setting{Decision: builtin.Deny}, call)
	require.True(t, ok)
	assert.True(t, f.deny)
	assert.Contains(t, f.say, "spawning is broken: harness claude-code maps no model; take a row with `./magus job exec <row>`")
}

// While ./magus is absent or built from another contract, rebuilding it
// is the root's own work. Once they agree, the build is integration again.
func TestRootRebuildsAStaleBinary(t *testing.T) {
	t.Parallel()
	at, _ := orchestratorFixture(t)
	require.NoError(t, os.Remove(filepath.Join(at.workspace, "magus")))
	assert.Empty(t, rootWorkClass("./magus run go-build .", at), "no binary yet")
	assert.Empty(t, rootWorkClass(ward.BootstrapCommand, at), "no binary yet")

	require.NoError(t, os.WriteFile(filepath.Join(at.workspace, "magus"), []byte("binary"), 0o755))
	assert.Equal(t, delegableIntegrate, rootWorkClass("./magus run go-build .", at), "a tree that carries no contract")

	writeSource(t, at.workspace, "internal/commands/testdata/api.lock")
	assert.True(t, differs(contract.Check(at.workspace)))
	assert.Empty(t, rootWorkClass("./magus run go-build .", at), "a binary built from another contract")
	assert.Empty(t, rootWorkClass(ward.BootstrapCommand, at))
	rebuild := fmt.Sprintf("GOEXPERIMENT=jsonv2 go -C %s run -trimpath ./cmd/magus run go-build --no-cache .", shellQuoted(at.workspace))
	assert.Empty(t, rootWorkClass(rebuild, at), "the stale-binary remedy runs as the root is handed it")
	assert.Equal(t, delegableIntegrate, rootWorkClass("./magus run go-build . && git add -A", at), "only alone on its line")
	assert.Equal(t, delegableIntegrate, rootWorkClass("./magus run generate .", at), "only the build")
}

// strictDeps is a workspace at the strict level with nothing else declared.
func strictDeps(t *testing.T) Dependencies {
	t.Helper()
	return levelDeps(t, types.GuardProfileStrict)
}

// The meters judge the main thread only, advise it at any level, and leave a subagent's
// calls alone.
func TestMainThreadCommandsAreJudgedByTheCostRules(t *testing.T) {
	ctx, cache := spawnFixture(t)
	deps := strictDeps(t)
	main := hookAttribution{Host: "claude-code", Session: "s"}
	writeCostState(hint.NewGate(cache, main.factsKey()), costState{Streak: 7})
	judge := func(agent string) verdict.Judgment {
		return Judge(ctx, deps, Request{Input: "git diff", Host: "claude-code", Session: "s", Agent: agent})
	}

	inferred := judge("")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Advise, Rule: string(denyRuleRootHeavyCommand)}, judgedAs(inferred),
		"the host has named no subagent, so the thread is inferred")

	assert.NotEqual(t, verdict.Deny, judge("a1").Decision, "a subagent's diff is its job")
	assert.NotEqual(t, verdict.Deny, judge("a1").Decision)

	assert.NotEqual(t, verdict.Deny, judge("").Decision, "the host has now named a subagent, and a strict meter still only advises")
}

// A spawn naming no model is refused at strict. A row forked with no model tier has no tier
// to compare a named model against, and the declaration is never opened for it.
func TestMainThreadSpawnsAreJudgedByTheSpawnRules(t *testing.T) {
	ctx, _ := fleetFixture(t, jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared, Agent: &jobtypes.Agent{Model: jobtypes.Model{ID: "haiku"}, Worker: jobtypes.Worker{Type: jobtypes.WorkerTypeResumed}}})
	deps := strictDeps(t)
	asked := 0
	deps.ModelTiers = func() *tier.Set {
		asked++
		return testModelTiers(t, "claude-code")
	}
	reportedMainTranscript(t, "s")

	v := judgeSpawn(ctx, t, deps, "")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleSpawnNamesModel)}, judgedAs(v))

	v = judgeSpawn(ctx, t, deps, "opus")
	assert.NotEqual(t, string(denyRuleSpawnNamesModel), v.Rule, "the row records no model tier")
	assert.NotEqual(t, string(denyRuleSpawnAboveModelTier), v.Rule)
	assert.Zero(t, asked, "a row with no tier never opens the declaration")
}

// The main session starting a desktop session passes every spawn rule, built-in and
// workspace alike; a leased caller starting one is still judged.
func TestRootStartSessionPassesTheSpawnRules(t *testing.T) {
	for _, tc := range []struct{ host, tool string }{
		{"claude-code", "mcp__ccd_session__start_session"},
		{"codex", "mcp__codex_app__create_thread"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			ctx, _ := spawnFixture(t)
			probe := &spawnRuleProbe{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "no"}}
			deps := strict(Dependencies{SpawnRule: probe.rule()})
			judge := func(tool, lease, agent string) verdict.Judgment {
				return Judge(ctx, deps, Request{Host: tc.host, Lease: lease, ObservesSkillLoads: true, Input: hookJSON(t, map[string]any{
					"session_id": "s", "agent_id": agent, "hook_event_name": "PreToolUse", "tool_name": tool,
					"tool_input": map[string]any{"title": "Review", "prompt": "Read internal/job and report.", "model": "sonnet"},
				})})
			}

			assert.Equal(t, verdict.Defer, judge(tc.tool, "", "").Decision)
			assert.Empty(t, probe.asked)
			assert.Equal(t, verdict.Deny, judge(tc.tool, "scout", "").Decision)
			assert.Equal(t, verdict.Deny, judge(tc.tool, "", "child").Decision)
			if tc.host == "codex" {
				assert.Equal(t, verdict.Deny, judge("spawn_agent", "", "").Decision)
			}
		})
	}
}

// At strict a spawn runs at the model tier its row was forked at, compared by rank through
// the host's aliases, and the refusal names the row's whole assignment.
func TestSpawnNamesModelComparesModelTierRanks(t *testing.T) {
	set := testModelTiers(t, "claude-code")
	ctx := tierFixture(t, set, jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared})
	deps := strictDeps(t)
	deps.ModelTiers = func() *tier.Set { return set }
	reportedMainTranscript(t, "s")

	v := judgeSpawn(ctx, t, deps, "haiku")
	assert.NotEqual(t, string(denyRuleSpawnNamesModel), v.Rule, "haiku is the economy alias")

	v = judgeSpawn(ctx, t, deps, "opus")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleSpawnNamesModel)}, judgedAs(v))
	assert.Contains(t, v.Reason, `magus workspace: this spawn runs opus, model tier principal (rank 2), and job scout was forked at `+
		`economy (rank 0) -> haiku, matrix: "two files" at hack/tiers.buzz:12; spawn it on haiku, or re-fork the job at the tier its work needs.`)

	v = judgeSpawn(ctx, t, deps, "claude-haiku-5-5")
	assert.Equal(t, verdict.Deny, v.Decision, "an id no alias names has no tier")
	assert.Contains(t, v.Reason, "claude-haiku-5-5, which harness claude-code maps to no model tier",
		"a denial for another reason than the last speaks in full")
}

// The shipped declaration maps full ids, and a host's spawn tool may take only the short
// name a mgs_listModels row declares as its alias. That alias resolves the spawn's tier.
func TestSpawnNamesModelResolvesAHarnessRowsAlias(t *testing.T) {
	set, err := tier.NewSet(tier.Declaration{
		Enum: "ModelTier", Site: "hack/tiers.buzz:3", Cases: []string{"economy", "standard", "principal"}, Default: 1,
		Bounds: []tier.Bounds{{}, {}, {}},
		Skills: []tier.SkillVariant{tier.SkillVariantFull, tier.SkillVariantShort, tier.SkillVariantShort},
		Hosts:  map[string][]string{"claude-code": {"claude-haiku-5-5", "claude-sonnet-5-5", "claude-opus-5-5"}},
	})
	require.NoError(t, err)
	ctx := tierFixture(t, set, jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared})
	deps := strictDeps(t)
	deps.ModelTiers = func() *tier.Set { return set }
	deps.ModelRows = func() []model.Row {
		return []model.Row{
			{ID: "claude-haiku-5-5", Tier: "economy", Alias: "haiku"},
			{ID: "claude-opus-5-5", Tier: "principal", Alias: "opus"},
		}
	}
	reportedMainTranscript(t, "s")

	v := judgeSpawn(ctx, t, deps, "haiku")
	assert.NotEqual(t, string(denyRuleSpawnNamesModel), v.Rule, "haiku is the economy row's alias")

	v = judgeSpawn(ctx, t, deps, "opus")
	assert.Equal(t, verdict.Deny, v.Decision)
	assert.Contains(t, v.Reason, "this spawn runs opus, model tier principal (rank 2), and job scout was forked at economy (rank 0)")
}

type LeasedNestedSpawnSuite struct{ suite.Suite }

func TestLeasedNestedSpawnSuite(t *testing.T) {
	suite.Run(t, new(LeasedNestedSpawnSuite))
}

func (s *LeasedNestedSpawnSuite) judge(model string, off bool) verdict.Judgment {
	t := s.T()
	set := testModelTiers(t, "claude-code")
	ctx := tierFixture(t, set, jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared})
	deps := strictDeps(t)
	deps.ModelTiers = func() *tier.Set { return set }
	if off {
		deps.Builtins[string(denyRuleSpawnNamesModel)] = builtin.Setting{Decision: builtin.Off}
	}
	return judgeLeasedNestedSpawn(ctx, t, deps, model)
}

func (s *LeasedNestedSpawnSuite) check(v verdict.Judgment, decision verdict.Decision, rule, reasonPart string) {
	if reasonPart != "" {
		s.Contains(v.Reason, reasonPart)
	}
	want := verdict.Judgment{APIVersion: v.APIVersion, Decision: decision, Rule: rule,
		LeaseFrom: v.LeaseFrom}
	v.Reason, v.NextSteps = "", nil
	s.Equal(want, v)
}

func (s *LeasedNestedSpawnSuite) TestMissingModelIsDenied() {
	s.check(s.judge("", false), verdict.Deny, string(denyRuleSpawnNamesModel), "this spawn names no model")
}

func (s *LeasedNestedSpawnSuite) TestPrincipalModelIsDeniedForEconomyRow() {
	s.check(s.judge("opus", false), verdict.Deny, string(denyRuleSpawnNamesModel),
		"model tier principal (rank 2), and job scout was forked at economy (rank 0)")
}

func (s *LeasedNestedSpawnSuite) TestEconomyModelMatchesRow() {
	s.check(s.judge("haiku", false), verdict.Defer, "", "")
}

func (s *LeasedNestedSpawnSuite) TestOffKeepsModelOmissionAllowed() {
	s.check(s.judge("", true), verdict.Defer, "", "")
}

func TestSpawnModelTiersReadInstalledClaudeCodeRows(t *testing.T) {
	if _, registered := project.DefaultSpellRegistry().Lookup("claude-code"); !registered {
		t.Cleanup(func() { project.DefaultSpellRegistry().UnregisterSpell("claude-code") })
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	root := t.TempDir()
	file := filepath.Join(root, "magusfile.buzz")
	require.NoError(t, os.WriteFile(file, []byte(fmt.Sprintf(`import "%s/libs/spell/claude-code/harness" as claude;`, filepath.ToSlash(repo))), 0o644))
	_, err = interp.Parse(t.Context(), &interp.Source{Dir: root, Files: []string{file}, Engine: "buzz"})
	require.NoError(t, err)
	descriptor, _, err := agent.LoadHarness(t.Context(), root, "claude-code")
	require.NoError(t, err)
	require.NotNil(t, descriptor.Tools)
	set, err := tier.NewSet(tier.Declaration{
		Enum: "ModelTier", Site: "magusfile.buzz:3", Cases: []string{"routine", "bounded", "design", "frontier"}, Default: 1,
		Bounds: []tier.Bounds{{}, {}, {}, {}},
		Skills: []tier.SkillVariant{tier.SkillVariantFull, tier.SkillVariantShort, tier.SkillVariantShort, tier.SkillVariantShort},
		Hosts:  map[string][]string{"claude-code": {"claude-haiku-5-5", "claude-sonnet-5-5", "claude-opus-5-5", "claude-fable-5-2"}},
	})
	require.NoError(t, err)
	tools := *descriptor.Tools
	for _, f := range agent.ToolFiles(tools, &agent.ModelFacts{Rows: descriptor.Models, Tiers: set}) {
		path := filepath.Join(root, f.Path)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(f.Content), 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, tools.Dir, types.ToolHostFile), []byte(descriptor.ID+"\n"), 0o644))
	facts, err := agent.FindToolRows(root, descriptor.ID).Models()
	require.NoError(t, err)
	assert.Equal(t, descriptor.Models, facts.Rows, "the hook reads the same model facts the harness publishes")
	for _, tc := range []struct {
		model, tier, parent string
		allow               bool
	}{
		{"opus", "design", "claude-opus-5-5", true},
		{"sonnet", "bounded", "claude-sonnet-5-5", true},
		{"haiku", "routine", "claude-haiku-5-5", true},
		{"fable", "frontier", "claude-fable-5-2", true},
		{"Opus", "design", "claude-opus-5-5", false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			ctx := tierFixture(t, facts.Tiers, jobtypes.Job{ID: "scout", Agent: &jobtypes.Agent{Model: jobtypes.Model{Tier: tc.tier}, Worker: jobtypes.Worker{Type: jobtypes.WorkerTypeResumed}}, ReadOnly: true, State: jobtypes.StateDeclared})
			deps := strictDeps(t)
			deps.ModelTiers = func() *tier.Set { return facts.Tiers }
			deps.ModelRows = func() []model.Row { return facts.Rows }
			at := hookLocation(ctx, deps)
			reportedMainTranscript(t, "s")
			writeCostState(hint.NewGate(at.cacheDir, hookAttribution{Host: "claude-code", Session: "s"}.factsKey()), costState{Model: tc.parent})
			v := judgeSpawn(ctx, t, deps, tc.model)
			if tc.allow {
				assert.Equal(t, verdict.Judgment{Decision: verdict.Defer}, judgedAs(v), v.Reason+v.Context)
				if tc.model == "sonnet" {
					deps.Builtins = levelDeps(t, types.GuardProfileStandard).Builtins
					higher := judgeSpawn(ctx, t, deps, "opus")
					assert.Equal(t, verdict.Advise, higher.Decision, "a child above its parent is advised, never refused")
					assert.Contains(t, higher.Context, "above this session's model")
				}
			} else {
				assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleSpawnNamesModel)}, judgedAs(v))
				assert.Contains(t, v.Reason, "maps to no model tier")
			}
		})
	}
}

// A declaration that maps no model for the spawning host is refused at strict, naming the
// hosts entry to add.
func TestSpawnNamesModelNamesTheHostEntryToAdd(t *testing.T) {
	set := testModelTiers(t, "other-host")
	ctx := tierFixture(t, set, jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared})
	deps := strictDeps(t)
	deps.ModelTiers = func() *tier.Set { return set }
	reportedMainTranscript(t, "s")

	v := judgeSpawn(ctx, t, deps, "haiku")

	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleSpawnNamesModel)}, judgedAs(v))
	assert.Contains(t, v.Reason, "maps no model for harness claude-code: its hosts are other-host")
	assert.Contains(t, v.Reason, "add a claude-code entry to the hosts magus\\modelTiers declares")
}

// A spawn on a tier ranked above its row's is advised, never refused, and one at or below
// it is not.
func TestSpawnAboveModelTierAdvisesByRank(t *testing.T) {
	set := testModelTiers(t, "claude-code")
	ctx := tierFixture(t, set, jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared})
	deps := levelDeps(t, types.GuardProfileStandard)
	deps.ModelTiers = func() *tier.Set { return set }
	reportedMainTranscript(t, "s")

	v := judgeSpawn(ctx, t, deps, "haiku")
	assert.NotEqual(t, string(denyRuleSpawnAboveModelTier), v.Rule)

	v = judgeSpawn(ctx, t, deps, "opus")
	assert.Equal(t, verdict.Advise, v.Decision, "it never refuses")
	assert.Contains(t, v.Context, `this spawn runs opus, model tier principal (rank 2), above job scout's economy (rank 0) -> haiku, matrix: "two files" at hack/tiers.buzz:12`)
}

// A root-context-budget figure above every window the model table holds is refused as a
// misdeclaration on the main thread's commands; with no table there is nothing to bound it.
func TestBudgetTokensPastEveryWindowIsRefused(t *testing.T) {
	deps := strictDeps(t)
	deps.Builtins[string(denyRuleRootContextBudget)] = builtin.Setting{Decision: builtin.Advise, Tokens: 2_000_000}
	judge := func(rows bool) verdict.Judgment {
		ctx, _ := spawnFixture(t)
		d := deps
		if rows {
			d.ModelRows = fixtureModelSource
		}
		return Judge(ctx, d, Request{Input: "ls", Host: "claude-code", Session: "s", Transcript: reportedMainTranscript(t, "s")})
	}

	assert.NotEqual(t, string(denyRuleRootContextBudget), judge(false).Rule, "no rows, no window to bound by")

	v := judge(true)
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleRootContextBudget)}, judgedAs(v))
	assert.Contains(t, v.Reason, string(types.GuardRuleMisdeclared))
	assert.Contains(t, v.Reason, `built-in rule "root-context-budget": tokens is 2000000, past the largest context window in the model table (1000000); give 1000000 or less`)
}

func TestBudgetPastEveryWindowReadsTheTableOnlyForAStatedFigure(t *testing.T) {
	t.Parallel()
	reads := 0
	table := func() model.Table {
		reads++
		return model.InEffect(fixtureModelRows, nil)
	}
	_, refused := budgetPastEveryWindow(builtin.Setting{Decision: builtin.Deny}, table)
	assert.False(t, refused)
	assert.Zero(t, reads, "no figure, no table")
	_, refused = budgetPastEveryWindow(builtin.Setting{Decision: builtin.Off, Tokens: 5_000_000}, table)
	assert.False(t, refused, "an off rule fires at no figure")
	_, refused = budgetPastEveryWindow(builtin.Setting{Decision: builtin.Advise, Tokens: 1_000_000}, table)
	assert.False(t, refused, "the largest window itself is reachable")
	_, refused = budgetPastEveryWindow(builtin.Setting{Decision: builtin.Advise, Tokens: 1_000_001}, table)
	assert.True(t, refused)
}

// levelDeps is a workspace at level with nothing else declared.
func levelDeps(t *testing.T, level types.GuardProfile) Dependencies {
	t.Helper()
	expanded, err := builtin.ResolveProfile(level, nil)
	require.NoError(t, err)
	resolved, err := builtin.Resolve(expanded)
	require.NoError(t, err)
	return Dependencies{Builtins: resolved, TierRule: tierWithin}
}

// tierWithin is tier.Ceiling's ordering without its allowance for an unassigned tier.
func tierWithin(parent, child tier.Tier) error { return child.Within(parent) }

// testModelTiers is the shipped tier shape with host mapping its aliases and an economy
// context cap of 100k.
func testModelTiers(t *testing.T, host string) *tier.Set {
	t.Helper()
	set, err := tier.NewSet(tier.Declaration{
		Enum: "ModelTier", Site: "hack/tiers.buzz:3", Cases: []string{"economy", "standard", "principal"}, Default: 1,
		Bounds: []tier.Bounds{{MaxContext: 100_000}, {}, {}},
		Skills: []tier.SkillVariant{tier.SkillVariantFull, tier.SkillVariantShort, tier.SkillVariantShort},
		Hosts:  map[string][]string{host: {"haiku", "sonnet", "opus"}},
	})
	require.NoError(t, err)
	return set
}

// tierFixture forks rows through a job store that assigns their model tiers from set, every
// one at economy by a matrix, and pins the location there.
func tierFixture(t *testing.T, set *tier.Set, rows ...jobtypes.Job) context.Context {
	t.Helper()
	testkit.Isolate(t)
	root, cacheDir := testkit.NewRepository(t, nil).Root(), t.TempDir()
	matrix := func(context.Context, types.ModelTierRequest) (*tier.Assignment, error) {
		return &tier.Assignment{Name: "economy", Rank: 0, Skills: tier.SkillVariantFull, Reason: "two files", Site: "hack/tiers.buzz:12"}, nil
	}
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: root, ModelTiers: set, ModelTierMatrix: matrix, SpawnRule: tierWithin})
	for _, row := range rows {
		row.Validated = 1
		_, err := store.Update(t.Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
		require.NoError(t, err)
	}
	return withSecrets(context.WithValue(t.Context(), locationKey{}, location{cacheDir: cacheDir, workspace: root}))
}

// judgeSpawn judges a Claude Code main-thread spawn of job scout on model, "" for none.
func judgeSpawn(ctx context.Context, t *testing.T, deps Dependencies, model string) verdict.Judgment {
	t.Helper()
	input := map[string]any{"description": "orchestrator/scout scout", "prompt": "Read internal/job and report."}
	if model != "" {
		input["model"] = model
	}
	return Judge(ctx, deps, Request{Host: "claude-code", Transcript: fixtureMainTranscript("s"), Input: hookJSON(t, map[string]any{
		"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "Agent", "tool_input": input,
	})})
}

func judgeLeasedNestedSpawn(ctx context.Context, t *testing.T, deps Dependencies, model string) verdict.Judgment {
	t.Helper()
	who := hookAttribution{Host: "claude-code", Session: "s", Agent: "worker"}
	require.True(t, recordSkillLoad(hint.NewGate(hookLocation(ctx, deps).cacheDir, who.skillsKey()), multiAgentSkill.String()))
	input := map[string]any{"description": "orchestrator/scout scout", "prompt": "Read internal/job and report."}
	if model != "" {
		input["model"] = model
	}
	return Judge(ctx, deps, Request{
		Host: "claude-code", Session: "s", Agent: "worker", Lease: "scout", ObservesSkillLoads: true,
		Input: hookJSON(t, map[string]any{
			"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "Agent", "tool_input": input,
		}),
	})
}

// RootGroundworkSuite judges a root whose bound spawn proves it delegates.
type RootGroundworkSuite struct {
	suite.Suite
	layers ctxLayers
	deps   Dependencies
}

func TestRootGroundworkSuite(t *testing.T) { suite.Run(t, new(RootGroundworkSuite)) }

func (s *RootGroundworkSuite) SetupTest() {
	s.layers, _ = fleetLayers(s.T(), jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared})
	s.deps = levelDeps(s.T(), types.GuardProfileLight)
	reportedMainTranscript(s.T(), "s")
	s.Require().NotEqual(verdict.Deny, judgeSpawn(s.testContext(), s.T(), s.deps, "haiku").Decision)
}

func (s *RootGroundworkSuite) judge(line string) verdict.Judgment {
	return Judge(s.testContext(), s.deps, Request{Input: line, Host: "claude-code", Session: "s", Transcript: fixtureMainTranscript("s")})
}

// The root must reopen the acceptance evidence a worker names by ref.
func (s *RootGroundworkSuite) TestRootReadsAnOutputRefWhileARowIsLive() {
	s.NotEqual(string(denyRuleOrchestratorGroundwork), s.judge("./magus -C /w query output r1a2b3c4").Rule)
}

func (s *RootGroundworkSuite) TestRootReadsAnOutputRefWithIdentity() {
	s.NotEqual(string(denyRuleOrchestratorGroundwork), s.judge("./magus query output --identity r1a2b3c4").Rule)
}

func (s *RootGroundworkSuite) TestRootReadsAnOutputRefWithProblems() {
	s.NotEqual(string(denyRuleOrchestratorGroundwork), s.judge("./magus query output --problems r1a2b3c4").Rule)
}

func (s *RootGroundworkSuite) TestRootDiffReadWhileARowIsLiveIsStillGroundwork() {
	v := s.judge("git show HEAD")
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleOrchestratorGroundwork)}, judgedAs(v))
}

func (s *RootGroundworkSuite) TestRootOutputRefThatWritesAFileIsStillGroundwork() {
	v := s.judge("./magus --tee out.log query output r1a2b3c4")
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleOrchestratorGroundwork)}, judgedAs(v))
}

func (s *RootGroundworkSuite) testContext() context.Context { return s.layers.of(s.T()) }

// RootCitedReadSuite judges a root reading a file a filed job result names.
type RootCitedReadSuite struct {
	suite.Suite
	layers ctxLayers
	deps   Dependencies
}

func (s *RootCitedReadSuite) testContext() context.Context { return s.layers.of(s.T()) }

func (s *RootCitedReadSuite) judge(line string) verdict.Judgment {
	return Judge(s.testContext(), s.deps, Request{Input: line, Host: "claude-code", Session: "s", Transcript: fixtureMainTranscript("s")})
}

func TestRootCitedReadSuite(t *testing.T) { suite.Run(t, new(RootCitedReadSuite)) }

func (s *RootCitedReadSuite) SetupTest() {
	research := jobtypes.Job{ID: "research", ReadOnly: true, State: jobtypes.StateExited}
	s.layers, _ = fleetLayers(s.T(), jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared}, research)
	s.deps = levelDeps(s.T(), types.GuardProfileLight)
	storeTries(s.T(), hookLocation(s.testContext(), s.deps), filedResult("research", &jobtypes.Result{
		ChangedPaths: []string{},
		Unresolved:   jobtypes.Unresolved{Risks: []string{"`docs/guide/page.md:12` contradicts internal/guard/root.go"}},
	}))
	reportedMainTranscript(s.T(), "s")
	s.Require().NotEqual(verdict.Deny, judgeSpawn(s.testContext(), s.T(), s.deps, "haiku").Decision)
}

func (s *RootCitedReadSuite) TestRootReadsAFileAResultCites() {
	s.NotEqual(string(denyRuleOrchestratorGroundwork), s.judge("cat docs/guide/page.md").Rule)
}

func (s *RootCitedReadSuite) TestRootReadOfAnUncitedFileIsStillGroundwork() {
	v := s.judge("cat docs/guide/other.md")
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleOrchestratorGroundwork)}, judgedAs(v))
}

func (s *RootCitedReadSuite) TestRootReadOfACitedAndAnUncitedFileIsStillGroundwork() {
	v := s.judge("cat docs/guide/page.md docs/guide/other.md")
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleOrchestratorGroundwork)}, judgedAs(v))
}

// RecoversOwnCheckoutSuite pins which line is the root's own recovery entry.
type RecoversOwnCheckoutSuite struct {
	suite.Suite
	root string
}

func TestRecoversOwnCheckoutSuite(t *testing.T) {
	suite.Run(t, new(RecoversOwnCheckoutSuite))
}

func (s *RecoversOwnCheckoutSuite) SetupTest() {
	s.root = s.T().TempDir()
}

func (s *RecoversOwnCheckoutSuite) TestTheDeclaredHookWithRecoverIsRootWork() {
	declareCheckoutHook(s.T(), s.root)
	s.True(recoversOwnCheckout("./magus buzz "+testCheckoutHook+" -- --recover", s.root))
}

func (s *RecoversOwnCheckoutSuite) TestARenamedHookIsReadFromMagusYAML() {
	body := "checkout:\n  bootstrap: tools/ready.buzz\n"
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magus.yaml"), []byte(body), 0o644))
	s.True(recoversOwnCheckout("./magus buzz tools/ready.buzz -- --recover", s.root))
	s.False(recoversOwnCheckout("./magus buzz "+testCheckoutHook+" -- --recover", s.root))
}

func (s *RecoversOwnCheckoutSuite) TestNoDeclaredHookRecoversNothing() {
	s.False(recoversOwnCheckout("./magus buzz "+testCheckoutHook+" -- --recover", s.root))
}

func (s *RecoversOwnCheckoutSuite) TestTheHookWithoutRecoverIsNotRecovery() {
	declareCheckoutHook(s.T(), s.root)
	s.False(recoversOwnCheckout("./magus buzz "+testCheckoutHook+" -- --force", s.root))
}

func (s *RecoversOwnCheckoutSuite) TestASecondCommandIsNotRecovery() {
	declareCheckoutHook(s.T(), s.root)
	s.False(recoversOwnCheckout("./magus buzz "+testCheckoutHook+" -- --recover && git push", s.root))
}

// RefreshesOwnCheckoutSuite pins which move of the root's own checkout to its base branch
// tip, and which build there, is the root's work. The checkout is detached one commit
// behind origin/main.
type RefreshesOwnCheckoutSuite struct {
	suite.Suite
	at   location
	rows []jobtypes.Job
	tip  string
	base string
}

func TestRootRefreshesOwnCheckoutSuite(t *testing.T) {
	suite.Run(t, new(RefreshesOwnCheckoutSuite))
}

func (s *RefreshesOwnCheckoutSuite) SetupTest() {
	t := s.T()
	s.at, _ = orchestratorFixture(t)
	s.Require().NoError(os.Remove(filepath.Join(s.at.workspace, ".git")))
	s.base = commitCheckout(t, s.at.workspace)
	s.tip = commitCheckout(t, s.at.workspace)
	fixtureGit(t, s.at.workspace, "update-ref", "refs/remotes/origin/main", s.tip)
	fixtureGit(t, s.at.workspace, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	fixtureGit(t, s.at.workspace, "checkout", "-q", "--detach", s.base)
	s.rows = []jobtypes.Job{{ID: "a1", State: jobtypes.StateRunning}}
}

func (s *RefreshesOwnCheckoutSuite) refreshes(line string) bool {
	return refreshesCheckout(jobs.WithSnapshot(s.T().Context(), jobs.Snapshot{Rows: s.rows}), line, s.at, nil)
}

func (s *RefreshesOwnCheckoutSuite) TestAFastForwardToTheTipIsRootWork() {
	s.True(s.refreshes("git merge --ff-only origin/main"))
	s.True(s.refreshes("git checkout --detach origin/main"))
	s.True(s.refreshes(fmt.Sprintf("git checkout %s --detach", s.tip)))
}

func (s *RefreshesOwnCheckoutSuite) TestAnyOtherMoveIsIntegration() {
	s.False(s.refreshes("git merge origin/main"), "a merge that may record a commit")
	s.False(s.refreshes("git merge --ff-only "+s.base), "not the tip")
	s.False(s.refreshes("git reset --hard origin/main"))
	s.False(s.refreshes("git checkout origin/main"))
	s.False(s.refreshes("git fetch && git merge --ff-only origin/main"), "only alone on its line")
	s.False(s.refreshes("cd .. && git merge --ff-only origin/main"))
}

func (s *RefreshesOwnCheckoutSuite) TestTheBuildWaitsForTheTip() {
	s.False(s.refreshes("./magus run go-build ."), "HEAD behind the tip")
	fixtureGit(s.T(), s.at.workspace, "checkout", "-q", "--detach", s.tip)
	s.True(s.refreshes("./magus run go-build ."))
	s.False(s.refreshes("./magus run generate ."), "only the relink")
}

func (s *RefreshesOwnCheckoutSuite) TestStagedWorkStaysTheIntegrators() {
	writeSource(s.T(), s.at.workspace, "staged.go")
	fixtureGit(s.T(), s.at.workspace, "add", "staged.go")
	s.False(s.refreshes("git merge --ff-only origin/main"))
}

func (s *RefreshesOwnCheckoutSuite) TestALiveRowEditingTheCheckoutKeepsIt() {
	row := jobtypes.Job{ID: "w1", State: jobtypes.StateRunning, CheckoutRoot: s.at.workspace}
	row.Paths.Write = []string{"a.go"}
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only origin/main"))
}

func (s *RefreshesOwnCheckoutSuite) TestNoOriginHeadNamesNoTip() {
	fixtureGit(s.T(), s.at.workspace, "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
	s.False(s.refreshes("git merge --ff-only origin/main"))
}

// RefreshesMainCheckoutSuite pins the refresh of the main checkout from a session in a
// worktree nested under it. The main checkout is on main, one commit behind origin/main.
type RefreshesMainCheckoutSuite struct {
	suite.Suite
	at   location
	main string
	rows []jobtypes.Job
	tip  string
	// generated is the paths the restore classifier calls declared outputs.
	generated []string
}

func TestRootRefreshesMainCheckoutSuite(t *testing.T) {
	suite.Run(t, new(RefreshesMainCheckoutSuite))
}

func (s *RefreshesMainCheckoutSuite) SetupTest() {
	t := s.T()
	at, _ := orchestratorFixture(t)
	s.Require().NoError(os.Remove(filepath.Join(at.workspace, ".git")))
	base := commitCheckout(t, at.workspace)
	s.tip = commitCheckout(t, at.workspace)
	fixtureGit(t, at.workspace, "update-ref", "refs/remotes/origin/main", s.tip)
	fixtureGit(t, at.workspace, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	fixtureGit(t, at.workspace, "reset", "-q", "--hard", base)
	s.main = canonicalPath(at.workspace)
	tree := filepath.Join(at.workspace, ".claude", "worktrees", "orchestrator")
	fixtureGit(t, at.workspace, "worktree", "add", "-q", "--detach", tree, s.tip)
	at.workspace, at.dir = tree, tree
	s.at = at
	s.rows = []jobtypes.Job{{ID: "a1", State: jobtypes.StateRunning}}
	s.generated = []string{"internal/spell/gen/decls/std.buzz"}
}

func (s *RefreshesMainCheckoutSuite) refreshes(line string) bool {
	generated := func(root string, rel []string) bool {
		return root == s.main && !slices.ContainsFunc(rel, func(p string) bool { return !slices.Contains(s.generated, p) })
	}
	return refreshesCheckout(jobs.WithSnapshot(s.T().Context(), jobs.Snapshot{Rows: s.rows}), line, s.at, generated)
}

func (s *RefreshesMainCheckoutSuite) git(args string) string {
	return fmt.Sprintf("git -C %s %s", s.main, args)
}

func (s *RefreshesMainCheckoutSuite) relink(project string) string {
	return fmt.Sprintf("%s/magus --root %s run go-build %s", s.main, s.main, project)
}

func (s *RefreshesMainCheckoutSuite) TestThePullAndTheFetchAreRootWork() {
	s.True(s.refreshes(s.git("pull --ff-only")))
	s.True(s.refreshes(s.git("fetch")))
	s.True(s.refreshes(s.git("fetch origin")))
	s.True(s.refreshes(s.git("merge --ff-only origin/main")))
}

func (s *RefreshesMainCheckoutSuite) TestTheRelinkWaitsForTheTip() {
	s.False(s.refreshes(s.relink(s.main)), "HEAD behind the tip")
	fixtureGit(s.T(), s.main, "merge", "-q", "--ff-only", s.tip)
	s.True(s.refreshes(s.relink(s.main)))
	s.True(s.refreshes(s.relink(".")))
	s.False(s.refreshes(fmt.Sprintf("%s/magus --root %s run go-build %s", s.at.workspace, s.main, s.main)), "another checkout's binary")
	s.False(s.refreshes(fmt.Sprintf("%s/magus --root %s run go-build docs", s.main, s.main)), "another project")
	s.False(s.refreshes(fmt.Sprintf("%s/magus --root %s run generate .", s.main, s.main)), "only the relink")
}

func (s *RefreshesMainCheckoutSuite) TestARestoreOfGeneratedOutputsIsRootWork() {
	s.True(s.refreshes(s.git("restore internal/spell/gen/decls/std.buzz")))
	s.True(s.refreshes(s.git("restore -- internal/spell/gen/decls/std.buzz")))
	s.False(s.refreshes(s.git("restore internal/guard/root.go")), "a source a person wrote")
	s.False(s.refreshes(s.git("restore .")), "everything")
	s.False(s.refreshes(s.git("restore --staged internal/spell/gen/decls/std.buzz")), "a flag")
	s.False(refreshesCheckout(s.T().Context(), s.git("restore internal/spell/gen/decls/std.buzz"), s.at, nil), "nothing classifies")
}

func (s *RefreshesMainCheckoutSuite) TestAnyOtherLineInTheMainCheckoutStaysRefused() {
	s.False(s.refreshes(s.git("pull")))
	s.False(s.refreshes(s.git("reset --hard origin/main")))
	s.False(s.refreshes(s.git("checkout --detach origin/main")), "leaves the base branch")
	s.False(s.refreshes(fmt.Sprintf("git -C %s/internal pull --ff-only", s.main)), "not a checkout root")
	s.False(s.refreshes(fmt.Sprintf("git -C %s pull --ff-only", s.T().TempDir())))
	s.False(s.refreshes(fmt.Sprintf("%s && %s", s.git("fetch"), s.git("merge --ff-only origin/main"))))
}

func (s *RefreshesMainCheckoutSuite) TestAMainCheckoutOffTheBaseBranchSwitchesBackFirst() {
	fixtureGit(s.T(), s.main, "checkout", "-q", "--detach")
	s.False(s.refreshes(s.git("pull --ff-only")), "a pull off the base branch")
	s.True(s.refreshes(s.git("switch main")))
	s.False(s.refreshes(s.git("switch topic")), "not the base branch")
	s.False(s.refreshes(s.git("switch -c main")))
	s.False(refreshesCheckout(s.T().Context(), "git switch main", s.at, nil), "the session's own checkout")
}

// The state on 11-26: main detached and dirty only in a build's rewritten outputs.
func (s *RefreshesMainCheckoutSuite) TestADetachedMainCheckoutDirtyInOutputsSwitchesBack() {
	t := s.T()
	fixtureGit(t, s.main, "checkout", "-q", "--detach")
	writeSource(t, s.main, s.generated[0])
	writeSource(t, s.main, "internal/guard/root.go")
	fixtureGit(t, s.main, "add", s.generated[0], "internal/guard/root.go")
	fixtureGit(t, s.main, "commit", "-q", "-m", "outputs")
	s.Require().NoError(os.WriteFile(filepath.Join(s.main, s.generated[0]), []byte("rewritten\n"), 0o644))
	s.True(s.refreshes(s.git("restore "+s.generated[0])), "a restore off the base branch")
	s.True(s.refreshes(s.git("switch main")))
	s.False(refreshesCheckout(t.Context(), s.git("switch main"), s.at, nil), "nothing classifies the dirt")
	s.Require().NoError(os.WriteFile(filepath.Join(s.main, "internal/guard/root.go"), []byte("package edited\n"), 0o644))
	s.False(s.refreshes(s.git("switch main")), "a person's edit")
}

func (s *RefreshesMainCheckoutSuite) TestStagedWorkInTheMainCheckoutKeepsIt() {
	writeSource(s.T(), s.main, "staged.go")
	fixtureGit(s.T(), s.main, "add", "staged.go")
	s.False(s.refreshes(s.git("pull --ff-only")))
}

func (s *RefreshesMainCheckoutSuite) TestALiveRowEditingTheMainCheckoutKeepsIt() {
	row := jobtypes.Job{ID: "w1", State: jobtypes.StateRunning, CheckoutRoot: s.main}
	row.Paths.Write = []string{"a.go"}
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes(s.git("pull --ff-only")))
}

func TestARowNamingFableSpawnsOnFable(t *testing.T) {
	set := testModelTiers(t, "claude-code")
	economy, ok := set.At(0)
	require.True(t, ok)
	f := forkedTier{job: "j", record: tier.Assignment{Name: "economy", Model: "claude-fable-5-1"}, tier: economy, set: set, rows: []model.Row{{ID: "claude-fable-5-1", Alias: "fable"}}}

	assert.Empty(t, f.refusal("claude-code", "fable"), "the row names Fable by id, the spawn by alias")
}

func TestATieredRowStillRefusesFable(t *testing.T) {
	set := testModelTiers(t, "claude-code")
	economy, ok := set.At(0)
	require.True(t, ok)
	f := forkedTier{job: "j", record: tier.Assignment{Name: "economy"}, tier: economy, set: set, rows: []model.Row{{ID: "claude-fable-5-1", Alias: "fable"}}}

	assert.Contains(t, f.refusal("claude-code", "claude-fable-5-1"), "maps to no model tier")
}

func TestGroundworkSaysJobExecRunsAlone(t *testing.T) {
	t.Parallel()
	deny := builtin.Setting{Decision: builtin.Deny}
	call := func(line string) mainCall {
		return mainCall{from: types.ThreadReported, orchestration: types.OrchestrationProven, work: types.DelegableSearch, line: line}
	}
	const sentence = "run `./magus job exec <row>` alone on its line, then the rest."
	f, ok := groundworkFinding(t.Context(), deny, call("./magus job exec dx-a && rg foo"))
	require.True(t, ok)
	assert.Contains(t, f.say, sentence)
	f, ok = groundworkFinding(t.Context(), deny, call("rg foo"))
	require.True(t, ok)
	assert.NotContains(t, f.say, sentence)
}

// IntegrationResultSuite pins the root's fast-forward to the recorded result of a passed
// integration row. The checkout is detached at origin/main's tip, and result is one commit
// past it.
type IntegrationResultSuite struct {
	suite.Suite
	at     location
	rows   []jobtypes.Job
	err    error
	base   string
	result string
}

func TestIntegrationResultSuite(t *testing.T) { suite.Run(t, new(IntegrationResultSuite)) }

func (s *IntegrationResultSuite) SetupTest() {
	t := s.T()
	s.at, _ = orchestratorFixture(t)
	s.Require().NoError(os.Remove(filepath.Join(s.at.workspace, ".git")))
	s.base = commitCheckout(t, s.at.workspace)
	s.result = commitCheckout(t, s.at.workspace)
	fixtureGit(t, s.at.workspace, "update-ref", "refs/remotes/origin/main", s.base)
	fixtureGit(t, s.at.workspace, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	fixtureGit(t, s.at.workspace, "checkout", "-q", "--detach", s.base)
	s.err = nil
	s.rows = []jobtypes.Job{passedIntegration(s.T(), "integrate", s.result)}
}

// passedIntegration is an integrating row that passed on clean runs at revision. Attempt
// runs its check, and the declared lint postcondition has a run of its own.
func passedIntegration(t *testing.T, id, revision string) jobtypes.Job {
	run := jobtypes.CapturedRun{Found: true, Ref: "r-" + id, Revision: revision}
	lint := run
	return jobtypes.Job{
		ID: id, State: jobtypes.StatePass, Integrates: []string{"feat/a"}, Attempt: &run,
		Check: fixtureCheck(t, "test"),
		Postconditions: []jobtypes.Postcondition{{
			ID: "lint", Kind: jobtypes.PostconditionKindCheck, Expect: jobtypes.ExpectPassed,
			Check: fixtureCheck(t, "lint"), Accept: []jobtypes.Basis{jobtypes.BasisWitnessed},
		}},
		PostconditionAttempts: []jobtypes.PostconditionAttempt{{PostconditionID: "lint", Attempt: lint}},
	}
}

// fixtureCheck is a check running target on the root project.
func fixtureCheck(t *testing.T, target string) jobtypes.Check {
	t.Helper()
	c, err := jobtypes.NewCheck(map[string]string{"target": target, "project": "."})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (s *IntegrationResultSuite) refreshes(line string) bool {
	ctx := jobs.WithSnapshot(s.T().Context(), jobs.Snapshot{Rows: s.rows, Err: s.err})
	return refreshesCheckout(ctx, line, s.at, nil)
}

// child commits an empty child of parent and leaves HEAD where it was. Each message must
// differ: two empty children of one parent made in the same second share a hash.
func (s *IntegrationResultSuite) child(parent, message string) string {
	t := s.T()
	head := fixtureGit(t, s.at.workspace, "rev-parse", "HEAD")
	fixtureGit(t, s.at.workspace, "checkout", "-q", "--detach", parent)
	fixtureGit(t, s.at.workspace, "commit", "-q", "--allow-empty", "-m", message)
	made := fixtureGit(t, s.at.workspace, "rev-parse", "HEAD")
	fixtureGit(t, s.at.workspace, "checkout", "-q", "--detach", head)
	return made
}

func (s *IntegrationResultSuite) TestAFastForwardToAPassedIntegrationResultIsRootWork() {
	s.True(s.refreshes("git merge --ff-only " + s.result))
	s.True(s.refreshes("git merge --ff-only "+s.result[:9]), "an abbreviated revision")
	s.True(s.refreshes("git checkout --detach " + s.result))
}

func (s *IntegrationResultSuite) TestAnUnknownRevisionIsRefused() {
	s.False(s.refreshes("git merge --ff-only " + s.child(s.base, "unknown")))
	s.False(s.refreshes("git merge --ff-only deadbeef"), "names no commit")
}

func (s *IntegrationResultSuite) TestANonFastForwardIsRefused() {
	fixtureGit(s.T(), s.at.workspace, "checkout", "-q", "--detach", s.child(s.base, "sibling"))
	s.False(s.refreshes("git checkout --detach "+s.result), "the result does not descend from HEAD")
}

func (s *IntegrationResultSuite) TestAnUnreadableStoreIsRefused() {
	s.err = errors.New("job store: permission denied")
	s.False(s.refreshes("git merge --ff-only " + s.result))
	s.False(s.refreshes("git merge --ff-only origin/main"), "the tip waits on the store too")
}

func (s *IntegrationResultSuite) TestAFailedRowGradesNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.State = jobtypes.StateFail
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestARowThatMergesNothingGradesNoResult() {
	row := passedIntegration(s.T(), "work", s.result)
	row.Integrates = nil
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestADirtyRunGradesNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.Attempt.Dirty = true
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestRunsAtTwoRevisionsGradeNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.PostconditionAttempts[0].Attempt.Revision = s.base
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestAPostconditionRunThatCannotBeFoundGradesNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.PostconditionAttempts[0].Attempt = jobtypes.CapturedRun{Ref: "r-gone"}
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestADeclaredCheckWithNoRunGradesNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.PostconditionAttempts = nil
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only "+s.result), "lint declares a check and has no run")
}
