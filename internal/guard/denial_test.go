package guard

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// TestRepeatedDenyIsKeptPerCaller pins who a deny's full text is spent on: the installed
// hook that called, named by host and transport, inside one session. The session id alone
// shortened a rule for a second hook form that had never been told it, and let two hosts
// that happen to present the same id spend each other's firings.
func TestRepeatedDenyIsKeptPerCaller(t *testing.T) {
	testkit.Isolate(t)
	root := t.TempDir()
	ctx := WithLocation(withSecrets(t.Context()), t.TempDir(), root, root)
	const session = "8f2c6a1e-3b7d-4c55-9e0a-5d1f2b9c7e41"
	judge := func(host, transport, input string) string {
		v := Judge(ctx, strict(testDependencies()), Request{Input: input, Host: host, Form: transport})
		require.Equal(t, verdict.Deny, v.Decision, "%s/%s", host, transport)
		return v.Reason
	}
	short := func(reason string) bool { return strings.HasPrefix(reason, "denied again [whole-tree]: ") }

	event := fmt.Sprintf("{\"session_id\":\"%s\",\"prompt_id\":\"550e8400-e29b-41d4-a716-446655440000\",\"transcript_path\":\"/Users/dev/.claude/projects/-Users-dev-repo/%s.jsonl\",\"cwd\":\"/Users/dev/repo\",\"permission_mode\":\"default\",\"hook_event_name\":\"PreToolUse\",\"tool_name\":\"Bash\",\"tool_input\":{\"command\":\"%s\",\"description\":\"Stash local changes\",\"timeout\":120000,\"run_in_background\":false},\"tool_use_id\":\"toolu_01ABC123\"}", session, session, "git stash")
	assert.False(t, short(judge("claude-code", "sh", event)), "the first firing is in full")
	assert.True(t, short(judge("claude-code", "sh", event)), "the same caller gets the short repeat")
	assert.False(t, short(judge("claude-code", "buzz", event)),
		"the Buzz form in the same session is another caller and has not been told")
	assert.True(t, short(judge("claude-code", "buzz", event)))

	// Codex reports session_id in the same field: https://learn.chatgpt.com/docs/hooks
	codex := `{"session_id":"` + session + `","turn_id":"turn-1","hook_event_name":"PreToolUse",` +
		`"tool_name":"Bash","tool_use_id":"call_7","tool_input":{"command":"git stash"},` +
		`"permission_mode":"default","cwd":"/Users/dev/repo","model":"gpt-5-codex"}`
	assert.False(t, short(judge("codex", "sh", codex)),
		"another host presenting the same session id shares no markers")
}

// TestSessionFactsAreSharedAcrossTransports pins the other half of the split: a skill load
// is a fact about the session, not text a caller was shown. A session whose Skill matcher
// runs the Buzz port and whose Task matcher runs the sh copy has read the brief once, and
// a spawn through either form must see it.
func TestSessionFactsAreSharedAcrossTransports(t *testing.T) {
	testkit.Isolate(t)
	root := t.TempDir()
	ctx := WithLocation(withSecrets(t.Context()), t.TempDir(), root, root)
	const session = "8f2c6a1e-3b7d-4c55-9e0a-5d1f2b9c7e41"
	head := `{"session_id":"` + session + `","transcript_path":"/Users/dev/.claude/projects/-Users-dev-repo/` +
		session + `.jsonl","cwd":"/Users/dev/repo","permission_mode":"default","hook_event_name":"PreToolUse",`
	skill := fmt.Sprintf("%s\"tool_name\":\"Skill\",\"tool_input\":{\"skill\":\"%s\"},\"tool_use_id\":\"toolu_01\"}", head, multiAgentSkill.String())
	spawn := fmt.Sprintf("%s\"tool_name\":\"Task\",\"tool_input\":{\"description\":\"Audit the store\",\"prompt\":\"Audit internal/job\",\"subagent_type\":\"general-purpose\"},\"tool_use_id\":\"toolu_02\"}", head)
	judge := func(transport, event string) verdict.Judgment {
		return Judge(ctx, strict(testDependencies()), Request{Input: event, Host: "claude-code", Form: transport, ObservesSkillLoads: true})
	}

	require.Equal(t, verdict.Deny, judge("sh", spawn).Decision, "fixture: an unbriefed spawn is denied")
	require.Equal(t, verdict.Defer, judge("buzz", skill).Decision)
	assert.NotEqual(t, verdict.Deny, judge("sh", spawn).Decision, "the load reported by the Buzz form clears the sh form's spawn")

	codex := hookAttribution{Host: "codex", Form: "sh", Session: session}
	assert.NotEqual(t, hookAttribution{Host: "claude-code", Session: session}.factsKey(), codex.factsKey(),
		"facts stay per host: another host presenting the same id has not read the brief")
	assert.Equal(t, "codex/"+session, codex.factsKey())
}

