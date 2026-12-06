package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const benchReason = "launches paid Claude sessions, $0.05-$4 each"

// benchWorkspace declares agent-bench-run human_only in the root, composed by bench-all,
// and evals:grade human_only, composed across projects by the root's evals-all.
func benchWorkspace(t *testing.T) Dependencies {
	t.Helper()
	policies := map[string]types.Target{
		"agent-bench-run": {HumanOnly: true, HumanOnlyReason: benchReason, SkipCache: true, SkipCacheReason: "a replay is a run that never happened"},
	}
	chains := map[string][]types.ChainStep{
		"bench-all": {{Target: "agent-bench-run"}},
		"evals-all": {{Project: "evals", Target: "grade"}},
		"test":      {{Target: "go-test"}},
	}
	root := &types.Project{Path: ".", TargetPolicies: policies, TargetChains: chains}
	evals := &types.Project{
		Path:           "evals",
		TargetPolicies: map[string]types.Target{"grade": {HumanOnly: true, HumanOnlyReason: "spends model tokens per case"}},
	}
	projects := []*types.Project{root, evals}
	ws := typestest.NewMockWorkspaceRepository(t)
	ws.EXPECT().All().Return(projects).Maybe()
	ws.EXPECT().Get(mock.Anything).RunAndReturn(func(path string) *types.Project {
		for _, p := range projects {
			if p.Path == path {
				return p
			}
		}
		return nil
	}).Maybe()
	ws.EXPECT().ClassifyFiles(mock.Anything, mock.Anything).Return(nil, nil).Maybe()
	ws.EXPECT().TargetGraph(mock.Anything).Return(types.TargetGraphOutput{}, nil).Maybe()
	return Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) { return ws, nil }}
}

// benchRecord is benchWorkspace's declarations as the knowledge store records them.
func benchRecord() types.TargetPolicyIndex {
	return types.TargetPolicyIndex{
		Projects: []string{".", "evals"},
		Targets: []types.TargetPolicy{
			{TargetRef: types.TargetRef{Project: ".", Target: "agent-bench-run"}, HumanOnly: true, Reason: benchReason, SkipCache: true,
				ReachedBy: []types.TargetRef{{Project: ".", Target: "bench-all"}}},
			{TargetRef: types.TargetRef{Project: "evals", Target: "grade"}, HumanOnly: true, Reason: "spends model tokens per case",
				ReachedBy: []types.TargetRef{{Project: ".", Target: "evals-all"}}},
		},
		Declared: []types.DeclaredProject{{Path: "."}, {Path: "evals"}},
	}
}

// TestBenchRecordIsTheOpenedIndex pins that the record the tests hand the rule is what
// opening the workspace indexes, so a record hit and an open give one verdict because they
// read one index.
func TestBenchRecordIsTheOpenedIndex(t *testing.T) {
	ws, err := benchWorkspace(t).Inspect(context.Background(), ".")
	require.NoError(t, err)
	assert.Equal(t, benchRecord(), types.IndexTargetPolicies(ws))
}

// benchRecorded is benchWorkspace with a current record of it, which the rule reads in
// place of opening the workspace.
func benchRecorded(t *testing.T) Dependencies {
	deps := benchWorkspace(t)
	deps.TargetPolicies = func(context.Context, string) (types.TargetPolicyIndex, bool) { return benchRecord(), true }
	return deps
}

// humanOnlySources are the two places the rule learns what a workspace declares: the
// opened workspace and the knowledge store's record of it. Every verdict must come out
// byte for byte the same from either, but for the note that says the workspace was opened.
var humanOnlySources = []struct {
	name string
	deps func(*testing.T) Dependencies
}{
	{"inspect", benchWorkspace},
	{"record", benchRecorded},
}

// judgedAlike runs judge once per source and requires the same answer from each.
func judgedAlike(t *testing.T, judge func(t *testing.T, deps func(*testing.T) Dependencies) string) {
	t.Helper()
	answers := map[string]string{}
	for _, src := range humanOnlySources {
		t.Run(src.name, func(t *testing.T) { answers[src.name] = judge(t, src.deps) })
	}
	assert.Equal(t, strings.ReplaceAll(answers["inspect"], "\n"+policyOpenedNote, ""), answers["record"],
		"the record and the opened workspace answer alike")
}

// benchWorker is a leased worker whose own check is the human-only target, so
// worker-check-only passes the run and human-only is the rule that answers.
func benchWorker() job.Job {
	return job.Job{
		ID:         "bench/run",
		Parent:     "root",
		Agent:      job.Instructed("run the benchmark"),
		Paths:      job.Paths{Write: []string{"benchmarks/agent/**"}},
		Check:      rawCheck("agent-bench-run", "."),
		State:      job.StateRunning,
		Registered: 1,
	}
}

