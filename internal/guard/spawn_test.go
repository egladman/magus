package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	// The interpreter a real magusfile load needs, which cmd/magus links in production.
	"github.com/egladman/magus/internal/fixture"
	_ "github.com/egladman/magus/internal/interp/bindings"
	_ "github.com/egladman/magus/internal/interp/engine/buzz"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// TestSpawnRequiresTheMultiAgentBrief pins the one thing this rule may read. It asks
// whether a marker exists, never what the prompt says, because Evaluate hands it spawns
// whose prose deliberately goes unjudged.
func TestSpawnRequiresTheMultiAgentBrief(t *testing.T) {
	t.Parallel()

	t.Run("the first spawn of a session is denied and names the skill", func(t *testing.T) {
		g := hint.NewGate(t.TempDir(), "session-a")
		reason := denySpawnWithoutBrief(g, true, "")
		require.NotEmpty(t, reason)
		assert.Contains(t, reason, "load Skill(magus-multi-agent)")
	})

	t.Run("loading the skill clears it for the rest of the session", func(t *testing.T) {
		g := hint.NewGate(t.TempDir(), "session-b")
		require.True(t, recordSkillLoad(g, multiAgentSkill.String()))
		assert.Empty(t, denySpawnWithoutBrief(g, true, ""))
	})

	t.Run("a different skill does not clear it", func(t *testing.T) {
		g := hint.NewGate(t.TempDir(), "session-c")
		recordSkillLoad(g, "magus-run")
		assert.NotEmpty(t, denySpawnWithoutBrief(g, true, ""),
			"any skill standing in for the brief would make the rule unfalsifiable")
	})

	t.Run("two sessions do not share the marker", func(t *testing.T) {
		dir := t.TempDir()
		recordSkillLoad(hint.NewGate(dir, "session-d"), multiAgentSkill.String())
		assert.NotEmpty(t, denySpawnWithoutBrief(hint.NewGate(dir, "session-e"), true, ""),
			"the marker is keyed on the session, so one session's load is not another's")
	})

	t.Run("a host reporting no session is not guarded here", func(t *testing.T) {
		assert.Empty(t, denySpawnWithoutBrief(hint.NewGate(t.TempDir(), ""), true, ""),
			"with no session pointer every spawn everywhere would share one bucket: the first denies and the rest pass")
		assert.False(t, recordSkillLoad(hint.NewGate(t.TempDir(), ""), multiAgentSkill.String()))
	})

	t.Run("an empty skill name records nothing", func(t *testing.T) {
		assert.False(t, recordSkillLoad(hint.NewGate(t.TempDir(), "session-f"), ""))
	})
}

// TestSpawnRuleStandsDownWhereLoadsGoUnobserved is the host-agnosticism guarantee, and the
// most important case here.
//
// Four harnesses ship and they wire hooks differently: one matches a skill tool, one wires
// four other matchers, one uses its own event names, and one wires no hook config at all.
// On a host that reports no skill load, a marker can never appear, so a rule that denied
// anyway would deny EVERY spawn for the life of the session with nothing the reader could
// do. Standing down is the only honest answer, and false is the default.
func TestSpawnRuleStandsDownWhereLoadsGoUnobserved(t *testing.T) {
	t.Parallel()

	g := hint.NewGate(t.TempDir(), "unobserved-host")
	assert.Empty(t, denySpawnWithoutBrief(g, false, ""),
		"a host that cannot report a skill load must not be held to having reported one")
	assert.NotEmpty(t, denySpawnWithoutBrief(g, true, ""),
		"the same session denies once the wiring declares it reports skills")
}

// TestDenyNamesTheInstallWhenTheSkillIsMissing pins the stale-install trap: a workspace whose
// installed skills predate the one the deny asks for. Telling that reader to load a skill no
// location carries is a deny nothing clears, so the remedy is the install that puts it there.
func TestDenyNamesTheInstallWhenTheSkillIsMissing(t *testing.T) {
	t.Parallel()

	workspace := t.TempDir()
	stale := filepath.Join(workspace, ".claude", "skills", "magus-delegate-ultra")
	require.NoError(t, os.MkdirAll(stale, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(stale, "SKILL.md"), []byte("old"), 0o644))

	reason := denySpawnWithoutBrief(hint.NewGate(t.TempDir(), "session-stale"), true, workspace)
	require.NotEmpty(t, reason)
	assert.Contains(t, reason, "not installed in .claude/skills")
	assert.Contains(t, reason, "magus agent install .claude/skills --force")

	current := filepath.Join(workspace, ".claude", "skills", multiAgentSkill.String())
	require.NoError(t, os.MkdirAll(current, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(current, "SKILL.md"), []byte("new"), 0o644))
	reason = denySpawnWithoutBrief(hint.NewGate(t.TempDir(), "session-installed"), true, workspace)
	assert.NotContains(t, reason, "not installed", "an installed skill only needs loading")
}

// TestSpawnIsAdvisedWhenTheCheckoutIsAlreadyHeld pins the advisory that makes the
// collision proof unskippable: an orchestrator handing out a second worker in a checkout
// somebody is already writing in is told so, with the union of the write paths to check and the
// worktree that makes the check unnecessary.
func TestSpawnIsAdvisedWhenTheCheckoutIsAlreadyHeld(t *testing.T) {
	held := jobtypes.Job{
		ID: "wave/holder", Agent: jobtypes.Instructed("the store"), Paths: jobtypes.Paths{Write: []string{"internal/job", "types/job.go"}},
		State: jobtypes.StateRunning, Registered: 1,
	}
	ctx, _ := fleetFixture(t, held)
	cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
	at := hookLocation(ctx, Dependencies{})

	t.Run("nothing bound here says nothing", func(t *testing.T) {
		assert.Empty(t, adviseSharedCheckoutSpawn(ctx, hint.NewGate(cacheDir, "quiet"), at))
	})

	execHere(t, ctx, held.ID)

	gate := hint.NewGate(cacheDir, "orchestrator")
	full := adviseSharedCheckoutSpawn(ctx, gate, at)
	note := full.Say
	require.NotEmpty(t, note)
	assert.NotEmpty(t, full.Why, "the first firing carries the rationale for the stored advice")
	assert.Contains(t, note, "wave/holder")
	assert.Contains(t, note, "internal/job")
	assert.Contains(t, note, "types/job.go")
	assert.Contains(t, note, hint.DescribeFile.String())
	assert.Contains(t, note, "worktree")

	t.Run("it fires once per session", func(t *testing.T) {
		again := adviseSharedCheckoutSpawn(ctx, gate, at).Say
		assert.NotEqual(t, note, again, "the full text is spent once; a brief line is what repeats")
	})
}

func TestSpawnIsAdvisedWhenTheLeaseStoreDoesNotRead(t *testing.T) {
	ctx, _ := fleetFixture(t)
	path, err := fleetLedger(t, ctx).Path()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o644))
	at := hookLocation(ctx, Dependencies{})

	got := adviseSharedCheckoutSpawn(ctx, hint.NewGate(at.cacheDir, "orchestrator"), at)
	assert.Contains(t, got.Say, "the lease store did not read")
	assert.Contains(t, got.Why, "worktree")
}

// A spawn_agent call reaches the guard as the payload a Codex PreToolUse writes: the
// prompt is `message` (or text `items`), and there is no `prompt` key.
func TestDecodeHookEnvelopeSpawnCodex(t *testing.T) {
	t.Parallel()

	const envelope = `{"session_id":"019e4c21-7d5a-7c11-9a0e-3f5b1c2d4e60","turn_id":"019e4c21-8a10-7a52-b6a1-0d2e9c1f7b33",` +
		`"transcript_path":"/Users/dev/.codex/sessions/2026/10/13/rollout-2026-10-13T09-14-02-019e4c21.jsonl","cwd":"/Users/dev/repo",` +
		`"hook_event_name":"PreToolUse","model":"gpt-5.5","permission_mode":"default","tool_name":"spawn_agent",` +
		`"tool_input":%s,"tool_use_id":"call_Qx8aTz1uJm"}`

	for name, tc := range map[string]struct {
		input string
		want  hookRequest
	}{
		"v1 message": {
			`{"message":"Read internal/guard/spawn.go and report the exported names.","agent_type":"explorer","model":"gpt-5.5","reasoning_effort":"low","fork_context":false}`,
			hookRequest{
				Value: "Read internal/guard/spawn.go and report the exported names.", IsSpawn: true, Tool: "spawn_agent",
				Child: "explorer", DeclaredModel: "gpt-5.5", Spawn: spawnFields{AgentType: "explorer", ReasoningEffort: "low"},
			},
		},
		"v1 items": {
			`{"items":[{"type":"text","text":"Run the tests."},{"type":"skill","name":"magus-run","path":"/skills/magus-run/SKILL.md"},{"type":"text","text":"Report failures."}],"agent_type":"worker"}`,
			hookRequest{
				Value: "Run the tests.\nReport failures.", IsSpawn: true, Tool: "spawn_agent",
				Child: "worker", Spawn: spawnFields{AgentType: "worker"},
			},
		},
		"v2 task_name": {
			`{"task_name":"audit_guard","message":"Audit internal/guard.","agent_type":"explorer","fork_turns":"none"}`,
			hookRequest{
				Value: "Audit internal/guard.", IsSpawn: true, Tool: "spawn_agent",
				Child: "explorer", Spawn: spawnFields{AgentType: "explorer", Name: "audit_guard"},
			},
		},
		"v2 named only": {
			`{"task_name":"audit_guard","message":"Audit internal/guard."}`,
			hookRequest{
				Value: "Audit internal/guard.", IsSpawn: true, Tool: "spawn_agent",
				Child: "audit_guard", Spawn: spawnFields{Name: "audit_guard"},
			},
		},
		"v2 job on first message line": {
			`{"task_name":"audit_guard","message":"orchestrator/review audit-guard\nAudit internal/guard."}`,
			hookRequest{
				Value: "orchestrator/review audit-guard\nAudit internal/guard.", IsSpawn: true, Tool: "spawn_agent",
				Child: "audit_guard", Spawn: spawnFields{Name: "audit_guard", Description: "orchestrator/review audit-guard"},
			},
		},
		"v2 explicit title wins": {
			`{"task_name":"job__root__review__audit_guard","message":"root/review other-job\nAudit internal/guard.","description":"root/review explicit"}`,
			hookRequest{
				Value: "root/review other-job\nAudit internal/guard.", IsSpawn: true, Tool: "spawn_agent",
				Child: "root/review explicit", Spawn: spawnFields{Name: "job__root__review__audit_guard", Description: "root/review explicit"},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			req, ok := decodeTestEnvelope(t, fmt.Sprintf(envelope, tc.input))
			require.True(t, ok)
			tc.want.Cwd = "/Users/dev/repo"
			tc.want.Who = hookAttribution{
				Session:    "019e4c21-7d5a-7c11-9a0e-3f5b1c2d4e60",
				Transcript: "/Users/dev/.codex/sessions/2026/10/13/rollout-2026-10-13T09-14-02-019e4c21.jsonl",
				Event:      "PreToolUse",
			}
			assert.Equal(t, tc.want, req)
		})
	}

	t.Run("a bare message is not a spawn", func(t *testing.T) {
		req, ok := decodeTestEnvelope(t, fmt.Sprintf(envelope, `{"message":"hello"}`))
		require.True(t, ok)
		assert.False(t, req.IsSpawn)
		assert.True(t, req.NothingToJudge)
	})
}

// The desktop start_session tool carries the spawn description as `title`.
func TestDecodeHookEnvelopeSpawnTitle(t *testing.T) {
	t.Parallel()

	req, ok := decodeTestEnvelope(t, `{"session_id":"s1","cwd":"/repo","hook_event_name":"PreToolUse","tool_name":"mcp__ccd_session__start_session",`+
		`"tool_input":{"title":"orchestrator/feat gate-fits","name":"gate-fits","prompt":"Do the job."}}`)
	require.True(t, ok)
	assert.Equal(t, hookRequest{
		Value: "Do the job.", IsSpawn: true, Tool: "mcp__ccd_session__start_session", Cwd: "/repo",
		Child: "orchestrator/feat gate-fits", Spawn: spawnFields{Description: "orchestrator/feat gate-fits", Name: "gate-fits"},
		Who: hookAttribution{Session: "s1", Event: "PreToolUse"},
	}, req)
}

// send_input, send_message and followup_task name their addressee `target`.
func TestDecodeHookEnvelopeContinueTarget(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		tool, toolInput, message, target string
	}{
		"send_input":    {"send_input", `{"target":"019e4c22-1b3d-7e90-8c44-5a6f7d8e9012","message":"Also check the tests.","interrupt":false}`, "Also check the tests.", "019e4c22-1b3d-7e90-8c44-5a6f7d8e9012"},
		"followup_task": {"x", `{"target":"/root/audit_guard","message":"Now the hook path."}`, "Now the hook path.", "/root/audit_guard"},
		"items":         {"x", `{"target":"/root/audit_guard","items":[{"type":"text","text":"Now the hook path."}]}`, "Now the hook path.", "/root/audit_guard"},
		"to":            {"x", `{"to":"brisk-heron","message":"Carry on."}`, "Carry on.", "brisk-heron"},
	} {
		t.Run(name, func(t *testing.T) {
			req, ok := decodeTestEnvelope(t, fmt.Sprintf(`{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":%q,"tool_input":%s}`, tc.tool, tc.toolInput))
			require.True(t, ok)
			assert.Equal(t, hookRequest{
				Value: tc.message, IsContinue: true, Target: tc.target, Tool: tc.tool,
				Who: hookAttribution{Session: "s1", Event: "PreToolUse"},
			}, req)
		})
	}

	t.Run("Codex threadId and prompt is a continuation, not a spawn", func(t *testing.T) {
		req, ok := decodeTestEnvelope(t, `{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"resume_agent","tool_input":{"threadId":"019e4c22-1b3d-7e90-8c44-5a6f7d8e9012","prompt":"Also check the tests."}}`)
		require.True(t, ok)
		assert.Equal(t, hookRequest{
			Value: "Also check the tests.", IsContinue: true, Target: "019e4c22-1b3d-7e90-8c44-5a6f7d8e9012", Tool: "resume_agent",
			Who: hookAttribution{Session: "s1", Event: "PreToolUse"},
		}, req)
	})

	t.Run("a target with no message is not a continuation", func(t *testing.T) {
		req, ok := decodeTestEnvelope(t, `{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"close_agent","tool_input":{"target":"/root/audit_guard"}}`)
		require.True(t, ok)
		assert.False(t, req.IsContinue)
		assert.True(t, req.NothingToJudge)
	})
}

// Cursor loads a skill by reading its SKILL.md, so the read is the load, and a write to
// the same path is not.
func TestDecodeHookEnvelopeSkillRead(t *testing.T) {
	t.Parallel()

	const skillPath = "/Users/dev/repo/.cursor/skills/magus-multi-agent/SKILL.md"
	decode := func(t *testing.T, toolInput string) hookRequest {
		t.Helper()
		req, ok := decodeTestEnvelope(t, fmt.Sprintf(`{"conversation_id":"c1","session_id":"c1","hook_event_name":"preToolUse","tool_name":"Read","tool_input":%s}`, toolInput))
		require.True(t, ok)
		return req
	}

	t.Run("a read of a SKILL.md", func(t *testing.T) {
		req := decode(t, `{"file_path":"`+skillPath+`"}`)
		wantReq := req
		wantReq.LoadedSkill, wantReq.Value = "magus-multi-agent", skillPath
		assert.Equal(t, wantReq, req)
	})
	t.Run("a bounded read", func(t *testing.T) {
		assert.Equal(t, "magus-run", decode(t, `{"file_path":"/Users/dev/.agents/skills/magus-run/SKILL.md","offset":1,"limit":40}`).LoadedSkill)
	})
	t.Run("a relative path", func(t *testing.T) {
		assert.Equal(t, "magus-run", decode(t, `{"file_path":"skills/magus-run/SKILL.md"}`).LoadedSkill)
	})
	for name, toolInput := range map[string]string{
		"a write":            `{"file_path":"` + skillPath + `","content":"x"}`,
		"an edit":            `{"file_path":"` + skillPath + `","old_string":"a","new_string":"b"}`,
		"a file not named":   `{"file_path":"/Users/dev/repo/.cursor/skills/magus-run/notes.md"}`,
		"outside skills":     `{"file_path":"/Users/dev/repo/docs/magus-run/SKILL.md"}`,
		"an invalid name":    `{"file_path":"/Users/dev/repo/skills/Magus Run/SKILL.md"}`,
		"a nested directory": `{"file_path":"/Users/dev/repo/skills/a/b/SKILL.md"}`,
	} {
		t.Run(name+" loads nothing", func(t *testing.T) {
			assert.Empty(t, decode(t, toolInput).LoadedSkill)
		})
	}

	t.Run("it records the load for the session", func(t *testing.T) {
		g := hint.NewGate(t.TempDir(), "c1")
		req := decode(t, `{"file_path":"`+skillPath+`"}`)
		require.True(t, recordSkillLoad(g, req.LoadedSkill))
		assert.True(t, skillLoaded(g, multiAgentSkill))
	})
}