// TestCallerKeyEscapesTheDelimiter pins that the key cannot be forged by a part that
// carries the delimiter: without escaping, host "a/b" in transport "c" and host "a" in
// transport "b/c" would name the same caller.
func TestCallerKeyEscapesTheDelimiter(t *testing.T) {
	assert.Equal(t, "claude-code/sh/s1", hookAttribution{Host: "claude-code", Form: "sh", Session: "s1"}.callerKey())
	assert.Equal(t, "claude-code//s1", hookAttribution{Host: "claude-code", Session: " s1 "}.callerKey(),
		"a form that declares no transport is still keyed on host and session")
	assert.Empty(t, hookAttribution{Host: "claude-code", Form: "sh"}.callerKey(),
		"no session keys nothing, so the gate falls back to its anonymous window")

	forged := hookAttribution{Host: "a/b", Form: "c", Session: "s"}.callerKey()
	honest := hookAttribution{Host: "a", Form: "b/c", Session: "s"}.callerKey()
	assert.NotEqual(t, forged, honest)
	assert.Equal(t, "a%2Fb/c/s", forged)
	assert.Equal(t, "a%2Fb/s", hookAttribution{Host: "a/b", Form: "c", Session: "s"}.factsKey())
	assert.NotEqual(t,
		hookAttribution{Host: "a%2Fb", Form: "c", Session: "s"}.callerKey(), forged,
		"an already escaped part does not collide with the raw delimiter")
}

// TestShapeDenyFallsBackToTheFullReason pins every arm that must never shorten: a repeat
// with nowhere to store the verdict would cite a ref that resolves to nothing, and a rule
// the catalog does not list has no summary line or page to cite.
func TestShapeDenyFallsBackToTheFullReason(t *testing.T) {
	const see = "\nsee: " + ruleDocsBase + "whole-tree/"
	const note = "\nnothing ran (2 commands)"

	noStore := hint.NewGate("", "s1")
	for range 2 {
		got, ref, served := shapeDeny(withSecrets(t.Context()), noStore, string(denyRuleWholeTree), "verdict.", "rationale.", note, nil, false, deniedCall{})
		assert.Equal(t, "verdict."+note+"\nrationale."+see, got, "without a cache dir every firing speaks in full")
		assert.Empty(t, ref)
		assert.Nil(t, served)
	}
	got, ref, _ := shapeDeny(withSecrets(t.Context()), noStore, string(denyRuleWholeTree), "verdict.", "rationale.", note, nil, true, deniedCall{})
	assert.Equal(t, "verdict."+note, got, "a preview shows what the call would, less the ref it stores nothing under")
	assert.Empty(t, ref)

	gate := hint.NewGate(t.TempDir(), "s1")
	remedy := []types.NextStep{hint.NextForDenyRemedy("whole-tree", []string{"magus", "status"}, "reads it.")}
	for _, rule := range []string{"a-workspace-rule", string(advisoryPushGate), workspaceCommandRule, workspaceWriteRule, workspaceSpawnRule} {
		for range 2 {
			got, ref, served := shapeDeny(withSecrets(t.Context()), gate, rule, "verdict.", "rationale.", note, remedy, false, deniedCall{})
			assert.Equal(t, "verdict.\nrationale.", got, "%s is not a catalogued deny, so its reason is untouched", rule)
			assert.Empty(t, ref)
			assert.Nil(t, served, "a rule with no page serves nothing")
		}
	}

	got, ref, _ = shapeDeny(withSecrets(t.Context()), gate, string(denyRuleWholeTree), "verdict."+note, "", note, nil, false, deniedCall{})
	require.NotEmpty(t, ref)
	assert.Equal(t, fmt.Sprintf(`verdict.%s
details: %s`, note, hint.NextForDenial(ref).Run), got, "a reason already carrying the note does not repeat it")
}

