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

// benchWorkspace declares agent-bench-run needs_approval in the root, composed by bench-all,
// and evals:grade needs_approval, composed across projects by the root's evals-all.
func benchWorkspace(t *testing.T) Dependencies {
	t.Helper()
	policies := map[string]types.Target{
		"agent-bench-run": {NeedsApproval: true, NeedsApprovalReason: benchReason, SkipCache: true, SkipCacheReason: "a replay is a run that never happened"},
	}
	chains := map[string][]types.ChainStep{
		"bench-all": {{Target: "agent-bench-run"}},
		"evals-all": {{Project: "evals", Target: "grade"}},
		"test":      {{Target: "go-test"}},
	}
	root := &types.Project{Path: ".", TargetPolicies: policies, TargetChains: chains}
	evals := &types.Project{
		Path:           "evals",
		TargetPolicies: map[string]types.Target{"grade": {NeedsApproval: true, NeedsApprovalReason: "spends model tokens per case"}},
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
			{TargetRef: types.TargetRef{Project: ".", Target: "agent-bench-run"}, NeedsApproval: true, Reason: benchReason, SkipCache: true,
				ReachedBy: []types.TargetRef{{Project: ".", Target: "bench-all"}}},
			{TargetRef: types.TargetRef{Project: "evals", Target: "grade"}, NeedsApproval: true, Reason: "spends model tokens per case",
				ReachedBy: []types.TargetRef{{Project: ".", Target: "evals-all"}}},
		},
		Declared: []types.DeclaredProject{{Path: "."}, {Path: "evals"}},
	}
}

// TestBenchRecordIsTheOpenedIndex pins that the record the tests hand the rule is what
// opening the workspace indexes. A record hit and an open read one index, so they give
// one verdict.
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

// needsApprovalSources are the two places the rule learns what a workspace declares: the
// opened workspace and the store's record of it. Verdicts match byte for byte, but for
// the note that says the workspace was opened.
var needsApprovalSources = []struct {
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
	for _, src := range needsApprovalSources {
		t.Run(src.name, func(t *testing.T) { answers[src.name] = judge(t, src.deps) })
	}
	assert.Equal(t, strings.ReplaceAll(answers["inspect"], "\n"+policyOpenedNote, ""), answers["record"],
		"the record and the opened workspace answer alike")
}

// benchWorker is a leased worker whose own check is the needs-approval target, so
// worker-check-only passes the run and needs-approval is the rule that answers.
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

