package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/jobs/evidence/coverage"
	"github.com/egladman/magus/internal/observability"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	codecjson "github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// commandRuleProbe is a workspace command rule that records what it was asked and answers
// as told.
type commandRuleProbe struct {
	asked  []types.CommandRequest
	gates  []hint.Gate
	answer verdict.Verdict
	err    error
}

func (p *commandRuleProbe) rule() workspace.CommandRule {
	return func(_ context.Context, req types.CommandRequest, facts hint.Gate) (verdict.Verdict, error) {
		p.asked = append(p.asked, req)
		p.gates = append(p.gates, facts)
		return p.answer, p.err
	}
}

// claudeBashEnvelope is a Claude Code shell call as its hook wiring hands it to `magus shell`.
const claudeBashEnvelope = `{"session_id":"8f2c6a1e","hook_event_name":"PreToolUse","tool_name":"Bash",` +
	`"tool_input":{"command":"GH_TOKEN=x timeout 60 gh pr checks 183 --watch","description":"watch ci"}}`

// The rule is handed the parsed programs the built-ins see, the caller's label for the
// command, and who is calling, so a policy never tokenizes a shell line itself.
func TestCommandRuleSeesTheNormalizedRequest(t *testing.T) {
	ctx, _ := spawnFixture(t)
	at := hookLocation(ctx, Dependencies{})
	require.NotEmpty(t, at.dir)
	probe := &commandRuleProbe{}
	v := Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: claudeBashEnvelope, Host: "claude-code"})
	assert.Equal(t, verdict.Defer, v.Decision)
	require.Len(t, probe.asked, 1)
	assert.Equal(t, types.CommandRequest{
		Host: "claude-code", Session: "8f2c6a1e",
		Command:     "GH_TOKEN=x timeout 60 gh pr checks 183 --watch",
		Description: "watch ci",
		Commands:    []types.CommandInvocation{{Program: "gh", Args: []string{"pr", "checks", "183", "--watch"}}},
		Role:        types.AgentRoleRoot,
		Thread:      types.AgentThreadMain,
		ThreadFrom:  types.ThreadInferred,
		Dir:         at.dir,
		Workspace:   at.workspace,
	}, probe.asked[0])
	assert.Equal(t, FactsKey("claude-code", "8f2c6a1e"), probe.gates[0].Session())
}

// A subagent magus never saw spawned, holding no lease, shares the main session's id and
// has no Parent; only the payload's agent id tells the policy it is not the main session.
func TestCommandRuleSeesTheHostsSubagentID(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &commandRuleProbe{}
	unseen := `{"session_id":"8f2c6a1e","agent_id":"a534fcfe","hook_event_name":"PreToolUse","tool_name":"Bash",` +
		`"tool_input":{"command":"git push origin HEAD:x"}}`
	Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: unseen, Host: "claude-code"})
	Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: claudeBashEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 2)
	sub, main := probe.asked[0], probe.asked[1]
	assert.Equal(t, types.CommandRequest{
		Host:    "claude-code",
		Session: main.Session,
		Command: "git push origin HEAD:x",
		Commands: []types.CommandInvocation{{
			Program: "git",
			Args:    []string{"push", "origin", "HEAD:x"},
			VCS:     &types.VCSInvocation{Tool: "git", Subcommand: "push", Args: []string{"origin", "HEAD:x"}},
		}},
		Agent:      "a534fcfe",
		Role:       types.AgentRoleRoot,
		Thread:     types.AgentThreadSub,
		ThreadFrom: types.ThreadReported,
		Checkout:   sub.Checkout, // read from the fixture's own checkout, which this test does not shape
		Push:       sub.Push,     // the same; TestCommandRuleIsHandedThePush pins what a push reads
		Dir:        sub.Dir,
		Workspace:  sub.Workspace,
	}, sub, "the subagent reports the main session's id; magus never saw it spawned, so no Parent or Lease")
	assert.Empty(t, main.Agent, "the main agent carries no subagent id")
}

// A bare command string, the form a host with no envelope sends, reaches the rule too.
func TestCommandRuleSeesABareCommand(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &commandRuleProbe{}
	Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "ls -la", Host: "opencode"})
	require.Len(t, probe.asked, 1)
	assert.Equal(t, []types.CommandInvocation{{Program: "ls", Args: []string{"-la"}}}, probe.asked[0].Commands)
}

// A worker's request carries its lease row, resolved the way every lease-scoped rule
// resolves it.
func TestCommandRuleSeesTheWorkersLease(t *testing.T) {
	row := jobtypes.Job{ID: "wave/worker", Agent: jobtypes.Instructed("the guard"), Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, State: jobtypes.StateRunning, Registered: 1}
	ctx, _ := fleetFixture(t, row)
	bindCaller(t, ctx, hookAttribution{Host: "claude-code", Session: "8f2c6a1e"}, row.ID)

	probe := &commandRuleProbe{}
	Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: claudeBashEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 1)
	assert.Equal(t, types.AgentRoleWorker, probe.asked[0].Role)
	require.NotNil(t, probe.asked[0].Lease)
	assert.Equal(t, row.ID, probe.asked[0].Lease.ID)
	assert.Equal(t, row.Paths.Write, probe.asked[0].Lease.Paths.Write)
}