// TestShapeDenyKeepsTheRationaleInTheStoredVerdict pins the inline contract: the verdict,
// the nothing-ran note, at most one next command and the ref. The rationale, every next
// with its why, and the rule's page live only in the stored verdict. A reason worded as
// one string is split at its first line.
func TestShapeDenyKeepsTheRationaleInTheStoredVerdict(t *testing.T) {
	const see = "\nsee: " + ruleDocsBase + "whole-tree/"
	const note = "\nnothing ran (2 commands)"
	cacheDir := t.TempDir()
	remedy := []types.NextStep{
		hint.NextForDenyRemedy(string(denyRuleWholeTree), []string{"magus", "status"}, "reads it."),
		hint.NextForDenyRemedy(string(denyRuleWholeTree), []string{"magus", "vcs", "add"}, "stages it."),
	}

	for _, tc := range []struct{ name, reason, why string }{
		{"a Why field", "verdict.", "first reason.\nsecond reason."},
		{"one string", "verdict.\nfirst reason.\nsecond reason.", ""},
	} {
		got, ref, served := shapeDeny(withSecrets(t.Context()), hint.NewGate(cacheDir, tc.name), string(denyRuleWholeTree), tc.reason, tc.why, note, remedy, false, deniedCall{})
		require.NotEmpty(t, ref, tc.name)
		assert.Equal(t, fmt.Sprintf(`verdict.%s
next:
  %s
details: %s`, note, remedy[0].Run, hint.NextForDenial(ref).Run), got, tc.name)
		stored, err := loggedPayload(cacheDir, ref)
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf(`verdict.%s
first reason.
second reason.
next:
  %s
      reads it.
  %s
      stages it.%s`, note, remedy[0].Run, remedy[1].Run, see), string(stored), tc.name)
		assert.Equal(t, remedy, served, "every next is served, so each is pre-authorized")
	}
}

// TestShapeDenyShowsEveryLineOfAVerdictWithAWhy pins the split a rule controls: with Why
// set, the whole Deny is shown, which is how a search denial keeps the graph's answer
// beside its verdict instead of behind the ref.
func TestShapeDenyShowsEveryLineOfAVerdictWithAWhy(t *testing.T) {
	cacheDir := t.TempDir()
	got, ref, _ := shapeDeny(withSecrets(t.Context()), hint.NewGate(cacheDir, "s1"), string(denyRuleSymbolSearch),
		"verdict.\nIts answer (1 result):\n  a.go", "the reason.", "", nil, false, deniedCall{})
	require.NotEmpty(t, ref)
	assert.Equal(t, "verdict.\nIts answer (1 result):\n  a.go\ndetails: "+hint.NextForDenial(ref).Run, got)
}