// A skill read is a read too: the load is recorded and the read meets the read rules, where
// it used to pass before any of them ran.
func TestSkillReadIsRecordedAndJudged(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	root := hookLocation(ctx, Dependencies{}).workspace
	skill := filepath.Join(root, ".cursor", "skills", "magus-run", "SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(skill), 0o755))
	require.NoError(t, os.WriteFile(skill, []byte("# magus-run\n"), 0o644))
	read := hookJSON(t, map[string]any{"conversation_id": "c1", "session_id": "c1", "cwd": root, "hook_event_name": "preToolUse",
		"tool_name": "Read", "tool_input": map[string]any{"file_path": skill}})
	var judged []types.CommandRequest
	deps := Dependencies{CommandRule: func(_ context.Context, req types.CommandRequest, _ hint.Gate) (verdict.Verdict, error) {
		judged = append(judged, req)
		return verdict.Verdict{Decision: verdict.Defer}, nil
	}}
	v := Judge(ctx, deps, Request{Input: read, Host: "cursor", ObservesSkillLoads: true})
	assert.Equal(t, verdict.Defer, v.Decision)
	assert.True(t, skillLoaded(location{cacheDir: cacheDir, workspace: root}.skillGate(ctx, hookAttribution{Host: "cursor", Session: "c1"}), agent.MustSkill("magus-run")))
	require.Len(t, judged, 1, "the read reaches the command rules")
	assert.Equal(t, "cat "+skill, judged[0].Command)
}

func TestAScheduledPromptIsNoSpawn(t *testing.T) {
	t.Parallel()
	for _, input := range []map[string]any{
		{"delaySeconds": float64(270), "prompt": "check the run", "reason": "waiting on CI"},
		{"cron": "*/5 * * * *", "prompt": "check the run", "recurring": true},
	} {
		req, ok := decodeTestEnvelope(t, hookJSON(t, map[string]any{"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "ScheduleWakeup", "tool_input": input}))
		require.True(t, ok)
		assert.False(t, req.IsSpawn, "%v", input)
		assert.True(t, req.NothingToJudge, "%v", input)
		assert.True(t, req.Schedules, "%v", input)
	}
}

func TestHeartbeatScheduleEnvelope(t *testing.T) {
	for _, mode := range []string{"create", "update"} {
		for _, tool := range []string{"mcp__codex_app__automation_update", "spawn_agent", "Task", "unknown_tool"} {
			input := map[string]any{"kind": "heartbeat", "mode": mode, "rrule": "FREQ=MINUTELY;INTERVAL=5", "prompt": "check progress", "status": "ACTIVE", "name": "progress"}
			req, ok := decodeTestEnvelope(t, hookJSON(t, map[string]any{"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": tool, "tool_input": input}))
			require.True(t, ok)
			expectedTool := tool
			expectedInput := map[string]any{"prompt": "check progress", "name": "progress"}
			if tool == "mcp__codex_app__automation_update" {
				expectedTool = "ScheduleWakeup"
				expectedInput = map[string]any{"prompt": "check progress", "cron": "*/5 * * * *"}
			}
			expected, ok := decodeTestEnvelope(t, hookJSON(t, map[string]any{"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": expectedTool, "tool_input": expectedInput}))
			require.True(t, ok)
			assert.Equal(t, expected, req, tool)
		}
	}
}

type scheduledPromptSuite struct {
	suite.Suite
	facts, stops hint.Gate
	now          time.Time
}

func TestScheduledPromptSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(scheduledPromptSuite))
}

func (s *scheduledPromptSuite) SetupTest() {
	dir := s.T().TempDir()
	s.facts, s.stops, s.now = hint.NewGate(dir, "facts"), hint.NewGate(dir, "stops"), time.Now()
}

func (s *scheduledPromptSuite) spawnChild(id string) {
	body, err := json.Marshal(spawnedAgent{ID: id})
	s.Require().NoError(err)
	writeAgentMarker(s.facts, spawnedAgentKind(id), body)
}

func (s *scheduledPromptSuite) TestPassesWithNothingPending() {
	s.Empty(gradeScheduledPrompt(s.facts, s.stops, "", s.now).Deny)
}

func (s *scheduledPromptSuite) TestIsATimerWhileAChildRuns() {
	s.spawnChild("child-1")
	v := gradeScheduledPrompt(s.facts, s.stops, "", s.now)
	s.Equal(denySleepTimer, v.Deny)
	s.Equal(string(denyRuleSleepPoll), v.RuleName())
}

func (s *scheduledPromptSuite) TestPassesOnceTheChildStopped() {
	s.spawnChild("child-1")
	s.stops.Touch(stoppedAgentKind("child-1"))
	s.Empty(gradeScheduledPrompt(s.facts, s.stops, "", s.now).Deny)
}

func (s *scheduledPromptSuite) TestPassesWhenTheTranscriptCannotBeRead() {
	s.Empty(gradeScheduledPrompt(s.facts, s.stops, "relative/transcript.jsonl", s.now).Deny)
}

// A host whose spawn answers with a name and whose child's calls carry an id: the child's
// start joins the id to the spawn before it, so the child is graded under the spawn's job.
func TestAChildsStartJoinsItToTheSpawnBeforeIt(t *testing.T) {
	row := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}}
	ctx, root := fleetFixture(t, row)
	target := filepath.Join(root, "internal", "guard", "guard.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
	require.NoError(t, os.WriteFile(target, []byte("package guard\n"), 0o644))
	codex := func(env map[string]any) verdict.Judgment {
		env["session_id"], env["cwd"] = "codex-s", root
		return Judge(ctx, Dependencies{}, Request{Input: hookJSON(t, env), Host: "codex"})
	}

	spawn := codex(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "collaborationspawn_agent",
		"tool_input": map[string]any{"message": "gAAAAencrypted", "task_name": "job__orchestrator__impl__guard_facts", "agent_type": "default"}})
	require.NotEqual(t, verdict.Deny, spawn.Decision, spawn.Reason)
	codex(map[string]any{"hook_event_name": "SubagentStart", "agent_id": "019e-child"})

	write := codex(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "apply_patch", "agent_id": "019e-child",
		"tool_input": map[string]any{"command": fmt.Sprintf("*** Begin Patch\n*** Update File: %s\n@@\n-package guard\n+package guard // x\n*** End Patch\n", target)}})
	assert.Equal(t, "guard-facts", write.Lease, "the child acts under the job its spawn named")
}

// A foreground spawn returns only after its child stopped, and the host sends no start for
// it, so the spawn's registration is all that can bind the child's first call.
func TestAForegroundChildsFirstCallJoinsItToItsSpawn(t *testing.T) {
	f := newForegroundFleet(t, "guard-facts")
	f.spawn(t, "guard-facts")

	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=guard-facts")
	write := f.write(t, "a1b2c3", "guard-facts")
	assert.Equal(t, "guard-facts", write.Lease, "the child acts under the job its spawn named")
}

// One message can start several foreground workers, and each declares the job it works as.
// The worker that calls second is bound to its own job, not to the oldest spawn waiting.
func TestParallelForegroundChildrenEachJoinTheirOwnSpawn(t *testing.T) {
	f := newForegroundFleet(t, "job-a", "job-b")
	f.spawn(t, "job-a")
	f.spawn(t, "job-b")

	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=job-b")
	assert.Equal(t, "job-b", f.write(t, "agent-b", "job-b").Lease)
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=job-a")
	assert.Equal(t, "job-a", f.write(t, "agent-a", "job-a").Lease)
}

// A subagent no waiting spawn names is advised and runs unbound, never refused: it may be no
// worker at all, and spawns wait up to pendingSpawnWindow. Only two spawns of the job it
// declares refuse it, since either could be its own.
func TestAForegroundChildThatCannotBePlacedIsAdvisedNotRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		claim    string
		spawns   []string
		decision verdict.Decision
		contains string
	}{
		"declaring no lease":              {"", []string{"job-a", "job-b"}, verdict.Advise, "none of the 2 waiting spawn(s) names this caller"},
		"declaring a job no spawn names":  {"job-c", []string{"job-a", "job-b"}, verdict.Advise, "runs under no lease"},
		"declaring a job two spawns name": {"job-a", []string{"job-a", "job-a"}, verdict.Deny, "2 waiting spawns name job job-a"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newForegroundFleet(t, "job-a", "job-b", "job-c")
			for _, id := range tc.spawns {
				f.spawn(t, id)
			}
			if tc.claim == "" {
				t.Setenv(recorder.EnvBaggage, "")
			} else {
				t.Setenv(recorder.EnvBaggage, fmt.Sprintf("%s=%s", recorder.BaggageLease, tc.claim))
			}
			// A read-only command, which no lease or path rule has an opinion on.
			list := f.call(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "agent_id": "agent-x",
				"agent_type": "general-purpose", "tool_input": map[string]any{"command": "ls"}})
			require.Equal(t, tc.decision, list.Decision, list.Reason)
			assert.Contains(t, list.Reason+list.Context, tc.contains)
		})
	}
}

// Claude Code files each child's spawn title beside the session transcript before the
// child's first call, and the hook process carries no worker's BAGGAGE. The title alone
// binds each parallel foreground worker to its own spawn, and a subagent whose title no
// waiting spawn carries passes unbound.
func TestTheHostsFiledSpawnTitleJoinsAForegroundChild(t *testing.T) {
	f := newForegroundFleet(t, "job-a", "job-b", "job-c")
	f.spawn(t, "job-a")
	f.spawn(t, "job-b")
	t.Setenv(recorder.EnvBaggage, "sentry-environment=production")
	transcript := filepath.Join(t.TempDir(), "claude-s.jsonl")
	file := func(agentID, title string) {
		dir := filepath.Join(strings.TrimSuffix(transcript, ".jsonl"), "subagents")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		body := fmt.Sprintf(`{"agentType":"general-purpose","description":"%s","toolUseId":"toolu_1"}`, title)
		require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("agent-%s.meta.json", agentID)), []byte(body), 0o644))
	}
	write := func(agentID, job string) verdict.Judgment {
		return f.call(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Write", "agent_id": agentID,
			"agent_type": "general-purpose", "transcript_path": transcript,
			"tool_input": map[string]any{"file_path": f.target(job), "content": "package x // y\n"}})
	}

	file("agent-b", "orchestrator/impl job-b")
	assert.Equal(t, "job-b", write("agent-b", "job-b").Lease, "the second spawn's child, calling first")
	file("agent-a", "orchestrator/impl job-a")
	assert.Equal(t, "job-a", write("agent-a", "job-a").Lease)

	f.spawn(t, "job-c")
	t.Setenv(recorder.EnvBaggage, "sentry-environment=production")
	file("scout", "explore the cache layer")
	scout := f.call(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "agent_id": "scout",
		"agent_type": "Explore", "transcript_path": transcript, "tool_input": map[string]any{"command": "ls"}})
	assert.Equal(t, verdict.Defer, scout.Decision, scout.Reason+scout.Context)
	assert.Empty(t, scout.Lease, "a subagent no waiting spawn names joins none")
	file("agent-c", "orchestrator/impl job-c")
	assert.Equal(t, "job-c", write("agent-c", "job-c").Lease, "the scout left job-c's spawn waiting for its own child")
}

func TestHostSpawnTitleReadsOnlyAPlainChildID(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "s.jsonl")
	dir := filepath.Join(strings.TrimSuffix(transcript, ".jsonl"), "subagents")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "agent-a1.meta.json"), []byte(`{"description":"root/review r1"}`), 0o644))

	title, ok := hostSpawnTitle(transcript, "a1")
	require.True(t, ok)
	assert.Equal(t, "root/review r1", title)
	nested, ok := hostSpawnTitle(filepath.Join(dir, "agent-parent.jsonl"), "a1")
	require.True(t, ok, "a nested child's call naming its parent's transcript")
	assert.Equal(t, "root/review r1", nested)
	for _, child := range []string{"", "..", "../a1", "missing"} {
		_, ok := hostSpawnTitle(transcript, child)
		assert.False(t, ok, child)
	}
	_, ok = hostSpawnTitle("", "a1")
	assert.False(t, ok, "a host that names no transcript files no title")
}

// foregroundFleet is a session whose orchestrator spawns foreground workers, one job row each.
type foregroundFleet struct {
	layers ctxLayers
	root   string
}

func newForegroundFleet(t *testing.T, jobs ...string) foregroundFleet {
	t.Helper()
	rows := make([]jobtypes.Job, len(jobs))
	for i, id := range jobs {
		rows[i] = jobtypes.Job{ID: id, State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{fmt.Sprintf("internal/%s/**", id)}}}
	}
	layers, root := fleetLayers(t, rows...)
	f := foregroundFleet{layers: layers, root: root}
	for _, id := range jobs {
		require.NoError(t, os.MkdirAll(filepath.Dir(f.target(id)), 0o755))
		require.NoError(t, os.WriteFile(f.target(id), []byte("package x\n"), 0o644))
	}
	return f
}

func (f foregroundFleet) target(job string) string {
	return filepath.Join(f.root, "internal", job, "x.go")
}

func (f foregroundFleet) call(t *testing.T, env map[string]any) verdict.Judgment {
	t.Helper()
	env["session_id"], env["cwd"] = "claude-s", f.root
	return Judge(f.layers.of(t), Dependencies{}, Request{Input: hookJSON(t, env), Host: "claude-code"})
}

func (f foregroundFleet) spawn(t *testing.T, job string) {
	t.Helper()
	t.Setenv(recorder.EnvBaggage, "")
	spawn := f.call(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Agent",
		"tool_input": map[string]any{"prompt": "implement it", "subagent_type": "general-purpose", "run_in_background": false, "description": "orchestrator/impl " + job}})
	require.NotEqual(t, verdict.Deny, spawn.Decision, spawn.Reason)
}

func (f foregroundFleet) write(t *testing.T, agentID, job string) verdict.Judgment {
	t.Helper()
	return f.call(t, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Write", "agent_id": agentID, "agent_type": "general-purpose",
		"tool_input": map[string]any{"file_path": f.target(job), "content": "package x // y\n"}})
}

type SpawnShapeSuite struct{ suite.Suite }

func TestSpawnShapeSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SpawnShapeSuite))
}

func (s *SpawnShapeSuite) TestUpdatePlanItemsAreNotASpawn() {
	_, ok := envelopeSpawn(map[string]any{"items": []any{
		map[string]any{"content": "Read the code", "status": "in_progress"},
		map[string]any{"content": "Fix it", "status": "pending"},
	}})
	s.False(ok)
}

func (s *SpawnShapeSuite) TestTextItemsAreASpawn() {
	prompt, ok := envelopeSpawn(map[string]any{"items": []any{
		map[string]any{"type": "text", "text": "Run the tests."},
	}})
	s.True(ok)
	s.Equal("Run the tests.", prompt)
}

func (s *SpawnShapeSuite) TestMessageWithTextlessItemsAndNoShapeKeyIsNotASpawn() {
	_, ok := envelopeSpawn(map[string]any{
		"message": "Run the tests.",
		"items":   []any{map[string]any{"content": "Read the code", "status": "pending"}},
	})
	s.False(ok)
}

func (s *SpawnShapeSuite) TestTextlessItemsWithASpawnKeyAreASpawn() {
	_, ok := envelopeSpawn(map[string]any{
		"items":      []any{map[string]any{"type": "skill", "name": "magus-run"}},
		"agent_type": "worker",
	})
	s.True(ok)
}

func (s *SpawnShapeSuite) judgeSessionStart(input map[string]any) verdict.Judgment {
	t := s.T()
	ctx := WithLocation(t.Context(), t.TempDir(), t.TempDir(), t.TempDir())
	input["title"], input["prompt"] = "Review", "Read internal/job and report."
	return Judge(ctx, strictDeps(t), Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
		"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "mcp__ccd_session__start_session", "tool_input": input,
	})})
}

func (s *SpawnShapeSuite) TestAFreshSessionStartWithNoModelIsRefused() {
	for _, input := range []map[string]any{{}, {"context": "fresh"}} {
		v := s.judgeSessionStart(input)
		s.Equal(verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Deny, Rule: string(denyRuleSpawnNamesModel), Reason: v.Reason}, v)
		s.Contains(v.Reason, "names no model")
		s.Contains(v.Reason, "pass `model`")
	}
}

func (s *SpawnShapeSuite) TestAProposalStartIsNotJudgedAgain() {
	v := s.judgeSessionStart(map[string]any{"proposal_id": "task_1"})
	s.Equal(verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Defer}, v)
}

func (s *SpawnShapeSuite) TestASessionStartNamingAModelPasses() {
	v := s.judgeSessionStart(map[string]any{"context": "fresh", "model": "sonnet"})
	s.Equal(verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Defer}, v)
}

func (s *SpawnShapeSuite) TestAForkSessionStartFollowsTheRuling() {
	v := s.judgeSessionStart(map[string]any{"context": "fork"})
	s.Equal(verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Advise, Rule: string(denyRuleSpawnNamesModel), Context: v.Context}, v)
	s.Contains(v.Context, "runs on this session's model")
}

// spawnRuleProbe is a workspace rule that records what it was asked and answers as told.
type spawnRuleProbe struct {
	asked  []types.SpawnRequest
	gates  []hint.Gate
	answer verdict.Verdict
	err    error
}

func (p *spawnRuleProbe) rule() workspace.SpawnRule {
	return func(_ context.Context, req types.SpawnRequest, facts hint.Gate) (verdict.Verdict, error) {
		p.asked = append(p.asked, req)
		p.gates = append(p.gates, facts)
		return p.answer, p.err
	}
}

