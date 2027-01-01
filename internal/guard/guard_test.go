package guard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	codecjson "github.com/egladman/magus/libs/codec/json"
	// Blank-imported so its init installs the spell registry's ensure hook, exactly as
	// cmd/magus/packs_interp.go does for the real binary: without it,
	// project.DefaultSpellRegistry().All() in testDependencies below runs against a registry
	// nothing ever populated, and every raw-tool test would match against an empty
	// catalog. See internal/interp/bindings/spell.go's init.
	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/interp"
	_ "github.com/egladman/magus/internal/interp/bindings"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawCheck is the check a row stores for target in project, as the store keeps it.
func rawCheck(target, project string) jobtypes.Check {
	return storedJSON(fmt.Sprintf(`{"target":%q,"project":%q}`, target, project))
}

// storedJSON is the check json spells, as a row stores it. Every json here is a literal
// the test spells, so it reads, and a [jobtypes.Check] reads any JSON value: what a check says
// is the spec's to refuse.
func storedJSON(json string) jobtypes.Check {
	var c jobtypes.Check
	_ = c.UnmarshalJSON([]byte(json))
	return c
}

// verdictWithRule is the verdict a rule reaches before any wording or lease attribution:
// pair it with unworded so a test compares the whole struct and still checks the prose by
// substring.
func verdictWithRule(decision verdict.Decision, rule string) verdict.Judgment {
	return verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: decision, Rule: rule}
}

// ruledAs is the decision and rule alone, the shape judgedAs keeps.
func ruledAs(decision verdict.Decision, rule string) verdict.Judgment {
	return verdict.Judgment{Decision: decision, Rule: rule}
}

// unworded is v without the fields a rule test leaves to other assertions. The prose is
// checked by substring, the lease attribution follows the environment, and the person's
// notice is pinned by KeychainNoticeSuite.
func unworded(v verdict.Judgment) verdict.Judgment {
	v.Reason, v.Context, v.Lease, v.LeaseFrom, v.Notice = "", "", "", "", ""
	return v
}

// judgedAs is v with only its decision and rule kept, for a test whose other assertions own
// the wording, the lease and the remedy: compare it with a verdict.Judgment of both.
func judgedAs(v verdict.Judgment) verdict.Judgment {
	return verdict.Judgment{Decision: v.Decision, Rule: v.Rule}
}

// WorkspaceInspect and WorkspaceCacheDir are the root package's Inspect and ResolveCacheDir.
// This package cannot import the root package, which imports it, so the external test
// package sets them (see workspace_rules_test.go) before any test runs.
var (
	WorkspaceInspect  func(ctx context.Context, root string) (types.WorkspaceRepository, error)
	WorkspaceCacheDir func(root string) (string, error)
)

// testDependencies resolves the workspace the way the CLI's hookDeps does, so a rule graded
// here reads the same tree the hook would.
func testDependencies() Dependencies {
	return Dependencies{
		Inspect: func(ctx context.Context, root string) (types.WorkspaceRepository, error) {
			if root == "" {
				found, err := workspace.FindRoot("")
				if err != nil {
					return nil, err
				}
				root = found
			}
			return WorkspaceInspect(ctx, root)
		},
		CacheDir: func(root string) (string, error) {
			if root == "" {
				found, err := workspace.FindRoot("")
				if err != nil {
					return "", err
				}
				root = found
			}
			return WorkspaceCacheDir(root)
		},
		Spells: project.DefaultSpellRegistry().All,
	}
}

// TestDecodeHookEnvelope_CommandStillWinsOverPrompt guards the ordering that makes the spawn
// branch purely additive: a payload carrying both is judged as the command it carries, so no
// envelope the guard already evaluated can start skipping the guard because a prompt appeared
// beside it.
func TestDecodeHookEnvelope_CommandStillWinsOverPrompt(t *testing.T) {
	req, ok := decodeTestEnvelope(t, `{"tool_input":{"command":"git stash","prompt":"delegate this"}}`)
	require.True(t, ok)
	assert.Equal(t, "git stash", req.Value)
	assert.False(t, req.IsSpawn)

	req, ok = decodeTestEnvelope(t, `{"tool_input":{"file_path":"MAGUS.md","prompt":"delegate this"}}`)
	require.True(t, ok)
	assert.Equal(t, "MAGUS.md", req.Value)
	assert.True(t, req.IsPath)
	assert.False(t, req.IsSpawn)
}

// TestDecodeHookEnvelope pins reading a host's hook payload directly. Without it, wiring
// the guard means `jq -r .tool_input.command | magus shell`: an extra dependency on the
// critical path of every tool call, in the one place that must not fail.
func TestDecodeHookEnvelope(t *testing.T) {
	cmdPayload := `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"Bash",` +
		`"tool_input":{"command":"magus run ci | tail"}}`
	req, ok := decodeTestEnvelope(t, cmdPayload)
	require.True(t, ok)
	assert.Equal(t, hookRequest{Value: "magus run ci | tail", Who: hookAttribution{Session: "s1", Event: "PreToolUse"}}, req)

	// A file_path payload is a WRITE, so the envelope decides the --path question too.
	writePayload := `{"hook_event_name":"PreToolUse","tool_input":{"file_path":"MAGUS.md"}}`
	req, ok = decodeTestEnvelope(t, writePayload)
	require.True(t, ok)
	assert.Equal(t, "MAGUS.md", req.Value)
	assert.True(t, req.IsPath, "a file_path payload must be judged as a path, not as a command")

	// Anything that is not a usable envelope is left alone for the bare-command form.
	for _, raw := range []string{
		"magus run ci | tail",           // a plain command
		`{"tool_input":{}}`,             // an envelope with nothing to judge
		`{not json`,                     // malformed
		`{"tool_input":{"command":""}}`, // explicitly empty
	} {
		_, ok := decodeTestEnvelope(t, raw)
		assert.False(t, ok, "must fall through to the literal form: %q", raw)
	}

	// TestHookCmd_EnvelopeWithNothingToJudge (cmd/magus/hook_test.go) exercises the same
	// payload end to end through hookCmd; this pins the decoder's own half of it, which that
	// test cannot reach directly since decodeHookEnvelope is unexported to this package.
	const nothingToJudge = `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"TodoWrite",` +
		`"tool_input":{"todos":[{"content":"never use sed -i here"}]}}`
	req, ok = decodeTestEnvelope(t, nothingToJudge)
	require.True(t, ok, "a payload naming a host hook event is an envelope")
	assert.True(t, req.NothingToJudge)
	assert.Empty(t, req.Value)

	// The same JSON with no envelope marker on it is still judged as the text it is: only a
	// payload that identifies itself as a host hook may claim the exemption.
	_, ok = decodeTestEnvelope(t, `{"tool_input":{"todos":[{"content":"never use sed -i here"}]}}`)
	assert.False(t, ok)
}

// TestDecodeHookEnvelopeReadsEveryWritePathSpelling: the path decoder used to see
// `file_path` alone, so a host tool naming its target anything else fell through to
// NothingToJudge and every write rule went unrun.
func TestDecodeHookEnvelopeReadsEveryWritePathSpelling(t *testing.T) {
	for name, payload := range map[string]string{
		"the documented spelling": `{"tool_name":"Write","tool_input":{"file_path":"MAGUS.md"}}`,
		"a notebook":              `{"tool_name":"NotebookEdit","tool_input":{"notebook_path":"MAGUS.md"}}`,
		"any other _path key":     `{"tool_name":"Other","tool_input":{"target_path":"MAGUS.md"}}`,
	} {
		req, ok := decodeTestEnvelope(t, payload)
		require.True(t, ok, name)
		assert.True(t, req.IsPath, name)
		assert.Equal(t, "MAGUS.md", req.Value, name)
	}

	// A field arriving with an unexpected type still reaches the MCP arm. Typed, it
	// failed the unmarshal outright and the raw JSON was judged as a shell line, which is
	// the one outcome the default arm of the decoder exists to prevent.
	req, ok := decodeTestEnvelope(t, `{"tool_name":"mcp__magus__buzz","tool_input":{"path":123}}`)
	require.True(t, ok)
	assert.Equal(t, "magus buzz 123", req.Value)
}

// TestGuardGradesTwoSessionsInOneCheckoutSeparately is the enforcement half of the
// per-session binding: each session's own record decides which write paths its writes are graded
// against, so two workers sharing a checkout are each denied outside their own paths
// rather than both running ungraded.
func TestGuardGradesTwoSessionsInOneCheckoutSeparately(t *testing.T) {
	one := jobtypes.Job{
		ID: "wave/one", Agent: jobtypes.Instructed("the store"), Paths: jobtypes.Paths{Write: []string{"internal/job/**"}},
		State: jobtypes.StateRunning, Checkpoint: "rev", ReportedBase: "rev", BaseVerdict: jobtypes.BaseMatch, Registered: 1,
	}
	two := jobtypes.Job{
		ID: "wave/two", Agent: jobtypes.Instructed("the guard"), Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}},
		State: jobtypes.StateRunning, Checkpoint: "rev", ReportedBase: "rev", BaseVerdict: jobtypes.BaseMatch, Registered: 1,
	}
	ctx, _ := fleetFixture(t, one, two)

	bindCaller(t, ctx, hookAttribution{Host: "test-host", Session: "session-one"}, one.ID)
	bindCaller(t, ctx, hookAttribution{Host: "test-host", Session: "session-two"}, two.ID)

	first := Judge(ctx, Dependencies{}, Request{
		Input: "internal/guard/spawn.go", IsPath: true, Session: "session-one", Host: "test-host",
	})
	assert.Equal(t, one.ID, first.Lease, "session one is graded under its own row")

	second := Judge(ctx, Dependencies{}, Request{
		Input: "internal/guard/spawn.go", IsPath: true, Session: "session-two", Host: "test-host",
	})
	assert.Equal(t, two.ID, second.Lease, "session two is graded under its own row, in the same checkout")
	assert.NotEqual(t, first.Lease, second.Lease)
}

// installToolRows declares host's harness in root and returns the tool rows it installs.
func installToolRows(ctx context.Context, t *testing.T, root, host string) agent.ToolRows {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	file := filepath.Join(root, "magusfile.buzz")
	if _, ok := project.DefaultSpellRegistry().Lookup(host); !ok {
		t.Cleanup(func() { project.DefaultSpellRegistry().UnregisterSpell(host) })
	}
	require.NoError(t, os.WriteFile(file, fmt.Appendf(nil, "import %q as harness;", filepath.ToSlash(filepath.Join(repo, "libs", "spell", host, "harness"))), 0o644))
	_, err = interp.Parse(ctx, &interp.Source{Dir: root, Files: []string{file}, Engine: "buzz"})
	require.NoError(t, err)
	desc, _, err := agent.LoadHarness(ctx, root, host)
	require.NoError(t, err)
	require.NotNil(t, desc.Tools)
	for _, f := range append(agent.ToolFiles(*desc.Tools, nil), types.AgentFile{Path: filepath.Join(desc.Tools.Dir, types.ToolHostFile), Content: host + "\n"}) {
		p := filepath.Join(root, f.Path)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(f.Content), 0o644))
	}
	rows := agent.FindToolRows(root, host)
	require.NoError(t, rows.Err)
	return rows
}

// The path is a Buzz script under hack/, where the interpreter-rewrite rule also looks.
func TestTheEditRefusalNamesASpliceScriptThatPasses(t *testing.T) {
	ctx, root, _ := writeFixture(t)
	rows := installToolRows(ctx, t, root, "claude-code")
	path := filepath.Join(root, "hack", "x.buzz")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("old\n"), 0o644))
	judge := func(tool string, input map[string]any) verdict.Judgment {
		return Judge(ctx, testDependencies(), Request{Host: "claude-code", Form: "sh", Dir: root, Tools: rows,
			Input: toolEnvelope(t, "author", root, tool, input)})
	}

	got := judge("Edit", map[string]any{"file_path": path, "old_string": "old", "new_string": "new"})
	require.Equal(t, ruledAs(verdict.Deny, string(denyRuleAgentAuthoring)), judgedAs(got), got.Reason)
	require.Contains(t, got.Reason, spliceRoute)

	script := filepath.Join(t.TempDir(), "edit.buzz")
	require.NoError(t, os.WriteFile(script, []byte(`import "splice";

fun main() > void !> any {
    final applied = splice\apply(splice\plan([splice\replace("hack/x.buzz", old: "old", new: "new")]));
}
`), 0o644))
	got = judge("Bash", map[string]any{"command": "./magus buzz " + script})
	require.NotEqual(t, verdict.Deny, got.Decision, got.Reason)
}

// TestHostUnnamedRefusesWithTheCodeAndTheRemedy pins the whole verdict: a deny, never an
// ask or a pass, carrying MGS3024 and the command that fixes it, and naming no form so
// the sh and Buzz forms of one template reply byte for byte alike.
func TestAgentAuthoringAcrossHarnesses(t *testing.T) {
	ctx, root, _ := writeFixture(t)
	path := filepath.Join(root, "note.txt")
	patch := "*** Begin Patch\n*** Add File: note.txt\n+hello\n*** End Patch"
	for _, tc := range []struct {
		host, tool string
		input      map[string]any
	}{
		{"claude-code", "Write", map[string]any{"file_path": path, "content": "hello"}},
		{"codex", "apply_patch", map[string]any{"command": patch}},
		{"opencode", "apply_patch", map[string]any{"patchText": patch}},
		{"cursor", "StrReplace", map[string]any{"file_path": path, "old_string": "old", "new_string": "hello"}},
	} {
		t.Run(tc.host, func(t *testing.T) {
			rows := installToolRows(ctx, t, root, tc.host)
			body := toolEnvelope(t, "author", root, tc.tool, tc.input)
			got := Judge(ctx, testDependencies(), Request{Host: tc.host, Form: "sh", Dir: root, Input: body, Tools: rows})
			require.Equal(t, ruledAs(verdict.Deny, string(denyRuleAgentAuthoring)), judgedAs(got), got.Reason)
			require.NoFileExists(t, path)
		})
	}
}

func TestHostUnnamedRefusesWithTheCodeAndTheRemedy(t *testing.T) {
	t.Parallel()
	got := hostUnnamed()
	assert.Equal(t, verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: got.Reason}, got)
	assert.Contains(t, got.Reason, string(types.HookHostUnnamed))
	assert.Contains(t, got.Reason, "--agent-name")
	assert.Contains(t, got.Reason, "magus describe harness")
	assert.NotContains(t, got.Reason, "buzz")
}

// TestJudgeRefusesInstalledGlueThatNamesNoHost is the refusal reached through Judge, before
// any rule or dependency is consulted: zero Dependencies would fail a rule's lookup, so a
// verdict equal to hostUnnamed's proves nothing past the check ran.
func TestJudgeRefusesInstalledGlueThatNamesNoHost(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"", "  "} {
		got := Judge(context.Background(), Dependencies{}, Request{Input: "ls", Form: "sh", Host: host})
		assert.Equal(t, hostUnnamed(), got, "host %q", host)
	}
}

// TestJudgeLeavesCallersWithoutAFormAlone keeps the refusal to installed glue. A person
// running `magus shell` names no form and no host, and is judged as before.
func TestJudgeLeavesCallersWithoutAFormAlone(t *testing.T) {
	t.Parallel()
	got := Judge(context.Background(), testDependencies(), Request{Input: ""})
	assert.Equal(t, verdict.Defer, got.Decision, "an empty input from a person passes")
	assert.NotContains(t, got.Reason, string(types.HookHostUnnamed))
}

// A command typed at a terminal is the CLI's: it records no session and is not an agent's,
// while its terminal window still keys what the guard remembers for it.
func TestATerminalCallIsRecordedAsTheCLIWithNoSession(t *testing.T) {
	dir := t.TempDir()
	ctx := recorder.ContextWithEntryPoint(withSecrets(WithLocation(t.Context(), dir, "/repo", "")), jobtypes.EntryPointCLI)

	Judge(ctx, Dependencies{}, Request{Input: "ls", Host: "test-host", Window: "tty:w1"})

	events := callsOfKind(t, dir, journal.CallKindAgentCommand)
	require.Len(t, events, 1)
	assert.Equal(t, jobtypes.EntryPointCLI, events[0].EntryPoint)
	assert.Empty(t, events[0].Session, "a terminal window is not a host session")
	assert.NotContains(t, events[0].Label(), "agent", "a terminal call is never labeled an agent")

	assert.Equal(t, "test-host/tty:w1", hookAttribution{Host: "test-host", Window: "tty:w1"}.factsKey())
	assert.Equal(t, "test-host/s1", hookAttribution{Host: "test-host", Session: "s1", Window: "tty:w1"}.factsKey(),
		"a host session wins over the window")
	assert.Empty(t, hookAttribution{Host: "test-host"}.factsKey(), "neither leaves the gate its anonymous window")
}

// policyRule matches a rule's line in hack/policy/guard.buzz's header: `//   name (`.
var policyRule = regexp.MustCompile(`(?m)^//   ([a-z][a-z-]+) \(`)