// TestShapeDenyServesTheRemedyOnEveryFiring pins the layout a remedy adds and that it is
// journaled, which is what pre-authorizes it: its command inline on every firing, and its
// why only in the stored verdict. Both firings cite the full-verdict ref, and it resolves.
func TestShapeDenyServesTheRemedyOnEveryFiring(t *testing.T) {
	const see = "\nsee: " + ruleDocsBase + "output-pipe/"
	cacheDir := t.TempDir()
	gate := hint.NewGate(cacheDir, "s1")
	remedy := []types.NextStep{hint.NextForDenyRemedy(string(denyRuleOutputPipe),
		[]string{"./magus", "run", "go-build", ".", "-s"}, "-s stays quiet until something fails.")}

	full := "one line.\nnext:\n  ./magus run go-build . -s\n      -s stays quiet until something fails."
	got, ref, served := shapeDeny(withSecrets(t.Context()), gate, string(denyRuleOutputPipe), "one line.", "", "", remedy, false, deniedCall{})
	require.NotEmpty(t, ref, "the first firing stores its verdict too")
	assert.Equal(t, "one line.\nnext:\n  ./magus run go-build . -s\ndetails: "+hint.NextForDenial(ref).Run, got)
	stored, err := loggedPayload(cacheDir, ref)
	require.NoError(t, err)
	assert.Equal(t, full+see, string(stored))
	assert.Equal(t, remedy, served)
	assert.Equal(t, "deny-output-pipe", servedNextPreauthorizes(gate, "./magus run go-build . -s"))

	got, ref, served = shapeDeny(withSecrets(t.Context()), gate, string(denyRuleOutputPipe), "one line.", "", "", remedy, false, deniedCall{})
	require.NotEmpty(t, ref)
	doc, _ := Rule(string(denyRuleOutputPipe))
	assert.Equal(t, fmt.Sprintf(`denied again [output-pipe]: %s
next:
  ./magus run go-build . -s
details: %s`, doc.Catches, hint.NextForDenial(ref).Run), got)
	assert.Equal(t, remedy, served)
	assert.Equal(t, "deny-verdict", servedNextPreauthorizes(gate, hint.NextForDenial(ref).Run))
}

// A catalogued rule that refuses for a second reason says that reason in full: its
// Catches line summarizes the first, and would misname the second.
func TestShapeDenyRepeatsOnlyTheSameReason(t *testing.T) {
	gate := hint.NewGate(t.TempDir(), "s1")
	rule := string(denyRuleSpawnNamesModel)
	deny := func(reason string) string {
		got, _, _ := shapeDeny(withSecrets(t.Context()), gate, rule, reason, "", "", nil, false, deniedCall{})
		return got
	}
	again := fmt.Sprintf("denied again [%s]: ", rule)

	assert.False(t, strings.HasPrefix(deny("this spawn names no model."), again))
	assert.False(t, strings.HasPrefix(deny("this spawn runs opus, at the wrong tier."), again),
		"another reason from the same rule is not a repeat")
	assert.True(t, strings.HasPrefix(deny("this spawn names no model."), again), "the same reason is")
}

// One verdict for two calls is stored under two refs and never worded as a repeat.
func TestShapeDenyKeysTheVerdictOnTheCall(t *testing.T) {
	gate := hint.NewGate(t.TempDir(), "s1")
	rule := string(denyRuleWholeTree)
	deny := func(call deniedCall) (string, string) {
		got, ref, _ := shapeDeny(withSecrets(t.Context()), gate, rule, "verdict.", "", "", nil, false, call)
		return got, ref
	}
	again := fmt.Sprintf("denied again [%s]: ", rule)

	_, first := deny(deniedCall{command: "git push", commit: "aaa"})
	got, otherCommit := deny(deniedCall{command: "git push", commit: "bbb"})
	assert.NotEqual(t, first, otherCommit)
	assert.False(t, strings.HasPrefix(got, again), "another commit is no repeat")
	got, otherCommand := deny(deniedCall{command: "gh pr create", commit: "bbb"})
	assert.NotEqual(t, otherCommit, otherCommand)
	assert.False(t, strings.HasPrefix(got, again), "another command is no repeat")
	got, same := deny(deniedCall{command: "git push", commit: "bbb"})
	assert.Equal(t, otherCommit, same)
	assert.True(t, strings.HasPrefix(got, again), "the same call is")
}