// TestHumanOnlyVerdicts pins the verdict table: an unbound session naming a human-only
// target is asked through a hook that renders ask and refused through one that cannot, a
// leased worker is refused, and a run reaching one through a chain is refused for anyone.
func TestHumanOnlyVerdicts(t *testing.T) {
	for _, tt := range []struct {
		name       string
		command    string
		lease      bool
		rendersAsk bool
		want       verdict.Decision
		contains   []string
	}{
		{"an unbound session through a hook that prompts", "magus run agent-bench-run .", false, true, verdict.Ask,
			[]string{"`magus run agent-bench-run .` is run by a person: " + benchReason, "never cached (skip_cache)", "To run it yourself: magus run agent-bench-run ."}},
		{"affected naming it", "magus affected agent-bench-run", false, true, verdict.Ask,
			[]string{"`magus affected agent-bench-run` is run by a person"}},
		{"an unbound session through a hook that cannot prompt", "magus run agent-bench-run .", false, false, verdict.Deny,
			[]string{"predates approval prompts", "running `magus run agent-bench-run .`", "magus describe harness"}},
		{"a leased worker", "magus run agent-bench-run .", true, true, verdict.Deny,
			[]string{benchReason, "bound to job bench/run", "Workers do not spend"}},
		{"a chain reaching it", "magus run bench-all .", false, true, verdict.Deny,
			[]string{"- .:agent-bench-run: " + benchReason, "run the targets it composes that are not human-only"}},
		{"a chain reaching one in another project", "magus run evals-all .", false, true, verdict.Deny,
			[]string{"- evals:grade: spends model tokens per case"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			judgedAlike(t, func(t *testing.T, deps func(*testing.T) Dependencies) string {
				row := benchWorker()
				ctx, _ := fleetFixture(t, row)
				req := Request{Input: tt.command, RendersAsk: tt.rendersAsk}
				if tt.lease {
					req.Lease = row.ID
				}
				v := Judge(ctx, deps(t), req)
				assert.Equal(t, verdictWithRule(tt.want, string(denyRuleHumanOnly)), unworded(v))
				full := v.Reason
				if tt.want == verdict.Deny {
					full = storedVerdict(t, hookLocation(ctx, Dependencies{}).cacheDir, v.Reason)
				}
				for _, s := range tt.contains {
					assert.Contains(t, full, s)
				}
				return fmt.Sprintf(`%s
%s`, v.Decision, full)
			})
		})
	}
}

// TestHumanOnlyJudgesAClientScript pins the MCP door: a client script's literal run is
// asked about as the shell line would be, and a run the guard cannot read is refused
// wherever a human-only target is declared.
func TestHumanOnlyJudgesAClientScript(t *testing.T) {
	client := func(t *testing.T, script string) string {
		return hookJSON(t, map[string]any{"session_id": "s", "hook_event_name": "PreToolUse",
			"tool_name": "mcp__magus__client", "tool_input": map[string]any{"script": `import "magus"; ` + script}})
	}
	for _, tt := range []struct {
		name, script string
		want         verdict.Decision
		contains     string
	}{
		{"a literal run", `magus\run(["agent-bench-run", "."]);`, verdict.Ask, "is run by a person: " + benchReason},
		{"a literal affected", `magus\cmd("affected", ["agent-bench-run"]);`, verdict.Ask, "is run by a person: " + benchReason},
		{"a computed argv", `final a = ["agent-bench-run"]; magus\run(a);`, verdict.Deny, "- .:agent-bench-run: " + benchReason},
		{"a script that does not parse", `magus\run(`, verdict.Deny, "- evals:grade: spends model tokens per case"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			judgedAlike(t, func(t *testing.T, deps func(*testing.T) Dependencies) string {
				ctx, _ := fleetFixture(t)
				v := Judge(ctx, deps(t), Request{Input: client(t, tt.script), Host: "claude-code", RendersAsk: true})
				assert.Equal(t, verdictWithRule(tt.want, string(denyRuleHumanOnly)), unworded(v))
				full := v.Reason
				if tt.want == verdict.Deny {
					full = storedVerdict(t, hookLocation(ctx, Dependencies{}).cacheDir, v.Reason)
					assert.Contains(t, full, "cannot read")
				}
				assert.Contains(t, full, tt.contains)
				return fmt.Sprintf(`%s
%s`, v.Decision, full)
			})
		})
	}

	for _, src := range humanOnlySources {
		ctx, _ := fleetFixture(t)
		v := Judge(ctx, src.deps(t), Request{Input: client(t, `magus\run(["test", "."]);`), Host: "claude-code", RendersAsk: true})
		assert.NotEqual(t, string(denyRuleHumanOnly), v.Rule, "%s: a run reaching no human-only target is left alone", src.name)
	}
}