// spawnFixture pins the trail, markers and job store to temporary dirs, so a spawn test
// writes nothing a developer's checkout reads. The root is a repository, so a
// row forked there records an authority.
func spawnFixture(t *testing.T) (ctx context.Context, cacheDir string) {
	t.Helper()
	testkit.Isolate(t)
	root := testkit.NewRepository(t, nil).Root()
	cacheDir = t.TempDir()
	return withSecrets(WithLocation(t.Context(), cacheDir, root, root)), cacheDir
}

// Envelopes as each host's wiring hands them to `magus shell`, shapes copied from the
// existing guard and shell tests.
const (
	claudeSpawnEnvelope = `{"session_id":"8f2c6a1e","transcript_path":"/Users/dev/.claude/projects/p/8f2c6a1e.jsonl",` +
		`"cwd":"/Users/dev/repo","permission_mode":"default","hook_event_name":"PreToolUse","tool_name":"Agent",` +
		`"tool_input":{"description":"orchestrator/brisk-heron/implement adr 0002","prompt":"Implement ADR 0002.",` +
		`"subagent_type":"general-purpose","model":"sonnet","name":"brisk-heron","run_in_background":true,"isolation":"worktree"},` +
		`"tool_use_id":"toolu_01"}`
	claudeContinueEnvelope = `{"session_id":"8f2c6a1e","cwd":"/Users/dev/repo","hook_event_name":"PreToolUse",` +
		`"tool_name":"SendMessage","tool_input":{"to":"brisk-heron","message":"Now fix the review comments."},"tool_use_id":"toolu_02"}`
	// The Cursor glue rewrites subagentStart into this shape: the parent conversation as the
	// session, the handed task as the prompt.
	cursorGlueEnvelope = `{"hook_event_name":"subagentStart","session_id":"conv-parent",` +
		`"tool_input":{"prompt":"Audit internal/job","subagent_type":"explore"}}`
	// The raw subagentStart payload, which the decoder reads without the glue's help.
	cursorRawEnvelope = `{"hook_event_name":"subagentStart","conversation_id":"conv-child",` +
		`"parent_conversation_id":"conv-parent","subagent_type":"explore","task":"Audit internal/job"}`
	// No shipped Codex wiring routes a spawn, because its SubagentStart carries no prompt.
	// This pins that a Codex-shaped event carrying one would be read by shape all the same.
	codexShapedEnvelope = `{"session_id":"codex-s","turn_id":"turn-1","hook_event_name":"PreToolUse",` +
		`"tool_name":"spawn_agent","tool_input":{"prompt":"Audit internal/job"},"permission_mode":"default","cwd":"/Users/dev/repo"}`
)

// TestSpawnRuleSeesEveryHostsEnvelope is the host-agnostic contract: whichever host sent
// the event, the rule gets the same normalized request, and a field the host did not
// send stays empty rather than guessed.
func TestSpawnRuleSeesEveryHostsEnvelope(t *testing.T) {
	cases := []struct {
		name, host, event string
		want              types.SpawnRequest
	}{
		{
			name: "claude-code spawn", host: "claude-code", event: claudeSpawnEnvelope,
			want: types.SpawnRequest{
				Kind: types.SpawnKindSpawn, Host: "claude-code", Session: "8f2c6a1e", Model: "sonnet",
				AgentType: "general-purpose", Description: "orchestrator/brisk-heron/implement adr 0002",
				Name: "brisk-heron", Prompt: "Implement ADR 0002.", Background: true, Isolated: true,
				Role: types.AgentRoleRoot, Thread: types.AgentThreadUnknown, ThreadFrom: types.ThreadInferred,
			},
		},
		{
			name: "claude-code continue", host: "claude-code", event: claudeContinueEnvelope,
			want: types.SpawnRequest{
				Kind: types.SpawnKindContinue, Host: "claude-code", Session: "8f2c6a1e",
				Prompt: "Now fix the review comments.", Role: types.AgentRoleRoot, Thread: types.AgentThreadMain, ThreadFrom: types.ThreadInferred,
				Target: &types.SpawnTarget{Agent: "brisk-heron"},
			},
		},
		{
			name: "cursor through its glue", host: "cursor", event: cursorGlueEnvelope,
			want: types.SpawnRequest{
				Kind: types.SpawnKindSpawn, Host: "cursor", Session: "conv-parent", AgentType: "explore",
				Prompt: "Audit internal/job", Role: types.AgentRoleRoot, Thread: types.AgentThreadMain, ThreadFrom: types.ThreadInferred,
			},
		},
		{
			name: "cursor raw", host: "cursor", event: cursorRawEnvelope,
			want: types.SpawnRequest{
				Kind: types.SpawnKindSpawn, Host: "cursor", Session: "conv-parent", AgentType: "explore",
				Prompt: "Audit internal/job", Role: types.AgentRoleRoot, Thread: types.AgentThreadMain, ThreadFrom: types.ThreadInferred,
			},
		},
		{
			name: "codex-shaped", host: "codex", event: codexShapedEnvelope,
			want: types.SpawnRequest{
				Kind: types.SpawnKindSpawn, Host: "codex", Session: "codex-s",
				Prompt: "Audit internal/job", Role: types.AgentRoleRoot, Thread: types.AgentThreadMain, ThreadFrom: types.ThreadInferred,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := spawnFixture(t)
			probe := &spawnRuleProbe{}
			v := Judge(ctx, Dependencies{SpawnRule: probe.rule()}, Request{Input: tc.event, Host: tc.host})
			assert.Equal(t, verdict.Defer, v.Decision, v.Reason)
			require.Len(t, probe.asked, 1, "the rule is asked once per event")
			at, _ := ctx.Value(locationKey{}).(location)
			tc.want.Checkout = at.workspace
			assert.Equal(t, tc.want, probe.asked[0])
			assert.Equal(t, FactsKey(tc.host, tc.want.Session), probe.gates[0].Session(),
				"once and count are keyed on the calling session")
		})
	}
}

// OpenCode's plugin hands the guard a bare command string, never an envelope, so there is
// no spawn for a rule to see there; a string is judged as the command it is.
func TestSpawnRuleIsNotAskedAboutACommand(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &spawnRuleProbe{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "no"}}
	Judge(ctx, Dependencies{SpawnRule: probe.rule()}, Request{Input: "ls", Host: "opencode"})
	assert.Empty(t, probe.asked)
}

// Strengthen only: a workspace allow cannot lift a built-in deny, and it is not even
// asked when one stands.
func TestSpawnRuleCannotLiftABuiltInDeny(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &spawnRuleProbe{answer: verdict.Verdict{Decision: verdict.Defer}}
	v := Judge(ctx, strict(Dependencies{SpawnRule: probe.rule()}), Request{Input: claudeSpawnEnvelope, Host: "claude-code", ObservesSkillLoads: true})
	assert.Equal(t, verdictWithRule("deny", string(denySpawnUnbriefed)), unworded(v), "the built-in reason stands")
	assert.Empty(t, probe.asked)
}

// A built-in spawn deny is worded as a command's is: the verdict inline, the rationale and
// the rule's page behind the ref, and one line naming the rule on a repeat.
func TestSpawnDenyIsTheVerdictAndARef(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	deps := strict(Dependencies{})
	req := Request{Input: claudeSpawnEnvelope, Host: "claude-code", ObservesSkillLoads: true}

	stored := shortDeny(t, cacheDir, Judge(ctx, deps, req), denySpawnUnbriefed,
		"spawning before the magus-multi-agent skill loaded; load Skill(magus-multi-agent), then retry.")
	assert.Contains(t, stored, "\nIt carries the lease, worktree, model-naming and git rules")
	assert.Contains(t, stored, "\nsee: "+ruleDocsBase+string(denySpawnUnbriefed)+"/")

	repeat := Judge(ctx, deps, req)
	doc, ok := Rule(string(denySpawnUnbriefed))
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(repeat.Reason, fmt.Sprintf("denied again [spawn-before-skill]: %s\ndetails: ", doc.Catches)), repeat.Reason)
}

// A subagent shares its parent's session and none of its context. Its first spawn deny is
// told in full however often the parent was refused.
func TestSpawnDenySpeaksInFullToEachAgent(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	deps := strict(Dependencies{})
	parent := Request{Input: claudeSpawnEnvelope, Host: "claude-code", ObservesSkillLoads: true}
	shortDeny(t, cacheDir, Judge(ctx, deps, parent), denySpawnUnbriefed,
		"spawning before the magus-multi-agent skill loaded; load Skill(magus-multi-agent), then retry.")
	require.True(t, strings.HasPrefix(Judge(ctx, deps, parent).Reason, "denied again [spawn-before-skill]"))

	child := parent
	child.Input = strings.Replace(claudeSpawnEnvelope, `"session_id":"8f2c6a1e",`, `"session_id":"8f2c6a1e","agent_id":"a1",`, 1)
	first := Judge(ctx, deps, child)
	require.Equal(t, verdict.Deny, first.Decision)
	assert.False(t, strings.HasPrefix(first.Reason, "denied again"), first.Reason)
	assert.True(t, strings.HasPrefix(Judge(ctx, deps, child).Reason, "denied again [spawn-before-skill]"))
}

// The trail row of a denied spawn names the ref the deny cited, as a command's row does, so a
// reader of the row can reopen the refusal the agent was shown.
func TestSpawnDenyTrailRowCarriesTheVerdictRef(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	deps := strict(Dependencies{})
	req := Request{Input: claudeSpawnEnvelope, Host: "claude-code", ObservesSkillLoads: true}

	first := Judge(ctx, deps, req)
	repeat := Judge(ctx, deps, req)

	rows := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
	require.Len(t, rows, 2)
	for i, shown := range []verdict.Judgment{first, repeat} {
		ref := verdictRef.FindString(shown.Reason)
		require.NotEmpty(t, ref, "the deny cites its stored verdict: %q", shown.Reason)
		require.NotNil(t, rows[i].Guard, "row %d", i)
		assert.Equal(t, ref, rows[i].Guard.Verdict.Ref, "row %d", i)
		stored, err := loggedPayload(cacheDir, rows[i].Guard.Verdict.Ref)
		require.NoError(t, err)
		assert.Contains(t, string(stored), "\nsee: "+ruleDocsBase+string(denySpawnUnbriefed)+"/")
	}
}

func TestSpawnUnbriefedAdvisesWhenSetToAdvise(t *testing.T) {
	ctx, _ := spawnFixture(t)
	req := Request{Input: claudeSpawnEnvelope, Host: "claude-code", ObservesSkillLoads: true}
	lowered := advising(Dependencies{}, string(denySpawnUnbriefed))

	first := Judge(ctx, lowered, req)
	// The context is the advice prose; the reason stays empty, which the comparison pins.
	got := first
	got.Context, got.Lease, got.LeaseFrom = "", "", ""
	assert.Equal(t, verdictWithRule("advise", string(denySpawnUnbriefed)), got)

	again := Judge(ctx, lowered, req)
	assert.NotEqual(t, string(denySpawnUnbriefed), again.Rule, "once per session")
}

func TestSpawnRuleDenyAndAdviseReachTheVerdict(t *testing.T) {
	ctx, _ := spawnFixture(t)
	deny := &spawnRuleProbe{answer: verdict.Verdict{Decision: verdict.Deny, Reason: "Name a model."}}
	v := Judge(ctx, Dependencies{SpawnRule: deny.rule()}, Request{Input: cursorGlueEnvelope, Host: "cursor"})
	assert.Equal(t, verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Deny, Reason: "Name a model.", Rule: workspaceSpawnRule}, v)

	// A message is never refused: the rule's deny reaches it as advice.
	ctx, _ = spawnFixture(t)
	v = Judge(ctx, Dependencies{SpawnRule: deny.rule()}, Request{Input: claudeContinueEnvelope, Host: "claude-code"})
	assert.Equal(t, verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Advise, Context: "Name a model.", Rule: workspaceSpawnRule}, v)

	ctx, _ = spawnFixture(t)
	advise := &spawnRuleProbe{answer: verdict.Verdict{Decision: verdict.Advise, Reason: "Add a Done when section."}}
	v = Judge(ctx, Dependencies{SpawnRule: advise.rule()}, Request{Input: cursorGlueEnvelope, Host: "cursor"})
	assert.Equal(t, verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Advise, Context: "Add a Done when section.", Rule: workspaceSpawnRule}, v)
}

// A broken rule judges nothing, following guard.shell's fail-open stance on a workspace
// rule it cannot use. Its failure is told in full once per session, and every spawn it
// skips still says which rules applied.
func TestSpawnRuleFailureFailsOpen(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &spawnRuleProbe{err: errors.New("magus\\guard.spawn: the rule raised: boom")}
	deps := Dependencies{SpawnRule: probe.rule()}

	first := Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	assert.Equal(t, verdictWithRule("advise", string(advisorySpawnRuleFailed)), unworded(first))
	assert.Contains(t, first.Context, "boom")
	assert.Contains(t, first.Context, "Only the built-in rules applied to this spawn.")

	repeat := Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	assert.Contains(t, repeat.Context, "Judged nothing again", "the note is told in full once")
	assert.NotContains(t, repeat.Context, "boom")
}

// The approved rule and the working-tree rule both run and the stricter answer stands,
// so an unapproved edit can tighten but never loosen.
func TestSpawnRulesKeepTheStricterSide(t *testing.T) {
	deny := verdict.Verdict{Decision: verdict.Deny, Reason: "unnamed model"}
	allow := verdict.Verdict{Decision: verdict.Defer}
	cases := []struct {
		name           string
		live, approved *verdict.Verdict
		want           verdict.Decision
		decidedBy      string
	}{
		{"a tightening in the working tree applies at once", &deny, &allow, verdict.Deny, decidedByWorktree},
		{"a loosening in the working tree waits for approval", &allow, &deny, verdict.Deny, decidedByApproved},
		{"no approved side runs the working tree alone", &allow, nil, verdict.Defer, ""},
		{"a rule deleted from the working tree still answers from the approved side", nil, &deny, verdict.Deny, decidedByApproved},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cacheDir := spawnFixture(t)
			deps := Dependencies{}
			if tc.live != nil {
				deps.SpawnRule = (&spawnRuleProbe{answer: *tc.live}).rule()
			}
			if tc.approved != nil {
				approved := (&spawnRuleProbe{answer: *tc.approved}).rule()
				deps.ApprovedSpawnRule = func(context.Context) (workspace.SpawnRule, error) { return approved, nil }
			}
			v := Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
			assert.Equal(t, tc.want, v.Decision)

			spawns := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
			require.Len(t, spawns, 1)
			assert.Equal(t, tc.decidedBy, callDecidedBy(spawns[0]), "the trail names which side decided")
		})
	}
}

// An approved rule that fails to resolve holds a spawn. The working tree alone cannot
// loosen the committed policy, and the trail names the failure.
func TestApprovedResolveFailureIsReported(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	deps := Dependencies{ApprovedSpawnRule: func(context.Context) (workspace.SpawnRule, error) {
		return nil, errors.New("approved magusfile: magusfile.buzz:3:1: expected expression")
	}}
	v := Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	assert.Equal(t, verdict.Deny, v.Decision)
	assert.Contains(t, v.Reason, "waits until the committed guard policy loads with this binary")

	spawns := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
	require.Len(t, spawns, 1)
	assert.Equal(t, []recorder.RuleFailure{{
		Side:  decidedByApproved,
		Error: "the rule could not be resolved: approved magusfile: magusfile.buzz:3:1: expected expression",
	}}, readSpawnBlob(t, cacheDir, spawns[0]).RuleFailures)
}

// A built-in advice and a workspace advice both reach the reader, and the trail names both.
func TestDecidedByNamesBothAdvisingSides(t *testing.T) {
	row := jobtypes.Job{ID: "wave/worker", Agent: jobtypes.Instructed("the guard"), Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, State: jobtypes.StateRunning, Registered: 1}
	ctx, _ := fleetFixture(t, row)
	cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
	execHere(t, ctx, row.ID)

	probe := &spawnRuleProbe{answer: verdict.Verdict{Decision: verdict.Advise, Reason: "Add a Done when section."}}
	Judge(ctx, Dependencies{SpawnRule: probe.rule()}, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})

	spawns := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
	require.Len(t, spawns, 1)
	assert.Equal(t, decidedByBuiltin+decidedByJoin+decidedByWorktree, callDecidedBy(spawns[0]))
}

// Role is computed from the job store, never declared by the caller.
func TestSpawnRuleRoleIsComputed(t *testing.T) {
	row := jobtypes.Job{ID: "wave/worker", Agent: jobtypes.Instructed("the guard"), Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, State: jobtypes.StateRunning, Registered: 1}
	ctx, _ := fleetFixture(t, row)

	probe := &spawnRuleProbe{}
	Judge(ctx, Dependencies{SpawnRule: probe.rule()}, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 1)
	assert.Equal(t, types.AgentRoleRoot, probe.asked[0].Role)
	assert.Nil(t, probe.asked[0].Lease)

	bindCaller(t, ctx, hookAttribution{Host: "claude-code", Session: "8f2c6a1e"}, row.ID)
	Judge(ctx, Dependencies{SpawnRule: probe.rule()}, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 2)
	assert.Equal(t, types.AgentRoleWorker, probe.asked[1].Role)
	require.NotNil(t, probe.asked[1].Lease)
	assert.Equal(t, row.ID, probe.asked[1].Lease.ID)
	assert.Equal(t, row.Paths.Write, probe.asked[1].Lease.Paths.Write, "the worker sees its whole lease row")
}