// policyCase is one real hook input and the verdict this repository's policy owes it.
type policyCase struct {
	rule     string
	name     string
	input    map[string]any
	decision verdict.Decision
	// reason is a fragment the verdict's reason must carry, "" to check none.
	reason string
	// worker is the spawn title the caller was started under, "" for a person.
	worker string
	// checkout is what the guard reads about a pushing checkout, nil for any other line.
	checkout *types.CheckoutState
	// jobs are the rows the job store holds when the input arrives. A running row with no
	// checkout root is taken in the case's own checkout.
	jobs []jobtypes.Job
	// corruptStore replaces the job store with bytes it cannot decode.
	corruptStore bool
	// lease is the job the caller acts under, "" for the orchestrator or a person.
	lease string
	// binary places an executable ./magus in the workspace, as every checkout a session runs in
	// has; the capture rule answers differently when there is none.
	binary bool
}

// placeBinary puts an executable file named magus at the workspace root.
func placeBinary(t *testing.T, workspace string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "magus"), []byte("#!/bin/sh\n"), 0o755))
}

func agentSpawn(toolInput map[string]any) map[string]any {
	return map[string]any{"tool_name": "Agent", "tool_input": toolInput}
}

func bash(command string) map[string]any {
	return map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}}
}

// assertNoCredit accepts Advise: the shape line's example varies with the command,
// so it is not dropped as repeated.
func assertNoCredit(t *testing.T, v verdict.Judgment) {
	t.Helper()
	assert.NotEqual(t, verdict.Deny, v.Decision, fmt.Sprintf("a path spelling a tool's name credits no one: %s%s", v.Reason, v.Context))
	assert.NotContains(t, v.Reason+v.Context, "[attribution]")
}

// assertUnreadDiff opens a pull request from a clone that lacks the named base, so
// pull-request-text denies it with the fetch. push-unverified measures from the clone's own
// head and finds nothing unread.
func assertUnreadDiff(t *testing.T, shellAt func(*testing.T, string, string) (func(string) verdict.Judgment, string), linkJudge func(string), describe string) {
	t.Helper()
	repo := testkit.NewRepository(t, map[string]string{"README.md": "# key\n"})
	repo.Git("switch", "-q", "-c", "trim-key")
	linkJudge(repo.Root())
	unread, _ := shellAt(t, "trim-key", repo.Root())
	t.Setenv("MAGUS_VCS_BASE_REF", "HEAD") // after shellAt, whose isolation clears it
	v := unread(describe + " --draft --base main")
	assert.Equal(t, verdictWithRule(verdict.Deny, workspaceShellPrefix+"pull-request-text"), unworded(v), v.Reason)
	assert.Contains(t, v.Reason, "the diff of this pull request cannot be read")
	assert.Contains(t, v.Reason, "run `git fetch origin main`, then retry")
}

const workspaceSessionRule = workspaceShellPrefix + "session"

// followTheSession are the policy's rules about who may act. Each is judged with the
// session rule alone, since a rule left in the house style is silent in another repository.
var followTheSession = []string{
	"worker-runs-gate", "detached-push-unqualified", "push-authority", "unplaced-call", "worker-builds-magus",
	"worker-bootstrap", "host-capture", "host-terminals", "sealed-read", "admin-merge", "auto-merge",
}

func policyDependencies(m *WorkspaceRules, rule string) Dependencies {
	deps := Dependencies{SessionRule: m.SessionRule(), SpawnRule: m.SpawnRule()}
	if !slices.Contains(followTheSession, rule) {
		deps.CommandRule, deps.WriteRule = m.CommandRule(), m.WriteRule()
	}
	return deps
}