// TestHumanOnlyLeavesOtherRunsAlone pins that the rule fires only on a declared target a
// parsed run reaches: another target, a report about the run, and a project that does not
// declare it all pass.
func TestHumanOnlyLeavesOtherRunsAlone(t *testing.T) {
	for _, src := range humanOnlySources {
		ctx, _ := fleetFixture(t)
		deps := src.deps(t)
		for _, command := range []string{
			"magus run test .",
			"magus run agent-bench-run . --plan",
			"magus run agent-bench-run evals",
			"magus explain target:.:agent-bench-run",
			"echo magus run agent-bench-run .",
		} {
			decision, reason, _ := gradeHumanOnly(ctx, deps, "", command)
			assert.Empty(t, decision, "%s, %q: %s", src.name, command, reason)
		}
	}
}

// A run the guard ran out of time reading is refused, not passed for naming
// nothing it could read.
func TestHumanOnlyRefusesARunWhosePoliciesLapsed(t *testing.T) {
	ctx, _ := fleetFixture(t)
	waitForLapsedWork(t)
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	ctx = context.WithValue(ctx, phaseLogKey{}, &phaseLog{start: time.Now()})
	release := make(chan struct{})
	defer close(release)
	deps := Dependencies{TargetPolicies: func(context.Context, string) (types.TargetPolicyIndex, bool) {
		<-release
		return types.TargetPolicyIndex{}, false
	}}
	decision, reason, lapsed := gradeHumanOnly(ctx, deps, "", "magus run agent-bench-run .")
	assert.Equal(t, verdict.Deny, decision)
	assert.True(t, lapsed, "a lapse is filed under guard-unfinished, not human-only")
	assert.Contains(t, reason, "reading this workspace's target policies")
}

// A workspace that cannot be read for any other reason stays as it was.
func TestHumanOnlyPassesAWorkspaceThatDidNotOpen(t *testing.T) {
	ctx, _ := fleetFixture(t)
	ctx = context.WithValue(ctx, phaseLogKey{}, &phaseLog{start: time.Now()})
	decision, _, _ := gradeHumanOnly(ctx, Dependencies{}, "", "magus run agent-bench-run .")
	assert.Empty(t, decision)
}

// humanOnlyLines are run lines across the rule's cases: named, composed, across projects,
// through affected, several on one line, and reaching nothing.
var humanOnlyLines = []string{
	"magus run agent-bench-run .",
	"magus affected agent-bench-run",
	"magus run bench-all .",
	"magus run evals-all .",
	"magus run grade evals",
	"magus run grade",
	"magus run bench-all . && magus run evals-all .",
	"magus run agent-bench-run . ; magus run bench-all .",
	"magus run agent-bench-run nosuchproject",
	"magus run test .",
}

// TestHumanOnlyCurrentRecordOpensNothing pins the latency half: a record the knowledge
// store can vouch for answers every line exactly as the opened workspace would, and the
// workspace is never opened to do it.
func TestHumanOnlyCurrentRecordOpensNothing(t *testing.T) {
	ctx, _ := fleetFixture(t)
	opened := benchWorkspace(t)
	recorded := Dependencies{
		Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
			t.Error("a current record opened the workspace")
			return nil, errors.New("not opened")
		},
		TargetPolicies: func(context.Context, string) (types.TargetPolicyIndex, bool) { return benchRecord(), true },
	}
	for _, line := range humanOnlyLines {
		wantDecision, wantReason, _ := gradeHumanOnly(ctx, opened, "", line)
		decision, reason, _ := gradeHumanOnly(ctx, recorded, "", line)
		assert.Equal(t, wantDecision, decision, line)
		if wantReason != "" {
			assert.Contains(t, wantReason, policyOpenedNote, "an open the record did not vouch for says so: %s", line)
		}
		assert.Equal(t, strings.TrimSuffix(wantReason, "\n"+policyOpenedNote), reason, line)
	}

	recorded.TargetPolicies = func(context.Context, string) (types.TargetPolicyIndex, bool) {
		return types.TargetPolicyIndex{Projects: []string{"."}}, true
	}
	decision, _, _ := gradeHumanOnly(ctx, recorded, "", "magus run agent-bench-run .")
	assert.Empty(t, decision, "a workspace recorded as declaring none reaches nothing, unopened")
}

// TestHumanOnlyOpensTheWorkspaceWhenTheRecordCannotVouch pins the other half: a record the
// store cannot prove current is never an answer, and the rule judges from the opened
// workspace as it did before there was one.
func TestHumanOnlyOpensTheWorkspaceWhenTheRecordCannotVouch(t *testing.T) {
	ctx, _ := fleetFixture(t)
	deps := benchWorkspace(t)
	inspect := deps.Inspect
	opens := 0
	deps.Inspect = func(ctx context.Context, root string) (types.WorkspaceRepository, error) {
		opens++
		return inspect(ctx, root)
	}
	deps.TargetPolicies = func(context.Context, string) (types.TargetPolicyIndex, bool) {
		return types.TargetPolicyIndex{Projects: []string{"."}}, false
	}
	decision, reason, _ := gradeHumanOnly(ctx, deps, "", "magus run agent-bench-run .")
	assert.Equal(t, verdict.Ask, decision)
	assert.Contains(t, reason, benchReason)
	assert.Equal(t, 1, opens)
}