// The glue reads a stale-binary deny's first line into its fallback trail, so every
// firing keeps the cause and its repair.
func TestShapeDenyNeverShortensAStaleBinaryDeny(t *testing.T) {
	gate := hint.NewGate(t.TempDir(), "s1")
	const say = "./magus was built from another contract; relink it with `go build -o magus ./cmd/magus`."
	for range 2 {
		got, _, _ := shapeDeny(withSecrets(t.Context()), gate, string(denyRuleStaleBinary), say, "the rationale.", "", nil, false, deniedCall{})
		assert.True(t, strings.HasPrefix(got, say), got)
	}
}

// Each agent of a session reads a deny in full once. A repeat with no remedy keeps
// the command its verdict words.
func TestShapeDenySpeaksInFullToEachAgent(t *testing.T) {
	cacheDir := t.TempDir()
	parent := hookAttribution{Host: "claude-code", Form: "buzz", Session: "s1"}
	child := parent
	child.Agent = "a1"
	assert.Equal(t, parent.callerKey(), parent.readerKey())
	assert.Equal(t, parent.callerKey()+"/agent/a1", child.readerKey())

	rule := string(denyRuleWholeTree)
	const say = "this destroys uncommitted work: `git stash` it first."
	deny := func(who hookAttribution) string {
		got, _, _ := shapeDeny(withSecrets(t.Context()), hint.NewGate(cacheDir, who.readerKey()), rule, say, "the rationale.", "", nil, false, deniedCall{})
		return got
	}
	assert.True(t, strings.HasPrefix(deny(parent), say))
	assert.True(t, strings.HasPrefix(deny(child), say), "the child has not read the parent's firing")
	again := deny(child)
	assert.True(t, strings.HasPrefix(again, fmt.Sprintf("denied again [%s]: %s", rule, say)), again)
}

// TestWholeTreeStoresTheBackendsScratchCheckout pins the scratch checkout a whole-tree deny
// names for its backend. It sits in the stored verdict, and an hg or jj user is never told
// to add a git worktree, which they cannot follow.
func TestWholeTreeStoresTheBackendsScratchCheckout(t *testing.T) {
	for command, want := range map[string]string{
		"hg purge":         "a throwaway clone",
		"jj abandon":       "a throwaway clone",
		"git reset --hard": "a throwaway `git worktree add`",
	} {
		v := Evaluate(withSecrets(t.Context()), strict(testDependencies()), command)
		require.Equal(t, denyRuleWholeTree, v.Rule.Name, command)
		cacheDir := t.TempDir()
		shown, _, _ := shapeDeny(withSecrets(t.Context()), hint.NewGate(cacheDir, "s1"), v.RuleName(), v.Deny, v.Why, "", nil, false, deniedCall{})
		stored := storedVerdict(t, cacheDir, shown)
		assert.Contains(t, shown, "destroys uncommitted work", command)
		assert.NotContains(t, shown, "throwaway", "the scratch checkout is rationale: %s", command)
		assert.Contains(t, stored, want, command)
		if !strings.HasPrefix(command, "git ") {
			assert.NotContains(t, stored, "git worktree add", command)
		}
	}
}