// The Buzz tests in hack/policy/*.buzz pin each rule against argvs they build by hand.
// This pins the other half: the policy the root magusfile actually registers, reached
// through the Go guard from the shell line or tool call a host sends, so a parse the Go
// side changes, or a request field it stops filling, fails here and not in a session.
// Every rule the header lists needs a case.
func TestWorkspacePolicyJudgesRealHookInputs(t *testing.T) {
	root, err := workspace.FindRoot("")
	require.NoError(t, err)
	m, err := LoadWorkspaceRules(withSecrets(t.Context()), root, types.VCSOptions{})
	require.NoError(t, err, "the policy loads the way the hook loads it")
	require.NotNil(t, m.SessionRule(), "the root magusfile registers a session rule")
	require.NotNil(t, m.CommandRule(), "the root magusfile registers a command rule")
	require.NotNil(t, m.SpawnRule(), "and a spawn rule")
	require.NotNil(t, m.WriteRule(), "and a write rule")

	cases := []policyCase{
		{rule: "ci-watch", name: "gh pr checks --watch", input: bash("gh pr checks 183 --watch"), decision: verdict.Deny, reason: "GREEN CHANGES NOTHING"},
		{rule: "ci-watch", name: "a while loop over gh pr checks", input: bash("while true; do gh pr checks 183; sleep 30; done"), decision: verdict.Deny, reason: "GREEN CHANGES NOTHING"},
		{rule: "ci-watch", name: "a for loop that sleeps over gh pr checks", input: bash("for i in $(seq 1 20); do gh pr checks 183; sleep 30; done"), decision: verdict.Deny, reason: "GREEN CHANGES NOTHING"},
		{rule: "ci-watch", name: "gh run watch behind env and timeout", input: bash("GH_TOKEN=x timeout 600 gh run watch 34069443069"), decision: verdict.Deny, reason: "GREEN CHANGES NOTHING"},
		{rule: "ci-batch-poll", name: "one pull request's checks", input: bash("gh pr checks 183"), decision: verdict.Advise, reason: "hack/ci/show-failures.buzz"},
		{rule: "ci-batch-poll", name: "all pull requests' checks", input: bash("gh pr list --state open --json number,mergeable,statusCheckRollup"), decision: verdict.Advise, reason: "hack/ci/show-failures.buzz"},
		{rule: "ci-log-read", name: "raw job logs", input: bash("gh run view 34069443069 --log-failed"), decision: verdict.Advise, reason: "hack/ci/show-failures.buzz"},
		{rule: "ci-log-read", name: "job logs API", input: bash("gh api repos/egladman/magus/actions/jobs/123/logs"), decision: verdict.Advise, reason: "without target artifacts"},
		{rule: "ci-watch", name: "repeated job logs API", input: bash("while true; do gh api repos/egladman/magus/actions/jobs/123/logs; sleep 30; done"), decision: verdict.Deny, reason: "GREEN CHANGES NOTHING"},
		{rule: "queue-poll", name: "the queue's runs", input: bash("gh run list --workflow queue.yaml --limit 5"), decision: verdict.Advise, reason: "magus queue ls"},
		{rule: "admin-merge", name: "gh pr merge --admin", input: bash("gh pr merge 12 --squash --admin"), decision: verdict.Deny, reason: "--auto --squash"},
		{rule: "auto-merge", name: "gh pr merge --auto", input: bash("gh pr merge 12 --squash --auto"), decision: verdict.Deny, reason: "a person enables auto-merge"},
		{rule: "auto-merge", name: "the enablePullRequestAutoMerge mutation through gh api", input: bash(`gh api graphql -f query='mutation { enablePullRequestAutoMerge(input: {pullRequestId: "PR_x"}) { clientMutationId } }'`),
			decision: verdict.Deny, reason: "a person enables auto-merge"},
		{rule: "auto-merge", name: "gh pr merge --disable-auto", input: bash("gh pr merge 12 --disable-auto"), decision: verdict.Defer},
		{rule: "pr-watch", name: "a for loop that sleeps over a pull request's state", input: bash("for i in 1 2 3; do gh pr view 300 --json state,autoMergeRequest; sleep 60; done"), decision: verdict.Deny, reason: "CI monitor"},
		{rule: "pr-watch", name: "a while loop over the pulls endpoint", input: bash(`while true; do gh api repos/egladman/magus/pulls/300 --jq .merged; sleep 60; done`), decision: verdict.Deny, reason: "CI monitor"},
		{rule: "pr-watch", name: "one read of a pull request's state", input: bash("gh pr view 300 --json state,autoMergeRequest"), decision: verdict.Defer},
		{rule: "worker-runs-gate", name: "a review worker runs the gate", input: bash("./magus affected ci --no-default-charms"), worker: "root/review footprint", decision: verdict.Deny, reason: "integrate"},
		{rule: "worker-runs-gate", name: "the checkout's integrator runs the gate", input: bash("./magus affected ci --no-default-charms"), worker: "root/integrate footprint",
			jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"docs/**"}}, Check: rawCheck("go-test", ".")}}, lease: "footprint", decision: verdict.Defer},
		{rule: "worker-runs-gate", name: "an integrate title with no lease taken here", input: bash("./magus affected ci --no-default-charms"), worker: "root/integrate footprint", decision: verdict.Deny, reason: "integrate"},
		{rule: "worker-builds-magus", name: "the checkout's integrator builds magus", input: bash("./magus run go-build ."), worker: "root/integrate footprint",
			jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"docs/**"}}, Check: rawCheck("go-test", ".")}}, lease: "footprint", decision: verdict.Defer},
		{rule: "detached-push-unqualified", name: "a detached push to a new branch", input: bash("git push origin HEAD:guard-pr-polling"),
			checkout: &types.CheckoutState{RemoteBranches: []string{"origin/main"}}, decision: verdict.Deny, reason: "HEAD:refs/heads/guard-pr-polling"},
		{rule: "push-authority", name: "a subagent opens a pull request", input: bash(`gh pr create --title "fix: pin the key" --body "Pins it."`),
			worker: "root/feat footprint", decision: verdict.Deny, reason: "only the main session pushes or opens a pull request"},
		{rule: "unplaced-call", name: "a push after a cd to a variable", input: bash(`cd "$X" && git push origin HEAD:pin-key`),
			decision: verdict.Deny, reason: "spell the directory as a literal path"},
		{rule: "push-unverified", name: "a push of the commit the same line rebases to", input: bash(`git rebase origin/main && git push origin HEAD:pin-key`),
			checkout: &types.CheckoutState{Branch: new("pin-key"), Base: "origin/main", RemoteBranches: []string{"origin/main"}}, decision: verdict.Deny,
			reason: "magus cannot tell, before the line runs, which commit this push publishes"},
		{rule: "branch-name", name: "the main session pushes an uppercase, underscored name", input: bash("git push origin HEAD:Pin_Key"),
			checkout: &types.CheckoutState{Branch: new("pin-key"), Base: "origin/main", RemoteBranches: []string{"origin/main"}}, decision: verdict.Deny, reason: "`Pin_Key` is not a branch name to publish"},
		{rule: "spawn-without-job-row", name: "a spawn titled for no job", input: agentSpawn(map[string]any{
			"description": "audit the store", "prompt": "Audit it.", "model": "sonnet",
		}), decision: verdict.Deny, reason: "magus job fork <job> --model sonnet"},
		{rule: "spawn-without-job-row", name: "a spawn naming a row the store lacks", input: agentSpawn(map[string]any{
			"description": "root/review footprint", "prompt": "Review it.", "model": "sonnet",
		}), decision: verdict.Deny, reason: "magus job fork footprint --parent root --model sonnet --read-only"},
		{rule: "spawn-without-job-row", name: "a spawn naming an ended row", input: agentSpawn(map[string]any{
			"description": "root/review footprint", "prompt": "Review it.", "model": "sonnet",
		}), jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StatePass}}, decision: verdict.Deny, reason: "has ended (pass)"},
		{rule: "spawn-without-job-row", name: "a spawn naming a live nested row", input: agentSpawn(map[string]any{
			"description": "root/review footprint", "prompt": "Review it.", "model": "sonnet",
		}), jobs: []jobtypes.Job{{ID: "root/footprint", Parent: "root", State: jobtypes.StateDeclared, ReadOnly: true}}, decision: verdict.Defer},
		{rule: "spawn-without-job-row", name: "a spawn while the store cannot be read", input: agentSpawn(map[string]any{
			"description": "root/review footprint", "prompt": "Review it.", "model": "sonnet",
		}), corruptStore: true, decision: verdict.Deny, reason: "Verify the job with the CLI version that wrote the store"},
		{rule: "change-role-spawn-not-isolated", name: "a feat worker sharing the checkout", input: agentSpawn(map[string]any{
			"description": "root/feat footprint", "prompt": "Build it.", "model": "sonnet",
		}), jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StateDeclared}}, decision: verdict.Deny, reason: `isolation: "worktree"`},
		{rule: "change-role-spawn-not-isolated", name: "a feat worker in its own worktree", input: agentSpawn(map[string]any{
			"description": "root/feat footprint", "prompt": "Build it.", "model": "sonnet", "isolation": "worktree",
		}), jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StateDeclared, Worktree: &jobtypes.Worktree{Root: "/checkouts/footprint"}}}, decision: verdict.Defer},
		{rule: "worker-builds-magus", name: "a worker rebuilds the binary", input: bash("./magus run go-build ."),
			lease: "footprint", jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StateRunning}}, decision: verdict.Deny, reason: "a worker does not build magus"},
		{rule: "worker-builds-magus", name: "a worker bootstraps the binary", input: bash("GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache ."),
			lease: "footprint", jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StateRunning}}, decision: verdict.Deny, reason: "ask the main session to place ./magus"},
		{rule: "worker-builds-magus", name: "the orchestrator rebuilds the binary", input: bash("./magus run go-build ."), decision: verdict.Defer},
		{rule: "brief-builds-magus", name: "a brief tells its worker to build", input: agentSpawn(map[string]any{
			"description": "root/feat footprint", "prompt": "Implement it, then run `./magus run go-build .` first.", "model": "sonnet", "isolation": "worktree",
		}), jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StateDeclared, Worktree: &jobtypes.Worktree{Root: "/checkouts/footprint"}}}, decision: verdict.Deny, reason: "tells the worker to build magus"},
		{rule: "brief-builds-magus", name: "a brief that names the build only to forbid it", input: agentSpawn(map[string]any{
			"description": "root/feat footprint", "prompt": "Never run `./magus run go-build .`; use the binary already placed.", "model": "sonnet", "isolation": "worktree",
		}), jobs: []jobtypes.Job{{ID: "footprint", State: jobtypes.StateDeclared, Worktree: &jobtypes.Worktree{Root: "/checkouts/footprint"}}}, decision: verdict.Defer},
		{rule: "worker-bootstrap", name: "a subagent runs the bootstrap", input: bash("go run -trimpath ./cmd/magus run go-build --no-cache ."),
			worker: "root/feat footprint", decision: verdict.Deny, reason: "a worker does not build magus"},
		{rule: "host-capture", name: "a cat of a run log", input: bash("cat .magus/logs/0123abcd.log"), binary: true, decision: verdict.Deny, reason: "magus query output"},
		{rule: "host-capture", name: "a cat of a run log where the workspace has no ./magus", input: bash("cat .magus/logs/0123abcd.log"), decision: verdict.Defer},
		{rule: "host-terminals", name: "a mkdir of a terminals directory", input: bash("mkdir -p terminals"), decision: verdict.Deny, reason: "a directory named terminals is a host session folder, not a run"},
		{rule: "sealed-read", name: "a cat of a sealed proofread set", input: bash("cat ~/.cache/proofread/calibration/sealed/round5/candidates.jsonl"),
			decision: verdict.Deny, reason: "stays sealed until its round is scored"},
		{rule: "sealed-read", name: "a read of the open labels beside it", input: bash("cat ~/.cache/proofread/calibration/labels/round4/counts.json"), decision: verdict.Defer},
	}

	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.rule] = true
		t.Run(fmt.Sprintf("%s/%s", tc.rule, tc.name), func(t *testing.T) {
			ctx, cacheDir := spawnFixture(t)
			if tc.binary {
				placeBinary(t, hookLocation(ctx, Dependencies{}).workspace)
			}
			store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: hookLocation(ctx, Dependencies{}).workspace})
			for _, row := range tc.jobs {
				if row.State == jobtypes.StateRunning && row.CheckoutRoot == "" {
					row.CheckoutRoot = hookLocation(ctx, Dependencies{}).workspace
				}
				row.Validated = 1
				_, err := store.Update(withSecrets(t.Context()), row.ID, func(cur *jobtypes.Job) { *cur = row })
				require.NoError(t, err)
				if row.Worktree != nil {
					_, err = store.RecordWorktree(withSecrets(t.Context()), row.ID, *row.Worktree)
					require.NoError(t, err)
				}
			}
			if tc.corruptStore {
				p, err := store.Path()
				require.NoError(t, err)
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
				require.NoError(t, os.WriteFile(p, []byte("{not a job store"), 0o644))
			}
			input := map[string]any{"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse"}
			for k, v := range tc.input {
				input[k] = v
			}
			if tc.worker != "" {
				input["agent_id"] = "a1"
				writeSpawnedAgent(hint.NewGate(cacheDir, FactsKey("claude-code", "8f2c6a1e")), "a1", spawnedAgent{Description: tc.worker})
			}
			// The built-ins as the policy declares them, so push-gate stays off where push.buzz
			// judges a push, and busy-wait off, so the policy's own loop rules (ci-watch,
			// pr-watch) decide and say why.
			builtins := map[string]builtin.Setting{}
			maps.Copy(builtins, m.Builtins())
			builtins[string(denyRuleBusyWait)] = builtin.Setting{Decision: builtin.Off}
			deps := policyDependencies(m, tc.rule)
			deps.Builtins = builtins
			if tc.checkout != nil {
				// push-unverified then measures from the fixture's head and finds nothing unread.
				t.Setenv("MAGUS_VCS_BASE_REF", "HEAD")
				deps.Inspect = testDependencies().Inspect
				deps.CheckoutState = func(context.Context, string) *types.CheckoutState { return tc.checkout }
			}
			v := Judge(ctx, deps, Request{Host: "claude-code", Input: hookJSON(t, input), Lease: tc.lease})
			assert.Equal(t, tc.decision, v.Decision, v.Reason)
			if tc.decision != verdict.Defer {
				assert.Contains(t, []string{workspaceSessionRule, workspaceCommandRule, workspaceSpawnRule, workspaceShellPrefix + tc.rule}, v.Rule, "the policy decided, not a built-in")
			}
			if tc.reason != "" {
				assert.Contains(t, v.Reason+v.Context, tc.reason)
			}
		})
	}

	// shellAt judges shell lines in a checkout on branch, whose base ref is origin/main, and
	// returns the cache dir they are judged against. The workspace is an empty temporary
	// dir unless one is named.
	shellAt := func(t *testing.T, branch, workspace string) (func(command string) verdict.Judgment, string) {
		t.Helper()
		ctx, cacheDir := spawnFixture(t)
		if workspace != "" {
			ctx = WithLocation(ctx, cacheDir, workspace, workspace)
		}
		deps := Dependencies{
			SessionRule: m.SessionRule(), CommandRule: m.CommandRule(), Inspect: testDependencies().Inspect,
			CheckoutState: func(context.Context, string) *types.CheckoutState {
				return &types.CheckoutState{Branch: &branch, Base: "origin/main"}
			},
		}
		return func(command string) verdict.Judgment {
			return Judge(ctx, deps, Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
				"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": "Bash",
				"tool_input": map[string]any{"command": command},
			})})
		}, cacheDir
	}
	shellIn := func(t *testing.T, branch, workspace string) func(command string) verdict.Judgment {
		t.Helper()
		run, _ := shellAt(t, branch, workspace)
		return run
	}

	t.Run("host-capture/a task capture outside the workspace names its own ref", func(t *testing.T) {
		wsRoot := testkit.NewWorkspace(t)
		wsRoot.WriteExecutable("magus", "#!/bin/sh\n")
		ws := wsRoot.Root()
		hostTemp := t.TempDir()
		tasks := filepath.Join(hostTemp, "claude-501", "project", "session", "tasks")
		require.NoError(t, os.MkdirAll(tasks, 0o755))
		capture := filepath.Join(tasks, "bi3m8xyic.output")
		require.NoError(t, os.WriteFile(capture, []byte("[fail] magus run (ran, 3s)\n  output: out1afa17d04e90\n"), 0o644))

		v := shellIn(t, "trim-key", ws)("cat " + capture)
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceSessionRule), unworded(v), "the policy decided, not a built-in: %s", v.Reason)
		assert.Contains(t, v.Reason, "`magus query output out1afa17d04e90`")

		// A backgrounded command that is not a magus run leaves a capture with no ref, and
		// reading it is the only way to see its output.
		plain := filepath.Join(tasks, "b7plain00.output")
		require.NoError(t, os.WriteFile(plain, []byte("go version go1.26 darwin/arm64\n"), 0o644))
		v = shellIn(t, "plain-capture", ws)("cat " + plain)
		assert.NotEqual(t, verdict.Deny, v.Decision, v.Reason)
	})

	// judged is a workspace holding the built proofread, which a commit message is denied
	// without.
	judged := func(t *testing.T) string {
		t.Helper()
		ws := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(ws, "libs"), 0o755))
		require.NoError(t, os.Symlink(filepath.Join(root, "libs", "proofread"), filepath.Join(ws, "libs", "proofread")))
		return ws
	}

	covered["commit-subject"] = true
	t.Run("commit-subject", func(t *testing.T) {
		run := shellIn(t, "trim-key", judged(t))
		for _, line := range []string{
			`git -c user.name=x commit -q -m "URL-parse the port; keep the key"`,
			`hg -R . --config ui.username=x commit -m "trim a fragment" -y`,
			`sl --cwd . ci -m "trim a fragment"`,
			`jj --no-pager commit -m "trim a fragment"`,
			`jj describe -r @- --message="trim a fragment"`,
			`rg "git commit -m" docs`,
		} {
			v := run(line)
			assert.NotEqual(t, verdict.Deny, v.Decision, fmt.Sprintf("%s: %s", line, v.Reason))
		}
		for _, line := range []string{
			`git -C . commit -m "fix(cache): keep the key"`,
			`hg -q commit -m "fix(cache): keep the key"`,
			`sl commit -m "fix(cache): keep the key"`,
			`jj --color=never commit -m "fix(cache): keep the key"`,
			`jj -R . describe -m "fix(cache): keep the key"`,
		} {
			v := run(line)
			assert.Equal(t, verdictWithRule(verdict.Deny, workspaceCommandRule), unworded(v), line)
			assert.Contains(t, v.Reason, "a colon", line)
			assert.Contains(t, v.Reason, "Write one subject line, lowercase and imperative", line)
			assert.NotContains(t, v.Reason, "Skill(", line)
		}

		v := run("git add a.go && git commit -m \"$(cat <<'EOF'\nfix(cache): keep the key\n\nCo-Authored-By: a <b@c>\nEOF\n)\"")
		assert.Equal(t, verdict.Deny, v.Decision, v.Reason)
		for _, want := range []string{"an attribution"} {
			assert.Contains(t, v.Reason, want)
		}
		assert.Contains(t, run(`git commit -m "fix(cache): keep the key"`).Reason, "a colon", "off the base branch a prefix is denied")
		for _, body := range []string{"why it matters", "* why it matters"} {
			v := run(fmt.Sprintf("git commit -m 'trim a fragment\n\n%s'", body))
			assert.Equal(t, verdict.Deny, v.Decision, body)
			assert.Contains(t, v.Reason, "a line break", body)
		}
	})

	t.Run("commit-subject on the base branch", func(t *testing.T) {
		run := shellIn(t, "main", judged(t))
		for _, line := range []string{
			`git commit -m "fix(cache): keep the key stable across runs"`,
			`jj describe -m "feat: add a commit-msg hook"`,
		} {
			v := run(line)
			assert.NotEqual(t, verdict.Deny, v.Decision, fmt.Sprintf("%s: %s", line, v.Reason))
		}
		v := run(`git commit -m "trim a fragment"`)
		assert.Equal(t, verdict.Deny, v.Decision, v.Reason)
		assert.Contains(t, v.Reason, "A commit made on main lands as written")
		assert.Contains(t, v.Reason, `"trim a fragment": no `+"`<type>: `"+` prefix`)
	})

	covered["pull-request-text"] = true
	t.Run("pull-request-text", func(t *testing.T) {
		// The rule runs proofread, which `magus run proofread-build libs/proofread` links into
		// the workspace's libs/proofread/gen, so this one holds that module, built output
		// and all; the root test target needs proofread-build. It is not the checkout itself, whose
		// branch diff would add advice about the areas it touches to every verdict.
		proofreadMod := filepath.Join(root, "libs", "proofread")
		linkJudge := func(ws string) {
			require.NoError(t, os.Mkdir(filepath.Join(ws, "libs"), 0o755))
			require.NoError(t, os.Symlink(proofreadMod, filepath.Join(ws, "libs", "proofread")))
		}

		// The rule reads the branch's diff and denies one it cannot read, so the workspace is
		// a repository whose branch adds a shipped file and the changelog fragment its fix
		// title owes. The judge's link is untracked and stays out of the diff.
		branchRepo := func() (string, string) {
			repo := testkit.NewRepository(t, map[string]string{"README.md": "# key\n"})
			repo.Git("update-ref", "refs/remotes/origin/main", "HEAD")
			repo.Git("switch", "-q", "-c", "trim-key")
			head := repo.Commit("sort the key", map[string]string{
				"internal/cache/key.go":          "package cache\n",
				"changes/unreleased/trim-key.md": "### Fixed\n\n- **Warm builds hit the cache again.** The key sorts its inputs before hashing.\n",
			})
			return repo.Root(), head
		}
		ws, head := branchRepo()
		linkJudge(ws)
		// gh edit reads the pull request's head and base from gh, which a test has no login for.
		bin := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"),
			[]byte(fmt.Sprintf(`#!/bin/sh
printf '{"headRefOid":"%%s","baseRefName":"main"}' %s
`, head)), 0o755))
		t.Setenv("PATH", fmt.Sprintf("%s%s%s", bin, string(os.PathListSeparator), os.Getenv("PATH")))
		run, cacheDir := shellAt(t, "trim-key", ws)
		const describe = `gh pr create --title "fix(cache): pin the key" --body "Warm builds miss the cache because the key hashes its inputs in map order; sorting them pins one key per build."`
		v := run(describe)
		assert.Contains(t, []verdict.Decision{verdict.Defer, verdict.Advise}, v.Decision, fmt.Sprintf("judged, not failed open: %s%s", v.Reason, v.Context))

		t.Run("unread diff", func(t *testing.T) { assertUnreadDiff(t, shellAt, linkJudge, describe) })

		// A cited ref is looked up in the store of the checkout being judged.
		store := cache.NewOutputStore(cacheDir)
		passed, err := store.Persist(withSecrets(t.Context()), strings.Repeat("a1", 32), []byte("ok\n"),
			cache.OutputDescriptor{Project: ".", Target: "go-test"})
		require.NoError(t, err)
		failed, err := store.Persist(withSecrets(t.Context()), strings.Repeat("b2", 32), []byte("FAIL\n"),
			cache.OutputDescriptor{Project: "libs/conventions", Target: "go-test", Failed: true})
		require.NoError(t, err)
		citing := func(ref string) string {
			return fmt.Sprintf("gh pr edit 9 --title \"fix(cache): pin the key\" --body \"Warm builds hit the cache again because the key now sorts its inputs; TestKey passed (%s).\"", ref)
		}
		// No voice file here: proofread's notice is the only advice.
		v = run(citing(passed.Ref))
		assert.Equal(t, verdict.Advise, v.Decision, fmt.Sprintf("a passing run this checkout holds: %s%s", v.Reason, v.Context))
		assert.Contains(t, v.Reason+v.Context, "proofread: no voice file at")
		assert.NotContains(t, v.Reason+v.Context, "cites")
		v = run(citing(failed.Ref))
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceShellPrefix+"pull-request-text"), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, fmt.Sprintf("`%s` cites a failed run (libs/conventions:go-test)", failed.Ref))
		v = run(citing("outc3c3c3c3c3c3"))
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceShellPrefix+"pull-request-text"), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, "`outc3c3c3c3c3c3` cites a run neither this checkout nor a verified job row holds a record of")

		// attribution ships off; this repository's decisions table turns it on.
		v = run("gh pr create --title \"Pin the key\" --body \"$(cat <<'EOF'\nClaude pinned the key.\nEOF\n)\"")
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceShellPrefix+"pull-request-text"), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, `pr-title: "Pin the key": no `+"`<type>: `"+` prefix`)
		assert.Contains(t, v.Reason, "Drop 'Claude': describe the change, not who or what produced it. [attribution]")
		assert.NotContains(t, v.Reason, "Skill(")

		v = run(`gh pr edit 412 --title "fix(cache): pin the key" --body "Workers miss the skill rules because the guard reads a stale copy; it reads .claude/skills/x/SKILL.md instead."`)
		assertNoCredit(t, v)

		v = run(`gh pr comment 412 --body "Good catch: the map is written from two goroutines, so it takes a lock now."`)
		assert.NotEqual(t, verdict.Deny, v.Decision, fmt.Sprintf("a reply is judged as a reply: %s%s", v.Reason, v.Context))
		v = run(`gh pr comment 412 --body "Let me delve into why the map is shared."`)
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceShellPrefix+"pull-request-text"), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, "[buzzword]")

		// The same sources with no gen/ dir: a judge never built denies, and never compiles.
		unbuilt, _ := branchRepo()
		mod := filepath.Join(unbuilt, "libs", "proofread")
		require.NoError(t, os.MkdirAll(mod, 0o755))
		entries, err := os.ReadDir(proofreadMod)
		require.NoError(t, err)
		for _, e := range entries {
			if e.Name() != "gen" {
				require.NoError(t, os.Symlink(filepath.Join(proofreadMod, e.Name()), filepath.Join(mod, e.Name())))
			}
		}
		v = shellIn(t, "trim-key", unbuilt)(describe)
		assert.Equal(t, verdict.Deny, v.Decision, v.Reason)
		assert.Contains(t, v.Reason, "libs/proofread/gen/proofread is not built; run `magus run proofread-build libs/proofread`")

		// The built judge beside a source it was not linked from is as stale as none.
		require.NoError(t, os.Symlink(filepath.Join(proofreadMod, "gen"), filepath.Join(mod, "gen")))
		require.NoError(t, os.WriteFile(filepath.Join(mod, "zz.go"), []byte("package proofread\n"), 0o644))
		v = shellIn(t, "trim-key", unbuilt)(describe)
		assert.Equal(t, verdict.Deny, v.Decision, v.Reason)
		assert.Contains(t, v.Reason, "was linked from other sources than the tree holds; run `magus run proofread-build libs/proofread`")
	})

	covered["code-comments"] = true
	t.Run("code-comments", func(t *testing.T) {
		// Without the built judge the verdict refuses naming it, not the one under test.
		proofreadMod := filepath.Join(root, "libs", "proofread")
		require.FileExists(t, filepath.Join(proofreadMod, "gen", "proofread"), "the comment judge is not built; run `magus run proofread-build libs/proofread`")
		linkJudge := func(ws string) {
			require.NoError(t, os.MkdirAll(filepath.Join(ws, "libs"), 0o755))
			require.NoError(t, os.Symlink(proofreadMod, filepath.Join(ws, "libs", "proofread")))
			decisions := filepath.Join("hack", "policy", "gen")
			require.NoError(t, os.MkdirAll(filepath.Join(ws, "hack", "policy"), 0o755))
			require.NoError(t, os.Symlink(filepath.Join(root, decisions), filepath.Join(ws, decisions)))
		}
		ctx, ws, _ := writeFixture(t)
		linkJudge(ws)
		write := func(name, content string) verdict.Judgment {
			return Judge(ctx, Dependencies{WriteRule: m.WriteRule()}, Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
				"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": "Write",
				"tool_input": map[string]any{"file_path": filepath.Join(ws, name), "content": content},
			})})
		}
		const rule = "keep only the comments that say what the code cannot"
		assert.NotContains(t, write("notes.md", "# A heading\n").Context, rule, "prose is not code")
		v := write("a.go", "package a\n\n// keyOf is stable across runs.\nfunc keyOf() {}\n")
		assert.Equal(t, verdict.Advise, v.Decision, v.Reason)
		assert.Contains(t, v.Reason+v.Context, rule)
		assert.NotContains(t, v.Reason+v.Context, "Skill(")
		assert.NotContains(t, write("b.go", "package a\n\n// again\n").Context, rule, "once per session")

		long := strings.Repeat("w ", 25) + "w."
		longComment := fmt.Sprintf("package a\n\nfunc f() {\n\t// %s\n\tg()\n}\n", long)
		v = write("c.go", longComment)
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceWriteRule), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, "c.go:4: Sentence runs 26 words against a budget of 25: split it. [code-comment-sentence]")
		v = write("d.buzz", fmt.Sprintf("// %s %s\nfun f() > void {}\n", long, long))
		assert.Equal(t, verdict.Deny, v.Decision, "a Buzz doc comment: %s", v.Reason)

		repo := testkit.NewRepository(t, map[string]string{"README.md": "# a\n"})
		linkJudge(repo.Root())
		// The commit's comment check reads the judge from the working directory.
		t.Chdir(repo.Root())
		require.NoError(t, os.WriteFile(filepath.Join(repo.Root(), "a.go"), []byte(longComment), 0o644))
		repo.Git("add", "a.go")
		v = shellIn(t, "trim-key", repo.Root())(`git commit -m "trim the key"`)
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceCommandRule), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, "a.go:4: Sentence runs 26 words against a budget of 25: split it. [code-comment-sentence]")
	})

	covered["host-cursor-rules"] = true
	t.Run("host-cursor-rules", func(t *testing.T) {
		ctx, ws, _ := writeFixture(t)
		write := func(name string) verdict.Judgment {
			return Judge(ctx, Dependencies{SessionRule: m.SessionRule()}, Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
				"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": "Write",
				"tool_input": map[string]any{"file_path": filepath.Join(ws, name), "content": "{}\n"},
			})})
		}
		v := write(".cursor/rules/x.mdc")
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceSessionRule), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, "docs/guides/integrations/agents/cursor.md")
		assert.NotEqual(t, verdict.Deny, write(".cursor/hooks.json").Decision)
	})

	// The binary rules read the trees a line names, so each case builds its own.
	judgeIn := func(t *testing.T, ws, command string) verdict.Judgment {
		t.Helper()
		testkit.Isolate(t)
		ctx := WithLocation(withSecrets(t.Context()), t.TempDir(), ws, ws)
		deps := Dependencies{SessionRule: m.SessionRule(), CommandRule: m.CommandRule(), SpawnRule: m.SpawnRule(), WriteRule: m.WriteRule()}
		return Judge(ctx, deps, Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
			"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": "Bash",
			"tool_input": map[string]any{"command": command},
		})})
	}
	checkout := func(t *testing.T, withBinary bool) string {
		t.Helper()
		w := testkit.NewWorkspace(t)
		w.Write("go.mod", "module github.com/egladman/magus\n\ngo 1.25\n")
		if withBinary {
			w.WriteExecutable("magus", "binary")
		}
		return w.Root()
	}

	covered["foreign-binary"] = true
	t.Run("foreign-binary", func(t *testing.T) {
		built, here := checkout(t, true), checkout(t, false)
		v := judgeIn(t, here, filepath.Join(built, "magus")+" run lint .")
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceSessionRule), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, "another checkout of magus")
	})

	covered["go-into-checkout"] = true
	t.Run("go-into-checkout", func(t *testing.T) {
		other := checkout(t, true)
		v := judgeIn(t, checkout(t, false), fmt.Sprintf("go -C %s test ./...", other))
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceSessionRule), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, "runs a toolchain command in another checkout")

		bare := checkout(t, false)
		assert.Equal(t, verdict.Defer, judgeIn(t, checkout(t, false), fmt.Sprintf("GOEXPERIMENT=jsonv2 go -C %s run -trimpath ./cmd/magus run go-build --no-cache .", bare)).Decision,
			"the bootstrap into a checkout with no binary passes")
		assert.Equal(t, verdict.Deny, judgeIn(t, checkout(t, false), fmt.Sprintf("go -C %s build -o magus ./cmd/magus", bare)).Decision,
			"a bare link is not the bootstrap")
	})

	// The binary answering this hook is the test binary, so a workspace whose ./magus is it
	// stands in for a checkout's own build.
	covered["stale-binary"] = true
	t.Run("stale-binary", func(t *testing.T) {
		exe, err := os.Executable()
		require.NoError(t, err)
		ws := checkout(t, false)
		require.NoError(t, os.Symlink(exe, filepath.Join(ws, "magus")))
		v := judgeIn(t, ws, "ls")
		assert.Equal(t, verdictWithRule(verdict.Advise, workspaceSessionRule), unworded(v), v.Reason)
		assert.Contains(t, v.Reason+v.Context, "./magus run go-build .")
	})

	// The test binary carries no go-build stamp, so the stale-binary rule judges it stale,
	// and a state-writing verb it would run is denied where a read-only one is advised.
	covered["stale-write"] = true
	t.Run("stale-write", func(t *testing.T) {
		exe, err := os.Executable()
		require.NoError(t, err)
		ws := checkout(t, false)
		require.NoError(t, os.Symlink(exe, filepath.Join(ws, "magus")))
		v := judgeIn(t, ws, "./magus init --vcs git")
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceSessionRule), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, "no go-build stamp")
		assert.Equal(t, verdict.Advise, judgeIn(t, ws, "./magus init --dry-run").Decision, "a dry run writes nothing")
	})

	// The rule reads the counter at the merge base with origin/main, so the workspace is a
	// repository whose branch already bumped it once.
	covered["version-bump-once"] = true
	t.Run("version-bump-once", func(t *testing.T) {
		testkit.Isolate(t)
		const catalog = "internal/agent/catalog.go"
		repo := testkit.NewRepository(t, map[string]string{catalog: "package agent\n\nconst skillStampFormat types.APIVersion = \"magus.skill-stamp/v1alpha1\"\n"})
		repo.Git("update-ref", "refs/remotes/origin/main", "HEAD")
		repo.Git("switch", "-q", "-c", "bump-skills")
		repo.Commit("bump the skill stamp format", map[string]string{catalog: "package agent\n\nconst skillStampFormat types.APIVersion = \"magus.skill-stamp/v1alpha2\"\n"})
		ws := repo.Root()
		ctx := WithLocation(withSecrets(t.Context()), t.TempDir(), ws, ws)
		edit := func(newText string) verdict.Judgment {
			return Judge(ctx, Dependencies{WriteRule: m.WriteRule()}, Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
				"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": "Edit",
				"tool_input": map[string]any{"file_path": filepath.Join(ws, catalog), "old_string": "const skillStampFormat types.APIVersion = \"magus.skill-stamp/v1alpha2\"", "new_string": newText},
			})})
		}
		v := edit("const skillStampFormat types.APIVersion = \"magus.skill-stamp/v1alpha3\"")
		assert.Equal(t, verdictWithRule(verdict.Deny, workspaceShellPrefix+"version-bump-once"), unworded(v), v.Reason)
		assert.Contains(t, v.Reason, `this branch already bumped skill-stamp-format from "magus.skill-stamp/v1alpha1" to "magus.skill-stamp/v1alpha2"`)
		assert.NotEqual(t, verdict.Deny, edit("const skillStampFormat types.APIVersion = \"magus.skill-stamp/v1alpha1\"").Decision, "back to the base value is allowed")
	})

	source, err := os.ReadFile(filepath.Join(root, "hack", "policy", "guard.buzz"))
	require.NoError(t, err)
	listed := policyRule.FindAllStringSubmatch(string(source), -1)
	require.NotEmpty(t, listed, "the header still lists its rules as `//   name (`")
	for _, rule := range listed {
		assert.True(t, covered[rule[1]], "%s is in the policy's header with no real-input case here", rule[1])
	}
}