// TestHumanOnlyNeverYieldsToPreauth pins that a command magus itself served is still put
// to the person: the cost is theirs, not the suggestion's.
func TestHumanOnlyNeverYieldsToPreauth(t *testing.T) {
	for _, src := range humanOnlySources {
		ctx, _ := fleetFixture(t)
		gate := hint.NewGate(hookLocation(ctx, Dependencies{}).cacheDir, "")
		serveNext(t, gate, "run-target", "magus", "run", "agent-bench-run", ".")
		require.Equal(t, "run-target", servedNextPreauthorizes(gate, "magus run agent-bench-run ."))

		v := Judge(ctx, src.deps(t), Request{Input: "magus run agent-bench-run .", RendersAsk: true})
		assert.Equal(t, verdictWithRule("ask", string(denyRuleHumanOnly)), unworded(v), src.name)
	}
}

// TestHumanOnlySetToAdviseLetsTheRunProceed pins the loosening a workspace may declare:
// the reason is told and nobody is asked.
func TestHumanOnlySetToAdviseLetsTheRunProceed(t *testing.T) {
	for _, src := range humanOnlySources {
		ctx, _ := fleetFixture(t)
		deps := src.deps(t)
		deps.Builtins = map[string]builtin.Setting{string(denyRuleHumanOnly): {Decision: builtin.Advise}}
		v := Judge(ctx, deps, Request{Input: "magus run agent-bench-run .", RendersAsk: true})
		assert.NotContains(t, []verdict.Decision{verdict.Ask, verdict.Deny}, v.Decision, src.name)
	}
}

// TestHumanOnlyReasonCarriesTheRecord pins the facts magus adds to the declaration: the
// recorded p75 and run count, read from the run history the workspace configures.
func TestHumanOnlyReasonCarriesTheRecord(t *testing.T) {
	ctx, _ := fleetFixture(t)
	history := filepath.Join(t.TempDir(), "history.json")
	h := forecast.History{Version: forecast.HistoryVersion, Projects: map[string]map[string]forecast.Stats{
		".": {"magusfile/agent-bench-run": {P75Ms: 372_000, Samples: 4}},
	}}
	require.NoError(t, forecast.UpdateHistory(ctx, history, func(dst *forecast.History) error {
		*dst = h
		return nil
	}))
	t.Setenv("MAGUS_HISTORY_PATH", history)

	for _, src := range humanOnlySources {
		decision, reason, _ := gradeHumanOnly(ctx, src.deps(t), "", "magus run agent-bench-run .")
		assert.Equal(t, verdict.Ask, decision, src.name)
		assert.Contains(t, reason, "Recorded: p75 6m12s over 4 runs; never cached (skip_cache).", src.name)
	}
}

// TestBriefCommandRefusesAHumanOnlyRun pins the spawn half: a brief telling a bound worker
// to run a human-only target is refused before the worker exists to be refused.
func TestBriefCommandRefusesAHumanOnlyRun(t *testing.T) {
	for _, src := range humanOnlySources {
		row := benchWorker()
		ctx, root := fleetFixture(t, row)
		require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), nil, 0o644))
		cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
		deps := src.deps(t)
		deps.CacheDir = func(string) (string, error) { return cacheDir, nil }
		deps.scope = workspaceScope{root: root}

		brief := fmt.Sprintf("JOB ID: %s\nRun the benchmark:\n\n```sh\nmagus run agent-bench-run .\n```\n", row.ID)
		v := judgeBriefOffCheck(deps, briefInput{text: brief})
		assert.Equal(t, denyRule{Name: denyRuleBriefCommand, Arg: string(denyRuleHumanOnly)}, v.Rule, src.name)
		assert.Contains(t, v.Deny, "job bench/run's worker to run `.:agent-bench-run`, which a person runs", src.name)
		assert.Contains(t, v.Why, benchReason, src.name)
		assert.Empty(t, judgeBriefCommand(t.Context(), deps, briefInput{text: brief, bound: true}).Deny,
			"%s: a message to a bound worker is not graded against its row", src.name)

		forbidding := fmt.Sprintf("JOB ID: %s\nNever run `magus run agent-bench-run .` yourself.\n", row.ID)
		assert.NotEqual(t, string(denyRuleHumanOnly), judgeBriefOffCheck(deps, briefInput{text: forbidding}).Rule.Arg,
			"%s: a line that forbids the run teaches the opposite", src.name)
	}
}