// TestNeedsApprovalVerdicts pins the verdict table. An unbound session naming a
// needs-approval target is asked where the hook renders ask, and refused where it cannot.
// A leased worker is refused, and so is anyone whose run reaches one through a chain.
func TestNeedsApprovalVerdicts(t *testing.T) {
	for _, tt := range []struct {
		name       string
		command    string
		lease      bool
		rendersAsk bool
		want       verdict.Decision
		contains   []string
	}{
		{"an unbound session through a hook that prompts", "magus run agent-bench-run .", false, true, verdict.Ask,
			[]string{"`magus run agent-bench-run .` needs approval: " + benchReason, "never cached (skip_cache)", "To run it yourself: magus run agent-bench-run ."}},
		{"affected naming it", "magus affected agent-bench-run", false, true, verdict.Ask,
			[]string{"`magus affected agent-bench-run` needs approval"}},
		{"an unbound session through a hook that cannot prompt", "magus run agent-bench-run .", false, false, verdict.Deny,
			[]string{"predates approval prompts", "running `magus run agent-bench-run .`", "magus describe harness"}},
		{"a leased worker", "magus run agent-bench-run .", true, true, verdict.Deny,
			[]string{benchReason, "bound to job bench/run", "Workers do not spend"}},
		{"a chain reaching it", "magus run bench-all .", false, true, verdict.Deny,
			[]string{"- .:agent-bench-run: " + benchReason, "run the targets it composes that are not needs-approval"}},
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
				assert.Equal(t, verdictWithRule(tt.want, string(denyRuleNeedsApproval)), unworded(v))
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

// TestNeedsApprovalJudgesAClientScript pins the MCP door. A literal client-script run is
// asked about like the shell line. An unreadable run is refused wherever such a target
// is declared.
func TestNeedsApprovalJudgesAClientScript(t *testing.T) {
	client := func(t *testing.T, script string) string {
		return hookJSON(t, map[string]any{"session_id": "s", "hook_event_name": "PreToolUse",
			"tool_name": "mcp__magus__client", "tool_input": map[string]any{"script": `import "magus"; ` + script}})
	}
	for _, tt := range []struct {
		name, script string
		want         verdict.Decision
		contains     string
	}{
		{"a literal run", `magus\run(["agent-bench-run", "."]);`, verdict.Ask, "needs approval: " + benchReason},
		{"a literal affected", `magus\cmd("affected", ["agent-bench-run"]);`, verdict.Ask, "needs approval: " + benchReason},
		{"a computed argv", `final a = ["agent-bench-run"]; magus\run(a);`, verdict.Deny, "- .:agent-bench-run: " + benchReason},
		{"a script that does not parse", `magus\run(`, verdict.Deny, "- evals:grade: spends model tokens per case"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			judgedAlike(t, func(t *testing.T, deps func(*testing.T) Dependencies) string {
				ctx, _ := fleetFixture(t)
				v := Judge(ctx, deps(t), Request{Input: client(t, tt.script), Host: "claude-code", RendersAsk: true})
				assert.Equal(t, verdictWithRule(tt.want, string(denyRuleNeedsApproval)), unworded(v))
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

	for _, src := range needsApprovalSources {
		ctx, _ := fleetFixture(t)
		v := Judge(ctx, src.deps(t), Request{Input: client(t, `magus\run(["test", "."]);`), Host: "claude-code", RendersAsk: true})
		assert.NotEqual(t, string(denyRuleNeedsApproval), v.Rule, "%s: a run reaching no needs-approval target is left alone", src.name)
	}
}

// TestNeedsApprovalLeavesOtherRunsAlone pins that the rule fires only on a declared target
// a parsed run reaches. Another target, a report about the run, and an undeclaring
// project all pass.
func TestNeedsApprovalLeavesOtherRunsAlone(t *testing.T) {
	for _, src := range needsApprovalSources {
		ctx, _ := fleetFixture(t)
		deps := src.deps(t)
		for _, command := range []string{
			"magus run test .",
			"magus run agent-bench-run . --plan",
			"magus run agent-bench-run evals",
			"magus explain target:.:agent-bench-run",
			"echo magus run agent-bench-run .",
		} {
			decision, reason, _ := gradeNeedsApproval(ctx, deps, "", command)
			assert.Empty(t, decision, "%s, %q: %s", src.name, command, reason)
		}
	}
}

// A run the guard ran out of time reading is refused, not passed for naming
// nothing it could read.
func TestNeedsApprovalRefusesARunWhosePoliciesLapsed(t *testing.T) {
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
	decision, reason, lapsed := gradeNeedsApproval(ctx, deps, "", "magus run agent-bench-run .")
	assert.Equal(t, verdict.Deny, decision)
	assert.True(t, lapsed, "a lapse is filed under guard-unfinished, not needs-approval")
	assert.Contains(t, reason, "reading this workspace's target policies")
}

// A workspace that cannot be read for any other reason stays as it was.
func TestNeedsApprovalPassesAWorkspaceThatDidNotOpen(t *testing.T) {
	ctx, _ := fleetFixture(t)
	ctx = context.WithValue(ctx, phaseLogKey{}, &phaseLog{start: time.Now()})
	decision, _, _ := gradeNeedsApproval(ctx, Dependencies{}, "", "magus run agent-bench-run .")
	assert.Empty(t, decision)
}

// needsApprovalLines are run lines across the rule's cases: named, composed, across projects,
// through affected, several on one line, and reaching nothing.
var needsApprovalLines = []string{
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

// TestNeedsApprovalCurrentRecordOpensNothing pins the latency half: a record the store can
// vouch for answers every line as the opened workspace would, without opening it.
func TestNeedsApprovalCurrentRecordOpensNothing(t *testing.T) {
	ctx, _ := fleetFixture(t)
	opened := benchWorkspace(t)
	recorded := Dependencies{
		Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
			t.Error("a current record opened the workspace")
			return nil, errors.New("not opened")
		},
		TargetPolicies: func(context.Context, string) (types.TargetPolicyIndex, bool) { return benchRecord(), true },
	}
	for _, line := range needsApprovalLines {
		wantDecision, wantReason, _ := gradeNeedsApproval(ctx, opened, "", line)
		decision, reason, _ := gradeNeedsApproval(ctx, recorded, "", line)
		assert.Equal(t, wantDecision, decision, line)
		if wantReason != "" {
			assert.Contains(t, wantReason, policyOpenedNote, "an open the record did not vouch for says so: %s", line)
		}
		assert.Equal(t, strings.TrimSuffix(wantReason, "\n"+policyOpenedNote), reason, line)
	}

	recorded.TargetPolicies = func(context.Context, string) (types.TargetPolicyIndex, bool) {
		return types.TargetPolicyIndex{Projects: []string{"."}}, true
	}
	decision, _, _ := gradeNeedsApproval(ctx, recorded, "", "magus run agent-bench-run .")
	assert.Empty(t, decision, "a workspace recorded as declaring none reaches nothing, unopened")
}

// TestNeedsApprovalOpensTheWorkspaceWhenTheRecordCannotVouch pins the other half: a record
// the store cannot prove current is never an answer, so the rule judges the opened
// workspace.
func TestNeedsApprovalOpensTheWorkspaceWhenTheRecordCannotVouch(t *testing.T) {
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
	decision, reason, _ := gradeNeedsApproval(ctx, deps, "", "magus run agent-bench-run .")
	assert.Equal(t, verdict.Ask, decision)
	assert.Contains(t, reason, benchReason)
	assert.Equal(t, 1, opens)
}

// TestNeedsApprovalNeverYieldsToPreauth pins that a command magus itself served is still put
// to the person: the cost is theirs, not the suggestion's.
func TestNeedsApprovalNeverYieldsToPreauth(t *testing.T) {
	for _, src := range needsApprovalSources {
		ctx, _ := fleetFixture(t)
		gate := hint.NewGate(hookLocation(ctx, Dependencies{}).cacheDir, "")
		serveNext(t, gate, "run-target", "magus", "run", "agent-bench-run", ".")
		require.Equal(t, "run-target", servedNextPreauthorizes(gate, "magus run agent-bench-run ."))

		v := Judge(ctx, src.deps(t), Request{Input: "magus run agent-bench-run .", RendersAsk: true})
		assert.Equal(t, verdictWithRule("ask", string(denyRuleNeedsApproval)), unworded(v), src.name)
	}
}

// TestNeedsApprovalSetToAdviseLetsTheRunProceed pins the loosening a workspace may declare:
// the reason is told and nobody is asked.
func TestNeedsApprovalSetToAdviseLetsTheRunProceed(t *testing.T) {
	for _, src := range needsApprovalSources {
		ctx, _ := fleetFixture(t)
		deps := src.deps(t)
		deps.Builtins = map[string]builtin.Setting{string(denyRuleNeedsApproval): {Decision: builtin.Advise}}
		v := Judge(ctx, deps, Request{Input: "magus run agent-bench-run .", RendersAsk: true})
		assert.NotContains(t, []verdict.Decision{verdict.Ask, verdict.Deny}, v.Decision, src.name)
	}
}

// TestNeedsApprovalReasonCarriesTheRecord pins the facts magus adds to the declaration: the
// recorded p75 and run count, read from the run history the workspace configures.
func TestNeedsApprovalReasonCarriesTheRecord(t *testing.T) {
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

	for _, src := range needsApprovalSources {
		decision, reason, _ := gradeNeedsApproval(ctx, src.deps(t), "", "magus run agent-bench-run .")
		assert.Equal(t, verdict.Ask, decision, src.name)
		assert.Contains(t, reason, "Recorded: p75 6m12s over 4 runs; never cached (skip_cache).", src.name)
	}
}

// TestBriefCommandRefusesANeedsApprovalRun pins the spawn half: a brief telling a bound worker
// to run a needs-approval target is refused before the worker exists to be refused.
func TestBriefCommandRefusesANeedsApprovalRun(t *testing.T) {
	for _, src := range needsApprovalSources {
		row := benchWorker()
		ctx, root := fleetFixture(t, row)
		require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), nil, 0o644))
		cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
		deps := src.deps(t)
		deps.CacheDir = func(string) (string, error) { return cacheDir, nil }
		deps.scope = workspaceScope{root: root}

		brief := fmt.Sprintf("JOB ID: %s\nRun the benchmark:\n\n```sh\nmagus run agent-bench-run .\n```\n", row.ID)
		v := judgeBriefOffCheck(deps, briefInput{text: brief})
		assert.Equal(t, denyRule{Name: denyRuleBriefCommand, Arg: string(denyRuleNeedsApproval)}, v.Rule, src.name)
		assert.Contains(t, v.Deny, "job bench/run's worker to run `.:agent-bench-run`, which needs approval", src.name)
		assert.Contains(t, v.Why, benchReason, src.name)
		assert.Empty(t, judgeBriefCommand(t.Context(), deps, briefInput{text: brief, bound: true}).Deny,
			"%s: a message to a bound worker is not graded against its row", src.name)

		forbidding := fmt.Sprintf("JOB ID: %s\nNever run `magus run agent-bench-run .` yourself.\n", row.ID)
		assert.NotEqual(t, string(denyRuleNeedsApproval), judgeBriefOffCheck(deps, briefInput{text: forbidding}).Rule.Arg,
			"%s: a line that forbids the run teaches the opposite", src.name)
	}
}