// TestWriteOutsideTheWorkspaceIsAdvisedNothing: a scratch file or a user-level config is
// not this workspace's to advise on, and the audit caught advisories on exactly those.
// The same write inside the root still is.
func TestWriteOutsideTheWorkspaceIsAdvisedNothing(t *testing.T) {
	testkit.Isolate(t)
	root, elsewhere := t.TempDir(), t.TempDir()
	ctx := WithLocation(withSecrets(t.Context()), t.TempDir(), root, root)
	write := func(path string) verdict.Judgment {
		return Judge(ctx, Dependencies{}, Request{Input: path, IsPath: true, Session: "s1", Host: "test-host"})
	}

	assert.Equal(t, verdict.Defer, write(elsewhere+"/CLAUDE.md").Decision)
	inside := write(root + "/CLAUDE.md")
	assert.Equal(t, verdictWithRule(verdict.Advise, string(advisoryInstruction)), unworded(inside))
}

// driftWorkspace is focusFixture loaded as the hook's workspace. Only the reader half and
// ClassifyFiles are reached on the write path.
type driftWorkspace struct {
	focusFixture
	types.TargetExpander
	types.AffectedComputer
	types.Inspector
}

func (driftWorkspace) ClassifyFiles(context.Context, []string) ([]types.FileEntry, error) {
	return nil, nil
}

// verdictRefLine opens the line a stored deny cites its grd ref on.
const verdictRefLine = "\ndetails: "

// verdictRef matches the grd ref a deny cites.
var verdictRef = regexp.MustCompile(string(journal.RefGuardVerdict) + `[0-9a-f]+`)

// storedVerdict is the full verdict a deny's reason cites, read from cacheDir: where the
// rationale and the rule's page live.
func storedVerdict(t *testing.T, cacheDir, reason string) string {
	t.Helper()
	ref := verdictRef.FindString(reason)
	require.NotEmpty(t, ref, "the deny cites its stored verdict: %q", reason)
	stored, err := loggedPayload(cacheDir, ref)
	require.NoError(t, err)
	return string(stored)
}

// adviceRefLine opens the line a stored advisory cites its grd ref on.
const adviceRefLine = "\ndetails: "

// withoutVerdictRef is v as a dry run renders it: the call stores its verdict or advice
// and cites the ref, and a dry run stores nothing, so it has no ref to cite.
func withoutVerdictRef(v verdict.Judgment) verdict.Judgment {
	v.Reason = withoutRefLine(v.Reason, verdictRefLine)
	v.Context = withoutRefLine(v.Context, adviceRefLine)
	return v
}

// withoutRefLine drops the line opening with line from text.
func withoutRefLine(text, line string) string {
	head, rest, ok := strings.Cut(text, line)
	if !ok {
		return text
	}
	if _, tail, more := strings.Cut(rest, "\n"); more {
		head += "\n" + tail
	}
	return head
}

type pathState struct {
	modTime time.Time
	body    string
}

// treeState is every path under dirs with its bytes and modification time.
func treeState(t *testing.T, dirs ...string) map[string]pathState {
	t.Helper()
	state := map[string]pathState{}
	for _, dir := range dirs {
		require.NoError(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			s := pathState{modTime: info.ModTime()}
			if !d.IsDir() {
				body, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				s.body = string(body)
			}
			state[path] = s
			return nil
		}))
	}
	return state
}

// treeChanges names each path added, removed or changed between two treeStates, so a
// failure says what wrote.
func treeChanges(before, after map[string]pathState) []string {
	var changes []string
	for path, was := range before {
		now, ok := after[path]
		switch {
		case !ok:
			changes = append(changes, "removed "+path)
		case now.body != was.body:
			changes = append(changes, "changed bytes "+path)
		case !now.modTime.Equal(was.modTime):
			changes = append(changes, fmt.Sprintf("changed mtime %s: %s -> %s", path, was.modTime.Format(time.RFC3339Nano), now.modTime.Format(time.RFC3339Nano)))
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			changes = append(changes, "added "+path)
		}
	}
	slices.Sort(changes)
	return changes
}

// A dry run reaches the verdict the call would and leaves the cache dir and the state dir
// as it found them, where the call itself writes to one of them. The second round reads
// what the first call wrote: a held advisory stays held, a recorded drift stays quiet.
// Only a repeated deny is worded differently.
func TestDryRunJudgesAsTheCallAndWritesNothing(t *testing.T) {
	// An open an earlier test left running without waiting for it, as one a loaded machine
	// lapses, would make the bytecode sealing key in a state dir set here.
	drainLapsedWork(t)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) (context.Context, Dependencies, Request)
		want  verdict.Judgment
	}{
		{
			name: "a write drifting into a second project",
			setup: func(t *testing.T) (context.Context, Dependencies, Request) {
				testkit.Isolate(t)
				cacheDir := t.TempDir()
				who := hookAttribution{Session: "s1"}
				scopeDrift{markers: hint.NewGate(cacheDir, who.factsKey()), project: "libs/ui"}.record()
				deps := Dependencies{
					Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
						return driftWorkspace{focusFixture: newFocusFixture()}, nil
					},
					Policy: func() PolicyState { return PolicyState{Digest: "d1", ShellRules: 1} },
				}
				return WithLocation(withSecrets(t.Context()), cacheDir, "/ws", "/ws"), deps, Request{Input: "/ws/app/main.go", IsPath: true, Session: who.Session}
			},
			want: verdict.Judgment{Decision: verdict.Advise, Rule: string(advisoryScopeDrift)},
		},
		{
			name: "a once-per-session notice",
			setup: func(t *testing.T) (context.Context, Dependencies, Request) {
				ctx, _ := fleetFixture(t, jobtypes.Job{ID: "finished", State: jobtypes.StatePass})
				return ctx, Dependencies{}, Request{Input: "ls", Lease: "finished", Session: "s1"}
			},
			want: verdict.Judgment{Decision: verdict.Advise, Rule: string(advisoryLeaseTerminal), Lease: "finished", LeaseFrom: string(jobtypes.LeaseSourceFlag)},
		},
		{
			name: "a denied command",
			setup: func(t *testing.T) (context.Context, Dependencies, Request) {
				testkit.Isolate(t)
				return WithLocation(withSecrets(t.Context()), t.TempDir(), "/ws", "/ws"), strict(Dependencies{}), Request{Input: "magus run ci | tail", Session: "s1"}
			},
			want: verdict.Judgment{Decision: verdict.Deny},
		},
		{
			name: "an unregistered worker's first write",
			setup: func(t *testing.T) (context.Context, Dependencies, Request) {
				ctx, root := fleetFixture(t, jobtypes.Job{ID: "worker", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"app/**"}}})
				bindCaller(t, ctx, hookAttribution{}, "worker")
				// An edit of a file already there, so no new-directory or new-file rule speaks.
				require.NoError(t, os.MkdirAll(filepath.Join(root, "app"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(root, "app", "main.go"), []byte("package main\n"), 0o644))
				commitCheckout(t, root)
				return ctx, Dependencies{}, Request{Input: filepath.Join(root, "app", "main.go"), IsPath: true}
			},
			want: verdict.Judgment{Decision: verdict.Defer, Lease: "worker", LeaseFrom: string(jobtypes.LeaseSourceCheckout)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, deps, req := tc.setup(t)
			// Its own, so another process's copy in the shared one is not read as this one's.
			t.Setenv("TMPDIR", t.TempDir())
			dirs := []string{hookLocation(ctx, deps).cacheDir, os.Getenv("XDG_STATE_HOME")}
			checked := req
			checked.DryRun = true
			for round := range 2 {
				before := treeState(t, dirs...)
				preview := Judge(ctx, deps, checked)
				assert.Empty(t, treeChanges(before, treeState(t, dirs...)), "round %d: the dry run wrote", round)
				leftover, err := filepath.Glob(filepath.Join(dryRunCopies(), "*"))
				require.NoError(t, err)
				assert.Empty(t, leftover, "round %d: the dry run left its copy behind", round)

				real := Judge(ctx, deps, req)
				if round == 0 {
					assert.NotContains(t, preview.Reason, verdictRefLine, "a dry run stores no verdict, so it cites none")
					assert.NotContains(t, preview.Context, adviceRefLine, "nor any advice")
					assert.Equal(t, withoutVerdictRef(real), preview)
					assert.NotEmpty(t, treeChanges(before, treeState(t, dirs...)), "the call itself records something")
					got := verdict.Judgment{Decision: real.Decision, Rule: real.Rule, Lease: real.Lease, LeaseFrom: real.LeaseFrom}
					if tc.want.Rule == "" {
						got.Rule = ""
					}
					assert.Equal(t, tc.want, got)
					continue
				}
				if real.Decision == verdict.Deny {
					real.Reason, preview.Reason = "", ""
				}
				assert.Equal(t, withoutVerdictRef(real), preview, "round %d", round)
			}
		})
	}
}

// A dry run past the hook's deadline still reads its copy, so only release removes it.
func TestSessionCopyHoldsItsGatesUntilRelease(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	cacheDir := t.TempDir()
	const kind = hint.MarkerKind("told")
	require.False(t, hint.NewGate(cacheDir, "s1").MarkFired(kind))

	dir, release := sessionCopy(cacheDir, hint.Gate{}, "s1")
	require.DirExists(t, dir)
	assert.True(t, hint.NewGate(dir, "s1").AlreadyFired(kind), "the copy carries the session's marker")
	release()
	assert.NoDirExists(t, dir)
	assert.True(t, hint.NewGate(cacheDir, "s1").AlreadyFired(kind), "the session's own marker stays")
}

// A hook process exits without waiting for a dry run that ran out of time, and that run's
// gates may write its copy until then; the next copy removes it, and keeps a live process's.
func TestSessionCopyRemovesTheCopyOfAnExitedProcess(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	const exited = 1 << 30
	parent := dryRunCopies()
	require.Equal(t, filepath.Clean(tmp), filepath.Dir(parent), "copies go under the temporary directory")
	orphan := filepath.Join(parent, fmt.Sprintf("%d-1", exited))
	require.False(t, hint.NewGate(orphan, "s1").MarkFired("told"), "a late write recreates the copy")
	require.DirExists(t, orphan)
	live := filepath.Join(parent, fmt.Sprintf("%d-1", os.Getpid()))
	unnamed := filepath.Join(parent, "2837461923")
	for _, dir := range []string{live, unnamed} {
		require.NoError(t, os.Mkdir(dir, 0o755))
	}

	dir, release := sessionCopy(t.TempDir(), hint.Gate{}, "s1")
	assert.NoDirExists(t, orphan)
	assert.DirExists(t, live)
	assert.DirExists(t, unnamed, "a copy that names no process is never guessed at")
	release()
	assert.NoDirExists(t, dir)
}