// A continue reports how long the addressed agent has been idle since magus last saw it,
// and nothing when magus never did.
func TestContinueReportsIdleTime(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	probe := &spawnRuleProbe{}
	deps := Dependencies{SpawnRule: probe.rule()}

	Judge(ctx, deps, Request{Input: claudeContinueEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 1)
	assert.Nil(t, probe.asked[0].Target.IdleMs, "an agent magus never saw has no idle time")

	Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	Judge(ctx, deps, Request{Input: finishedSpawnEnvelope, Host: "claude-code"})
	seen := hint.MarkerPath(cacheDir, FactsKey("claude-code", "8f2c6a1e"), agentSeenKind("a1b2c3"))
	aged := time.Now().Add(-10 * time.Minute)
	require.NoError(t, os.Chtimes(seen, aged, aged))

	Judge(ctx, deps, Request{Input: claudeContinueEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 3)
	idle := probe.asked[2].Target.IdleMs
	require.NotNil(t, idle)
	assert.GreaterOrEqual(t, *idle, (10 * time.Minute).Milliseconds(), "the name reads the clock filed under the id")

	byID := strings.Replace(claudeContinueEnvelope, `"to":"brisk-heron"`, `"to":"a1b2c3"`, 1)
	Judge(ctx, deps, Request{Input: byID, Host: "claude-code"})
	require.Len(t, probe.asked, 4)
	assert.GreaterOrEqual(t, *probe.asked[3].Target.IdleMs, (10 * time.Minute).Milliseconds(),
		"a cold continue without human approval does not restart the worker's clock")
}

// finishedSpawnEnvelope is claudeSpawnEnvelope's call after it ran, naming the child's id.
const finishedSpawnEnvelope = `{"session_id":"8f2c6a1e","hook_event_name":"PostToolUse","tool_name":"Agent",` +
	`"tool_input":{"description":"orchestrator/brisk-heron/implement adr 0002","prompt":"Implement ADR 0002.","name":"brisk-heron"},` +
	`"tool_response":{"status":"async_launched","agentId":"a1b2c3"}}`

// spawnBlob is the part of an agent_spawn request blob these tests read.
type spawnBlob struct {
	Target       string                 `json:"target"`
	RuleFailures []recorder.RuleFailure `json:"rule_failures"`
}

func readSpawnBlob(t *testing.T, cacheDir string, e journal.Call) spawnBlob {
	t.Helper()
	body, err := loggedPayload(cacheDir, e.Request.Ref)
	require.NoError(t, err)
	var got spawnBlob
	require.NoError(t, json.Unmarshal(body, &got))
	return got
}

// A syntax error left in the working tree cannot switch off the approved rule: the load
// failure no longer reads as "no rule registered", the approved side still denies, and
// the failure is reported and kept on the trail.
func TestBrokenWorkingTreeStillRunsTheApprovedRule(t *testing.T) {
	loadErr := errors.New("magusfile.buzz:3:1: expected expression")
	cases := []struct {
		name     string
		approved verdict.Verdict
		want     verdict.Decision
		by       string
	}{
		{"an approved deny still denies", verdict.Verdict{Decision: verdict.Deny, Reason: "Name a model."}, verdict.Deny, decidedByApproved},
		{"an approved defer reports the failure", verdict.Verdict{Decision: verdict.Defer}, verdict.Advise, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cacheDir := spawnFixture(t)
			approved := (&spawnRuleProbe{answer: tc.approved}).rule()
			deps := Dependencies{
				LoadFailure:       loadErr,
				ApprovedSpawnRule: func(context.Context) (workspace.SpawnRule, error) { return approved, nil },
			}
			v := Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
			assert.Equal(t, tc.want, v.Decision)
			if tc.want == verdict.Advise {
				assert.Contains(t, v.Context, "failed to load")
				assert.Contains(t, v.Context, loadErr.Error())
				assert.Contains(t, v.Context, "Only the built-in rules and the approved magus\\guard.spawn rule applied to this spawn.")
			}

			spawns := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
			require.Len(t, spawns, 1)
			assert.Equal(t, tc.by, callDecidedBy(spawns[0]))
			assert.Equal(t, []recorder.RuleFailure{{Side: decidedByWorktree, Error: "the magusfile failed to load: " + loadErr.Error()}},
				readSpawnBlob(t, cacheDir, spawns[0]).RuleFailures)
		})
	}
}

// A workspace advise joins a built-in one rather than being dropped behind it.
func TestWorkspaceAdviseJoinsABuiltInAdvise(t *testing.T) {
	row := jobtypes.Job{ID: "wave/worker", Agent: jobtypes.Instructed("the guard"), Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, State: jobtypes.StateRunning, Registered: 1}
	ctx, _ := fleetFixture(t, row)
	execHere(t, ctx, row.ID)

	probe := &spawnRuleProbe{answer: verdict.Verdict{Decision: verdict.Advise, Reason: "Add a Done when section."}}
	v := Judge(ctx, Dependencies{SpawnRule: probe.rule()}, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	assert.Equal(t, verdictWithRule("advise", string(advisorySharedCheckout)), unworded(v), "the built-in advice keeps its rule")
	assert.Contains(t, v.Context, "Add a Done when section.")
}

// A continuation is recorded like a spawn, naming the agent it addressed by its id.
func TestContinueIsRecordedOnTheTrail(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	deps := Dependencies{SpawnRule: (&spawnRuleProbe{}).rule()}
	Judge(ctx, deps, Request{Input: finishedSpawnEnvelope, Host: "claude-code"})
	Judge(ctx, deps, Request{Input: claudeContinueEnvelope, Host: "claude-code"})

	spawns := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
	require.Len(t, spawns, 1)
	assert.Equal(t, recorder.NameAgentContinue, spawns[0].Name)
	assert.Equal(t, spawnBlob{Target: "a1b2c3"}, readSpawnBlob(t, cacheDir, spawns[0]))
}

// parent is what the CALLING agent was spawned as, recorded from the finished spawn call
// that started it and looked up by the agent id its own later calls carry.
func TestSpawnRuleSeesTheCallersParent(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &spawnRuleProbe{}
	deps := Dependencies{SpawnRule: probe.rule()}

	Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 1)
	assert.Empty(t, probe.asked[0].Parent, "the root session has no parent")

	finished := `{"session_id":"8f2c6a1e","hook_event_name":"PostToolUse","tool_name":"Agent",` +
		`"tool_input":{"description":"orchestrator/brisk-heron/implement adr 0002","prompt":"Implement ADR 0002.","name":"brisk-heron"},` +
		`"tool_response":{"status":"async_launched","agentId":"a1b2c3"}}`
	assert.Equal(t, verdict.Defer, Judge(ctx, deps, Request{Input: finished, Host: "claude-code"}).Decision)
	require.Len(t, probe.asked, 1, "a finished spawn call is recorded, not judged")
	anonymous := `{"session_id":"8f2c6a1e","hook_event_name":"PostToolUse","tool_name":"Agent",` +
		`"tool_input":{"prompt":"Implement ADR 0002."},"tool_response":"done"}`
	assert.Equal(t, verdict.Defer, Judge(ctx, deps, Request{Input: anonymous, Host: "claude-code"}).Decision)
	require.Len(t, probe.asked, 1, "a finished call naming no child is still not judged a second time")

	helper := `{"session_id":"8f2c6a1e","agent_id":"a1b2c3","agent_type":"general-purpose","hook_event_name":"PreToolUse",` +
		`"tool_name":"Agent","tool_input":{"description":"brisk-heron/reviewer/read shell.go","prompt":"Review shell.go.","model":"haiku"}}`
	Judge(ctx, deps, Request{Input: helper, Host: "claude-code"})
	require.Len(t, probe.asked, 2)
	assert.Equal(t, "orchestrator/brisk-heron/implement adr 0002", probe.asked[1].Parent)

	unknown := `{"session_id":"8f2c6a1e","agent_id":"never-seen","hook_event_name":"PreToolUse",` +
		`"tool_name":"Agent","tool_input":{"prompt":"x"}}`
	Judge(ctx, deps, Request{Input: unknown, Host: "claude-code"})
	assert.Empty(t, probe.asked[2].Parent, "an agent whose spawn magus never saw finish has no recorded parent")

	Judge(ctx, deps, Request{Input: cursorGlueEnvelope, Host: "cursor"})
	assert.Empty(t, probe.asked[3].Parent, "a host with no subagent identity reports none")
}

// The spawn request names the calling subagent by the payload's id whether or not magus saw
// it spawned, so a rule can tell it from the main agent of the same session.
func TestSpawnRuleSeesTheHostsSubagentID(t *testing.T) {
	ctx, _ := spawnFixture(t)
	probe := &spawnRuleProbe{}
	deps := Dependencies{SpawnRule: probe.rule()}

	unseen := `{"session_id":"8f2c6a1e","agent_id":"never-seen","hook_event_name":"PreToolUse",` +
		`"tool_name":"Agent","tool_input":{"prompt":"x"}}`
	Judge(ctx, deps, Request{Input: unseen, Host: "claude-code"})
	Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 2)
	assert.Equal(t, types.SpawnRequest{
		Kind:       types.SpawnKindSpawn,
		Host:       "claude-code",
		Session:    probe.asked[1].Session,
		Checkout:   probe.asked[1].Checkout,
		Prompt:     "x",
		Agent:      "never-seen",
		Role:       types.AgentRoleRoot,
		Thread:     types.AgentThreadSub,
		ThreadFrom: types.ThreadReported,
	}, probe.asked[0], "the subagent reports the main session's id; magus never saw it spawned, so no Parent")
	assert.Empty(t, probe.asked[1].Agent, "the main agent carries no subagent id")
}

// A spawn titled for a live row carries the model tier the row was forked at; a title that
// names no row carries none.
func TestSpawnRuleSeesTheRowsModelTier(t *testing.T) {
	ctx := tierFixture(t, testModelTiers(t, "claude-code"), jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared, Validated: 1})
	probe := &spawnRuleProbe{}
	deps := Dependencies{SpawnRule: probe.rule()}

	judgeSpawn(ctx, t, deps, "haiku")
	Judge(ctx, deps, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 2)
	assert.Equal(t, &tier.Assignment{Name: "economy", Rank: 0, Skills: tier.SkillVariantFull, Source: tier.SourceMatrix,
		Reason: "two files", Site: "hack/tiers.buzz:12"}, probe.asked[0].ModelTier)
	assert.Nil(t, probe.asked[1].ModelTier)
}

// A row that owns a checkout runs its worker there, so the spawn needs no host isolation.
func TestSpawnRuleCountsARowsOwnCheckoutAsIsolation(t *testing.T) {
	ctx := tierFixture(t, testModelTiers(t, "claude-code"),
		jobtypes.Job{ID: "scout", ReadOnly: true, State: jobtypes.StateDeclared, Validated: 1},
		jobtypes.Job{ID: "other", ReadOnly: true, State: jobtypes.StateDeclared, Validated: 1})
	at, _ := ctx.Value(locationKey{}).(location)
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace})
	_, err := store.RecordWorktree(ctx, "scout", jobtypes.Worktree{Root: t.TempDir(), Source: at.workspace})
	require.NoError(t, err)

	probe := &spawnRuleProbe{}
	deps := Dependencies{SpawnRule: probe.rule()}
	judgeSpawn(ctx, t, deps, "haiku")
	Judge(ctx, deps, Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
		"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "Agent",
		"tool_input": map[string]any{"description": "orchestrator/scout other", "prompt": "Read internal/job and report."},
	})})
	require.Len(t, probe.asked, 2)
	assert.True(t, probe.asked[0].Isolated, "the title names a row with a checkout of its own")
	assert.False(t, probe.asked[1].Isolated, "a row with none still needs the host's isolation")
}

func TestSpawnRuleSeesTheCheckoutItWasJudgedIn(t *testing.T) {
	ctx, _ := spawnFixture(t)
	at, _ := ctx.Value(locationKey{}).(location)
	probe := &spawnRuleProbe{}
	Judge(ctx, Dependencies{SpawnRule: probe.rule()}, Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	require.Len(t, probe.asked, 1)
	assert.NotEmpty(t, at.workspace)
	assert.Equal(t, at.workspace, probe.asked[0].Checkout)
}

// callsOfKind returns matching calls oldest-first, so a
// lineage assertion reads in the order it happened.
func callsOfKind(t *testing.T, base string, kind journal.CallKind) []journal.Call {
	t.Helper()
	all, err := loggedCalls(t.Context(), base, 1000)
	require.NoError(t, err)
	var out []journal.Call
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Kind == kind {
			out = append(out, all[i])
		}
	}
	return out
}

// bindCaller records who as acting under id, the record bindOnExec writes.
func bindCaller(t *testing.T, ctx context.Context, who hookAttribution, id string) {
	t.Helper()
	at := hookLocation(ctx, Dependencies{})
	require.NoError(t, jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace}).Bind(who.caller(), id))
}

// execHere records id as taken in the fixture's checkout, as `magus job exec` does. The
// checkout is committed to git first, since exec reads its base from the tree.
func execHere(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	at := hookLocation(ctx, Dependencies{})
	commitCheckout(t, at.workspace)
	_, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace}).Exec(ctx, id)
	require.NoError(t, err)
}

// commitCheckout makes root a git checkout with everything it holds committed, and returns
// HEAD: a registered base is read from the checkout itself.
func commitCheckout(t *testing.T, root string) string {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		fixtureGit(t, root, "init", "-q", "-b", "main")
	}
	fixtureGit(t, root, "add", "-A")
	fixtureGit(t, root, "commit", "-q", "--allow-empty", "-m", "fixture")
	return fixtureGit(t, root, "rev-parse", "HEAD")
}

// linkedWorktree adds a worktree of the git checkout at main and returns it. Its link names
// main by the path given rather than the one git resolves, since that path is what main's
// job store is keyed on, and the two checkouts share the store only when the keys agree.
func linkedWorktree(t *testing.T, main string) string {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "worker")
	fixtureGit(t, main, "worktree", "add", "-q", "-b", "worker", wt)
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".git"),
		[]byte(fmt.Sprintf("gitdir: %s\n", filepath.Join(main, ".git", "worktrees", "worker"))), 0o644))
	return wt
}

// fixtureGit runs git in dir with no global or system config, so a developer's settings
// never reach a fixture, and returns its trimmed output.
func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	isolated := []string{"-C", dir, "-c", "user.name=magus test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.excludesFile=" + os.DevNull,
		"-c", "maintenance.auto=false", "-c", "gc.auto=0"}
	cmd := exec.Command("git", append(isolated, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
	return strings.TrimSpace(string(out))
}

// hookJSON renders an envelope the way a host writes it to the hook's stdin.
func hookJSON(t *testing.T, env map[string]any) string {
	t.Helper()
	body, err := json.Marshal(env)
	require.NoError(t, err)
	return string(body)
}

// finishedSpawn is Claude Code's PostToolUse for a background Agent call: the same
// tool_input the PreToolUse carried, and a response naming the child's id.
func finishedSpawn(t *testing.T, description, name, model, isolation, agentID string) string {
	t.Helper()
	input := map[string]any{"description": description, "prompt": "Carry the job to its done-when.", "subagent_type": "general-purpose", "run_in_background": true}
	for key, value := range map[string]string{"name": name, "model": model, "isolation": isolation} {
		if value != "" {
			input[key] = value
		}
	}
	response := map[string]any{"status": "async_launched", "agentId": agentID, "description": description}
	return hookJSON(t, map[string]any{"session_id": "8f2c6a1e", "transcript_path": "/Users/dev/.claude/projects/p/8f2c6a1e.jsonl", "cwd": "/Users/dev/repo", "permission_mode": "default", "hook_event_name": "PostToolUse", "tool_name": "Agent", "tool_input": input, "tool_use_id": "toolu_01", "tool_response": response})
}

// subagentStop is Claude Code's SubagentStop: no tool call, and the path of the
// subagent's own transcript.
func subagentStop(t *testing.T, agentID, transcript string) string {
	t.Helper()
	return hookJSON(t, map[string]any{"session_id": "8f2c6a1e", "transcript_path": "/Users/dev/.claude/projects/p/8f2c6a1e.jsonl", "cwd": "/Users/dev/repo", "permission_mode": "default", "hook_event_name": "SubagentStop", "stop_hook_active": false, "agent_id": agentID, "agent_type": "general-purpose", "agent_transcript_path": transcript})
}

// Transcript records shaped like a Claude Code subagent log: a user turn, two assistant
// turns carrying usage, then a tool result carrying none.
const (
	transcriptUser      = `{"parentUuid":null,"isSidechain":true,"agentId":"a1b2c3","type":"user","message":{"role":"user","content":"Carry the job to its done-when."},"uuid":"u1","timestamp":"2026-09-22T10:00:00.000Z"}`
	transcriptFirstTurn = `{"parentUuid":"u1","isSidechain":true,"agentId":"a1b2c3","type":"assistant","message":{"model":"claude-sonnet-4-5","id":"msg_01","type":"message","role":"assistant","content":[{"type":"text","text":"Reading the seam."}],"usage":{"input_tokens":3,"cache_creation_input_tokens":5120,"cache_read_input_tokens":14000,"output_tokens":42,"service_tier":"standard"}},"uuid":"a1","timestamp":"2026-09-22T10:00:04.000Z"}`
	transcriptLastTurn  = `{"parentUuid":"a1","isSidechain":true,"agentId":"a1b2c3","type":"assistant","message":{"model":"claude-sonnet-4-5","id":"msg_02","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_9","name":"Read","input":{"file_path":"/Users/dev/repo/types/spawn.go"}}],"usage":{"input_tokens":5,"cache_creation_input_tokens":800,"cache_read_input_tokens":19120,"output_tokens":210,"service_tier":"standard"}},"uuid":"a2","timestamp":"2026-09-22T10:00:09.000Z"}`
	transcriptToolReply = `{"parentUuid":"a2","isSidechain":true,"agentId":"a1b2c3","type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_9","content":"package types"}]},"uuid":"u2","timestamp":"2026-09-22T10:00:09.500Z"}`
	// transcriptLastTokens is transcriptLastTurn's input + cache read + cache write.
	transcriptLastTokens = int64(5 + 19120 + 800)
)

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent-a1b2c3.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644))
	return path
}