// A worker's request names the checkout its row owns, and not one another job's fork made.
func TestCommandRuleSeesTheCheckoutsTheCallerOwns(t *testing.T) {
	row := jobtypes.Job{ID: "wave/worker", Agent: jobtypes.Instructed("the guard"), Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, State: jobtypes.StateRunning, Registered: 1}
	other := jobtypes.Job{ID: "wave/other", Agent: jobtypes.Instructed("the docs"), Paths: jobtypes.Paths{Write: []string{"docs/**"}}, State: jobtypes.StateRunning, Registered: 1}
	ctx, _ := fleetFixture(t, row, other)
	at, _ := ctx.Value(locationKey{}).(location)
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace})
	owned, foreign := t.TempDir(), t.TempDir()
	for id, root := range map[string]string{row.ID: owned, other.ID: foreign} {
		_, err := store.RecordWorktree(ctx, id, jobtypes.Worktree{Root: root, Source: at.workspace})
		require.NoError(t, err)
	}
	bindCaller(t, ctx, hookAttribution{Host: "claude-code", Session: "8f2c6a1e"}, row.ID)

	probe := &commandRuleProbe{}
	Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: claudeBashEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 1)
	assert.Equal(t, []string{owned}, probe.asked[0].OwnedCheckouts)
}

func TestCommandInvocations(t *testing.T) {
	cases := []struct {
		name, line string
		want       []types.CommandInvocation
	}{
		{"wrappers peel to the program", `env -u X nohup sh -c 'gh run watch 1'`,
			[]types.CommandInvocation{{Program: "gh", Args: []string{"run", "watch", "1"}}}},
		{"a path names its base program and its file", `/opt/bin/gh pr list`,
			[]types.CommandInvocation{{Program: "gh", Args: []string{"pr", "list"}, Path: "/opt/bin/gh"}}},
		{"a relative path resolves against the line's directory", `timeout 60 ./magus run lint .`,
			[]types.CommandInvocation{{Program: "magus", Args: []string{"run", "lint", "."}, Path: "/work/tree/magus"}}},
		{"a quoted path is still literal", `"../other/magus" ls`,
			[]types.CommandInvocation{{Program: "magus", Args: []string{"ls"}, Path: "/work/other/magus"}}},
		{"a program found on PATH has no file", `magus ls`,
			[]types.CommandInvocation{{Program: "magus", Args: []string{"ls"}}}},
		{"a variable leaves the file unknown", `$T/magus --root $T ls`,
			[]types.CommandInvocation{{Program: "magus", Args: []string{"--root", "", "ls"}}}},
		{"a cd earlier on the line leaves a relative file unknown", `cd sub && ./magus ls && /abs/magus ls`,
			[]types.CommandInvocation{
				{Program: "cd", Args: []string{"sub"}},
				{Program: "magus", Args: []string{"ls"}},
				{Program: "magus", Args: []string{"ls"}, Path: "/abs/magus"},
			}},
		{"a program reparsed from a -c payload has no file", `sh -c './magus ls'`,
			[]types.CommandInvocation{{Program: "magus", Args: []string{"ls"}}}},
		{"a while loop marks its condition and body", `while true; do gh run list; sleep 5; done; echo done`,
			[]types.CommandInvocation{
				{Program: "true", Args: []string{}, Repeats: true},
				{Program: "gh", Args: []string{"run", "list"}, Repeats: true},
				{Program: "sleep", Args: []string{"5"}, Repeats: true},
				{Program: "echo", Args: []string{"done"}},
			}},
		{"an until loop repeats too", `until gh pr checks 1; do sleep 30; done`,
			[]types.CommandInvocation{
				{Program: "gh", Args: []string{"pr", "checks", "1"}, Repeats: true},
				{Program: "sleep", Args: []string{"30"}, Repeats: true},
			}},
		{"a for loop walks a list and repeats nothing", `for i in 1 2; do gh pr view $i; done`,
			[]types.CommandInvocation{{Program: "gh", Args: []string{"pr", "view", ""}}}},
		{"a for loop that sleeps between passes polls", `for i in 1 2 3; do gh pr view 7 --json state; sleep 60; done`,
			[]types.CommandInvocation{
				{Program: "gh", Args: []string{"pr", "view", "7", "--json", "state"}, Repeats: true},
				{Program: "sleep", Args: []string{"60"}, Repeats: true},
			}},
		{"a line that does not parse runs nothing", `gh pr view "`, nil},
		{"git's global options before its subcommand are taken out", `git -C .. -c user.name=x --no-pager commit -q -m "trim a fragment"`,
			[]types.CommandInvocation{{
				Program: "git", Args: []string{"-C", "..", "-c", "user.name=x", "--no-pager", "commit", "-q", "-m", "trim a fragment"},
				VCS: &types.VCSInvocation{Tool: "git", Subcommand: "commit", Args: []string{"-q", "-m", "trim a fragment"}},
			}}},
		{"git reads its help flag as the help command", `git --help commit`,
			[]types.CommandInvocation{{
				Program: "git", Args: []string{"--help", "commit"},
				VCS: &types.VCSInvocation{Tool: "git", Subcommand: "help", Args: []string{"commit"}},
			}}},
		{"hg's global options are taken out wherever they sit", `hg -R ../repo --config ui.username=x commit -m "trim a fragment" -y`,
			[]types.CommandInvocation{{
				Program: "hg", Args: []string{"-R", "../repo", "--config", "ui.username=x", "commit", "-m", "trim a fragment", "-y"},
				VCS: &types.VCSInvocation{Tool: "hg", Subcommand: "commit", Args: []string{"-m", "trim a fragment"}},
			}}},
		{"sl reads its own global options", `sl --configfile x.rc ci -m "trim a fragment"`,
			[]types.CommandInvocation{{
				Program: "sl", Args: []string{"--configfile", "x.rc", "ci", "-m", "trim a fragment"},
				VCS: &types.VCSInvocation{Tool: "sl", Subcommand: "ci", Args: []string{"-m", "trim a fragment"}},
			}}},
		{"jj's global options are taken out after the subcommand too", `jj --no-pager describe -r @- -m "trim a fragment" --color=never`,
			[]types.CommandInvocation{{
				Program: "jj", Args: []string{"--no-pager", "describe", "-r", "@-", "-m", "trim a fragment", "--color=never"},
				VCS: &types.VCSInvocation{Tool: "jj", Subcommand: "describe", Args: []string{"-r", "@-", "-m", "trim a fragment"}},
			}}},
		{"a substituted message renders empty in the parsed arguments too", `jj commit -m "$(cat msg)"`,
			[]types.CommandInvocation{
				{
					Program: "jj", Args: []string{"commit", "-m", ""},
					VCS: &types.VCSInvocation{Tool: "jj", Subcommand: "commit", Args: []string{"-m", ""}},
				},
				{Program: "cat", Args: []string{"msg"}},
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, commandInvocations(tc.line, DialectBash, "/work/tree"))
		})
	}
}