// Judging a spawn records it, so a dry run refuses one rather than record it.
func TestDryRunRefusesASpawn(t *testing.T) {
	testkit.Isolate(t)
	cacheDir := t.TempDir()
	ctx := WithLocation(withSecrets(t.Context()), cacheDir, "/ws", "/ws")
	v := Judge(ctx, Dependencies{}, Request{Input: claudeSpawnEnvelope, Host: "claude-code", DryRun: true})
	assert.Equal(t, verdict.Deny, v.Decision)
	entries, err := os.ReadDir(cacheDir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// TestJudgeServesADenyRemedyItThenPreauthorizes is the plan's proof run end to end: the
// redirect is refused with its --tee line as next, and running that line passes,
// cleared by the remedy's own id.
func TestJudgeServesADenyRemedyItThenPreauthorizes(t *testing.T) {
	ctx, _ := fleetFixture(t)
	cacheDir := ctx.Value(locationKey{}).(location).cacheDir
	deps := strict(testDependencies())

	v := Judge(ctx, deps, Request{Input: "./magus ls jobs -o json > f"})
	want := types.NextStep{
		ID: "deny-output-redirect", Run: "magus ls jobs -o json --tee f",
		Argv: []string{"magus", "ls", "jobs", "-o", "json", "--tee", "f"},
		Why:  "--tee writes the structured record to the file and still prints it.",
	}
	ref := verdictRef.FindString(v.Reason)
	require.NotEmpty(t, ref, "the first firing cites its stored verdict")
	require.Equal(t, verdict.Judgment{
		APIVersion: agent.GuardAPIVersion,
		Decision:   verdict.Deny,
		Reason:     fmt.Sprintf("`ls jobs >f` keeps console text, which is not a format anything should parse.\nnext:\n  magus ls jobs -o json --tee f%smagus query ref %s", verdictRefLine, ref),
		Rule:       string(denyRuleOutputRedirect),
		Lease:      v.Lease, // follows the environment the test ran in
		LeaseFrom:  v.LeaseFrom,
		NextSteps:  []verdict.NextStep{verdict.NextStep(want)},
	}, v, "one line plus the next and the verdict ref")

	assert.Equal(t, "deny-output-redirect", servedNextPreauthorizes(hint.NewGate(cacheDir, ""), want.Run))
	assert.NotEqual(t, verdict.Deny, Judge(ctx, deps, Request{Input: want.Run}).Decision, "the served line passes")
}

// TestJudgeDropsARemedyTheRoleMayNotRun pins the other half: a worker refused a piped gate
// is not handed the gate unpiped, because a served next stands the lease rules down.
func TestJudgeDropsARemedyTheRoleMayNotRun(t *testing.T) {
	worker := narrowLease()
	ctx, _ := fleetFixture(t, worker)
	deps := strict(testDependencies())
	const piped = "magus affected ci | tail -5"

	// The worker first: its firing is the one worded in full.
	leased := Judge(ctx, deps, Request{Input: piped, Lease: worker.ID})
	require.Equal(t, verdict.Judgment{
		APIVersion: agent.GuardAPIVersion,
		Decision:   verdict.Deny,
		Reason:     leased.Reason, // the prose is checked by substring below
		Rule:       string(denyRuleOutputPipe),
		Lease:      worker.ID,
		LeaseFrom:  leased.LeaseFrom, // which channel answered is not this test's concern
	}, leased, "the worker may not run the gate, so it is not served one")
	assert.Contains(t, leased.Reason, "`-s` stays quiet until something fails", "the prose names the lever instead")
	assert.NotContains(t, leased.Reason, "next:")

	unbound := Judge(ctx, deps, Request{Input: piped})
	require.Len(t, unbound.NextSteps, 1)
	assert.Equal(t, "magus affected ci -s", unbound.NextSteps[0].Run)
}

// TestEveryJudgedDecisionNamesItsRule reads Judge itself: a statement setting a verdict to
// deny, advise or ask must sit where a judgment.Rule assignment covers it, in its own block
// or one around it. Recorded verdicts once carried no rule name by the thousand, and
// the recent ones all came from a site that set the decision and not the name.
func TestEveryJudgedDecisionNamesItsRule(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "guard.go", nil, 0)
	require.NoError(t, err)
	var judge *ast.FuncDecl
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "Judge" {
			judge = fn
		}
	}
	require.NotNil(t, judge, "Judge moved out of guard.go and this gate stopped reading it")

	verdictField := func(e ast.Expr, field string) bool {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != field {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && id.Name == "judgment"
	}
	assignsRule := func(s ast.Stmt) bool {
		as, ok := s.(*ast.AssignStmt)
		return ok && slices.ContainsFunc(as.Lhs, func(e ast.Expr) bool { return verdictField(e, "Rule") })
	}
	decides := func(s ast.Stmt) bool {
		as, ok := s.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return false
		}
		for i, e := range as.Lhs {
			sel, ok := as.Rhs[i].(*ast.SelectorExpr)
			if !ok || !verdictField(e, "Decision") {
				continue
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "verdict" && sel.Sel.Name != "Defer" {
				return true
			}
		}
		return false
	}
	checked := 0
	var walk func(list []ast.Stmt, named bool)
	walk = func(list []ast.Stmt, named bool) {
		named = named || slices.ContainsFunc(list, assignsRule)
		for _, s := range list {
			if decides(s) {
				checked++
				assert.True(t, named, "%s sets a decision no judgment.Rule assignment names", fset.Position(s.Pos()))
			}
			ast.Inspect(s, func(n ast.Node) bool {
				switch b := n.(type) {
				case *ast.BlockStmt:
					walk(b.List, named)
					return false
				case *ast.CaseClause:
					walk(b.Body, named)
					return false
				}
				return true
			})
		}
	}
	walk(judge.Body.List, false)
	assert.Greater(t, checked, 10, "found too few decisions; the walk stopped reaching Judge's arms")
}

// The notices about the acting lease itself honor every decision a workspace may set:
// advise says so once a session, off says nothing, and deny refuses every call rather
// than only the first.
func TestJudgeLeaseNoticesHonorEveryDecision(t *testing.T) {
	for _, notice := range []struct {
		rule  hint.MarkerKind
		lease string
	}{
		{advisoryLeaseTerminal, "finished"},
		{advisoryLeaseInvalid, "lease b!"},
	} {
		for _, tt := range []struct {
			decision     fmt.Stringer
			first, again verdict.Decision
		}{
			{decision: builtin.Advise, first: verdict.Advise, again: verdict.Defer},
			{decision: builtin.Off, first: verdict.Defer, again: verdict.Defer},
			{decision: builtin.Deny, first: verdict.Deny, again: verdict.Deny},
		} {
			t.Run(fmt.Sprintf("%s/%s", string(notice.rule), tt.decision), func(t *testing.T) {
				ctx, _ := fleetFixture(t, jobtypes.Job{ID: "finished", State: jobtypes.StatePass})
				deps := withSetting(string(notice.rule), tt.decision)
				judge := func() verdict.Judgment {
					v := Judge(ctx, deps, Request{Input: "ls", Lease: notice.lease, Session: "s1"})
					return verdict.Judgment{Decision: v.Decision, Rule: v.Rule}
				}
				want := func(decision verdict.Decision) verdict.Judgment {
					if decision == verdict.Defer {
						return verdict.Judgment{Decision: verdict.Defer}
					}
					return verdict.Judgment{Decision: decision, Rule: string(notice.rule)}
				}

				assert.Equal(t, want(tt.first), judge())
				assert.Equal(t, want(tt.again), judge())
			})
		}
	}
}

// The shell advisories that spoke with no name, each now naming a catalogued rule.
func TestShellAdvisoriesNameACataloguedRule(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]denyRuleName{
		"./magus run lint . && echo done": advisoryEchoOnSuccess,
		"time ./magus run test . -s":      advisoryTimedMagus,
		"npm update":                      advisoryDependencyUpdate,
		"pnpm install":                    advisoryDependencyInstall,
	} {
		v := Evaluate(withSecrets(t.Context()), advising(testDependencies()), command)
		require.NotEmpty(t, v.Context, command)
		assert.Equal(t, string(want), v.advisoryName(), command)
		_, ok := Rule(v.advisoryName())
		assert.True(t, ok, "%q names %q, which the catalog does not list", command, v.advisoryName())
	}
}

// BenchmarkWithJobStoreRows is one guard call's read of the job store: a store the size a
// working session leaves behind, in a real repository so the store's placement resolves as
// it does for a hook.
func BenchmarkWithJobStoreRows(b *testing.B) {
	testkit.Isolate(b)
	root, err := workspace.FindRoot("")
	require.NoError(b, err)
	cacheDir := b.TempDir()
	at := location{cacheDir: cacheDir, workspace: root, dir: root}
	store := jobs.NewStore(at.jobs())
	states := []jobtypes.State{jobtypes.StatePass, jobtypes.StatePass, jobtypes.StateFail, jobtypes.StateNoReturn, jobtypes.StateDeclared}
	for i := range 300 {
		row := jobtypes.Job{
			ID: fmt.Sprintf("root-%d/job-%d", i%20, i), Parent: fmt.Sprintf("root-%d", i%20),
			State: states[i%len(states)], Paths: jobtypes.Paths{Write: []string{"internal/guard/guard.go"}},
		}
		_, err := store.Update(b.Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
		require.NoError(b, err)
	}
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		withJobStoreRows(ctx, at)
	}
}

// Every call reads the store as it is: a row written between two calls is in the second.
func TestJobStoreRowsAreReadFreshEachCall(t *testing.T) {
	testkit.Isolate(t)
	root, cacheDir := t.TempDir(), t.TempDir()
	at := location{cacheDir: cacheDir, workspace: root, dir: root}
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: root})
	put := func(row jobtypes.Job) {
		t.Helper()
		_, err := store.Update(withSecrets(t.Context()), row.ID, func(cur *jobtypes.Job) { *cur = row })
		require.NoError(t, err)
	}
	rowsOf := func() []string {
		t.Helper()
		snap, ok := jobs.SnapshotFromContext(withJobStoreRows(withSecrets(t.Context()), at))
		require.True(t, ok)
		require.NoError(t, snap.Err)
		var ids []string
		for _, r := range snap.Rows {
			ids = append(ids, r.ID)
		}
		return ids
	}

	put(jobtypes.Job{ID: "a", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"x.go"}}, Agent: &jobtypes.Agent{Model: jobtypes.Model{ID: "sonnet"}, Worker: jobtypes.Worker{Type: jobtypes.WorkerTypeResumed}}})
	assert.Equal(t, []string{"a"}, rowsOf())
	put(jobtypes.Job{ID: "b", State: jobtypes.StateDeclared})
	assert.Equal(t, []string{"a", "b"}, rowsOf())
}

// recoverableRules are the compiled rules a caller recovers from by running the command the
// refusal names. They deny by default (ADR 0013), and a workspace may set one to advise.
var recoverableRules = []string{
	"ambiguous-ci-word", "architecture-before-skill", "spawn-command", "spawn-plain-commands", "buzz-before-skill", "chained-run",
	"exit-status-echo", "filter-without-input", "grep-reader", "interpreter-rewrite", "interpreter-script", "magus-timeout",
	"monitor-duplicate", "monitor-pile", "output-pipe", "output-redirect", "raw-tool", "read-navigation",
	"read-paging", "search-translation", "sed-in-place", "sibling-checkout",
	"spawn-before-skill", "spawn-waiter", "stage-all", "symbol-search", "throwaway-copy", "unjudged-step",
	"unknown-env",
}

// commandAdvisories are the advisories whose text names a command, which deny by default.
var commandAdvisories = []string{
	"capture-filter", "check-timeout", "checkpoint-state", "dependency-install", "dependency-update",
	"verify-repeat", "generated-write", "graph-pipe", "installed-skill", "lease-invalid",
	"model-tier-context-cap", "spawn-nested-waiter",
}

// strict returns deps with every rule's setting spelled out, so a test pins the denial
// whatever deps carried before.
func strict(deps Dependencies) Dependencies {
	deps.Builtins = make(map[string]builtin.Setting)
	for name, d := range builtin.Defaults() {
		deps.Builtins[name] = builtin.Setting{Decision: d}
	}
	return indexReads(deps)
}

// advising returns deps with each named rule set to advise, the opt-out a workspace
// declares by name in magus\guard.builtins. With no names it lowers every rule ADR 0013
// made deny.
func advising(deps Dependencies, names ...string) Dependencies {
	if len(names) == 0 {
		names = slices.Concat(recoverableRules, commandAdvisories)
	}
	builtins := maps.Clone(deps.Builtins)
	if builtins == nil {
		builtins = make(map[string]builtin.Setting, len(names))
	}
	for _, name := range names {
		builtins[name] = builtin.Setting{Decision: builtin.Advise}
	}
	deps.Builtins = builtins
	return deps
}

func TestRecoverableRulesDenyUnlessSetToAdvise(t *testing.T) {
	t.Parallel()
	defaults := builtin.Defaults()

	for _, name := range slices.Concat(recoverableRules, commandAdvisories) {
		require.Contains(t, defaults, name, "a rule the table does not carry")
		assert.Equal(t, builtin.Deny, defaults[name], name)
	}
	assert.Len(t, strict(Dependencies{}).Builtins, len(defaults))

	assert.Equal(t, denyRuleSedInPlace, Evaluate(withSecrets(t.Context()), Dependencies{}, sedInPlace).Rule.Name, "the default denies")
	assert.Empty(t, Evaluate(withSecrets(t.Context()), advising(Dependencies{}), sedInPlace).Deny, "advise is the opt-out")
}

// sedInPlace is a recoverable deny on its own line, and nothing else.
const sedInPlace = `sed -i 's/a/b/' f.go`

// withSetting is dependencies whose one built-in rule takes decision d. d is read through
// its wire name, so the test never names the decision type the rules package keeps to itself.
func withSetting(rule string, d fmt.Stringer) Dependencies {
	var s builtin.Setting
	if err := codecjson.Unmarshal(fmt.Appendf(nil, `{"decision":%q}`, d.String()), &s); err != nil {
		panic(err)
	}
	return Dependencies{Builtins: map[string]builtin.Setting{rule: s}}
}
func TestGradeDeny(t *testing.T) {
	t.Parallel()
	deny := ShellVerdict{Deny: "use the editor", Rule: denyRule{Name: denyRuleSedInPlace}}

	for _, tt := range []struct {
		decision fmt.Stringer
		want     ShellVerdict
	}{
		{builtin.Deny, deny},
		{builtin.Advise, ShellVerdict{Context: "use the editor", Kind: hint.MarkerKind(denyRuleSedInPlace), demoted: true}},
		{builtin.Off, ShellVerdict{}},
	} {
		got := withSetting(string(denyRuleSedInPlace), tt.decision).grade(deny)
		assert.Equal(t, tt.want, got, tt.decision)
		assert.Equal(t, got, withSetting(string(denyRuleSedInPlace), tt.decision).grade(got), "grading is idempotent: %s", tt.decision)
	}
}

func TestGradeAdvisory(t *testing.T) {
	t.Parallel()
	advice := ShellVerdict{Context: "read the map", Kind: advisorySourceRead, Brief: "map"}

	for _, tt := range []struct {
		decision fmt.Stringer
		want     ShellVerdict
	}{
		{builtin.Advise, advice},
		{builtin.Deny, ShellVerdict{Deny: "read the map", Rule: denyRule{Name: denyRuleName(advisorySourceRead)}}},
		{builtin.Off, ShellVerdict{}},
	} {
		assert.Equal(t, tt.want, withSetting(string(advisorySourceRead), tt.decision).grade(advice), tt.decision)
	}
}

func TestGradeDefaultsAndUnknownRules(t *testing.T) {
	t.Parallel()
	var deps Dependencies

	sed := ShellVerdict{Deny: "x", Rule: denyRule{Name: denyRuleSedInPlace}}
	assert.Equal(t, sed, deps.grade(sed), "nil Builtins grades by the defaults")
	assert.True(t, advising(deps, string(denyRuleSedInPlace)).grade(sed).demoted, "advise demotes")
	whole := ShellVerdict{Deny: "x", Rule: denyRule{Name: denyRuleWholeTree}}
	assert.Equal(t, whole, deps.grade(whole))
	uncatalogued := ShellVerdict{Deny: "x", Rule: denyRule{Name: "not-a-rule"}}
	assert.Equal(t, uncatalogued, deps.grade(uncatalogued), "a rule the table does not carry keeps its decision")
}

func TestEvaluateGradesEachSite(t *testing.T) {
	t.Parallel()

	advised := Evaluate(withSecrets(t.Context()), withSetting(string(denyRuleSedInPlace), builtin.Advise), sedInPlace)
	assert.Empty(t, advised.Deny)
	assert.True(t, advised.demoted)
	assert.Equal(t, hint.MarkerKind(denyRuleSedInPlace), advised.Kind)

	assert.Equal(t, denyRuleSedInPlace, Evaluate(withSecrets(t.Context()), Dependencies{}, sedInPlace).Rule.Name)
	assert.Equal(t, ShellVerdict{}, Evaluate(withSecrets(t.Context()), withSetting(string(denyRuleSedInPlace), builtin.Off), sedInPlace))
}