func TestLastContextUsageReadsTheTail(t *testing.T) {
	// A record bigger than the tail, so the only usage before it is out of reach.
	filler := fmt.Sprintf(`{"type":"user","message":{"role":"user","content":"%s"}}`, strings.Repeat("x", agentUsageTail+1024))
	cases := []struct {
		name string
		path func(t *testing.T) string
		want int64
		ok   bool
	}{
		{"the last usage record wins", func(t *testing.T) string {
			return writeTranscript(t, transcriptUser, transcriptFirstTurn, transcriptLastTurn, transcriptToolReply)
		}, transcriptLastTokens, true},
		{"a usage record after a cut first line", func(t *testing.T) string {
			return writeTranscript(t, transcriptFirstTurn, filler, transcriptLastTurn)
		}, transcriptLastTokens, true},
		{"usage only before the tail is not read", func(t *testing.T) string {
			return writeTranscript(t, transcriptFirstTurn, filler, transcriptToolReply)
		}, 0, false},
		{"no usage at all", func(t *testing.T) string {
			return writeTranscript(t, transcriptUser, transcriptToolReply)
		}, 0, false},
		{"a malformed line is skipped", func(t *testing.T) string {
			return writeTranscript(t, transcriptLastTurn, `{"type":"assistant","message":`)
		}, transcriptLastTokens, true},
		{"an empty file", func(t *testing.T) string { return writeTranscript(t) }, 0, false},
		{"a missing file", func(t *testing.T) string { return filepath.Join(t.TempDir(), "gone.jsonl") }, 0, false},
		{"a relative path", func(*testing.T) string { return "agent-a1b2c3.jsonl" }, 0, false},
		{"a directory", func(t *testing.T) string { return t.TempDir() }, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := lastContextUsage(tc.path(t))
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got.Tokens)
		})
	}
}

// A continue carries what magus recorded about its target: the title and model its spawn
// named, and the context size its host last reported. Addressed by name or by id alike.
func TestContinueTargetCarriesTheTargetsSpawnFacts(t *testing.T) {
	continueTo := func(to string) string {
		return fmt.Sprintf(`{"session_id":"8f2c6a1e","cwd":"/Users/dev/repo","hook_event_name":"PreToolUse",`+
			`"tool_name":"SendMessage","tool_input":{"to":"%s","message":"Now fix the review comments."},"tool_use_id":"toolu_02"}`, to)
	}
	tokens := transcriptLastTokens
	const title = "orchestrator/integrator guard-facts"
	// Positional: spawned, stopped, stopFirst, the address, the target wanted, whether the
	// idle clock is running.
	cases := []struct {
		name      string
		spawned   bool
		stopped   bool
		stopFirst bool
		to        string
		want      types.SpawnTarget
		wantIdle  bool
	}{
		{"by name, after the spawn and a stop", true, true, false, "brisk-heron",
			types.SpawnTarget{Agent: "brisk-heron", Description: title, Model: "sonnet", ContextTokens: &tokens}, true},
		{"by id, after the spawn and a stop", true, true, false, "a1b2c3",
			types.SpawnTarget{Agent: "a1b2c3", Description: title, Model: "sonnet", ContextTokens: &tokens}, true},
		{"before the host reported any usage", true, false, false, "brisk-heron",
			types.SpawnTarget{Agent: "brisk-heron", Description: title, Model: "sonnet"}, true},
		// A foreground spawn returns after its child stopped, so the stop is filed first.
		{"a stop filed before the spawn record", true, true, true, "a1b2c3",
			types.SpawnTarget{Agent: "a1b2c3", Description: title, Model: "sonnet", ContextTokens: &tokens}, true},
		{"an agent magus never saw", false, false, false, "ghost", types.SpawnTarget{Agent: "ghost"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := spawnFixture(t)
			probe := &spawnRuleProbe{}
			deps := Dependencies{SpawnRule: probe.rule()}
			transcript := writeTranscript(t, transcriptUser, transcriptFirstTurn, transcriptLastTurn, transcriptToolReply)
			stop := func() {
				assert.Equal(t, verdict.Defer, Judge(ctx, deps, Request{Input: subagentStop(t, "a1b2c3", transcript), Host: "claude-code"}).Decision)
			}
			if tc.stopped && tc.stopFirst {
				stop()
			}
			if tc.spawned {
				Judge(ctx, deps, Request{Input: finishedSpawn(t, title, "brisk-heron", "sonnet", "", "a1b2c3"), Host: "claude-code"})
			}
			if tc.stopped && !tc.stopFirst {
				stop()
			}
			require.Empty(t, probe.asked, "neither the stop nor the finished spawn is judged")

			Judge(ctx, deps, Request{Input: continueTo(tc.to), Host: "claude-code"})
			require.Len(t, probe.asked, 1)
			got := probe.asked[0].Target
			require.NotNil(t, got)
			if tc.wantIdle {
				require.NotNil(t, got.IdleMs, "the finished spawn started the clock")
				tc.want.IdleMs = got.IdleMs
			}
			assert.Equal(t, tc.want, *got)
		})
	}
}

// An agent record is published 0644, not with its temp file's 0600.
func TestAgentMarkerMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no POSIX modes")
	}
	facts := hint.NewGate(t.TempDir(), FactsKey("claude-code", "8f2c6a1e"))
	writeSpawnedAgent(facts, "a1b2c3", spawnedAgent{})

	fi, err := os.Stat(hint.MarkerPath(facts.CacheDir(), facts.Session(), spawnedAgentKind("a1b2c3")))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), fi.Mode().Perm())
}

// A marker that does not decode is absent, never a zero record that reads as present.
func TestCorruptMarkerReadsAsAbsent(t *testing.T) {
	facts := hint.NewGate(t.TempDir(), FactsKey("claude-code", "8f2c6a1e"))
	for _, kind := range []hint.MarkerKind{spawnedAgentKind("a1b2c3"), costStateKind, stallRecordKind} {
		path := hint.MarkerPath(facts.CacheDir(), facts.Session(), kind)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(`{"truncated`), 0o644))
	}

	_, ok := readMarker[spawnedAgent](facts, spawnedAgentKind("a1b2c3"))
	assert.False(t, ok)
	assert.Equal(t, costState{}, readCostState(facts))
	assert.Equal(t, stallRecord{}, readStall(facts))
}

// A stop for an agent magus never saw spawned still records its size, and a transcript
// with no usage records nothing rather than a zero.
func TestSubagentStopRecordsOnlyReportedUsage(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	facts := hint.NewGate(cacheDir, FactsKey("claude-code", "8f2c6a1e"))

	Judge(ctx, Dependencies{}, Request{Input: subagentStop(t, "a1b2c3", writeTranscript(t, transcriptUser)), Host: "claude-code"})
	_, ok := readSpawnedAgent(facts, "a1b2c3")
	assert.False(t, ok, "no usage, no record")

	Judge(ctx, Dependencies{}, Request{Input: subagentStop(t, "a1b2c3", writeTranscript(t, transcriptFirstTurn, transcriptLastTurn)), Host: "claude-code"})
	rec, ok := readSpawnedAgent(facts, "a1b2c3")
	require.True(t, ok)
	tokens := transcriptLastTokens
	assert.Equal(t, spawnedAgent{ContextTokens: &tokens}, rec)
}

// The rule reads the same job rows the guard graded the call against, through the
// snapshot magus\workspace().jobs answers from.
func TestSpawnRuleSeesTheGuardsJobRows(t *testing.T) {
	row := jobtypes.Job{ID: "guard-facts", Agent: jobtypes.Instructed("the seam"), Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, State: jobtypes.StateRunning, Registered: 1}
	ctx, _ := fleetFixture(t, row)
	var seen []jobs.Snapshot
	rule := func(ctx context.Context, _ types.SpawnRequest, _ hint.Gate) (verdict.Verdict, error) {
		snap, ok := jobs.SnapshotFromContext(ctx)
		require.True(t, ok, "the rule runs under the guard's rows")
		seen = append(seen, snap)
		return verdict.Verdict{}, nil
	}
	Judge(ctx, Dependencies{SpawnRule: rule}, Request{Input: claudeContinueEnvelope, Host: "claude-code"})
	require.Len(t, seen, 1)
	require.NoError(t, seen[0].Err)
	require.Len(t, seen[0].Rows, 1)
	assert.Equal(t, row.ID, seen[0].Rows[0].ID)
	assert.Equal(t, row.Paths.Write, seen[0].Rows[0].Paths.Write)
}

// A spawn titled `<parent>/<role> <job>` naming a live job attributes the child to it:
// the child's later calls are graded under that lease, and the child's first call records
// its checkout's base for a job that never reported one.
func TestSpawnTitleAttributesTheChildToItsJob(t *testing.T) {
	// base stands for the checkout's own HEAD, which each case reads once it has one.
	const base = "<the checkout's HEAD>"
	type outcome struct {
		Lease        string
		Denied       bool
		ReportedBase string
		Registered   bool
	}
	const title = "orchestrator/integrator guard-facts"
	running := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}}
	reported := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, ReportedBase: "77aa01c", Registered: 1}
	finished := jobtypes.Job{ID: "guard-facts", State: jobtypes.StatePass, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}}
	nested := jobtypes.Job{ID: "orchestrator/facts", Parent: "orchestrator", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}}
	// Positional: the spawn title, its isolation, an explicit --lease, the stored row, and
	// what the child's write then meets.
	cases := []struct {
		name, title, isolation, lease string
		row                           jobtypes.Job
		want                          outcome
		// elsewhere is a call whose reported directory is outside the checkout magus
		// resolved, which says nothing about where the child runs.
		elsewhere bool
	}{
		{"a live job, shared checkout", title, "", "", running, outcome{Lease: "guard-facts", ReportedBase: base, Registered: true}, false},
		{"a call placed outside the resolved checkout registers nothing", title, "worktree", "", running, outcome{Lease: "guard-facts", Denied: true}, true},
		{"an isolated child's base is recorded all the same", title, "worktree", "", running, outcome{Lease: "guard-facts", ReportedBase: base, Registered: true}, false},
		{"a job forked beneath the title's parent", "orchestrator/integrator facts", "", "", nested, outcome{Lease: "orchestrator/facts", ReportedBase: base, Registered: true}, false},
		{"a base already reported is kept", title, "", "", reported, outcome{Lease: "guard-facts", ReportedBase: "77aa01c", Registered: true}, false},
		{"a finished job attributes nothing", title, "", "", finished, outcome{}, false},
		{"a title in another form attributes nothing", "orchestrator/brisk-heron/implement adr 0002", "", "", running, outcome{}, false},
		{"a title naming no role attributes nothing", "orchestrator guard-facts", "", "", running, outcome{}, false},
		{"an explicit lease outranks the attribution", title, "", "other", running, outcome{Lease: "other", Denied: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, root := fleetFixture(t, tc.row)
			at := hookLocation(ctx, Dependencies{})
			deps := Dependencies{}
			target := filepath.Join(root, "internal", "guard", "guard.go")
			require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
			require.NoError(t, os.WriteFile(target, []byte("package guard\n"), 0o644))
			head := commitCheckout(t, root)
			want := tc.want
			if want.ReportedBase == base {
				want.ReportedBase = head
			}

			Judge(ctx, deps, Request{Input: finishedSpawn(t, tc.title, "brisk-heron", "sonnet", tc.isolation, "a1b2c3"), Host: "claude-code"})
			edit := map[string]any{"file_path": target, "old_string": "package guard", "new_string": "package guard // edited"}
			cwd := root
			if tc.elsewhere {
				cwd = t.TempDir()
			}
			write := hookJSON(t, map[string]any{"session_id": "8f2c6a1e", "agent_id": "a1b2c3", "agent_type": "general-purpose", "cwd": cwd, "permission_mode": "default", "hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": edit})
			v := Judge(ctx, deps, Request{Input: write, Host: "claude-code", Lease: tc.lease})

			rows, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace}).List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Equal(t, want, outcome{
				Lease:        v.Lease,
				Denied:       v.Decision == verdict.Deny,
				ReportedBase: rows[0].ReportedBase,
				Registered:   rows[0].Registered != 0,
			})
		})
	}
}

// The attribution is the agent's own: its parent, calling with no agent id, is not
// graded under the job it handed out.
func TestAttributionDoesNotReachTheParent(t *testing.T) {
	row := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, Registered: 1, ReportedBase: "77aa01c"}
	ctx, _ := fleetFixture(t, row)
	Judge(ctx, Dependencies{}, Request{Input: finishedSpawn(t, "orchestrator/integrator guard-facts", "", "", "", "a1b2c3"), Host: "claude-code"})
	v := Judge(ctx, Dependencies{}, Request{Input: `{"session_id":"8f2c6a1e","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`, Host: "claude-code"})
	assert.Empty(t, v.Lease)
}

// A worker spawned the documented way, a background Agent call titled for a live job, into
// its own worktree: its hooks run with a cache dir the spawner never wrote to, and its
// calls are still graded under the job, with its base recorded from its own checkout and
// the lease on every trail event.
func TestAWorkerInItsOwnWorktreeIsGradedUnderItsJob(t *testing.T) {
	row := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}}
	spawnerCtx, spawnerRoot := fleetFixture(t, row)
	spawnerHead := commitCheckout(t, spawnerRoot)
	// A linked worktree of the spawner's repository, which is what shares the job store.
	workerRoot, workerCache := linkedWorktree(t, spawnerRoot), t.TempDir()
	fixtureGit(t, workerRoot, "commit", "-q", "--allow-empty", "-m", "the worker's own")
	workerHead := fixtureGit(t, workerRoot, "rev-parse", "HEAD")
	require.NotEqual(t, spawnerHead, workerHead, "the worker's checkout is on a revision of its own")
	workerCtx := withSecrets(WithLocation(t.Context(), workerCache, workerRoot, workerRoot))
	deps := Dependencies{}

	Judge(spawnerCtx, deps, Request{Input: finishedSpawn(t, "orchestrator/fix guard-facts", "guard-facts", "opus", "worktree", "a1b2c3"), Host: "claude-code"})

	edit := func(rel string) verdict.Judgment {
		target := filepath.Join(workerRoot, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
		require.NoError(t, os.WriteFile(target, []byte("package x\n"), 0o644))
		input := map[string]any{"file_path": target, "old_string": "package x", "new_string": "package y"}
		return Judge(workerCtx, deps, Request{Host: "claude-code", Input: hookJSON(t, map[string]any{
			"session_id": "8f2c6a1e", "agent_id": "a1b2c3", "agent_type": "general-purpose", "cwd": workerRoot,
			"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": input,
		})})
	}
	type graded struct {
		Decision verdict.Decision
		Lease    string
		From     jobtypes.LeaseSource
	}
	inside, outside := edit("internal/guard/guard.go"), edit("internal/job/store.go")
	assert.Equal(t, graded{verdict.Defer, "guard-facts", jobtypes.LeaseSourceBinding}, graded{inside.Decision, inside.Lease, jobtypes.LeaseSource(inside.LeaseFrom)})
	assert.Equal(t, graded{verdict.Deny, "guard-facts", jobtypes.LeaseSourceBinding}, graded{outside.Decision, outside.Lease, jobtypes.LeaseSource(outside.LeaseFrom)})

	rows, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: workerCache, Root: workerRoot}).List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	rev, _ := types.ParseCheckpointToken(rows[0].ReportedBase)
	assert.Equal(t, workerHead, rev, "the base is read from the worker's checkout, not the spawner's")

	events := callsOfKind(t, workerCache, journal.CallKindAgentCommand)
	require.Len(t, events, 2)
	for _, e := range events {
		assert.Equal(t, graded{Lease: "guard-facts", From: jobtypes.LeaseSourceBinding}, graded{Lease: e.Lease, From: e.LeaseFrom})
	}
}