// Strengthen only: a built-in deny stands and the rule is not even asked, a workspace deny
// replaces a pass, and a workspace advice fills a pass.
func TestCommandRuleStrengthensOnly(t *testing.T) {
	t.Run("a built-in deny stands", func(t *testing.T) {
		ctx, _ := spawnFixture(t)
		probe := &commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Defer}}
		v := Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "git stash", Host: "claude-code"})
		assert.Equal(t, verdict.Deny, v.Decision)
		assert.NotEqual(t, workspaceCommandRule, v.Rule)
		assert.Empty(t, probe.asked)
	})
	t.Run("a workspace deny blocks", func(t *testing.T) {
		ctx, cacheDir := spawnFixture(t)
		probe := &commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "Ask for the board once."}}
		v := Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "gh run watch 1", Host: "claude-code"})
		assert.Equal(t, verdictWithRule("deny", workspaceCommandRule), unworded(v))
		assert.Contains(t, v.Reason, "Ask for the board once.")

		commands := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
		require.Len(t, commands, 1)
		assert.Equal(t, decidedByWorktree, callDecidedBy(commands[0]))
	})
	t.Run("a workspace advice fills a pass", func(t *testing.T) {
		ctx, _ := spawnFixture(t)
		probe := &commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Advise, Reason: "Batch-poll instead."}}
		v := Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "gh pr checks 1", Host: "claude-code"})
		assert.Contains(t, v.Notice, "`gh pr checks 1`", "the keychain notice rides beside the advice")
		assert.Equal(t, verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Advise, Context: "Batch-poll instead.", Rule: workspaceCommandRule, Notice: v.Notice}, v)
	})
	t.Run("an allow changes nothing", func(t *testing.T) {
		ctx, _ := spawnFixture(t)
		probe := &commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Defer}}
		v := Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "ls", Host: "claude-code"})
		assert.Equal(t, verdict.Defer, v.Decision)
		require.Len(t, probe.asked, 1)
	})
}

// A broken rule judges nothing and says so once per session, the stance the spawn rule
// takes; the command still runs.
func TestCommandRuleFailureFailsOpen(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	probe := &commandRuleProbe{err: errors.New("magus\\guard.command: the rule raised: boom")}
	deps := Dependencies{CommandRule: probe.rule()}

	first := Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdictWithRule("advise", string(advisoryCommandRuleFailed)), unworded(first))
	assert.Contains(t, first.Context, "The working tree's magus\\guard.command rule judged nothing: the rule failed: magus\\guard.command: the rule raised: boom")
	assert.Contains(t, first.Context, "Only the built-in rules applied to this command.")

	repeat := Judge(ctx, deps, Request{Input: "ls", Host: "claude-code", Session: "s1"})
	assert.Contains(t, repeat.Context, "Judged nothing again", "the note is told in full once")
	assert.NotContains(t, repeat.Context, "boom")

	commands := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
	require.NotEmpty(t, commands)
	assert.Equal(t, []recorder.RuleFailure{{Side: decidedByWorktree, Error: "the rule failed: magus\\guard.command: the rule raised: boom"}},
		readCommandBlob(t, cacheDir, commands[0]).RuleFailures)
}

// commandBlob is the part of an agent_command response blob these tests read.
type commandBlob struct {
	RuleFailures []recorder.RuleFailure `json:"rule_failures"`
}

func readCommandBlob(t *testing.T, cacheDir string, e journal.Call) commandBlob {
	t.Helper()
	body, err := loggedPayload(cacheDir, e.Response.Ref)
	require.NoError(t, err)
	var got commandBlob
	require.NoError(t, codecjson.Unmarshal(body, &got))
	return got
}

// The approved rule and the working-tree rule both run and the stricter answer stands, so
// an agent's edit to the policy can tighten it but not loosen it.
func TestCommandRulesKeepTheStricterSide(t *testing.T) {
	deny := verdict.Verdict{Decision: verdict.Deny, Reason: "no watching"}
	allow := verdict.Verdict{Decision: verdict.Defer}
	cases := []struct {
		name           string
		live, approved *verdict.Verdict
		want           verdict.Decision
		decidedBy      string
	}{
		{"a tightening in the working tree applies at once", &deny, &allow, verdict.Deny, decidedByWorktree},
		{"a loosening in the working tree waits for approval", &allow, &deny, verdict.Deny, decidedByApproved},
		{"a rule deleted from the working tree still answers from the approved side", nil, &deny, verdict.Deny, decidedByApproved},
		{"no approved side runs the working tree alone", &allow, nil, verdict.Defer, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cacheDir := spawnFixture(t)
			deps := Dependencies{}
			if tc.live != nil {
				deps.CommandRule = (&commandRuleProbe{answer: *tc.live}).rule()
			}
			if tc.approved != nil {
				approved := (&commandRuleProbe{answer: *tc.approved}).rule()
				deps.ApprovedCommandRule = func(context.Context) (workspace.CommandRule, error) { return approved, nil }
			}
			v := Judge(ctx, deps, Request{Input: "gh run watch 1", Host: "claude-code"})
			assert.Equal(t, tc.want, v.Decision)

			commands := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
			require.Len(t, commands, 1)
			assert.Equal(t, tc.decidedBy, callDecidedBy(commands[0]))
		})
	}
}