func TestDemotedDenyDoesNotHideALaterDeny(t *testing.T) {
	t.Parallel()

	for _, command := range []string{
		sedInPlace + " && git reset --hard",
		"git add -A && git reset --hard",
		"git add -A && git stash",
	} {
		v := Evaluate(withSecrets(t.Context()), advising(Dependencies{}), command)
		assert.Equal(t, denyRuleWholeTree, v.Rule.Name, command)
		assert.NotEmpty(t, v.Deny, command)
	}
}

func TestDemotedDenyOutranksAdvisories(t *testing.T) {
	t.Parallel()

	v := Evaluate(withSecrets(t.Context()), advising(Dependencies{}), sedInPlace+" && git commit -m x")
	assert.True(t, v.demoted, "the held advice outranks the commit advisory")
	assert.Equal(t, hint.MarkerKind(denyRuleSedInPlace), v.Kind)

	off := Evaluate(withSecrets(t.Context()), withSetting(string(denyRuleSedInPlace), builtin.Off), sedInPlace+" && git commit -m x")
	assert.Equal(t, advisoryStageClassify, off.Kind, "an off rule leaves the line to the advisory")
}

func TestDemotedDenyKeepsThePushGate(t *testing.T) {
	t.Parallel()

	v := Evaluate(withSecrets(t.Context()), advising(Dependencies{}), sedInPlace+" && git push")
	assert.Equal(t, advisoryPushGate, v.Rule.Name, "Judge upgrades the push gate, so no advice may hide it")
}

func TestStrongerRanks(t *testing.T) {
	t.Parallel()
	deny := ShellVerdict{Deny: "d", Rule: denyRule{Name: denyRuleWholeTree}}
	demoted := ShellVerdict{Context: "h", Kind: "sed-in-place", demoted: true}
	push := ShellVerdict{Context: "p", Rule: denyRule{Name: advisoryPushGate}}
	advisory := ShellVerdict{Context: "a", Kind: advisorySourceRead}

	for _, tt := range []struct {
		name       string
		a, b, want ShellVerdict
	}{
		{"deny over demoted", demoted, deny, deny},
		{"deny kept over demoted", deny, demoted, deny},
		{"demoted over advisory", advisory, demoted, demoted},
		{"demoted kept over advisory", demoted, advisory, demoted},
		{"advisory over silence", ShellVerdict{}, advisory, advisory},
		{"push gate kept over demoted", push, demoted, push},
		{"first demoted kept", demoted, ShellVerdict{Context: "h2", Kind: "raw-tool", demoted: true}, demoted},
	} {
		assert.Equal(t, tt.want, stronger(tt.a, tt.b), tt.name)
	}
}

func TestRankGraded(t *testing.T) {
	t.Parallel()
	advisory := ShellVerdict{Context: "a", Kind: advisorySourceRead}
	deny := ShellVerdict{Deny: "d", Rule: denyRule{Name: denyRuleWholeTree}}

	lowered := withSetting(string(denyRuleSiblingCheckout), builtin.Advise)
	got := lowered.rankGraded(advisory, denyRuleSiblingCheckout, "relocated", rankSiblingCheckout)
	assert.True(t, got.demoted, "a demoted sibling checkout outranks an advisory")
	assert.Equal(t, deny, lowered.rankGraded(deny, denyRuleSiblingCheckout, "relocated", rankSiblingCheckout))

	assert.Equal(t, denyRuleSiblingCheckout, Dependencies{}.rankGraded(advisory, denyRuleSiblingCheckout, "relocated", rankSiblingCheckout).Rule.Name)
	assert.Equal(t, advisory, withSetting(string(denyRuleSiblingCheckout), builtin.Off).rankGraded(advisory, denyRuleSiblingCheckout, "relocated", rankSiblingCheckout))
}

// The committed load is skipped only when no pending path can change what the root load
// registers, so each shape that can is pinned here.
func TestPendingTouchesLoad(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte("import \"magus\";\n"), 0o644))
	sources := []interp.SourceFile{
		{Path: filepath.Join(root, "magusfile.buzz")},
		{Path: filepath.Join(root, "hack", "policy", "guard.buzz")},
	}
	sep := string(filepath.Separator)
	cases := []struct {
		name    string
		pending []string
		want    bool
	}{
		{"a file the load read", []string{filepath.Join(root, "hack", "policy", "guard.buzz")}, true},
		{"the root magusfile", []string{filepath.Join(root, "magusfile.buzz")}, true},
		{"the config that shapes the load", []string{filepath.Join(root, "magus.yaml")}, true},
		{"a new magusfiles source", []string{filepath.Join(root, "magusfiles", "a.buzz")}, true},
		{"an untracked directory holding a source", []string{filepath.Join(root, "hack") + sep}, true},
		{"an untracked magusfiles directory", []string{filepath.Join(root, "magusfiles") + sep}, true},
		{"a spell no load read", []string{filepath.Join(root, "spells", "go", "spell.buzz")}, false},
		{"an untracked directory elsewhere", []string{filepath.Join(root, "scratch") + sep}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, pendingTouchesLoad(root, newPendingSet(tc.pending), sources))
		})
	}
}

// A second Pending of an unchanged scope trusts the recorded answer, which is
// how a hook avoids git status. The recorded file is rewritten with a sentinel
// path under the same fingerprint; only a call that did not ask git can return
// it. An edit, and a commit of that edit, both change the fingerprint, so the
// sentinel is dropped and git answers again.
func TestPendingReusesAStatusWhenNothingChanged(t *testing.T) {
	t.Setenv("MAGUS_CACHE_DIR", "")
	repo := testkit.NewRepository(t, map[string]string{"policy.buzz": "fun judge() > void {}\n"})
	root := repo.Root()
	git := func(args ...string) { repo.Git(args...) }
	file := repo.Path("policy.buzz")

	res, err := vcs.Resolve(withSecrets(t.Context()), root, "", types.VCSOptions{})
	require.NoError(t, err)
	require.NotNil(t, res.VCS)
	h := headPolicy{
		workspace: root,
		driver:    res.VCS,
		repoRoot: func(ctx context.Context) (string, error) {
			return res.VCS.Root(ctx, root)
		},
		batch:    &objectBatchState{},
		cacheDir: WorkspaceCacheDir,
	}
	scope := []string{file}

	got, err := h.Pending(withSecrets(t.Context()), scope)
	require.NoError(t, err)
	assert.Empty(t, got)

	cache, ok := h.pendingCacheFile(scope)
	require.True(t, ok)
	body, err := os.ReadFile(cache)
	require.NoError(t, err)
	fp, _, ok := strings.Cut(string(body), "\n")
	require.True(t, ok)
	sentinel := filepath.Join(root, "sentinel.buzz")
	require.NoError(t, os.WriteFile(cache, []byte(fmt.Sprintf(`%s
%s
`, fp, sentinel)), 0o644))

	got, err = h.Pending(withSecrets(t.Context()), scope)
	require.NoError(t, err)
	assert.Equal(t, []string{sentinel}, got, "an unchanged tree must reuse the recorded pending list")

	require.NoError(t, os.WriteFile(file, []byte("fun judge() > void { changed; }\n"), 0o644))
	got, err = h.Pending(withSecrets(t.Context()), scope)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, canonicalPath(file), canonicalPath(got[0]), "an edit must ask git again")

	git("add", "policy.buzz")
	git("commit", "-q", "-m", "edit")
	got, err = h.Pending(withSecrets(t.Context()), scope)
	require.NoError(t, err)
	assert.Empty(t, got, "a commit of that edit is clean, which HEAD has to say because the file bytes did not change again")
}

// gitPolicy is a committed repository holding files, and the approval authority over
// it. git runs a command in the repository.
func gitPolicy(t *testing.T, files map[string]string) (root string, h headPolicy, git func(...string)) {
	t.Helper()
	repo := testkit.NewRepository(t, files)
	root = repo.Root()
	git = func(args ...string) { repo.Git(args...) }
	res, err := vcs.Resolve(withSecrets(t.Context()), root, "", types.VCSOptions{})
	require.NoError(t, err)
	require.NotNil(t, res.VCS)
	return root, headPolicy{
		workspace: root,
		driver:    res.VCS,
		repoRoot:  func(ctx context.Context) (string, error) { return res.VCS.Root(ctx, root) },
		batch:     &objectBatchState{},
		held:      &heldFiles{},
		cacheDir:  WorkspaceCacheDir,
	}, git
}

// racingDriver runs before and after around each status, standing in for a
// writer that races the hook.
type racingDriver struct {
	types.VCSDriver
	before, after func()
}

func (d racingDriver) DirtyFiles(ctx context.Context, dir string, paths []string) ([]string, error) {
	d.before()
	out, err := d.VCSDriver.DirtyFiles(ctx, dir, paths)
	d.after()
	return out, err
}

func (d racingDriver) CheckoutID(dir string) (string, bool) {
	return d.VCSDriver.(vcs.CheckoutIDReader).CheckoutID(dir)
}

// A status answer is recorded only for the state it saw. Otherwise a file
// swapped to its committed bytes while status runs, or a checkout moved after
// it, files a clean answer under the key of a loosened tree, and the next hook
// reads that tree as approved.
func TestPendingRecordsOnlyTheStateStatusSaw(t *testing.T) {
	t.Setenv("MAGUS_CACHE_DIR", "")
	loosen := func(t *testing.T, file string) {
		require.NoError(t, os.WriteFile(file, []byte("loosened\n"), 0o644))
	}
	cases := []struct {
		name string
		// setup leaves the file loosened; before and after race the status.
		setup         func(t *testing.T, file string, git func(...string))
		before, after func(t *testing.T, file string, git func(...string))
		// restore puts the loosened bytes back once the racing call returns.
		restore bool
	}{
		{
			name:  "a file swapped to its committed bytes while status runs",
			setup: func(t *testing.T, file string, _ func(...string)) { loosen(t, file) },
			before: func(t *testing.T, file string, _ func(...string)) {
				require.NoError(t, os.WriteFile(file, []byte("strict\n"), 0o644))
			},
			after:   func(*testing.T, string, func(...string)) {},
			restore: true,
		},
		{
			name: "the checkout moved after status",
			setup: func(t *testing.T, file string, git func(...string)) {
				loosen(t, file)
				git("commit", "-q", "-am", "loosen")
			},
			before: func(*testing.T, string, func(...string)) {},
			after:  func(_ *testing.T, _ string, git func(...string)) { git("reset", "-q", "--soft", "HEAD~1") },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, h, git := gitPolicy(t, map[string]string{"policy.buzz": "strict\n"})
			file := filepath.Join(root, "policy.buzz")
			tc.setup(t, file, git)
			scope := []string{file}
			racing := h
			racing.driver = racingDriver{
				VCSDriver: h.driver,
				before:    func() { tc.before(t, file, git) },
				after:     func() { tc.after(t, file, git) },
			}
			_, err := racing.Pending(withSecrets(t.Context()), scope)
			require.NoError(t, err)
			if tc.restore {
				loosen(t, file)
			}

			got, err := h.Pending(withSecrets(t.Context()), scope)
			require.NoError(t, err)
			require.Len(t, got, 1, "the loosened file differs from HEAD")
			assert.Equal(t, canonicalPath(file), canonicalPath(got[0]))
		})
	}
}

// Every scope keeps its own record, so the scopes a hook asks about in turn
// do not evict each other, and the record lives in the cache dir magus.yaml
// names.
func TestPendingRecordsEachScopeInTheConfiguredCacheDir(t *testing.T) {
	t.Setenv("MAGUS_CACHE_DIR", "")
	root, h, _ := gitPolicy(t, map[string]string{
		"magus.yaml": "cache:\n  dir: elsewhere\n",
		"a.buzz":     "a\n",
		"b.buzz":     "b\n",
	})
	scopeA := []string{filepath.Join(root, "a.buzz")}
	scopeB := []string{filepath.Join(root, "b.buzz")}
	for _, scope := range [][]string{scopeA, scopeB} {
		_, err := h.Pending(withSecrets(t.Context()), scope)
		require.NoError(t, err)
	}
	a, ok := h.pendingCacheFile(scopeA)
	require.True(t, ok)
	b, ok := h.pendingCacheFile(scopeB)
	require.True(t, ok)
	assert.NotEqual(t, a, b)
	for _, p := range []string{a, b} {
		assert.FileExists(t, p)
		assert.Equal(t, filepath.Join(root, "elsewhere", "policy-pending"), filepath.Dir(p))
	}
	assert.NoDirExists(t, filepath.Join(root, ".magus"))
}

// A workspace nested in a repository has no marker of its own, and its
// checkout id is read from the repository above it.
func TestCheckoutIDReadsTheRepositoryAboveANestedWorkspace(t *testing.T) {
	root, h, _ := gitPolicy(t, map[string]string{"sub/magusfile.buzz": "x\n"})
	top, ok := checkoutID(h.driver, root)
	require.True(t, ok)
	nested, ok := checkoutID(h.driver, filepath.Join(root, "sub"))
	require.True(t, ok)
	assert.Equal(t, top, nested)
}

// Each hashed record is framed with its kind, so a file whose bytes spell out
// the missing marker does not hash like an absent file.
func TestHashPendingTellsContentFromAMissingFile(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "x.buzz")
	absent, ok := hashPending(root, []string{p})
	require.True(t, ok)
	require.NoError(t, os.WriteFile(p, []byte("\x07\x00\x00\x00missing"), 0o644))
	present, ok := hashPending(root, []string{p})
	require.True(t, ok)
	assert.NotEqual(t, absent, present)
}

// unbatchedDriver is a driver with no object batch that counts the reads it
// serves, as jj is.
type unbatchedDriver struct {
	types.VCSDriver
	reads *[]string
}

func (d unbatchedDriver) ReadRevisionFile(ctx context.Context, root, rev, rel string) (string, error) {
	*d.reads = append(*d.reads, rel)
	return d.VCSDriver.ReadRevisionFile(ctx, root, rev, rel)
}

// Without a batch every approved read is a process, so a file the whole
// tree's pending answer does not cover is read from disk. A batched authority
// reads every path through the batch, since its pending answer may be scoped.
func TestApprovedReaderReadsCleanFilesFromDiskWithoutABatch(t *testing.T) {
	root, h, _ := gitPolicy(t, map[string]string{"clean.buzz": "clean\n", "edited.buzz": "committed\n"})
	clean := filepath.Join(root, "clean.buzz")
	edited := filepath.Join(root, "edited.buzz")
	require.NoError(t, os.WriteFile(edited, []byte("loosened\n"), 0o644))

	var reads []string
	unbatched := h
	unbatched.driver = unbatchedDriver{VCSDriver: h.driver, reads: &reads}
	pending, err := unbatched.Pending(withSecrets(t.Context()), nil)
	require.NoError(t, err)
	read := approvedReader(withSecrets(t.Context()), unbatched, pending)
	got, err := read(clean)
	require.NoError(t, err)
	assert.Equal(t, "clean\n", string(got))
	got, err = read(edited)
	require.NoError(t, err)
	assert.Equal(t, "committed\n", string(got))
	assert.Equal(t, []string{"edited.buzz"}, reads, "only the pending file costs a process")

	assert.True(t, h.batched())
	defer func() { _ = h.Close() }()
	got, err = approvedReader(withSecrets(t.Context()), h, nil)(edited)
	require.NoError(t, err)
	assert.Equal(t, "committed\n", string(got), "a batched authority does not trust disk")
}

// A read that fails for any reason but absence is the error, never "no magusfile".
func TestApprovedMagusfilesReportsAFailedRead(t *testing.T) {
	root := t.TempDir()
	broken := errors.New("object store unreadable")
	_, err := approvedMagusfiles(root, nil, func(string) ([]byte, error) { return nil, broken }, nil)
	require.ErrorIs(t, err, broken)

	files, err := approvedMagusfiles(root, nil, func(string) ([]byte, error) { return nil, vcs.ErrObjectMissing }, nil)
	require.NoError(t, err)
	assert.Empty(t, files)
}

// A file the revision lists but cannot read is a failed read, never an absent file.
func TestAnUnreadableApprovedFileIsNotAbsent(t *testing.T) {
	root, h, _ := gitPolicy(t, map[string]string{"held.buzz": "held\n"})
	defer func() { _ = h.Close() }()
	ctx := withSecrets(t.Context())
	_, err := h.ReadFile(ctx, filepath.Join(root, "absent.buzz"))
	require.Error(t, err)
	assert.True(t, approvedLacks(err))

	h.driver = unreadableDriver{h.driver}
	_, err = h.ReadFile(ctx, filepath.Join(root, "held.buzz"))
	require.ErrorContains(t, err, "the approved state holds held.buzz")
	assert.False(t, approvedLacks(err))
}

// unreadableDriver lists held.buzz and calls every object missing.
type unreadableDriver struct{ types.VCSDriver }

func (unreadableDriver) ReadRevisionFile(context.Context, string, string, string) (string, error) {
	return "", vcs.ErrObjectMissing
}

func (unreadableDriver) ListRevisionFiles(context.Context, string, string, string) ([]string, error) {
	return []string{"held.buzz"}, nil
}