// TestShapeAdvisoryStoresTheRationale pins an advisory's two forms: its verdict inline with
// the ref, and the rationale and the rule's page behind that ref. An advisory with nothing
// stored behind it, a brief or a joined notice with no rationale, prints as it is.
func TestShapeAdvisoryStoresTheRationale(t *testing.T) {
	const see = "\nsee: " + ruleDocsBase + "push-gate/"
	cacheDir := t.TempDir()
	gate := hint.NewGate(cacheDir, "s1")
	whys := map[string]string{"run the gate.": "it reaches every project."}

	got, ref := shapeAdvice(withSecrets(t.Context()), gate, string(advisoryPushGate), "run the gate.\n\nan aside.", whys, false)
	require.NotEmpty(t, ref)
	assert.Equal(t, "run the gate.\n\nan aside.\ndetails: "+hint.NextForDenial(ref).Run, got)
	stored, err := loggedPayload(cacheDir, ref)
	require.NoError(t, err)
	assert.Equal(t, "run the gate.\nit reaches every project.\n\nan aside."+see, string(stored))
	assert.Equal(t, adviceVerdictID, servedNextPreauthorizes(gate, hint.NextForDenial(ref).Run))

	got, ref = shapeAdvice(withSecrets(t.Context()), gate, string(advisoryPushGate), "a brief.", whys, false)
	assert.Equal(t, "a brief.", got, "no rationale, nothing to store")
	assert.Empty(t, ref)

	got, ref = shapeAdvice(withSecrets(t.Context()), gate, string(advisoryPushGate), "run the gate.", whys, true)
	assert.Equal(t, "run the gate.", got, "a preview stores nothing, so it cites nothing")
	assert.Empty(t, ref)

	got, ref = shapeAdvice(withSecrets(t.Context()), hint.Gate{}, string(advisoryPushGate), "run the gate.", whys, false)
	assert.Equal(t, "run the gate.\nit reaches every project."+see, got, "with nowhere to store it, the advisory speaks in full")
	assert.Empty(t, ref)
}

// A verdict a hook stores from a linked worktree is stored in the primary checkout too,
// which `magus query output` searches from every checkout of the repository.
func TestStoreVerdictReachesThePrimaryCheckout(t *testing.T) {
	r := newWorktreeRepository(t)
	session := r.add("session")
	cacheDir := filepath.Join(session, ".magus")

	primary, ok := primaryCacheDir(cacheDir)
	require.True(t, ok)
	assert.Equal(t, filepath.Join(canonicalPath(r.main), ".magus"), primary)

	ref := storeVerdict(withSecrets(t.Context()), cacheDir, "denied: a verdict")
	require.NotEmpty(t, ref)
	for _, dir := range []string{cacheDir, primary} {
		got, err := loggedPayload(dir, ref)
		require.NoError(t, err, dir)
		assert.Equal(t, "denied: a verdict", string(got))
	}

	_, ok = primaryCacheDir(filepath.Join(r.main, ".magus"))
	assert.False(t, ok, "the primary checkout is its own")
	_, ok = primaryCacheDir(t.TempDir())
	assert.False(t, ok, "a cache dir in no checkout")
}

// DenialRouteSuite pins two denials that left an agent with no next step: a
// lease list printed whole, and a dry run no command provides.
type DenialRouteSuite struct{ suite.Suite }

func TestDenialRouteSuite(t *testing.T) { suite.Run(t, new(DenialRouteSuite)) }

func (s *DenialRouteSuite) TestALongLeaseNamesItsNearestPathsAndCountsTheRest() {
	paths := []string{"docs/a.md", "docs/b.md", "internal/job/fork.go", "internal/job/fork_test.go", "internal/job/wait.go"}
	for i := range 40 {
		paths = append(paths, fmt.Sprintf("libs/x/f%d.go", i))
	}
	got := nearestWritePaths(job.Job{ID: "big", Paths: job.Paths{Write: paths}}, "internal/job/exit.go")
	s.Equal("internal/job/fork.go, internal/job/fork_test.go, internal/job/wait.go and 42 more; `magus describe job big` lists them", got)
}

func (s *DenialRouteSuite) TestAShortLeaseIsNamedWhole() {
	s.Equal("a.go, b.go", nearestWritePaths(job.Job{ID: "small", Paths: job.Paths{Write: []string{"a.go", "b.go"}}}, "c.go"))
}