// A working tree that fails to load cannot switch the approved command rule off.
func TestBrokenWorkingTreeStillRunsTheApprovedCommandRule(t *testing.T) {
	ctx, _ := spawnFixture(t)
	approved := (&commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "no watching"}}).rule()
	deps := Dependencies{
		LoadFailure:         errors.New("magusfile.buzz:3:1: expected expression"),
		ApprovedCommandRule: func(context.Context) (workspace.CommandRule, error) { return approved, nil },
	}
	v := Judge(ctx, deps, Request{Input: "gh run watch 1", Host: "claude-code"})
	assert.Equal(t, verdict.Deny, v.Decision)
	assert.Contains(t, v.Reason, "no watching")
}

// Running out of time resolving the approved side refuses a command as not judged, a read
// included. Nothing judges it without that side.
func TestApprovedCommandRuleTimeoutRefusesAChangeAndARead(t *testing.T) {
	slow := Dependencies{ApprovedCommandRule: func(ctx context.Context) (workspace.CommandRule, error) {
		<-ctx.Done()
		return nil, nil
	}}
	judge := func(t *testing.T, command string) (verdict.Judgment, []recorder.RuleFailure) {
		ctx, cacheDir := spawnFixture(t)
		ctx, cancel := context.WithTimeout(ctx, judgeReserve+600*time.Millisecond)
		defer cancel()
		v := Judge(ctx, slow, Request{Input: command, Host: "claude-code", Session: "s1"})
		commands := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
		require.Len(t, commands, 1)
		return v, readCommandBlob(t, cacheDir, commands[0]).RuleFailures
	}

	v, failures := judge(t, "touch notes.txt")
	assert.Equal(t, verdictWithRule("deny", workspaceCommandRule), unworded(v))
	assert.Regexp(t, `Not judged: magus did not finish judging this command: resolving the approved magus\\guard\.command rule did not finish within \d+ms`, v.Reason)
	require.Len(t, failures, 1)
	assert.Regexp(t, `^resolving the rule did not finish within \d+ms$`, failures[0].Error)

	v, _ = judge(t, "ls")
	assert.Equal(t, verdictWithRule("deny", workspaceCommandRule), unworded(v))
	assert.Contains(t, v.Reason, "magus --dry-run shell ls")
}

// A rule that runs past its share of the deadline is named with the budget it had.
func TestSlowWorkingTreeCommandRuleIsNamedWithItsBudget(t *testing.T) {
	ctx, _ := spawnFixture(t)
	ctx, cancel := context.WithTimeout(ctx, judgeReserve+600*time.Millisecond)
	defer cancel()
	deps := Dependencies{CommandRule: func(ctx context.Context, _ types.CommandRequest, _ hint.Gate) (verdict.Verdict, error) {
		<-ctx.Done()
		return verdict.Verdict{}, ctx.Err()
	}}

	v := Judge(ctx, deps, Request{Input: "touch notes.txt", Host: "claude-code", Session: "s1"})
	assert.Equal(t, verdict.Deny, v.Decision)
	assert.Regexp(t, `the working tree's magus\\guard\.command rule did not answer within \d+ms`, v.Reason)
}

// The checkout's state costs processes, so it is read only for a line that pushes or
// commits. A push wins over a commit on the same line, since the push rules read it.
func TestCommandRuleSeesCheckoutStateOnlyForAPushOrACommit(t *testing.T) {
	ctx, _ := spawnFixture(t)
	var read []string
	state := &types.CheckoutState{Branch: new("main"), Base: "origin/main"}
	deps := Dependencies{CheckoutState: func(_ context.Context, dir string) *types.CheckoutState { read = append(read, dir); return state }}
	probe := &commandRuleProbe{}
	deps.CommandRule = probe.rule()
	at := hookLocation(ctx, Dependencies{})

	for _, line := range []string{
		`git commit -m "trim a fragment"`,
		`jj -R ../j describe -m "trim a fragment"`,
		`hg ci -m "trim a fragment"`,
		`git -C a commit -m x && git -C b push origin HEAD:topic`,
		`git log -m`,
	} {
		Judge(ctx, deps, Request{Input: line, Host: "claude-code"})
	}
	require.Len(t, probe.asked, 5)
	for i := range 4 {
		assert.Equal(t, state, probe.asked[i].Checkout, probe.asked[i].Command)
	}
	assert.Nil(t, probe.asked[4].Checkout, "git log records nothing")
	assert.Equal(t, []string{at.dir, filepath.Join(at.dir, "../j"), at.dir, filepath.Join(at.dir, "b")}, read)
}

// A push's checkout is the one its -C names.
func TestCommandRuleSeesThePushedCheckout(t *testing.T) {
	ctx, _ := spawnFixture(t)
	var read []string
	state := &types.CheckoutState{RemoteBranches: []string{"origin/main"}}
	deps := Dependencies{CheckoutState: func(_ context.Context, dir string) *types.CheckoutState { read = append(read, dir); return state }}
	probe := &commandRuleProbe{}
	deps.CommandRule = probe.rule()

	Judge(ctx, deps, Request{Input: "git status", Host: "claude-code"})
	Judge(ctx, deps, Request{Input: "git -C ../other push -q origin HEAD:topic", Host: "claude-code"})
	require.Len(t, probe.asked, 2)
	assert.Nil(t, probe.asked[0].Checkout)
	assert.Equal(t, state, probe.asked[1].Checkout)
	at := hookLocation(ctx, Dependencies{})
	assert.Equal(t, []string{filepath.Join(at.dir, "../other")}, read, "read once, in the checkout -C names")
}