// listingDriver counts whole-tree listings and fails each with err when it is set.
type listingDriver struct {
	types.VCSDriver
	listed *int
	err    error
}

func (d listingDriver) ListRevisionFiles(ctx context.Context, root, rev, dir string) ([]string, error) {
	*d.listed++
	if d.err != nil {
		return nil, d.err
	}
	return d.VCSDriver.(types.RevisionLister).ListRevisionFiles(ctx, root, rev, dir)
}

// An absence no listing confirmed is unknown, and unknown refuses the load, even when the
// listing's own error wraps fs.ErrNotExist.
func TestAFailedListingRefusesTheApprovedLoad(t *testing.T) {
	root, h, _ := gitPolicy(t, map[string]string{"magusfile.buzz": "import \"./gone\" as gone;\n"})
	listed := 0
	h.driver = listingDriver{VCSDriver: h.driver, listed: &listed, err: fmt.Errorf("git ls-tree: %w", fs.ErrNotExist)}
	ctx := withSecrets(t.Context())
	gone := filepath.Join(root, "gone.buzz")
	require.NoError(t, os.WriteFile(gone, []byte("export fun x() > int { return 1; }\n"), 0o644))
	pending, err := h.Pending(ctx, nil)
	require.NoError(t, err)

	_, err = approvedReader(ctx, h, pending)(gone)
	require.ErrorContains(t, err, "could not be listed")
	assert.False(t, approvedLacks(err))

	_, err = approvedRegistry(ctx, root, h, pending)
	require.ErrorContains(t, err, "could not be listed")
	assert.Equal(t, 1, listed, "a failed listing is not retried within the load")
}

// An answered miss hides no committed file, whether or not the working tree deleted it. A
// file only the working tree has stays absent.
func TestOneListingAnswersEveryApprovedProbe(t *testing.T) {
	root, h, _ := gitPolicy(t, map[string]string{"a/held.buzz": "held\n", "b/kept.buzz": "kept\n"})
	listed := 0
	h.driver = listingDriver{VCSDriver: h.driver, listed: &listed}
	ctx := withSecrets(t.Context())
	require.NoError(t, os.RemoveAll(filepath.Join(root, "a")))
	untracked := filepath.Join(root, "untracked.buzz")
	require.NoError(t, os.WriteFile(untracked, []byte("loosened\n"), 0o644))
	pending, err := h.Pending(ctx, nil)
	require.NoError(t, err)
	read := approvedReader(ctx, h, pending)

	for _, p := range []string{untracked, filepath.Join(root, "b", "held.buzz"), untracked} {
		_, err := read(p)
		require.Error(t, err)
		assert.True(t, approvedLacks(err), p)
	}
	for rel, want := range map[string]string{"a/held.buzz": "held\n", "b/kept.buzz": "kept\n"} {
		got, err := read(filepath.Join(root, filepath.FromSlash(rel)))
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
	assert.Equal(t, 1, listed)
}

// A repository with no commit has no approved policy, which is an answer and not a failure.
func TestARepositoryWithoutACommitHoldsNoApprovedFile(t *testing.T) {
	root, h, git := gitPolicy(t, map[string]string{"magusfile.buzz": "x\n"})
	git("switch", "-q", "--orphan", "fresh")
	defer func() { _ = h.Close() }()

	_, err := h.ReadFile(withSecrets(t.Context()), filepath.Join(root, "magusfile.buzz"))

	require.Error(t, err)
	assert.True(t, approvedLacks(err), err)
}

// The recorded answer is the guard's own state, private to its owner.
func TestWritePendingIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX modes")
	}
	ws := t.TempDir()
	h := headPolicy{workspace: ws, cacheDir: func(root string) (string, error) { return filepath.Join(root, ".magus"), nil }}
	h.writePending([]string{"hack"}, "fp", []string{"hack/a.buzz"})

	got, ok := h.readPending([]string{"hack"}, "fp")
	require.True(t, ok)
	assert.Equal(t, []string{"hack/a.buzz"}, got)
	path, ok := h.pendingCacheFile([]string{"hack"})
	require.True(t, ok)
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
}

// The working tree tightens at once and loosens only as far as the approved declaration,
// which falls back to the compiled defaults where it says nothing.
func TestStricterBuiltins(t *testing.T) {
	defaults := builtin.Defaults()
	require.Equal(t, builtin.Deny, defaults["capture-filter"], "the cases below assume capture-filter denies by default")
	require.Equal(t, builtin.Deny, defaults["whole-tree"], "the cases below assume whole-tree denies by default")

	cases := []struct {
		name     string
		approved map[string]builtin.Setting
		working  map[string]builtin.Setting
		rule     string
		want     builtin.Setting
	}{
		{
			name:     "a tightening applies before approval",
			approved: map[string]builtin.Setting{"capture-filter": {Decision: builtin.Advise}},
			working:  map[string]builtin.Setting{"capture-filter": {Decision: builtin.Deny}},
			rule:     "capture-filter",
			want:     builtin.Setting{Decision: builtin.Deny},
		},
		{
			name:    "a loosening below the default waits",
			working: map[string]builtin.Setting{"whole-tree": {Decision: builtin.Off}},
			rule:    "whole-tree",
			want:    builtin.Setting{Decision: builtin.Deny},
		},
		{
			name:     "a loosening below the approved setting waits",
			approved: map[string]builtin.Setting{"capture-filter": {Decision: builtin.Deny}},
			working:  map[string]builtin.Setting{"capture-filter": {Decision: builtin.Off}},
			rule:     "capture-filter",
			want:     builtin.Setting{Decision: builtin.Deny},
		},
		{
			name:     "an approved loosening applies",
			approved: map[string]builtin.Setting{"capture-filter": {Decision: builtin.Off}},
			working:  map[string]builtin.Setting{"capture-filter": {Decision: builtin.Off}},
			rule:     "capture-filter",
			want:     builtin.Setting{Decision: builtin.Off},
		},
		{
			name:     "dropping an approved loosening restores the default at once",
			approved: map[string]builtin.Setting{"capture-filter": {Decision: builtin.Off}},
			rule:     "capture-filter",
			want:     builtin.Setting{Decision: builtin.Deny},
		},
		{
			name:     "fewer lines is stricter",
			approved: map[string]builtin.Setting{"read-navigation": {Decision: builtin.Deny, Lines: 300}},
			working:  map[string]builtin.Setting{"read-navigation": {Decision: builtin.Deny, Lines: 120}},
			rule:     "read-navigation",
			want:     builtin.Setting{Decision: builtin.Deny, Lines: 120},
		},
		{
			name:     "raising lines waits",
			approved: map[string]builtin.Setting{"read-navigation": {Decision: builtin.Deny, Lines: 120}},
			working:  map[string]builtin.Setting{"read-navigation": {Decision: builtin.Deny, Lines: 300}},
			rule:     "read-navigation",
			want:     builtin.Setting{Decision: builtin.Deny, Lines: 120},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stricterBuiltins(tc.approved, tc.working)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got[tc.rule])
			assert.Len(t, got, len(defaults), "every compiled rule has a setting")
		})
	}
}

// Without an approval authority the working tree is the whole policy, so its loosening
// applies at once.
func TestEffectiveBuiltinsWithoutAnApprovalAuthority(t *testing.T) {
	disabled := false
	rules := &WorkspaceRules{root: t.TempDir(), opts: types.VCSOptions{Enabled: &disabled}, registry: workspace.NewWorkspaceRegistry()}

	got, err := rules.effectiveBuiltins(withSecrets(t.Context()))
	require.NoError(t, err)
	assert.Equal(t, builtin.Setting{Decision: builtin.Advise, Profile: types.GuardProfileLight}, got["stall"],
		"nothing declared is the light level")
	assert.Equal(t, builtin.Setting{Decision: builtin.Off}, got["root-repeat"], "a rule light leaves alone keeps its default")

	rules.registry.SetBuiltins(map[string]builtin.Setting{"whole-tree": {Decision: builtin.Off}})
	got, err = rules.effectiveBuiltins(withSecrets(t.Context()))
	require.NoError(t, err)
	assert.Equal(t, builtin.Setting{Decision: builtin.Off}, got["whole-tree"])
	assert.Equal(t, builtin.Setting{Decision: builtin.Deny}, got["capture-filter"])
}

// A builtins declaration is policy: the digest moves with it, and declaring one alone is
// enough for there to be one.
func TestPolicyDigestCoversBuiltins(t *testing.T) {
	none := buildPolicy(nil, seamRules{}, nil, nil)
	assert.Empty(t, none.Digest)

	off := buildPolicy(nil, seamRules{}, map[string]builtin.Setting{"capture-filter": {Decision: builtin.Off}}, nil)
	deny := buildPolicy(nil, seamRules{}, map[string]builtin.Setting{"capture-filter": {Decision: builtin.Deny}}, nil)
	lines := buildPolicy(nil, seamRules{}, map[string]builtin.Setting{"read-navigation": {Decision: builtin.Deny, Lines: 120}}, nil)
	moreLines := buildPolicy(nil, seamRules{}, map[string]builtin.Setting{"read-navigation": {Decision: builtin.Deny, Lines: 300}}, nil)
	assert.NotEmpty(t, off.Digest)
	assert.Equal(t, 1, off.Builtins)
	assert.NotEqual(t, off.Digest, deny.Digest)
	assert.NotEqual(t, lines.Digest, moreLines.Digest)

	shell := []workspace.ShellRule{{Name: "x", Decision: string(verdict.Deny), Program: "curl", Reason: "r"}}
	assert.NotEqual(t,
		buildPolicy(shell, seamRules{}, nil, nil).Digest,
		buildPolicy(shell, seamRules{}, map[string]builtin.Setting{"capture-filter": {Decision: builtin.Off}}, nil).Digest)
}

// A step rule is code: registering one is a policy, and its kind names it.
func TestPolicyDigestCoversStepRules(t *testing.T) {
	refund := buildPolicy(nil, seamRules{Steps: []string{"refund"}}, nil, nil)
	egress := buildPolicy(nil, seamRules{Steps: []string{"egress"}}, nil, nil)
	assert.NotEmpty(t, refund.Digest)
	assert.Equal(t, []string{"refund"}, refund.StepRules)
	assert.NotEqual(t, refund.Digest, egress.Digest)
}

func TestARemovedStepRuleWaitsOnApproval(t *testing.T) {
	prev := policyMarker{Digest: "a", StepRules: []string{"refund"}}
	assert.Equal(t, PolicyLoosenPending, classifyPolicy(prev, true, PolicyState{Digest: "b"}, true))
	assert.Equal(t, PolicyTightened, classifyPolicy(policyMarker{Digest: "a"}, true, PolicyState{Digest: "b", StepRules: []string{"refund"}}, true))
}

func TestPendingSetCoversFilesUnderAnUntrackedDirectory(t *testing.T) {
	root := t.TempDir()
	set := newPendingSet([]string{filepath.Join(root, "new") + string(filepath.Separator), filepath.Join(root, "a.buzz")})
	assert.True(t, set.covers(filepath.Join(root, "a.buzz")))
	assert.True(t, set.covers(filepath.Join(root, "new", "deep", "b.buzz")))
	assert.False(t, set.covers(filepath.Join(root, "newer.buzz")), "a sibling sharing the prefix is not under it")
	assert.False(t, set.covers(filepath.Join(root, "b.buzz")))
}

// profileRules returns isolated rules whose working tree is the whole policy, and the
// user tier's config directory. No magusfile is compiled.
func profileRules(t *testing.T, level types.GuardProfile) (*WorkspaceRules, string) {
	t.Helper()
	testkit.Isolate(t)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	disabled := false
	rules := &WorkspaceRules{root: t.TempDir(), opts: types.VCSOptions{Enabled: &disabled}, registry: workspace.NewWorkspaceRegistry()}
	if level != "" {
		rules.registry.SetProfile(level)
	}
	return rules, filepath.Join(home, "magus")
}

func userAgents(t *testing.T, dir, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "magus.yaml"), []byte(body), 0o600))
}

func TestGuardProfileUnsetIsLight(t *testing.T) {
	rules, _ := profileRules(t, "")
	assert.Equal(t, types.GuardProfileLight, EffectiveProfile(withSecrets(t.Context()), rules, ""))

	approved, err := LoadApprovedProfile(withSecrets(t.Context()), rules.root)
	require.NoError(t, err)
	assert.Equal(t, types.GuardProfileLight, approved, "no approval authority is light")
	assert.Equal(t, types.GuardProfileLight, EffectiveProfile(withSecrets(t.Context()), nil, rules.root))
}

// A person's agents.profile raises the workspace's level and never lowers it, including
// below the light a workspace that declares nothing gets.
func TestGuardProfileUserTierOnlyTightens(t *testing.T) {
	rules, user := profileRules(t, types.GuardProfileStandard)
	assert.Equal(t, types.GuardProfileStandard, EffectiveProfile(withSecrets(t.Context()), rules, ""))

	userAgents(t, user, "agents:\n  profile: strict\n")
	assert.Equal(t, types.GuardProfileStrict, EffectiveProfile(withSecrets(t.Context()), rules, ""))
	userAgents(t, user, "agents:\n  profile: off\n")
	assert.Equal(t, types.GuardProfileStandard, EffectiveProfile(withSecrets(t.Context()), rules, ""))

	unset, user := profileRules(t, "")
	userAgents(t, user, "agents:\n  profile: off\n")
	assert.Equal(t, types.GuardProfileLight, EffectiveProfile(withSecrets(t.Context()), unset, ""))

	off, user := profileRules(t, types.GuardProfileOff)
	assert.Equal(t, types.GuardProfileOff, EffectiveProfile(withSecrets(t.Context()), off, ""), "a workspace may declare off")
	userAgents(t, user, "agents:\n  profile: standard\n")
	assert.Equal(t, types.GuardProfileStandard, EffectiveProfile(withSecrets(t.Context()), off, ""))
}

// With no level that sets anything, a declaration still applies, and a magus.yaml that
// does not load is reported beside the answer, never in place of it.
func TestEffectiveBuiltinsReadsTheUserTier(t *testing.T) {
	rules, user := profileRules(t, types.GuardProfileOff)
	got, err := rules.effectiveBuiltins(withSecrets(t.Context()))
	require.NoError(t, err)
	assert.Nil(t, got, "no level sets a rule yet, so nothing is declared")

	rules.registry.SetBuiltins(map[string]builtin.Setting{"whole-tree": {Decision: builtin.Off}})
	got, err = rules.effectiveBuiltins(withSecrets(t.Context()))
	require.NoError(t, err)
	assert.Equal(t, builtin.Setting{Decision: builtin.Off}, got["whole-tree"])

	userAgents(t, user, "agents:\n  billing: oauth\n")
	got, err = rules.effectiveBuiltins(withSecrets(t.Context()))
	require.Error(t, err)
	assert.Equal(t, builtin.Setting{Decision: builtin.Off}, got["whole-tree"], "the declaration still applies")
	assert.Equal(t, builtin.Setting{Decision: builtin.Off}, BuiltinSettings(withSecrets(t.Context()), rules, "")["whole-tree"])
}

func TestBuiltinSettingsAtTheOffLevelAreTheBareDefaults(t *testing.T) {
	rules, _ := profileRules(t, types.GuardProfileOff)
	assert.Nil(t, BuiltinSettings(withSecrets(t.Context()), rules, ""))
}

// The approved side alone resolves the declaration over the defaults when no working tree
// loaded; with no approval authority that is the defaults.
func TestLoadApprovedBuiltinsWithoutAnAuthority(t *testing.T) {
	rules, user := profileRules(t, "")
	got, err := LoadApprovedBuiltins(withSecrets(t.Context()), rules.root)
	require.NoError(t, err)
	assert.Equal(t, builtin.Setting{Decision: builtin.Deny}, got["whole-tree"])

	userAgents(t, user, "agents:\n  profile: max\n")
	_, err = LoadApprovedBuiltins(withSecrets(t.Context()), rules.root)
	require.Error(t, err, "a magus.yaml that does not load is an error")
}

// Push facts come from the checkout's version control: a detached checkout names no
// branch, and a directory under none is unknown.
func TestReadCheckoutState(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{"README": "x\n"})
	root := repo.Root()
	repo.Git("update-ref", "refs/remotes/origin/main", "HEAD")

	got := readCheckoutState(withSecrets(t.Context()), root)
	require.NotNil(t, got)
	assert.NotNil(t, got.Branch)
	assert.Equal(t, []string{"origin/main"}, got.RemoteBranches)

	repo.Git("checkout", "-q", "--detach")
	got = readCheckoutState(withSecrets(t.Context()), root)
	require.NotNil(t, got)
	assert.Nil(t, got.Branch)

	assert.Nil(t, readCheckoutState(withSecrets(t.Context()), t.TempDir()), "outside any version control")
}