// A subagent's first call registers its job in the checkout that call runs in, which the
// sweep later stats: a registration in the spawner's checkout would outlive the worker's
// worktree and keep the job live forever.
func TestRegisterAgentBaseRecordsTheCallersCheckout(t *testing.T) {
	row := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, Validated: 1}
	_, spawnerRoot := fleetFixture(t, row)
	head := commitCheckout(t, spawnerRoot)
	workerRoot := linkedWorktree(t, spawnerRoot)
	worker := location{cacheDir: t.TempDir(), workspace: workerRoot, dir: workerRoot}
	deps := Dependencies{}

	require.True(t, registerAgentBase(t.Context(), deps, worker, row.ID))
	assert.False(t, registerAgentBase(t.Context(), deps, worker, row.ID), "a job registers once")

	rows, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: worker.cacheDir, Root: workerRoot}).List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	abs, err := filepath.Abs(workerRoot)
	require.NoError(t, err)
	// The store stamps the schema, the times, who registered and the holder; they are copied
	// across so the rest of the row is compared whole.
	got := rows[0]
	// The fork's authority predates the spawner's later commit.
	assert.NotEqual(t, head, got.Authority)
	assert.Equal(t, jobtypes.Job{
		ID:           row.ID,
		Paths:        jobtypes.Paths{Write: row.Paths.Write},
		State:        jobtypes.StateRunning,
		ReportedBase: head,
		BaseVerdict:  got.BaseVerdict,
		RegisteredBy: got.RegisteredBy,
		Authority:    got.Authority,
		ForkedIn:     got.ForkedIn,
		Registered:   got.Registered,
		CheckoutRoot: abs,
		// A linked checkout the fork did not run in is adopted.
		Worktree:   &jobtypes.Worktree{Root: abs, Source: got.ForkedIn, Base: head, Created: got.Worktree.Created},
		Generation: 1,
		Validated:  row.Validated,
		Created:    got.Created,
		Updated:    got.Updated,
	}, got)
}

// An isolated worker registers on its first call, at the revision its worktree was created
// on, and only then switches to the branch it was handed. The registration follows it there
// rather than staying frozen on a diverged creation base; a worker whose own commit moved
// a matching checkout is not re-registered, since its commit would read as a divergence.
func TestRegisterAgentBaseFollowsADivergedCheckout(t *testing.T) {
	// Commits of one fixture repository, by role: the checkpoint the job was handed, the
	// revision the worktree was created on, and one more.
	const checkpoint, created, other = "checkpoint", "created", "other"
	for _, tc := range []struct {
		name string
		// reported is where the checkout stood when it first registered, and live where it
		// stands at the call; "" for live is a checkout whose revision cannot be read.
		reported, live string
		wantBase       string
		wantVerdict    jobtypes.BaseVerdict
	}{
		{"switched onto its checkpoint", created, checkpoint, checkpoint, jobtypes.BaseMatch},
		{"switched onto another base", created, other, other, jobtypes.BaseDiverged},
		{"still where it registered", created, created, created, jobtypes.BaseDiverged},
		{"a commit on its checkpoint", checkpoint, other, checkpoint, jobtypes.BaseMatch},
		{"no revision to read", created, "", created, jobtypes.BaseDiverged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := jobtypes.Job{ID: "lease-life", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}}
			ctx, root := fleetFixture(t, row)
			at := hookLocation(ctx, Dependencies{})
			revs := map[string]string{}
			for _, role := range []string{checkpoint, created, other} {
				revs[role] = commitCheckout(t, root)
			}
			store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace})
			_, err := store.Update(ctx, row.ID, func(u *jobtypes.Job) { u.Checkpoint = revs[checkpoint] })
			require.NoError(t, err)
			fixtureGit(t, root, "checkout", "-q", revs[tc.reported])
			_, err = store.Exec(ctx, row.ID)
			require.NoError(t, err)
			if tc.live != "" {
				fixtureGit(t, root, "checkout", "-q", revs[tc.live])
			}
			deps := Dependencies{
				Revision: func(_ context.Context, dir, rev string) string {
					assert.Equal(t, []string{root, ""}, []string{dir, rev}, "the revision is read from the worker's checkout")
					return revs[tc.live]
				},
			}

			wrote := registerAgentBase(ctx, deps, at, row.ID)

			rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Equal(t, []any{tc.wantBase != tc.reported, revs[tc.wantBase], tc.wantVerdict},
				[]any{wrote, rows[0].ReportedBase, rows[0].BaseVerdict})
		})
	}
}

// A diverged worker that exits after a commit keeps its exit. Exec would reopen
// the row, and the worker's next call after `job exit` would read it running.
func TestRegisterAgentBaseLeavesAnExitedRowExited(t *testing.T) {
	row := jobtypes.Job{ID: "lease-life", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}}
	ctx, root := fleetFixture(t, row)
	at := hookLocation(ctx, Dependencies{})
	checkpoint, created, committed := commitCheckout(t, root), commitCheckout(t, root), commitCheckout(t, root)
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace})
	_, err := store.Update(ctx, row.ID, func(u *jobtypes.Job) { u.Checkpoint = checkpoint })
	require.NoError(t, err)
	fixtureGit(t, root, "checkout", "-q", created)
	_, err = store.Exec(ctx, row.ID)
	require.NoError(t, err)
	_, err = store.Update(ctx, row.ID, func(u *jobtypes.Job) { u.State = jobtypes.StateExited })
	require.NoError(t, err)
	fixtureGit(t, root, "checkout", "-q", committed)
	deps := Dependencies{Revision: func(context.Context, string, string) string { return committed }}

	wrote := registerAgentBase(ctx, deps, at, row.ID)

	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, []any{false, jobtypes.StateExited, created},
		[]any{wrote, rows[0].State, rows[0].ReportedBase})
}

// A registration the job store refuses (another checkout holds the job) is not tried again
// until the row changes: each try reads the checkout's base, a VCS process, for nothing.
func TestRegisterAgentBaseStopsAfterARefusal(t *testing.T) {
	row := jobtypes.Job{ID: "lease-life", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, CheckoutRoot: t.TempDir()}
	ctx, root := fleetFixture(t, row)
	commitCheckout(t, root)
	at := hookLocation(ctx, Dependencies{})

	require.False(t, refusalRemembered(t, ctx, at, row.ID))
	assert.False(t, registerAgentBase(ctx, Dependencies{}, at, row.ID))
	assert.True(t, refusalRemembered(t, ctx, at, row.ID), "the refused row is not tried again")
	assert.False(t, registerAgentBase(ctx, Dependencies{}, at, row.ID))

	changed := row
	changed.CheckoutRoot = ""
	assert.NotEqual(t, agentBaseRefusedKind(row, at.workspace), agentBaseRefusedKind(changed, at.workspace), "a changed row is tried again")
}

// A registration that fails for a reason that passes, here a cancelled wait for a store
// lock another process holds, is tried again on the next call: remembering it would refuse
// the worker's writes for as long as the row stands. That holds for a row another checkout
// holds too: only the store's holder refusal is remembered, never the row's look.
func TestRegisterAgentBaseRetriesAPassingFailure(t *testing.T) {
	t.Run("a declared row", func(t *testing.T) {
		row := jobtypes.Job{ID: "lease-life", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}}
		ctx, root := fleetFixture(t, row)
		commitCheckout(t, root)
		at := hookLocation(ctx, Dependencies{})

		withLapsedLock(t, ctx, at, func(lapsed context.Context) {
			assert.False(t, registerAgentBase(lapsed, Dependencies{}, at, row.ID))
		})
		assert.True(t, registerAgentBase(ctx, Dependencies{}, at, row.ID), "the lapsed try is not remembered as a refusal")
	})
	t.Run("a row another checkout holds", func(t *testing.T) {
		row := jobtypes.Job{ID: "lease-life", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, CheckoutRoot: t.TempDir()}
		ctx, root := fleetFixture(t, row)
		commitCheckout(t, root)
		at := hookLocation(ctx, Dependencies{})

		withLapsedLock(t, ctx, at, func(lapsed context.Context) {
			assert.False(t, registerAgentBase(lapsed, Dependencies{}, at, row.ID))
		})
		assert.False(t, refusalRemembered(t, ctx, at, row.ID), "the lapsed try is tried again")
		assert.False(t, registerAgentBase(ctx, Dependencies{}, at, row.ID), "the holder refuses")
		assert.True(t, refusalRemembered(t, ctx, at, row.ID), "the holder's refusal is not tried again")
	})
}

// refusalRemembered reports whether registerAgentBase remembered the job store refusing
// id's row as it now stands, which is what keeps it from trying that row again.
func refusalRemembered(t *testing.T, ctx context.Context, at location, id string) bool {
	t.Helper()
	rows, err := leaseRows(ctx, at)
	require.NoError(t, err)
	for _, row := range rows {
		if row.ID == id {
			return hint.NewGate(at.cacheDir, agentBaseRefusals).AlreadyFired(agentBaseRefusedKind(row, at.workspace))
		}
	}
	t.Fatalf("no row %s", id)
	return false
}

// withLapsedLock runs fn with a cancelled context while another process holds the job
// store's lock.
func withLapsedLock(t *testing.T, ctx context.Context, at location, fn func(lapsed context.Context)) {
	t.Helper()
	path, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace}).Path()
	require.NoError(t, err)
	lapsed, cancel := context.WithCancel(ctx)
	cancel()
	require.NoError(t, file.WithLock(ctx, path+".lock", 0, func() error {
		fn(lapsed)
		return nil
	}))
}

// A checkout's current revision is read once per judgment, however many rules compare
// against it; a named revision is read each time.
func TestRevisionIsReadOncePerJudgment(t *testing.T) {
	reads := 0
	deps := Dependencies{
		Revision:  func(context.Context, string, string) string { reads++; return "9c0ffee" },
		revisions: &checkoutRevisions{current: map[string]string{}},
	}
	for range 3 {
		assert.Equal(t, "9c0ffee", deps.revision(t.Context(), "/w", ""))
	}
	deps.revision(t.Context(), "/w", "HEAD~1")
	assert.Equal(t, 2, reads)
}

// The command and path glue forward one field of the event, not the envelope, so the
// subagent id arrives as --agent beside the extracted command. It must attribute exactly as
// the envelope's agent_id does, or every subagent shell call is graded as its parent's.
func TestAgentFlagAttributesAnExtractedCommandToTheSubagentsJob(t *testing.T) {
	row := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, Registered: 1, ReportedBase: "77aa01c"}
	ctx, _ := fleetFixture(t, row)
	Judge(ctx, Dependencies{}, Request{Input: finishedSpawn(t, "orchestrator/integrator guard-facts", "", "", "", "a1b2c3"), Host: "claude-code"})

	child := Judge(ctx, Dependencies{}, Request{Input: "ls", Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"})
	assert.Equal(t, "guard-facts", child.Lease, "a subagent's extracted command is graded under its job")

	parent := Judge(ctx, Dependencies{}, Request{Input: "ls", Host: "claude-code", Session: "8f2c6a1e"})
	assert.Empty(t, parent.Lease, "the same command with no agent id is the parent's")
}

type spawnCorrectionSuite struct{ suite.Suite }

func TestASpawnCorrection(t *testing.T) { suite.Run(t, new(spawnCorrectionSuite)) }

// A worker corrected on its own thread, with no continue, spends what follows the
// rejection on the next submission.
func (s *spawnCorrectionSuite) TestUsageAfterARejectionIsTheNextSubmissions() {
	t := s.T()
	row := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, Registered: 1, Generation: 1, ReportedBase: "77aa01c"}
	ctx, _ := fleetFixture(t, row)
	at := hookLocation(ctx, Dependencies{})
	store := jobs.NewStore(at.jobs())
	start := time.Now().Add(-time.Minute)
	attempt, err := store.StartAttempt(ctx, row.ID, start)
	s.Require().NoError(err)
	Judge(ctx, Dependencies{}, Request{Input: finishedSpawn(t, "orchestrator/integrator guard-facts", "", "", "", "a1b2c3"), Host: "claude-code"})

	rejected := start.Add(30 * time.Second).Unix()
	live, err := store.ChangeLiveAttempt(ctx, row.ID, func(a *jobtypes.Attempt) bool {
		a.FileResult(jobtypes.Result{}, &jobtypes.Rejection{Submission: a.Submission(), At: rejected}, rejected)
		return true
	})
	s.Require().NoError(err)
	s.Require().Equal(2, live.Submission())

	call := hookJSON(t, map[string]any{"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}, "agent_id": "a1b2c3", "agent_type": "general-purpose"})
	Judge(ctx, Dependencies{}, Request{Input: call, Host: "claude-code"})

	events := make([]session.LoadEvent, 2)
	for i, ms := range []int64{(rejected - 5) * 1000, (rejected + 5) * 1000} {
		events[i] = session.LoadEvent{Session: "a1b2c3", Event: session.AgentEvent{Host: "claude-code", Kind: session.EventUsage, AtMs: ms, Usage: &session.Usage{Parent: "8f2c6a1e"}}}
	}
	JoinSpawnUsage(events, at.cacheDir)

	before, after := events[0].Event.Assignment, events[1].Event.Assignment
	s.Require().NotNil(before)
	s.Require().NotNil(after)
	s.Equal(session.SpawnAssignment{ExecutionID: before.ExecutionID, Job: row.ID, Attempt: attempt.N, Generation: 1, Submission: 1}, *before)
	s.Equal(session.SpawnAssignment{ExecutionID: after.ExecutionID, Job: row.ID, Attempt: attempt.N, Generation: 1, Submission: 2}, *after)
	s.NotEqual(before.ExecutionID, after.ExecutionID)
}

// A spawn title is the spawner's claim, and any process can pipe a spawn envelope into
// `magus shell`. A leased worker that names another live job must not be graded under it
// through a child id it made up; it may hand out only its own lease or a job forked beneath
// it. An unleased spawner, the orchestrator or a person, may name any live job.
func TestASpawnAttributesOnlyAJobItsSpawnerCanHandOut(t *testing.T) {
	running := func(id, parent string) jobtypes.Job {
		return jobtypes.Job{ID: id, Parent: parent, State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{fmt.Sprintf("internal/%s/**", id)}}, Registered: 1, Generation: 1, ReportedBase: "77aa01c"}
	}
	ctx, root := fleetFixture(t, running("worker-job", ""), running("victim-job", ""), running("sub-job", "worker-job"), running("grandchild-job", "sub-job"))
	cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
	bindCaller(t, ctx, hookAttribution{Host: "claude-code", Session: "worker-session"}, "worker-job")
	facts := hint.NewGate(cacheDir, hookAttribution{Host: "claude-code", Session: "worker-session"}.factsKey())

	spawn := func(title, child string) {
		t.Helper()
		env := strings.Replace(finishedSpawn(t, title, "", "", "", child), `"session_id":"8f2c6a1e"`, `"session_id":"worker-session"`, 1)
		Judge(ctx, Dependencies{}, Request{Input: env, Host: "claude-code"})
	}
	graded := func(child string) verdict.Judgment {
		return Judge(ctx, Dependencies{}, Request{Input: "ls", Host: "claude-code", Session: "worker-session", Agent: child})
	}

	spawn("worker/forger victim-job", "forged")
	rec, ok := readSpawnedAgent(facts, "forged")
	require.True(t, ok)
	assert.Empty(t, jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: root}).Bound(jobs.Caller{Host: "claude-code", Session: "worker-session", Agent: "forged"}),
		"a leased spawner cannot hand out a job outside its own tree")
	assert.Equal(t, "victim-job", rec.UntrustedJob, "the claim is kept for a reader")
	assert.Empty(t, graded("forged").Lease, "no record answers for the forged child, and it never reads its spawner's")

	store := jobs.NewStore(hookLocation(ctx, Dependencies{}).jobs())
	start := time.Now().Add(-time.Minute)
	attempt, err := store.StartAttempt(ctx, "grandchild-job", start)
	require.NoError(t, err)
	spawn("worker/integrator grandchild-job", "helper")
	assert.Equal(t, "grandchild-job", graded("helper").Lease, "a job forked beneath the spawner's lease is its to hand out")

	trusted, forged := &session.Usage{Parent: "worker-session"}, &session.Usage{Parent: "worker-session"}
	trusted.Job = "victim-job"
	events := []session.LoadEvent{
		{Session: "helper", Event: session.AgentEvent{Host: "claude-code", Kind: session.EventUsage, Usage: trusted}},
		{Session: "forged", Event: session.AgentEvent{Host: "claude-code", Kind: session.EventUsage, Usage: forged}},
	}
	JoinSpawnUsage(events, cacheDir)
	require.NotNil(t, events[0].Event.Assignment)
	first := *events[0].Event.Assignment
	require.NotEmpty(t, first.ExecutionID)
	assert.Equal(t, session.SpawnAssignment{
		ExecutionID: first.ExecutionID, Job: "grandchild-job", Attempt: attempt.N, Generation: 1, Submission: 1,
	}, first)
	assert.Equal(t, "victim-job", trusted.Job)
	assert.Nil(t, events[1].Event.Assignment)

	spawn("worker/replay grandchild-job", "helper")
	events[0].Event.Assignment = nil
	JoinSpawnUsage(events, cacheDir)
	require.Equal(t, &first, events[0].Event.Assignment)

	// Reusing the thread must leave its earlier responses with their own attempt.
	rec, ok = readSpawnedAgent(facts, "helper")
	require.True(t, ok)
	next := attempt
	next.N++
	rec.observeExecution(running("grandchild-job", "sub-job"), next, start.UnixMilli()+10000)
	writeSpawnedAgent(facts, "helper", rec)
	replay := []session.LoadEvent{events[0], events[0], events[0]}
	for i, ms := range []int64{start.UnixMilli(), start.UnixMilli() + 11000, 0} {
		replay[i].Event.Assignment = nil
		replay[i].Event.AtMs = ms
	}
	JoinSpawnUsage(replay, cacheDir)
	assert.Equal(t, &first, replay[0].Event.Assignment)
	require.NotNil(t, replay[1].Event.Assignment)
	assert.NotEqual(t, first.ExecutionID, replay[1].Event.Assignment.ExecutionID)
	assert.Equal(t, next.N, replay[1].Event.Assignment.Attempt)
	assert.Nil(t, replay[2].Event.Assignment)

	spawn("worker/integrator worker-job", "twin")
	assert.Equal(t, "worker-job", graded("twin").Lease, "its own lease is its to hand out")
}