// A push after a cd only running the line resolves is marked unplaced,
// so the rule can tell its Dir is not where the push runs.
func TestCommandRuleSeesAPushItCannotPlace(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &commandRuleProbe{}
	deps := Dependencies{CommandRule: probe.rule()}
	at := hookLocation(ctx, Dependencies{})

	Judge(ctx, deps, Request{Input: `cd "$X" && git push origin HEAD:topic`, Host: "claude-code"})
	Judge(ctx, deps, Request{Input: `cd "$(git rev-parse --show-toplevel)" && gh pr create --title t --body b`, Host: "claude-code"})
	Judge(ctx, deps, Request{Input: "cd sub && git push origin HEAD:topic", Host: "claude-code"})
	Judge(ctx, deps, Request{Input: `cd "$X" && git status`, Host: "claude-code"})
	require.Len(t, probe.asked, 4)
	for _, req := range probe.asked[:2] {
		assert.True(t, req.Unplaced, req.Command)
		assert.Nil(t, req.Checkout, req.Command)
		assert.Equal(t, at.dir, req.Dir, "it stays where the line starts: %s", req.Command)
	}
	assert.False(t, probe.asked[2].Unplaced, "a literal cd places the push")
	assert.False(t, probe.asked[3].Unplaced, "a line that pushes nothing has nothing to place")
}

// A command magus itself served stays served: the rule's advice stands down, as every
// advisory does on one.
func TestCommandRuleAdviceStandsDownOnAServedCommand(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &commandRuleProbe{answer: verdict.Verdict{Decision: verdict.Advise, Reason: "Batch-poll instead."}}
	v, rec := gradeWorkspaceCommand(ctx, Dependencies{CommandRule: probe.rule()},
		verdict.Judgment{Decision: verdict.Defer}, commandRuleInput{command: "gh pr checks 1", preauth: "next"}, hookAttribution{}, hookLocation(ctx, Dependencies{}))
	assert.Equal(t, verdict.Defer, v.Decision)
	assert.Empty(t, rec.decidedBy)

	probe.answer = verdict.Verdict{Decision: verdict.Deny, Reason: "no"}
	v, _ = gradeWorkspaceCommand(ctx, Dependencies{CommandRule: probe.rule()},
		verdict.Judgment{Decision: verdict.Defer}, commandRuleInput{command: "gh pr checks 1", preauth: "next"}, hookAttribution{}, hookLocation(ctx, Dependencies{}))
	assert.Equal(t, verdict.Deny, v.Decision, "its deny still holds")
}

// slowCompiles is a telemetry provider for one load that counts its Buzz compile phases and
// sleeps slow on the first one past free: a load that compiles more than free phases stands
// in for a cold compile of the approved policy.
type slowCompiles struct {
	observability.Nop
	free   int32
	slow   time.Duration
	phases atomic.Int32
}

func (*slowCompiles) Enabled() bool { return true }

func (p *slowCompiles) RecordBuzzCompile(context.Context, observability.BuzzCompile) {
	if p.phases.Add(1) == p.free+1 {
		time.Sleep(p.slow)
	}
}

// A cold compile of the approved policy that runs past its share of the hook's deadline
// costs that one hook: the compile it paid for is kept, so the next hook compiles nothing
// and the approved rule answers.
func TestColdApprovedCompileLapsesOnlyOnce(t *testing.T) {
	testkit.Isolate(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := testkit.NewRepository(t, map[string]string{
		"magus.yaml":     "{}\n",
		"magusfile.buzz": "import \"magus\";\n\nmagus\\guard.command(fun (req: CommandRequest) > GuardVerdict {\n    return magus\\guard.deny(\"committed\");\n});\n",
	})
	repo.Magusfile("import \"magus\";\n")

	const share = time.Second
	// Each hook is its own process with its own load, as WorkspaceRules keeps the approved
	// resolve for one judgment.
	hook := func(provider *slowCompiles) rulesAnswer {
		rules, err := LoadWorkspaceRules(t.Context(), repo.Root(), types.VCSOptions{})
		require.NoError(t, err)
		require.Nil(t, rules.CommandRule(), "the working tree drops the rule, so the approved one is pending")
		resolve := func(ctx context.Context) (ruleCall, error) {
			rule, err := rules.ApprovedCommandRule(ctx)
			if rule == nil {
				return nil, err
			}
			return func(ctx context.Context) (verdict.Verdict, error) {
				return rule(ctx, types.CommandRequest{Command: "touch notes.txt"}, hint.NewGate(t.TempDir(), "s"))
			}, err
		}
		// The resolve holds two shares of the deadline to the approved rule's one.
		ctx, cancel := context.WithTimeout(observability.WithProvider(t.Context(), provider), judgeReserve+share*3/2)
		defer cancel()
		return askWorkspaceRules(ctx, seamCommand, Dependencies{}, resolve, nil)
	}

	// What a load costs with the policy's compile kept, against one that compiles it. The
	// rest is what the module it imports declares, compiled on every load.
	cold, warm := &slowCompiles{}, &slowCompiles{}
	require.Nil(t, hook(cold).lapse)
	require.Nil(t, hook(warm).lapse)
	free := warm.phases.Load()
	require.Less(t, free, cold.phases.Load(), "the second load does not compile the policy")

	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	first := hook(&slowCompiles{free: free, slow: 2 * share})
	require.NotNil(t, first.lapse, "the cold compile runs past the hook's deadline")
	assert.Equal(t, rulesAnswer{
		answer:   verdict.Verdict{Decision: verdict.Deny, Reason: "committed"},
		by:       decidedByApproved,
		answered: []string{decidedByApproved},
	}, hook(&slowCompiles{free: free, slow: 2 * share}), "the next hook answers")
}

// The approved side runs what the committed revision holds however the working tree edits
// the policy: an edit is not found under the approved chunks' keys, and the chunks a
// working-tree load compiled, moved over the approved ones under the same names, do not
// verify there.
func TestApprovedCommandRuleIgnoresAWorkingTreeEditOfItsSources(t *testing.T) {
	testkit.Isolate(t)
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const rule = "import \"magus\";\n\nexport fun rule(req: CommandRequest) > GuardVerdict {\n    return magus\\guard.%s;\n}\n"
	repo := testkit.NewRepository(t, map[string]string{
		"magus.yaml":      "{}\n",
		"magusfile.buzz":  "import \"magus\";\nimport \"./lib/policy\" as policy;\n\nmagus\\guard.command(policy\\rule);\n",
		"lib/policy.buzz": fmt.Sprintf(rule, `deny("committed")`),
	})
	root := repo.Root()
	worktreeStore := filepath.Join(cache, "magus", "buzz-bytecode")
	approvedStore := filepath.Join(cache, "magus", "buzz-bytecode-approved")
	decide := func(rule workspace.CommandRule) verdict.Decision {
		t.Helper()
		require.NotNil(t, rule)
		got, err := rule(t.Context(), types.CommandRequest{Command: "ls"}, hint.NewGate(t.TempDir(), "s"))
		require.NoError(t, err)
		return got.Decision
	}
	judge := func(edit string) []verdict.Decision {
		t.Helper()
		repo.Write("lib/policy.buzz", fmt.Sprintf(rule, edit))
		rules, err := LoadWorkspaceRules(t.Context(), root, types.VCSOptions{})
		require.NoError(t, err)
		approved, err := rules.ApprovedCommandRule(t.Context())
		require.NoError(t, err)
		return []verdict.Decision{decide(rules.CommandRule()), decide(approved)}
	}

	assert.Equal(t, []verdict.Decision{verdict.Defer, verdict.Deny}, judge("defer()"))

	moved := 0
	require.NoError(t, filepath.WalkDir(worktreeStore, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(worktreeStore, path)
		require.NoError(t, err)
		dst := filepath.Join(approvedStore, rel)
		if _, err := os.Stat(dst); err == nil {
			moved++
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o700))
		return os.WriteFile(dst, data, 0o600)
	}))
	require.Positive(t, moved, "the unedited magusfile's working-tree chunk has the approved chunk's name")

	assert.Equal(t, []verdict.Decision{verdict.Advise, verdict.Deny}, judge(`advise("edited again")`))
}