// The job store's read can run the VCS once per row, so the deadline bounds
// it. A FIFO with no writer stands in for a stalled store.
func TestJobRowsReadIsBoundedByTheDeadline(t *testing.T) {
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("no mkfifo to stand in for a stalled store")
	}
	ctx, cacheDir := spawnFixture(t)
	waitForLapsedWork(t)
	at := hookLocation(ctx, Dependencies{})
	path, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: at.workspace}).Path()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, exec.CommandContext(ctx, mkfifo, path).Run())
	t.Cleanup(func() {
		// A writer that opens and closes ends the stalled read with EOF. The read is
		// parked in its own open, so this open does not wait for a reader.
		go func() {
			if w, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
				_ = w.Close()
			}
		}()
	})

	ctx = withPhaseLog(ctx, journal.Phase{})
	ctx, cancel := context.WithTimeout(ctx, judgeReserve+200*time.Millisecond)
	defer cancel()
	start := time.Now()
	pinned := withJobStoreRows(ctx, at)
	assert.Less(t, time.Since(start), time.Second, "bounded by the deadline less the reserve")
	snap, ok := jobs.SnapshotFromContext(pinned)
	require.True(t, ok)
	require.ErrorIs(t, snap.Err, context.DeadlineExceeded)
	phase, ok := judgmentPhases(ctx).lapsedPhase(phaseJobRows)
	require.True(t, ok, "recorded as the lapsed job_rows phase")
	assert.Positive(t, phase.BudgetMs)

	start = time.Now()
	snap, _ = jobs.SnapshotFromContext(withJobStoreRows(ctx, at))
	assert.Less(t, time.Since(start), 50*time.Millisecond, "a second read answers at once")
	assert.ErrorIs(t, snap.Err, context.DeadlineExceeded)

	asked := askWorkspaceRules(ctx, seamCommand, Dependencies{}, nil, nil)
	require.NotNil(t, asked.lapse)
	assert.Contains(t, asked.lapse.what(), "reading the job store did not finish within")
}

// OpenedWorkspacesSuite pins what Dependencies.Opens carries from one judgment to the next:
// an open that succeeded, never one that failed.
type OpenedWorkspacesSuite struct {
	suite.Suite
	opens int
	fail  bool
}

func TestOpenedWorkspacesSuite(t *testing.T) {
	suite.Run(t, new(OpenedWorkspacesSuite))
}

func (s *OpenedWorkspacesSuite) SetupTest() {
	s.opens, s.fail = 0, false
}

// stubWorkspace is an opened workspace no rule here reads.
type stubWorkspace struct{ types.WorkspaceRepository }

// judgment is one judgment's Dependencies over opened, as Judge fills them.
func (s *OpenedWorkspacesSuite) judgment(opened *OpenedWorkspaces) Dependencies {
	deps := Dependencies{Opens: opened, Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
		s.opens++
		if s.fail {
			return nil, errors.New("did not open")
		}
		return stubWorkspace{}, nil
	}}
	deps.opens = &workspaceOpens{byRoot: map[string]workspaceOpen{}, shared: deps.Opens}
	return deps
}

func (s *OpenedWorkspacesSuite) TestWithoutKeptWorkspacesEachJudgmentOpens() {
	for range 2 {
		deps := s.judgment(nil)
		_, _ = deps.inspect(s.T().Context(), "/w")
		_, _ = deps.inspect(s.T().Context(), "/w")
	}
	s.Equal(2, s.opens, "once per judgment, however often a rule asks")
}

func (s *OpenedWorkspacesSuite) TestAKeptWorkspaceServesEveryJudgment() {
	opened := NewOpenedWorkspaces()
	opened.Keep("/w", stubWorkspace{})
	for range 2 {
		_, err := s.judgment(opened).inspect(s.T().Context(), "/w")
		s.Require().NoError(err)
	}
	s.Zero(s.opens)
}

func (s *OpenedWorkspacesSuite) TestAnOpenServesTheJudgmentsAfterIt() {
	opened := NewOpenedWorkspaces()
	for range 3 {
		_, err := s.judgment(opened).inspect(s.T().Context(), "/w")
		s.Require().NoError(err)
	}
	s.Equal(1, s.opens)
}

func (s *OpenedWorkspacesSuite) TestAFailedOpenIsTriedAgainNextJudgment() {
	opened := NewOpenedWorkspaces()
	s.fail = true
	_, err := s.judgment(opened).inspect(s.T().Context(), "/w")
	s.Require().Error(err)
	s.fail = false
	_, err = s.judgment(opened).inspect(s.T().Context(), "/w")
	s.Require().NoError(err)
	s.Equal(2, s.opens)
}

// authoritySuite pins ADR 0045's policy wait. What changed since the
// authority's revision, committed or not, is pending until it holds it.
type authoritySuite struct {
	suite.Suite
	root   string
	file   string
	before string
	h      headPolicy
	git    func(...string)
}

func TestAuthority(t *testing.T) { suite.Run(t, new(authoritySuite)) }

func (s *authoritySuite) SetupTest() {
	s.T().Setenv("MAGUS_CACHE_DIR", "")
	s.root, s.h, s.git = gitPolicy(s.T(), map[string]string{"policy.buzz": "strict\n"})
	s.file = filepath.Join(s.root, "policy.buzz")
	before, err := s.h.driver.FindCommit(s.T().Context(), s.root, "")
	s.Require().NoError(err)
	s.before = before.ID
	s.Require().NoError(os.WriteFile(s.file, []byte("loosened\n"), 0o644))
	s.git("commit", "-q", "-am", "loosen")
}

// at is the authority over the same checkout read at rev.
func (s *authoritySuite) at(rev string) headPolicy {
	h := s.h
	h.revision, h.batch = rev, &objectBatchState{}
	return h
}

func (s *authoritySuite) TestACommittedLooseningIsPendingSinceTheAuthority() {
	got, err := s.at(s.before).Pending(s.T().Context(), []string{s.file})

	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.Equal(canonicalPath(s.file), canonicalPath(got[0]))
}

func (s *authoritySuite) TestTheCheckedOutCommitApprovesItsOwnCommit() {
	got, err := s.h.Pending(s.T().Context(), []string{s.file})

	s.Require().NoError(err)
	s.Empty(got)
}

func (s *authoritySuite) TestTheApprovedSourceIsReadAtTheAuthority() {
	h := s.at(s.before)
	defer func() { _ = h.Close() }()

	got, err := h.ReadFile(s.T().Context(), s.file)

	s.Require().NoError(err)
	s.Equal("strict\n", string(got))
}

func (s *authoritySuite) TestAnUnbatchedReadIsAtTheAuthorityToo() {
	h := s.at(s.before)
	h.driver = unbatchedDriver{VCSDriver: h.driver, reads: &[]string{}}

	got, err := h.ReadFile(s.T().Context(), s.file)

	s.Require().NoError(err)
	s.Equal("strict\n", string(got))
}

func (s *authoritySuite) TestADriverThatCannotDiffARevisionLeavesTheAuthorityUnreadable() {
	h := s.at(s.before)
	h.driver = unbatchedDriver{VCSDriver: h.driver, reads: &[]string{}}

	_, err := h.Pending(s.T().Context(), []string{s.file})

	s.ErrorContains(err, fmt.Sprintf("the authority %s is unreadable", s.before))
}

func (s *authoritySuite) TestThePendingRecordIsKeyedByTheAuthority() {
	s.NotEqual(s.at(s.before).pendingKey("id", "files"), s.h.pendingKey("id", "files"))
}

// One authority's record does not answer for another over the same scope.
func (s *authoritySuite) TestAnotherAuthorityDoesNotReuseTheRecord() {
	scope := []string{s.file}
	_, err := s.h.Pending(s.T().Context(), scope)
	s.Require().NoError(err)

	got, err := s.at(s.before).Pending(s.T().Context(), scope)

	s.Require().NoError(err)
	s.Len(got, 1)
}

// resolveAuthoritySuite pins ResolveAuthority. A leased call takes its row's
// checkout and authority, and a call with no row the request's own.
type resolveAuthoritySuite struct {
	suite.Suite
	ws       string
	checkout string
}

func TestResolveAuthority(t *testing.T) { suite.Run(t, new(resolveAuthoritySuite)) }

type rowsReader []jobtypes.Job

func (r rowsReader) List(context.Context, ...jobtypes.ListOption) ([]jobtypes.Job, error) {
	return r, nil
}

func (s *resolveAuthoritySuite) SetupTest() {
	s.ws = s.T().TempDir()
	s.checkout = s.T().TempDir()
}

func (s *resolveAuthoritySuite) resolve(req Request, rows ...jobtypes.Job) CallAuthority {
	ctx := withSecrets(WithLocation(s.T().Context(), filepath.Join(s.ws, ".magus"), s.ws, s.ws))
	return ResolveAuthority(ctx, Dependencies{JobReader: rowsReader(rows)}, req)
}

func (s *resolveAuthoritySuite) TestALeasedCallTakesItsRowsCheckoutAndAuthority() {
	row := jobtypes.Job{ID: "task", State: jobtypes.StateRunning, Authority: "abc123", CheckoutRoot: s.checkout}

	got := s.resolve(Request{Input: "ls", Lease: "task", Authority: "ignored"}, row)

	s.Equal(CallAuthority{Lease: "task", Checkout: s.checkout, Revision: "abc123"}, got)
}

func (s *resolveAuthoritySuite) TestAForkedWorktreeOutranksTheExecCheckout() {
	row := jobtypes.Job{ID: "task", State: jobtypes.StateRunning, Authority: "abc123", CheckoutRoot: s.T().TempDir(),
		Worktree: &jobtypes.Worktree{Root: s.checkout}}

	s.Equal(s.checkout, s.resolve(Request{Input: "ls", Lease: "task"}, row).Checkout)
}

func (s *resolveAuthoritySuite) TestACheckoutGoneFromDiskLoadsTheCallersOwn() {
	row := jobtypes.Job{ID: "task", State: jobtypes.StateRunning, Authority: "abc123", CheckoutRoot: filepath.Join(s.checkout, "gone")}

	s.Empty(s.resolve(Request{Input: "ls", Lease: "task"}, row).Checkout)
}

func (s *resolveAuthoritySuite) TestACallWithNoRowTakesTheRequestsAuthority() {
	s.Equal(CallAuthority{Revision: "target"}, s.resolve(Request{Input: "ls", Authority: "target"}))
}

func (s *resolveAuthoritySuite) TestALeaseNoRowCarriesKeepsTheRequestsAuthority() {
	got := s.resolve(Request{Input: "ls", Lease: "nobody", Authority: "target"})

	s.Equal(CallAuthority{Lease: "nobody", Revision: "target"}, got)
}

func (s *resolveAuthoritySuite) TestAPendingRowHasNoAuthorityYet() {
	got := s.resolve(Request{Input: "ls", PendingRow: &jobtypes.Job{ID: "fork"}, Authority: "target"})

	s.Equal(CallAuthority{Lease: "fork", Revision: "target"}, got)
}

// shardChildEnv marks a process the sharding parent started.
const shardChildEnv = "MAGUS_GUARD_TEST_SHARD"

// Most tests here take testkit.Isolate or t.Setenv, which forbid t.Parallel.
// So the top-level tests run as several processes at once, each serial inside.
func TestMain(m *testing.M) {
	leftRunning = lapsedWork.hold
	if os.Getenv(shardChildEnv) == "" && shardable(os.Args[1:]) {
		os.Exit(runShards(os.Args[1:]))
	}
	testkit.Main(m, shardChildEnv)
}

// Any other flag, such as -run or -bench, keeps the run in one process: a
// split would change what it selects.
var shardableFlags = []string{
	"-test.v", "-test.timeout", "-test.paniconexit0", "-test.testlogfile",
	"-test.count=1", "-test.short", "-test.failfast",
	"-test.coverprofile", "-test.gocoverdir", "-test.outputdir",
}

func shardable(args []string) bool {
	for _, a := range args {
		ok := false
		for _, f := range shardableFlags {
			if a == f || strings.HasPrefix(a, f+"=") {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

type shardResult struct {
	output []byte
	err    error
}

// runShards deals the top-level tests round-robin into more chunks than
// workers, so slow tests spread and the tail stays short.
func runShards(args []string) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "guard shard:", err)
		return 1
	}
	names, err := listTests(exe)
	if err != nil {
		fmt.Fprintln(os.Stderr, "guard shard: listing tests:", err)
		return 1
	}

	workers := min(runtime.NumCPU(), 8)
	chunks := make([][]string, min(workers*4, max(len(names), 1)))
	for i, name := range names {
		k := i % len(chunks)
		chunks[k] = append(chunks[k], regexp.QuoteMeta(name))
	}

	flags := parseShardFlags(args)
	verbose, logPath, coverPath, forwarded := flags.verbose, flags.logPath, flags.coverPath, flags.forwarded
	var (
		mu     sync.Mutex
		failed bool
		wg     sync.WaitGroup
	)
	jobs := make(chan int)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				res := runChunk(exe, forwarded, logPath, coverPath, i, chunks[i])
				mu.Lock()
				if res.err != nil {
					failed = true
					os.Stdout.Write(res.output)
					fmt.Printf("guard shard %d: %v\n", i, res.err)
				} else if verbose {
					os.Stdout.Write(bytes.TrimSuffix(res.output, []byte("PASS\n")))
				}
				mu.Unlock()
			}
		}()
	}
	for i := range chunks {
		if len(chunks[i]) > 0 {
			jobs <- i
		}
	}
	close(jobs)
	wg.Wait()

	if logPath != "" {
		mergeTestLogs(logPath, len(chunks))
	}
	if coverPath != "" {
		mergeCoverProfiles(coverPath, len(chunks))
	}
	if failed {
		fmt.Println("FAIL")
		return 1
	}
	fmt.Println("PASS")
	return 0
}

// listTests is every top-level test the binary at exe holds.
func listTests(exe string) ([]string, error) {
	list := exec.Command(exe, "-test.list=^Test")
	list.Env = append(os.Environ(), shardChildEnv+"=list")
	listed, err := list.Output()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(string(listed), "\n") {
		if strings.HasPrefix(line, "Test") {
			names = append(names, line)
		}
	}
	return names, nil
}

// shardFlags splits the parent's test flags into what each child is passed
// and what the parent merges itself: the test log and the cover profile.
type shardFlags struct {
	verbose   bool
	logPath   string
	coverPath string
	forwarded []string
}

func parseShardFlags(args []string) shardFlags {
	var f shardFlags
	outDir := ""
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "-test.coverprofile="):
			f.coverPath = strings.TrimPrefix(a, "-test.coverprofile=")
		case strings.HasPrefix(a, "-test.outputdir="):
			outDir = strings.TrimPrefix(a, "-test.outputdir=")
			f.forwarded = append(f.forwarded, a)
		case a == "-test.v" || a == "-test.v=true":
			f.verbose = true
			f.forwarded = append(f.forwarded, a)
		case strings.HasPrefix(a, "-test.testlogfile="):
			f.logPath = strings.TrimPrefix(a, "-test.testlogfile=")
		default:
			f.forwarded = append(f.forwarded, a)
		}
	}
	if f.coverPath != "" && !filepath.IsAbs(f.coverPath) {
		f.coverPath = filepath.Join(outDir, f.coverPath)
	}
	return f
}

func runChunk(exe string, forwarded []string, logPath, coverPath string, i int, chunk []string) shardResult {
	args := append([]string{fmt.Sprintf("-test.run=^(%s)$", strings.Join(chunk, "|"))}, forwarded...)
	if logPath != "" {
		args = append(args, fmt.Sprintf("-test.testlogfile=%s.shard%d", logPath, i))
	}
	if coverPath != "" {
		args = append(args, fmt.Sprintf("-test.coverprofile=%s.shard%d", coverPath, i))
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), shardChildEnv+"=run")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return shardResult{output: out.Bytes(), err: err}
}

// The profile parser sums duplicate blocks, so each child's blocks follow the
// first child's mode line.
func mergeCoverProfiles(coverPath string, chunks int) {
	var merged []byte
	for i := range chunks {
		part := fmt.Sprintf("%s.shard%d", coverPath, i)
		b, err := os.ReadFile(part)
		if err != nil {
			continue
		}
		os.Remove(part)
		header, body, _ := bytes.Cut(b, []byte("\n"))
		if merged == nil {
			merged = append(append([]byte(nil), header...), '\n')
		}
		merged = append(merged, body...)
	}
	if merged == nil {
		return
	}
	if err := os.WriteFile(coverPath, merged, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "guard shard: writing cover profile:", err)
	}
}

// go test keys its result cache on this log, so it must name what every
// child opened.
func mergeTestLogs(logPath string, chunks int) {
	merged := []byte("# test log\n")
	for i := range chunks {
		part := fmt.Sprintf("%s.shard%d", logPath, i)
		b, err := os.ReadFile(part)
		if err != nil {
			continue
		}
		merged = append(merged, bytes.TrimPrefix(b, []byte("# test log\n"))...)
		os.Remove(part)
	}
	if err := os.WriteFile(logPath, merged, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "guard shard: writing test log:", err)
	}
}