// BAGGAGE reaches a hook from the host's environment, so it is the one lease answer a
// worker, or the orchestrator that spawned it, can rewrite from a shell. A spawn record
// and a checkout's binding are records, and each outranks it; the claim answers only
// when neither does. The trail records which source answered.
func TestARecordOutranksTheBaggageClaim(t *testing.T) {
	running := func(id string) jobtypes.Job {
		return jobtypes.Job{ID: id, State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{fmt.Sprintf("internal/%s/**", id)}}, Registered: 1, ReportedBase: "77aa01c"}
	}
	ctx, _ := fleetFixture(t, running("agent-job"), running("bound-job"), running("claimed-job"))
	cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
	bindCaller(t, ctx, hookAttribution{Host: "claude-code", Session: "bound-session"}, "bound-job")
	Judge(ctx, Dependencies{}, Request{Input: finishedSpawn(t, "orchestrator/integrator agent-job", "", "", "", "a1b2c3"), Host: "claude-code"})
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=claimed-job")

	type answer struct {
		Lease string
		From  jobtypes.LeaseSource
	}
	for name, tc := range map[string]struct {
		req  Request
		want answer
	}{
		"the claim, when no record answers": {
			Request{Input: "ls", Host: "claude-code", Session: "free-session"},
			answer{"claimed-job", jobtypes.LeaseSourceEnvironment},
		},
		"the session's binding over the claim": {
			Request{Input: "ls", Host: "claude-code", Session: "bound-session"},
			answer{"bound-job", jobtypes.LeaseSourceContested},
		},
		"the subagent's job over the claim": {
			Request{Input: "ls", Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"},
			answer{"agent-job", jobtypes.LeaseSourceContested},
		},
		"an explicit flag over every record": {
			Request{Input: "ls", Host: "claude-code", Session: "bound-session", Lease: "agent-job"},
			answer{"agent-job", jobtypes.LeaseSourceContested},
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := Judge(ctx, Dependencies{}, tc.req)
			assert.Equal(t, tc.want, answer{v.Lease, jobtypes.LeaseSource(v.LeaseFrom)})

			events := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
			require.NotEmpty(t, events)
			last := events[len(events)-1]
			assert.Equal(t, tc.want, answer{last.Lease, last.LeaseFrom}, "the trail records the same answer")
		})
	}
}

// bashCall is Claude Code's PreToolUse for a Bash call, from the subagent agent inside
// session, or from the root session when agent is "".
func bashCall(t *testing.T, session, agent, command string) string {
	t.Helper()
	env := map[string]any{"session_id": session, "cwd": "/Users/dev/repo", "hook_event_name": "PreToolUse",
		"tool_name": "Bash", "tool_input": map[string]any{"command": command}}
	if agent != "" {
		env["agent_id"], env["agent_type"] = agent, "general-purpose"
	}
	return hookJSON(t, env)
}

// graded is what a verdict says about who acted: whether it refused, and under which lease.
type graded struct {
	Denied bool
	Lease  string
	From   jobtypes.LeaseSource
}

func gradedAs(v verdict.Judgment) graded {
	return graded{v.Decision == verdict.Deny, v.Lease, jobtypes.LeaseSource(v.LeaseFrom)}
}

// TestASubagentsExecNeverBindsItsParent is the 2026-09-26 incident. An orchestrator spawned
// a researcher in the foreground, so no spawn response attributed it while it ran, and the
// researcher ran `magus job exec` on a read-only job in the orchestrator's checkout. The
// CLI wrote a checkout-wide marker, the orchestrator's session fell back to it, and its
// next `job fork` and `git merge` were refused as the worker's.
func TestASubagentsExecNeverBindsItsParent(t *testing.T) {
	research := jobtypes.Job{ID: "linux-platform-design", Parent: "harness-audit", Agent: jobtypes.Instructed("research only"), ReadOnly: true, State: jobtypes.StateDeclared, Checkpoint: "23558048b"}
	ctx, root := fleetFixture(t,
		jobtypes.Job{ID: "harness-audit", Agent: jobtypes.Instructed("the audit"), State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}},
		research)
	cacheDir := hookLocation(ctx, Dependencies{}).cacheDir
	const session = "8f2c6a1e"

	// The foreground spawn's PreToolUse; its PostToolUse lands only after the child stops.
	foreground := strings.Replace(claudeSpawnEnvelope, `"run_in_background":true`, `"run_in_background":false`, 1)
	require.NotEqual(t, verdict.Deny, Judge(ctx, Dependencies{}, Request{Input: foreground, Host: "claude-code"}).Decision)

	took := Judge(ctx, Dependencies{}, Request{Input: bashCall(t, session, "a1b2c3", "./magus job exec "+research.ID), Host: "claude-code"})
	require.Equal(t, graded{}, gradedAs(took), "the child held nothing when it took the job")
	commitCheckout(t, root)
	_, err := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: root}).Exec(ctx, research.ID)
	require.NoError(t, err, "the CLI half of the exec")

	child := Judge(ctx, Dependencies{}, Request{Input: bashCall(t, session, "a1b2c3", "ls"), Host: "claude-code"})
	assert.Equal(t, graded{Lease: research.ID, From: jobtypes.LeaseSourceBinding}, gradedAs(child), "the child is graded under the job it took")

	got := map[string]graded{}
	for _, command := range []string{"./magus job fork harness-audit/next --instructions 'the next step'", "git merge linux-platform-design"} {
		got[command] = gradedAs(Judge(ctx, Dependencies{}, Request{Input: bashCall(t, session, "", command), Host: "claude-code"}))
	}
	assert.Equal(t, map[string]graded{
		"./magus job fork harness-audit/next --instructions 'the next step'": {},
		"git merge linux-platform-design":                                    {},
	}, got, "the parent sharing the child's session and checkout acts under nothing")

	lease, from := jobs.ActingLease(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir}, "")
	assert.Equal(t, graded{}, graded{Lease: lease, From: from}, "a process that is not a hook, the sandbox's run included, reads no binding either")
}

// Exec binds exactly the identity the host named on the call, through either door, and
// nobody sharing its session or checkout.
func TestExecBindsTheCallersIdentity(t *testing.T) {
	running := func(id string) jobtypes.Job {
		return jobtypes.Job{ID: id, State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{fmt.Sprintf("internal/%s/**", id)}}, Registered: 1, ReportedBase: "77aa01c"}
	}
	ctx, root := fleetFixture(t, running("session-job"), running("agent-job"), running("tool-job"))
	commitCheckout(t, root)

	Judge(ctx, Dependencies{}, Request{Input: "magus job exec session-job", Host: "codex", Session: "s1"})
	Judge(ctx, Dependencies{}, Request{Input: "magus --root . job exec agent-job", Host: "claude-code", Session: "s2", Agent: "a1"})
	tool := hookJSON(t, map[string]any{"session_id": "s3", "hook_event_name": "PreToolUse", "tool_name": "mcp__magus__client",
		"tool_input": map[string]any{"script": `import "magus"; magus\job("tool-job").register();`}})
	Judge(ctx, Dependencies{}, Request{Input: tool, Host: "claude-code"})

	got := map[string]string{}
	for name, req := range map[string]Request{
		"the session-only caller":   {Input: "ls", Host: "codex", Session: "s1"},
		"the subagent":              {Input: "ls", Host: "claude-code", Session: "s2", Agent: "a1"},
		"the job tool's caller":     {Input: "ls", Host: "claude-code", Session: "s3"},
		"the subagent's parent":     {Input: "ls", Host: "claude-code", Session: "s2"},
		"a sibling subagent":        {Input: "ls", Host: "claude-code", Session: "s2", Agent: "a2"},
		"the session on other host": {Input: "ls", Host: "claude-code", Session: "s1"},
		"an identity-less caller":   {Input: "ls"},
	} {
		got[name] = Judge(ctx, Dependencies{}, req).Lease
	}
	assert.Equal(t, map[string]string{
		"the session-only caller":   "session-job",
		"the subagent":              "agent-job",
		"the job tool's caller":     "tool-job",
		"the subagent's parent":     "",
		"a sibling subagent":        "",
		"the session on other host": "",
		"an identity-less caller":   "",
	}, got)
}

// A job that has exited or ended holds its caller to nothing, so the next exec takes the
// next job with nothing to give up first. Exited is live, yet nobody is required to wait
// on it, so a caller held to it could be stuck for good. A job a verdict ended has
// released its caller by the time the exec is graded.
func TestExecAfterAnEndedJobRebinds(t *testing.T) {
	for _, state := range []jobtypes.State{jobtypes.StateExited, jobtypes.StatePass, jobtypes.StateFail, jobtypes.StateNoReturn} {
		t.Run(string(state), func(t *testing.T) {
			held := jobtypes.Job{ID: "held-job", State: state, Paths: jobtypes.Paths{Write: []string{"internal/held/**"}}, Registered: 1}
			next := jobtypes.Job{ID: "next-job", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"internal/next/**"}}}
			ctx, _ := fleetFixture(t, held, next)
			who := hookAttribution{Host: "claude-code", Session: "s1", Agent: "a1"}
			bindCaller(t, ctx, who, held.ID)

			v := Judge(ctx, Dependencies{}, Request{Input: "magus job exec next-job", Host: who.Host, Session: who.Session, Agent: who.Agent})
			want := graded{}
			if state.Live() {
				want = graded{Lease: held.ID, From: jobtypes.LeaseSourceBinding}
			}
			assert.Equal(t, want, gradedAs(v))
			assert.Equal(t, jobs.Binding{Job: next.ID}, boundJob(who, hookLocation(ctx, Dependencies{})))
		})
	}
}

// A job still declared or running holds its caller: taking another is how a worker would
// be graded against a boundary nobody handed it. Taking its own again passes.
func TestExecUnderARunningJobIsRefused(t *testing.T) {
	for _, state := range []jobtypes.State{jobtypes.StateDeclared, jobtypes.StateRunning} {
		t.Run(string(state), func(t *testing.T) {
			held := jobtypes.Job{ID: "held-job", State: state, Paths: jobtypes.Paths{Write: []string{"internal/held/**"}}, Registered: 1}
			other := jobtypes.Job{ID: "other-job", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"internal/other/**"}}}
			ctx, _ := fleetFixture(t, held, other)
			who := hookAttribution{Host: "claude-code", Session: "s1", Agent: "a1"}
			bindCaller(t, ctx, who, held.ID)
			judge := func(input string) graded {
				return gradedAs(Judge(ctx, Dependencies{}, Request{Input: input, Host: who.Host, Session: who.Session, Agent: who.Agent}))
			}

			assert.Equal(t, graded{Denied: true, Lease: held.ID, From: jobtypes.LeaseSourceBinding}, judge("magus job exec other-job"))
			assert.Equal(t, graded{Denied: true, Lease: held.ID, From: jobtypes.LeaseSourceBinding}, judge("client op=register id=other-job"))
			assert.Equal(t, graded{Lease: held.ID, From: jobtypes.LeaseSourceBinding}, judge("magus job exec held-job"))
			assert.Equal(t, jobs.Binding{Job: held.ID}, boundJob(who, hookLocation(ctx, Dependencies{})), "a refused exec rebinds nothing")
		})
	}
}