// committedRules is a root magusfile that registers every function rule, each denying, for a
// working tree that drops or breaks them to leave the approved side pending.
const committedRules = `import "magus";

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    return magus\guard.deny("committed");
});

magus\guard.write(fun (req: WriteRequest) > GuardVerdict {
    return magus\guard.deny("committed");
});

magus\guard.spawn(fun (req: SpawnRequest) > GuardVerdict {
    return magus\guard.deny("committed");
});
`

// A hook judges one call, and the compiled rules' settings and every function rule read the
// approved sources: each read past the first answers from the first, so a slow status or
// load costs the judgment once and not once per rule. Whether the working tree loads or
// not, the reads after the first compile nothing.
// The first judgment writes the policy snapshot. The second, a hit,
// loads the approved sources on its first read.
func TestOneJudgmentResolvesTheApprovedSourcesOnce(t *testing.T) {
	for name, worktree := range map[string]string{
		"loaded":   "import \"magus\";\n",
		"unloaded": "import \"magus\";\n\nmagus\\guard.shell(\n",
	} {
		t.Run(name, func(t *testing.T) {
			testkit.Isolate(t)
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": committedRules})
			repo.Magusfile(worktree)

			judge := func() []int32 {
				compiles := &slowCompiles{}
				ctx := observability.WithProvider(t.Context(), compiles)
				deps, _ := NewDependencies(ctx, Wiring{Root: repo.Root()})
				var extra []int32
				mark := compiles.phases.Load()
				command, err := deps.ApprovedCommandRule(ctx)
				require.NoError(t, err)
				require.NotNil(t, command)
				got, err := command(ctx, types.CommandRequest{Command: "ls"}, hint.NewGate(t.TempDir(), "s"))
				require.NoError(t, err)
				require.Equal(t, verdict.Verdict{Decision: verdict.Deny, Reason: "committed"}, got)
				extra = append(extra, compiles.phases.Load()-mark)
				mark = compiles.phases.Load()
				write, err := deps.ApprovedWriteRule(ctx)
				require.NoError(t, err)
				require.NotNil(t, write)
				extra = append(extra, compiles.phases.Load()-mark)
				mark = compiles.phases.Load()
				spawn, err := deps.ApprovedSpawnRule(ctx)
				require.NoError(t, err)
				require.NotNil(t, spawn)
				return append(extra, compiles.phases.Load()-mark)
			}
			assert.Equal(t, []int32{0, 0, 0}, judge())
			assert.Equal(t, []int32{0, 0}, judge()[1:])
		})
	}
}

// A resolve that ran out of time is not the answer: the next read in the same judgment
// resolves again rather than reading "no rule" off a cancelled status.
func TestApprovedResolveUnderAnExpiredDeadlineIsNotKept(t *testing.T) {
	testkit.Isolate(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": committedRules})
	repo.Magusfile("import \"magus\";\n")
	rules, err := LoadWorkspaceRules(t.Context(), repo.Root(), types.VCSOptions{})
	require.NoError(t, err)

	expired, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = rules.ApprovedCommandRule(expired)
	rule, err := rules.ApprovedCommandRule(t.Context())
	require.NoError(t, err)
	require.NotNil(t, rule)
	got, err := rule(t.Context(), types.CommandRequest{Command: "ls"}, hint.NewGate(t.TempDir(), "s"))
	require.NoError(t, err)
	assert.Equal(t, verdict.Verdict{Decision: verdict.Deny, Reason: "committed"}, got)
}

// A pull request call that follows a cd is judged at the checkout it cds into, so the rule
// reads that tree's fragments and build rather than the session's own.
func TestCommandRuleSeesThePullRequestCallsCheckout(t *testing.T) {
	ctx, _ := spawnFixture(t)
	target := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(target, "magusfile.buzz"), nil, 0o644))
	probe := &commandRuleProbe{}
	line := fmt.Sprintf("cd %s && gh pr create --head topic --title t --body b", target)
	Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: line, Host: "claude-code"})
	require.Len(t, probe.asked, 1)
	asked := probe.asked[0]
	assert.Equal(t, []string{target, target}, []string{asked.Dir, asked.Workspace})

	probe = &commandRuleProbe{}
	Judge(ctx, Dependencies{CommandRule: probe.rule()}, Request{Input: "gh pr create --head topic --title t --body b", Host: "claude-code"})
	require.Len(t, probe.asked, 1)
	at := hookLocation(ctx, Dependencies{})
	assert.Equal(t, at.workspace, probe.asked[0].Workspace, "a call with no cd stays at the session's checkout")
}