func (s *DenialRouteSuite) TestAContractPickNamesTheForkThatLandsIt() {
	root, _, decls, _ := contractCheckout(s.T())
	got := denyContractPick(context.Background(), Dependencies{}, location{workspace: root, dir: root}, "git cherry-pick "+decls, DialectBash)
	s.Contains(got, "job fork <integration> --checkout <dir>")
	s.NotContains(got, "dry run")
}

// ClockDeniedSuite pins which denies are worded as a repeat.
type ClockDeniedSuite struct{ suite.Suite }

func TestClockDeniedSuite(t *testing.T) { suite.Run(t, new(ClockDeniedSuite)) }

// A deny the clock or an unfinished read caused judged nothing, so its retry is no repeat,
// whichever rule refused.
func (s *ClockDeniedSuite) TestADenyThatJudgedNothingIsNeverARepeat() {
	gate := hint.NewGate(s.T().TempDir(), "clock")
	call := deniedCall{command: "git push origin HEAD:topic", commit: "aaa"}
	lapsed := &phaseLog{}
	lapsed.markLapseDenied()
	unread := &phaseLog{}
	unread.markUnread()
	for _, log := range []*phaseLog{lapsed, unread} {
		ctx := context.WithValue(withSecrets(s.T().Context()), phaseLogKey{}, log)
		for range 2 {
			got, _, _ := shapeDeny(ctx, gate, string(denyRuleWholeTree), "verdict.", "", "", nil, false, call)
			s.NotContains(got, "denied again")
		}
	}
	got, _, _ := shapeDeny(withSecrets(s.T().Context()), gate, string(denyRuleWholeTree), "verdict.", "", "", nil, false, call)
	s.NotContains(got, "denied again", "neither set a marker for the judged deny after it")
	got, _, _ = shapeDeny(withSecrets(s.T().Context()), gate, string(denyRuleWholeTree), "verdict.", "", "", nil, false, call)
	s.Contains(got, "denied again", "a judged deny repeats")
}

func (s *ClockDeniedSuite) TestAnUnfinishedJudgmentIsNeverARepeat() {
	gate := hint.NewGate(s.T().TempDir(), "unfinished")
	for range 2 {
		got, _, _ := shapeDeny(withSecrets(s.T().Context()), gate, string(advisoryUnfinished), "Not judged.", "", "", nil, false, deniedCall{command: "git push", commit: "aaa"})
		s.NotContains(got, "denied again")
	}
}

// The same line in another checkout is another call.
func TestShapeDenyKeysTheVerdictOnTheCheckout(t *testing.T) {
	gate := hint.NewGate(t.TempDir(), "checkout")
	here := deniedCall{command: "git push origin HEAD:topic", checkout: "/a", commit: "aaa"}
	there := deniedCall{command: here.command, checkout: "/b", commit: here.commit}
	_, _, _ = shapeDeny(withSecrets(t.Context()), gate, string(denyRuleWholeTree), "verdict.", "", "", nil, false, here)
	got, _, _ := shapeDeny(withSecrets(t.Context()), gate, string(denyRuleWholeTree), "verdict.", "", "", nil, false, there)
	assert.NotContains(t, got, "denied again")
	got, _, _ = shapeDeny(withSecrets(t.Context()), gate, string(denyRuleWholeTree), "verdict.", "", "", nil, false, here)
	assert.Contains(t, got, "denied again")
}

func TestALapseDenyIsNeverWordedAsARepeat(t *testing.T) {
	gate := hint.NewGate(t.TempDir(), "lapse")
	const reason = "the guard did not finish reading this workspace's target policies."
	for range 3 {
		got, _, _ := shapeDeny(withSecrets(t.Context()), gate, string(advisoryUnfinished), reason, "", "", nil, false, deniedCall{})
		assert.Equal(t, reason, got)
		assert.NotContains(t, got, "denied again")
	}
}