// A worker its spawn already attributed is bound; its exec records the base and binds
// nothing new, here or in the checkout.
func TestAttributedWorkersExecIsIdempotent(t *testing.T) {
	row := jobtypes.Job{ID: "guard-facts", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/guard/**"}}, Registered: 1, ReportedBase: "77aa01c"}
	ctx, _ := fleetFixture(t, row)
	Judge(ctx, Dependencies{}, Request{Input: finishedSpawn(t, "orchestrator/integrator guard-facts", "", "", "", "a1b2c3"), Host: "claude-code"})
	who := hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
	at := hookLocation(ctx, Dependencies{})
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace})
	jobs, err := store.Path()
	require.NoError(t, err)
	records := func() []string {
		entries, err := os.ReadDir(filepath.Join(filepath.Dir(jobs), "agents"))
		require.NoError(t, err)
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		return names
	}
	before := records()
	require.Len(t, before, 1, "the spawn recorded the child")

	v := Judge(ctx, Dependencies{}, Request{Input: bashCall(t, who.Session, who.Agent, "magus job exec guard-facts"), Host: "claude-code"})
	assert.Equal(t, graded{Lease: row.ID, From: jobtypes.LeaseSourceBinding}, gradedAs(v))

	assert.Equal(t, before, records(), "no second record")
	assert.Equal(t, row.ID, store.Bound(who.caller()))
	_, err = os.Stat(at.jobs().MarkerPath())
	assert.True(t, os.IsNotExist(err), "no checkout record")
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	assert.Equal(t, "77aa01c", rows[0].ReportedBase, "the base already reported is kept")
}

// denyEverySpawn is a magusfile whose spawn rule denies every spawn.
const denyEverySpawn = `import "magus";

magus\guard.spawn(fun (req: SpawnRequest) > GuardVerdict {
    return magus\guard.deny("Name a model.");
});
`

// committedSpawnRule is a git repository whose committed magusfile is denyEverySpawn and
// whose working tree then holds worktree in its place.
func committedSpawnRule(t *testing.T, worktree string) string {
	t.Helper()
	r := testkit.NewRepository(t, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": denyEverySpawn})
	r.Magusfile(worktree)
	return r.Root()
}

func loadRules(t *testing.T, root string) *WorkspaceRules {
	t.Helper()
	rules, err := LoadWorkspaceRules(t.Context(), root, types.VCSOptions{})
	require.NoError(t, err, "the working tree still loads")
	return rules
}

// A fresh checkout has no lineage recording that a spawn rule ever existed, so deleting the
// rule from its working tree must not be what decides whether the approved rule is asked.
func TestApprovedRuleAppliesAfterTheWorkingTreeDeletesIt(t *testing.T) {
	m := loadRules(t, committedSpawnRule(t, "import \"magus\";\n"))
	require.Nil(t, m.SpawnRule(), "the working tree registers no rule")

	ctx, _ := spawnFixture(t)
	v := Judge(ctx, Dependencies{SpawnRule: m.SpawnRule(), ApprovedSpawnRule: m.ApprovedSpawnRule},
		Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	assert.Equal(t, verdict.Judgment{APIVersion: v.APIVersion, Decision: verdict.Deny, Reason: "Name a model.", Rule: workspaceSpawnRule, Lease: v.Lease, LeaseFrom: v.LeaseFrom}, v)
}

// Resolving the approved rule is the one part of a spawn an agent can slow down, so running
// out of time denies rather than letting the working tree's looser rule stand alone.
func TestSlowApprovedRuleDenies(t *testing.T) {
	m := loadRules(t, committedSpawnRule(t, `import "magus";

magus\guard.spawn(fun (req: SpawnRequest) > GuardVerdict {
    return magus\guard.defer();
});
`))
	require.NotNil(t, m.SpawnRule())

	slow := func(ctx context.Context) (workspace.SpawnRule, error) {
		<-ctx.Done()
		return m.ApprovedSpawnRule(ctx)
	}

	ctx, cacheDir := spawnFixture(t)
	ctx, cancel := context.WithTimeout(ctx, judgeReserve+600*time.Millisecond)
	defer cancel()
	v := Judge(ctx, Dependencies{SpawnRule: m.SpawnRule(), ApprovedSpawnRule: slow},
		Request{Input: claudeSpawnEnvelope, Host: "claude-code"})
	assert.Equal(t, verdictWithRule("deny", workspaceSpawnRule), unworded(v))
	assert.Regexp(t, `Not judged: magus did not finish judging a subagent spawn: resolving the approved magus\\guard\.spawn rule did not finish within \d+ms`, v.Reason)

	spawns := callsOfKind(t, cacheDir, journal.CallKindAgentSpawn)
	require.Len(t, spawns, 1)
	assert.Equal(t, decidedByApproved, callDecidedBy(spawns[0]))
	failures := readSpawnBlob(t, cacheDir, spawns[0]).RuleFailures
	require.Len(t, failures, 2, "under one deadline the working tree's rule has none left after the approved resolve")
	assert.Equal(t, decidedByApproved, failures[0].Side)
	assert.Regexp(t, `^resolving the rule did not finish within \d+ms$`, failures[0].Error)
	assert.Equal(t, recorder.RuleFailure{Side: decidedByWorktree, Error: "the rule had no time left before the guard's deadline"}, failures[1])
	require.NotEmpty(t, guardPhases(spawns[0]))
	assert.Equal(t, phaseApprovedResolve, guardPhases(spawns[0])[0].Name)
	assert.True(t, guardPhases(spawns[0])[0].Lapsed)
}

// Codex reports a finished spawn's response as a string holding JSON, and its v2 spawn
// names the child by path rather than by id.
func TestSpawnedAgentIDShapes(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		response any
		want     string
	}{
		"a map, camel case":     {map[string]any{"agentId": "a1b2c3"}, "a1b2c3"},
		"a map, snake case":     {map[string]any{"agent_id": "a1b2c3"}, "a1b2c3"},
		"a JSON string":         {`{"agent_id":"019e4c22-1b3d-7e90-8c44-5a6f7d8e9012","nickname":"Hubble"}`, "019e4c22-1b3d-7e90-8c44-5a6f7d8e9012"},
		"a JSON string, v2":     {`{"task_name":"/root/audit_guard"}`, "/root/audit_guard"},
		"a map, v2":             {map[string]any{"task_name": "/root/audit_guard", "nickname": "Hubble"}, "/root/audit_guard"},
		"an id beats a path":    {`{"agent_id":"a1b2c3","task_name":"/root/x"}`, "a1b2c3"},
		"a string, not JSON":    {"Agent spawned", ""},
		"a JSON string, a list": {`["a1b2c3"]`, ""},
		"an empty string":       {"", ""},
		"no response":           {nil, ""},
		"a number":              {42.0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, spawnedAgentID(tc.response))
		})
	}
}

// The PostToolUse of a Codex spawn_agent carries the response as a string, and the
// decoder must hand its child id on.
func TestDecodeHookEnvelopeSpawnCodexResponse(t *testing.T) {
	t.Parallel()

	req, ok := decodeTestEnvelope(t, `{"session_id":"019e4c21","cwd":"/Users/dev/repo","hook_event_name":"PostToolUse","tool_name":"spawn_agent",`+
		`"tool_input":{"message":"Audit internal/guard.","agent_type":"explorer"},"tool_use_id":"call_Qx8aTz1uJm",`+
		`"tool_response":"{\"agent_id\":\"019e4c22-1b3d-7e90-8c44-5a6f7d8e9012\",\"nickname\":\"Hubble\"}"}`)
	require.True(t, ok)
	assert.True(t, req.IsSpawn)
	assert.True(t, req.AfterCall)
	assert.Equal(t, "019e4c22-1b3d-7e90-8c44-5a6f7d8e9012", req.SpawnedAgent)
}

// Codex records usage as event_msg/token_count lines in its rollout. Its input_tokens
// already counts the cached tokens, so the size is that figure and no sum.
func TestTranscriptUsageCodexTokenCount(t *testing.T) {
	const (
		started = `{"timestamp":"2026-10-13T09:14:02.100Z","type":"event_msg","payload":{"type":"task_started","turn_id":"019e4c21"}}`
		first   = `{"timestamp":"2026-10-13T09:14:09.500Z","type":"event_msg","payload":{"type":"token_count","info":{` +
			`"total_token_usage":{"input_tokens":30673,"cached_input_tokens":11008,"output_tokens":314,"reasoning_output_tokens":56,"total_tokens":30987},` +
			`"last_token_usage":{"input_tokens":30673,"cached_input_tokens":11008,"output_tokens":314,"reasoning_output_tokens":56,"total_tokens":30987},` +
			`"model_context_window":258400},"rate_limits":{"primary":{"used_percent":4.0}}}}`
		last = `{"timestamp":"2026-10-13T09:14:21.900Z","type":"event_msg","payload":{"type":"token_count","info":{` +
			`"total_token_usage":{"input_tokens":93120,"cached_input_tokens":61000,"output_tokens":901,"reasoning_output_tokens":120,"total_tokens":94021},` +
			`"last_token_usage":{"input_tokens":62447,"cached_input_tokens":50000,"output_tokens":587,"reasoning_output_tokens":64,"total_tokens":63034},` +
			`"model_context_window":258400},"rate_limits":{"primary":{"used_percent":5.0}}}}`
		rateLimitsOnly = `{"timestamp":"2026-10-13T09:14:22.000Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"primary":{"used_percent":5.0}}}}`
		otherEvent     = `{"timestamp":"2026-10-13T09:14:22.100Z","type":"event_msg","payload":{"type":"agent_message","message":"done"}}`
	)

	t.Run("the last count wins, with its window", func(t *testing.T) {
		got, ok := lastContextUsage(writeTranscript(t, started, first, last, otherEvent))
		require.True(t, ok)
		assert.Equal(t, types.ContextWindow{Tokens: 62447, Window: 258400, Source: types.ContextFromTranscript}, got)
	})
	t.Run("a count with no info is skipped", func(t *testing.T) {
		got, ok := lastContextUsage(writeTranscript(t, first, rateLimitsOnly))
		require.True(t, ok)
		assert.Equal(t, int64(30673), got.Tokens)
	})
	t.Run("no count at all", func(t *testing.T) {
		_, ok := lastContextUsage(writeTranscript(t, started, rateLimitsOnly, otherEvent))
		assert.False(t, ok)
	})
	t.Run("a Claude Code record reports no window", func(t *testing.T) {
		got, ok := lastContextUsage(writeTranscript(t, transcriptLastTurn))
		require.True(t, ok)
		assert.Equal(t, transcriptLastTokens, got.Tokens)
		assert.Zero(t, got.Window)
	})
	t.Run("a stop files the size and the window", func(t *testing.T) {
		ctx, cacheDir := spawnFixture(t)
		facts := hint.NewGate(cacheDir, FactsKey("claude-code", "8f2c6a1e"))
		Judge(ctx, Dependencies{}, Request{Input: subagentStop(t, "a1b2c3", writeTranscript(t, first, last)), Host: "claude-code"})
		rec, ok := readSpawnedAgent(facts, "a1b2c3")
		require.True(t, ok)
		tokens := int64(62447)
		assert.Equal(t, spawnedAgent{ContextTokens: &tokens, ContextWindow: 258400}, rec)
	})
}

// A session bound to a job it exited is graded under the job its BAGGAGE claims, when that
// one is still declared or running: a resumed worker handed a new job was judged as the
// one it had finished, so every write to its new paths was refused. The binding is
// released, and the claim answers from then on. Without a claim, or with one naming no job
// in flight, the exited job still holds, since a rejected wait sends its holder back to it.
func TestAnExitedBindingYieldsToABaggageClaim(t *testing.T) {
	who := hookAttribution{Host: "claude-code", Session: "s1", Agent: "a1"}
	row := func(id string, state jobtypes.State) jobtypes.Job {
		return jobtypes.Job{ID: id, State: state, Paths: jobtypes.Paths{Write: []string{fmt.Sprintf("internal/%s/**", id)}}, Registered: 1, ReportedBase: "77aa01c"}
	}
	for _, tc := range []struct {
		name  string
		held  jobtypes.State
		claim string
		want  graded
		bound jobs.Binding
	}{
		{"an exited job and a claim on a running one", jobtypes.StateExited, "next-job",
			graded{Lease: "next-job", From: jobtypes.LeaseSourceEnvironment}, jobs.Binding{}},
		{"an exited job and a claim on a declared one", jobtypes.StateExited, "fresh-job",
			graded{Lease: "fresh-job", From: jobtypes.LeaseSourceEnvironment}, jobs.Binding{}},
		{"an exited job and no claim", jobtypes.StateExited, "",
			graded{Lease: "held-job", From: jobtypes.LeaseSourceBinding}, jobs.Binding{Job: "held-job"}},
		{"an exited job and a claim on itself", jobtypes.StateExited, "held-job",
			graded{Lease: "held-job", From: jobtypes.LeaseSourceBinding}, jobs.Binding{Job: "held-job"}},
		{"an exited job and a claim on another exited one", jobtypes.StateExited, "done-job",
			graded{Lease: "held-job", From: jobtypes.LeaseSourceContested}, jobs.Binding{Job: "held-job"}},
		{"an exited job and a claim on no job", jobtypes.StateExited, "absent-job",
			graded{Lease: "held-job", From: jobtypes.LeaseSourceContested}, jobs.Binding{Job: "held-job"}},
		{"a running job outranks the claim", jobtypes.StateRunning, "next-job",
			graded{Lease: "held-job", From: jobtypes.LeaseSourceContested}, jobs.Binding{Job: "held-job"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := fleetFixture(t, row("held-job", tc.held), row("next-job", jobtypes.StateRunning),
				row("fresh-job", jobtypes.StateDeclared), row("done-job", jobtypes.StateExited))
			bindCaller(t, ctx, who, "held-job")
			if tc.claim != "" {
				t.Setenv(recorder.EnvBaggage, fmt.Sprintf("%s=%s", recorder.BaggageLease, tc.claim))
			} else {
				t.Setenv(recorder.EnvBaggage, "")
			}

			v := Judge(ctx, Dependencies{}, Request{Input: bashCall(t, who.Session, who.Agent, "ls"), Host: who.Host})
			assert.Equal(t, tc.want, gradedAs(v), v.Reason)
			assert.Equal(t, tc.bound, boundJob(who, hookLocation(ctx, Dependencies{})), "the caller's record")
		})
	}
}

// No guard test reads this machine's broker: a full budget there would advise on every
// root spawn the tests expect to pass.
func init() {
	budgetSnapshot = func(context.Context) (budget.Snapshot, error) {
		return budget.Snapshot{}, errors.New("no broker in a guard test")
	}
}

// standBudget makes s the budget every spawn reads until the test ends. Callers never run
// in parallel, since the reader is the package's.
func standBudget(t *testing.T, s budget.Snapshot) {
	t.Helper()
	was := budgetSnapshot
	budgetSnapshot = func(context.Context) (budget.Snapshot, error) { return s, nil }
	t.Cleanup(func() { budgetSnapshot = was })
}

// The orchestrator waits for the build budget so its workers never do: a spawn into a
// full budget is told how full it is and what holds it, and a worker's own spawn is not.
func TestSpawnIntoAFullBuildBudgetIsAdvised(t *testing.T) {
	ctx, _ := spawnFixture(t)
	spawn := func(session, agent string) verdict.Judgment {
		env := map[string]any{
			"session_id": session, "hook_event_name": "PreToolUse", "tool_name": "Agent",
			"tool_input": map[string]any{"description": "orchestrator/impl pricing", "prompt": "Carry it out."},
		}
		if agent != "" {
			env["agent_id"] = agent
		}
		return Judge(ctx, Dependencies{}, Request{Input: hookJSON(t, env), Host: "claude-code"})
	}
	since := time.Now().Add(-6 * time.Minute)
	full := budget.Snapshot{BudgetSlots: 2, HeldSlots: 2, Holders: []budget.Claimant{
		{Project: ".", Target: "go-test", Dir: "/w/a", Since: since},
		{Project: "docs", Target: "lint", Dir: "/w/b", Since: since.Add(time.Minute)},
	}}

	standBudget(t, budget.Snapshot{BudgetSlots: 2, HeldSlots: 1})
	assert.Equal(t, verdict.Defer, spawn("budget-room", "").Decision, "a free slot says nothing")

	standBudget(t, full)
	v := spawn("budget-full", "")
	require.Equal(t, verdict.Judgment{Decision: verdict.Advise, Rule: string(denyRuleSleepPoll)}, judgedAs(v))
	assert.Contains(t, v.Context, "slots 2/2")
	assert.Contains(t, v.Context, "go-test . in /w/a, has held its seat 6m")
	assert.Equal(t, verdict.Advise, spawn("budget-full", "").Decision, "each spawn into a full budget hears it")
	assert.Equal(t, verdict.Defer, spawn("budget-worker", "a1b2c3").Decision, "a worker reports a full budget rather than waiting on it")
}

func TestSpawnIntoAFullBudgetSkipsAdviceForAWorkerThatRunsNoTarget(t *testing.T) {
	check := rawCheck("go-test", ".")
	full := budget.Snapshot{BudgetSlots: 2, HeldSlots: 2}
	for _, tc := range []struct {
		name   string
		row    jobtypes.Job
		advise bool
	}{
		{"read-only without a check", jobtypes.Job{ReadOnly: true}, false},
		{"read-only with a check", jobtypes.Job{ReadOnly: true, Check: check}, true},
		{"read-only with a check postcondition", jobtypes.Job{ReadOnly: true, Postconditions: []jobtypes.Postcondition{{Kind: jobtypes.PostconditionKindCheck, Check: check}}}, true},
		{"read-only with a paths postcondition only", jobtypes.Job{ReadOnly: true, Postconditions: []jobtypes.Postcondition{{Kind: jobtypes.PostconditionKindPaths, Paths: []string{"a/**"}}}}, false},
		{"write paths", jobtypes.Job{Paths: jobtypes.Paths{Write: []string{"a/**"}}}, true},
		{"read-only with write paths", jobtypes.Job{ReadOnly: true, Paths: jobtypes.Paths{Write: []string{"a/**"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			standBudget(t, full)
			tc.row.ID, tc.row.State, tc.row.Validated = "scout-job", jobtypes.StateDeclared, 1
			ctx, _ := fleetFixture(t, tc.row)
			v := Judge(ctx, Dependencies{}, Request{Input: hookJSON(t, map[string]any{
				"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": "Agent",
				"tool_input": map[string]any{"description": "orchestrator/impl scout-job", "prompt": "Carry it out."},
			}), Host: "claude-code"})
			assert.Equal(t, tc.advise, v.Rule == string(denyRuleSleepPoll), v.Context)
		})
	}
}

type SpawnUnisolatedSuite struct {
	suite.Suite
}

func TestSpawnUnisolatedSuite(t *testing.T) { suite.Run(t, new(SpawnUnisolatedSuite)) }

func (s *SpawnUnisolatedSuite) spawn(row jobtypes.Job, isolated bool, own func(root string) *jobtypes.Worktree) verdict.Judgment {
	t := s.T()
	ctx, root := fleetFixture(t, row)
	at := hookLocation(ctx, Dependencies{})
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: at.cacheDir, Root: at.workspace})
	_, err := store.Update(ctx, row.ID, func(u *jobtypes.Job) { u.Validated = 1 })
	require.NoError(t, err)
	if own != nil {
		_, err = store.RecordWorktree(ctx, row.ID, *own(root))
		require.NoError(t, err)
	}
	input := map[string]any{"description": "orchestrator/impl guard-facts", "prompt": "Carry the job."}
	if isolated {
		input["isolation"] = "worktree"
	}
	return Judge(ctx, Dependencies{}, Request{Input: hookJSON(t, map[string]any{
		"session_id": "8f2c6a1e", "hook_event_name": "PreToolUse", "tool_name": "Agent",
		"tool_input": input,
	}), Host: "claude-code"})
}

func (s *SpawnUnisolatedSuite) writer() jobtypes.Job {
	return jobtypes.Job{ID: "guard-facts", State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"a/**"}}}
}

// Host isolation is how a writer gets a checkout of its own: exec adopts it.
func (s *SpawnUnisolatedSuite) TestIsolatedWritingRowWithNoCheckoutPasses() {
	v := s.spawn(s.writer(), true, nil)
	assert.NotEqual(s.T(), string(denyRuleSpawnUnisolatedRow), v.Rule, v.Reason)
}

// An adopted checkout nobody took moves to the host's, even the spawner's own.
func (s *SpawnUnisolatedSuite) TestRowWhoseAdoptedCheckoutIsTheSpawnersPasses() {
	v := s.spawn(s.writer(), true, func(root string) *jobtypes.Worktree { return &jobtypes.Worktree{Root: root} })
	assert.NotEqual(s.T(), string(denyRuleSpawnUnisolatedRow), v.Rule, v.Reason)
}

func (s *SpawnUnisolatedSuite) TestRowWhoseForkMadeItsCheckoutIsDenied() {
	v := s.spawn(s.writer(), true, func(root string) *jobtypes.Worktree { return &jobtypes.Worktree{Root: root + "-made", Made: true} })
	require.Equal(s.T(), verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleSpawnUnisolatedRow)}, judgedAs(v), v.Context)
	assert.Contains(s.T(), v.Reason, "-made, the checkout its fork made")

	v = s.spawn(s.writer(), false, func(root string) *jobtypes.Worktree { return &jobtypes.Worktree{Root: root + "-made", Made: true} })
	assert.NotEqual(s.T(), string(denyRuleSpawnUnisolatedRow), v.Rule, "without isolation the worker can take it there")
}

func (s *SpawnUnisolatedSuite) TestTheRefusalNamesTheRecordRoute() {
	v := s.spawn(s.writer(), true, func(root string) *jobtypes.Worktree { return &jobtypes.Worktree{Root: root + "-made", Made: true} })
	require.Equal(s.T(), verdict.Deny, v.Decision)
	assert.Contains(s.T(), v.Reason, "job fork --dry-run")
}

func (s *SpawnUnisolatedSuite) TestReadOnlyRowPasses() {
	row := s.writer()
	row.ReadOnly = true
	row.Paths.Write = nil
	v := s.spawn(row, true, nil)
	assert.NotEqual(s.T(), string(denyRuleSpawnUnisolatedRow), v.Rule)
}

func (s *SpawnUnisolatedSuite) TestRowWithItsOwnCheckoutPasses() {
	v := s.spawn(s.writer(), true, func(root string) *jobtypes.Worktree { return &jobtypes.Worktree{Root: root + "-own"} })
	assert.NotEqual(s.T(), string(denyRuleSpawnUnisolatedRow), v.Rule)
}

func (s *SpawnUnisolatedSuite) TestNonIsolatedSpawnPasses() {
	v := s.spawn(s.writer(), false, nil)
	assert.NotEqual(s.T(), string(denyRuleSpawnUnisolatedRow), v.Rule)
}