// pushPlaced is the request the command rule is handed for line, run from main.
func pushPlaced(main, line string) types.CommandRequest {
	req := types.CommandRequest{Dir: main, Workspace: main}
	at := magusRepoAt
	at.workspace, at.dir = main, main
	placeMovedCall(&req, commandRuleInput{command: line, dialect: DialectBash}, at)
	return req
}

// A root session started in one checkout cds into a fork to push it. The rule
// reads the fork's commits, not the branch the host's checkout is on.
func TestTheRuleJudgesAPushInTheCheckoutTheLineEnters(t *testing.T) {
	main, own := t.TempDir(), t.TempDir()
	placeFile(t, own, "magus.yaml", "")
	req := pushPlaced(main, fmt.Sprintf("cd %s; git push -u origin HEAD:main-spell-charms", own))
	assert.Equal(t, types.CommandRequest{Dir: own, Workspace: own}, req)
}

func TestTheRuleJudgesAGitDashCPushInTheCheckoutItNames(t *testing.T) {
	main, own := t.TempDir(), t.TempDir()
	placeFile(t, own, "magus.yaml", "")
	assert.Equal(t, own, pushPlaced(main, fmt.Sprintf("git -C %s push origin HEAD:topic", own)).Dir)
}

func TestTheRuleJudgesAnHgPushInTheRepositoryItNames(t *testing.T) {
	main, own := t.TempDir(), t.TempDir()
	placeFile(t, own, "magus.yaml", "")
	assert.Equal(t, own, pushPlaced(main, fmt.Sprintf("hg -R %s push -B topic", own)).Dir)
}

func TestTheRuleJudgesAJjPushInTheRepositoryItNames(t *testing.T) {
	main, own := t.TempDir(), t.TempDir()
	placeFile(t, own, "magus.yaml", "")
	assert.Equal(t, own, pushPlaced(main, fmt.Sprintf("jj -R %s git push -b topic", own)).Dir)
}

// The push and the pull request after it share one site, entered once. gh
// does not apply the relative cd a second time.
func TestTheRuleJudgesARelativeCdPushBesideAPullRequestOnce(t *testing.T) {
	main := t.TempDir()
	placeFile(t, main, "fix/magus.yaml", "")
	req := pushPlaced(main, `cd fix && git push -u origin HEAD:topic && gh pr create --title "add a topic" --body x`)
	assert.Equal(t, types.CommandRequest{Dir: filepath.Join(main, "fix"), Workspace: main}, req, "fix is inside the hook's own workspace")
}

func TestTheRuleStaysPutForAPushWithNoCd(t *testing.T) {
	main := t.TempDir()
	assert.Equal(t, main, pushPlaced(main, "git push -u origin HEAD:topic").Dir)
}

func TestTheRuleStaysPutForAPushAfterACdTheShellResolves(t *testing.T) {
	main := t.TempDir()
	assert.Equal(t, main, pushPlaced(main, `cd "$CHECKOUT" && git push -u origin HEAD:topic`).Dir)
}

func TestNoCommandRuleReadsNoPushedRevision(t *testing.T) {
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	driver := typestest.NewMockVCSDriver(t)
	driver.EXPECT().Name().Return("git").Maybe()
	driver.EXPECT().Base().Return("main").Maybe()
	at := location{dir: repo.Root(), workspace: repo.Root()}

	got, _ := gradeWorkspaceCommand(t.Context(), Dependencies{VCS: types.VCSOptions{Driver: driver}},
		verdict.Judgment{Decision: verdict.Defer}, commandRuleInput{command: "git push", dialect: DialectBash}, hookAttribution{}, at)
	assert.Equal(t, verdict.Defer, got.Decision)
	driver.AssertNotCalled(t, "FindCommit", mock.Anything, mock.Anything, mock.Anything)
}

func TestCommandRuleIsHandedThePush(t *testing.T) {
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	probe := &commandRuleProbe{}
	at := location{dir: repo.Root(), workspace: repo.Root()}

	gradeWorkspaceCommand(t.Context(), Dependencies{CommandRule: probe.rule()},
		verdict.Judgment{Decision: verdict.Defer}, commandRuleInput{command: "git push", dialect: DialectBash}, hookAttribution{}, at)
	require.Len(t, probe.asked, 1)
	require.NotNil(t, probe.asked[0].Push)
	assert.Equal(t, repo.Head(), probe.asked[0].Push.Revision)
}

func TestCommandRuleCanCallTheUnverifiedReader(t *testing.T) {
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{"a.txt": "a\n"})
	pinned := false
	deps := Dependencies{CommandRule: func(ctx context.Context, _ types.CommandRequest, _ hint.Gate) (verdict.Verdict, error) {
		_, pinned = coverage.PinnedReader(ctx)
		return verdict.Verdict{}, nil
	}}
	at := location{dir: repo.Root(), workspace: repo.Root()}

	gradeWorkspaceCommand(t.Context(), deps, verdict.Judgment{Decision: verdict.Defer},
		commandRuleInput{command: "ls", dialect: DialectBash}, hookAttribution{}, at)
	assert.True(t, pinned)
}

// OtherRepositoryPullRequestSuite opens pull requests from a session of one repository. Its
// rule denies every pull request but one another repository's rule judges.
type OtherRepositoryPullRequestSuite struct {
	suite.Suite
	ours, theirs *testkit.Repo
}

func TestOtherRepositoryPullRequestSuite(t *testing.T) {
	suite.Run(t, new(OtherRepositoryPullRequestSuite))
}

const (
	oursMagusfile = `import "magus";

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    if (req.otherWorkspace == "") {
        return magus\guard.deny("ours");
    }
    return magus\guard.defer();
});
`
	theirsMagusfile = `import "magus";

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    if (req.command.indexOf("Update") == null) {
        return magus\guard.deny("theirs wants an update");
    }
    return magus\guard.defer();
});
`
)

func (s *OtherRepositoryPullRequestSuite) SetupTest() {
	testkit.Isolate(s.T())
	s.ours = s.clone("ours", oursMagusfile)
	s.theirs = s.clone("theirs", theirsMagusfile)
}

func (s *OtherRepositoryPullRequestSuite) clone(name, magusfile string) *testkit.Repo {
	repo := testkit.NewRepository(s.T(), map[string]string{".gitignore": ".magus/\n", "magus.yaml": "{}\n", "magusfile.buzz": magusfile})
	repo.Git("remote", "add", "origin", fmt.Sprintf("git@github.com:example/%s.git", name))
	return repo
}

func (s *OtherRepositoryPullRequestSuite) judge(line string) verdict.Judgment {
	root := s.ours.Root()
	cacheDir := func(of string) (string, error) { return filepath.Join(cmp.Or(of, root), ".magus"), nil }
	deps, _ := NewDependencies(s.T().Context(), Wiring{Root: root, CacheDir: cacheDir})
	ctx := withSecrets(WithLocation(s.T().Context(), filepath.Join(root, ".magus"), root, root))
	got, _ := gradeWorkspaceCommand(ctx, deps, verdict.Judgment{Decision: verdict.Defer}, commandRuleInput{command: line, dialect: DialectBash},
		hookAttribution{Host: "claude-code", Session: "s"}, hookLocation(ctx, deps))
	return got
}

func (s *OtherRepositoryPullRequestSuite) opens(title string) string {
	return fmt.Sprintf("cd %s && gh pr create --repo example/theirs --title %q --body b", s.theirs.Root(), title)
}

func (s *OtherRepositoryPullRequestSuite) TestItsOwnPolicyAdmitsIt() {
	s.Equal(verdict.Defer, s.judge(s.opens("Update it")).Decision)
}

func (s *OtherRepositoryPullRequestSuite) TestItsOwnPolicyRefusesIt() {
	s.Equal(verdict.Judgment{
		Decision: verdict.Deny,
		Reason:   fmt.Sprintf("the policy of %s refuses this pull request: theirs wants an update", s.theirs.Root()),
		Rule:     "workspace:command",
	}, s.judge(s.opens("Fix it")))
}

func (s *OtherRepositoryPullRequestSuite) TestAPolicyThatDoesNotLoadRefusesItNamingWhy() {
	s.theirs.Commit("break", map[string]string{"magusfile.buzz": "import \"gone\";\n"})
	got := s.judge(s.opens("Update it"))
	s.Equal(verdict.Deny, got.Decision)
	s.Contains(got.Reason, fmt.Sprintf("the policy of %s refuses", s.theirs.Root()))
	s.Contains(got.Reason, `import "gone": module not found`)
}

func (s *OtherRepositoryPullRequestSuite) TestARepositoryWithNoPolicyAdmitsIt() {
	s.theirs.Commit("drop", map[string]string{"magusfile.buzz": "import \"magus\";\n"})
	s.Equal(verdict.Defer, s.judge(s.opens("Fix it")).Decision)
}

func (s *OtherRepositoryPullRequestSuite) TestLoadingItLeavesTheSessionsPendingSnapshotAlone() {
	slot := &snapshotWrite{}
	ctx := context.WithValue(s.T().Context(), snapshotWriteKey{}, slot)
	deps, _ := NewDependencies(ctx, Wiring{Root: s.ours.Root(), CacheDir: func(root string) (string, error) {
		return filepath.Join(root, ".magus"), nil
	}})
	slot.write = nil
	s.Require().NotNil(deps.RulesOf(ctx, s.theirs.Root()).CommandRule)
	s.Nil(slot.write)
	s.Equal(filepath.Join(s.ours.Root(), ".magus"), slot.cacheDir)
}

func (s *OtherRepositoryPullRequestSuite) TestALineMagusCannotPlaceThereStaysWithTheSessionsPolicy() {
	cd := fmt.Sprintf("cd %s && ", s.theirs.Root())
	back := fmt.Sprintf("cd %s && gh pr create --repo example/ours --title Update --body b", s.ours.Root())
	for name, line := range map[string]string{
		"no --repo":                     cd + "gh pr create --title Update --body b",
		"the session's repository":      cd + "gh pr create --repo example/ours --title Update --body b",
		"the last --repo wins":          cd + "gh pr create --repo example/theirs -R example/ours --title Update --body b",
		"a variable for --repo":         cd + `gh pr create --repo "$REPO" --title Update --body b`,
		"a pull request named by URL":   cd + "gh pr edit https://github.com/example/ours/pull/3 --repo example/theirs --title Update",
		"a label that reads as --repo":  cd + "gh pr edit 3 --add-label --repo=example/theirs --title Update",
		"not from its checkout":         "gh pr create --repo example/theirs --title Update --body b",
		"one of ours after it":          fmt.Sprintf("%s && %s", s.opens("Update"), back),
		"one of ours in a substitution": fmt.Sprintf("%s && echo $(%s)", s.opens("Update"), back),
	} {
		s.Equal("ours", s.judge(line).Reason, name)
	}
}
