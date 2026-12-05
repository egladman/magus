package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/job"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// Transcript lines shaped like Claude Code 2.1.295's, cut from a subagent log and a root
// log of 2026-10-13: the calls that start a background task, the results that name its
// id, and the records that end it.
const (
	bgSearchCall    = `{"parentUuid":"fc15","isSidechain":true,"agentId":"a05d44b006f8f68af","message":{"model":"claude-opus-5-5","type":"message","role":"assistant","content":[{"type":"tool_use","id":"toolu_01LEU9","name":"Bash","input":{"command":"cd ~/.claude/projects; grep -rhoE 'denied' --include='*.jsonl' . | sort | uniq -c","run_in_background":true},"caller":{"type":"direct"}}]},"type":"assistant","uuid":"327c","timestamp":"2026-10-13T11:37:41.120Z"}`
	bgSearchResult  = `{"parentUuid":"327c","isSidechain":true,"agentId":"a05d44b006f8f68af","type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_01LEU9","type":"tool_result","content":"Command running in background with ID: bc0m5o2bg. Output is being written to: /private/tmp/claude-501/p/s/tasks/bc0m5o2bg.output. You will be notified when it completes. To check interim output, use Read on that file path.","is_error":false}]},"uuid":"2aef","timestamp":"2026-10-13T11:37:42.674Z"}`
	bgSearchDenied  = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_01LEU9","type":"tool_result","content":"denied [symbol-search]: a text search of the tree","is_error":true}]},"uuid":"2af0","timestamp":"2026-10-13T11:37:42.700Z"}`
	bgSearchErrored = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_01LEU9","type":"tool_result","content":"Command running in background with ID: bc0m5o2bg. failed to start","is_error":true}]},"uuid":"2af1","timestamp":"2026-10-13T11:37:42.800Z"}`
	bgSearchDone    = `{"parentUuid":"be04","isSidechain":true,"agentId":"a05d44b006f8f68af","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>bc0m5o2bg</task-id>\n<tool-use-id>toolu_01LEU9</tool-use-id>\n<output-file>/private/tmp/claude-501/p/s/tasks/bc0m5o2bg.output</output-file>\n<status>completed</status>\n<summary>Background command \"grep\" completed (exit code 0)</summary>\n</task-notification>","commandMode":"task-notification","origin":{"kind":"task-notification","producer":"session-task"}},"type":"attachment","uuid":"f850","timestamp":"2026-10-13T11:38:57.259Z"}`

	movedCall   = `{"parentUuid":"0c59","isSidechain":true,"agentId":"a05d44b006f8f68af","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_012PTz","name":"Bash","input":{"command":"grep -rhoE 'git (rm|mv)' --include='*.jsonl' ."}}]},"type":"assistant","uuid":"0c5a","timestamp":"2026-10-13T11:42:00.000Z"}`
	movedResult = `{"parentUuid":"0c5a","isSidechain":true,"agentId":"a05d44b006f8f68af","type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_012PTz","type":"tool_result","content":"Command did not complete within its 120s timeout and was moved to the background (ID: bwu4rorj7). Output is being written to: /private/tmp/claude-501/p/s/tasks/bwu4rorj7.output. You will be notified when it completes. To check interim output, use Read on that file path.\nSession cwd remains /Users/dev/repo; directory changes made by the backgrounded command do not apply to subsequent commands.","is_error":false}]},"uuid":"3eb6","timestamp":"2026-10-13T11:44:00.000Z"}`
	movedStop   = `{"parentUuid":"958e","isSidechain":true,"agentId":"a05d44b006f8f68af","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01DSoU","name":"TaskStop","input":{"task_id":"bwu4rorj7"},"caller":{"type":"direct"}}]},"type":"assistant","uuid":"facc","timestamp":"2026-10-13T11:47:06.000Z"}`
	// A read of the task's output that waits: it names the task and stops nothing.
	movedRead = `{"isSidechain":true,"message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01Rd","name":"TaskOutput","input":{"task_id":"bwu4rorj7","block":true,"timeout":30000}}]},"type":"assistant","uuid":"r1","timestamp":"2026-10-13T11:46:00.000Z"}`

	bgWatchCall   = `{"isSidechain":true,"agentId":"a248ebb0781a027a9","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_019mBZ","name":"Monitor","input":{"command":"until grep -q . /tmp/t.output; do sleep 3; done; echo done","description":"wait for push test run","timeout_ms":600000,"persistent":"false"}}]},"type":"assistant","uuid":"m1","timestamp":"2026-10-13T12:00:00.000Z"}`
	bgWatchResult = `{"isSidechain":true,"agentId":"a248ebb0781a027a9","type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_019mBZ","type":"tool_result","content":"Monitor started (task bpbnai1yv, expires in 10m unless the source ends first; you get one notice at expiry - re-arm if you still need the watch). You will be notified on each event. Keep working - do not poll or sleep."}]},"uuid":"m2","timestamp":"2026-10-13T12:00:01.000Z"}`
	bgWatchEvent  = `{"isSidechain":true,"agentId":"a248ebb0781a027a9","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>bpbnai1yv</task-id>\n<summary>Monitor event: \"wait for push test run\"</summary>\n<event>[pass] magus (cached, 10ms)</event>\n</task-notification>","commandMode":"task-notification"},"type":"attachment","uuid":"m3","timestamp":"2026-10-13T12:01:00.000Z"}`
	bgWatchEnded  = `{"isSidechain":true,"agentId":"a248ebb0781a027a9","attachment":{"type":"queued_command","prompt":"<task-notification>\n<task-id>bpbnai1yv</task-id>\n<tool-use-id>toolu_019mBZ</tool-use-id>\n<status>completed</status>\n<summary>Monitor \"wait for push test run\" stream ended</summary>\n<event>done</event>\n</task-notification>","commandMode":"task-notification"},"type":"attachment","uuid":"m4","timestamp":"2026-10-13T12:02:00.000Z"}`

	// A root session records a notice twice: queued, then delivered as the user's turn.
	rootNoticeQueued    = `{"type":"queue-operation","operation":"enqueue","timestamp":"2026-10-13T11:38:57.000Z","sessionId":"6696e31d","content":"<task-notification>\n<task-id>bc0m5o2bg</task-id>\n<tool-use-id>toolu_01LEU9</tool-use-id>\n<status>failed</status>\n<summary>Background command failed</summary>\n</task-notification>"}`
	rootNoticeDelivered = `{"parentUuid":"x","isSidechain":false,"type":"user","message":{"role":"user","content":"<task-notification>\n<task-id>bwu4rorj7</task-id>\n<tool-use-id>toolu_012PTz</tool-use-id>\n<status>stopped</status>\n</task-notification>"},"origin":{"kind":"task-notification","producer":"session-task"},"timestamp":"2026-10-13T11:50:00.000Z"}`

	// An agent quoting a notice in its reply, and a search printing one: neither ends a task.
	quotedNotice  = `{"isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"The notice read <task-notification><task-id>bc0m5o2bg</task-id><status>completed</status></task-notification>."}]},"type":"assistant","uuid":"q1","timestamp":"2026-10-13T11:39:00.000Z"}`
	searchPrinted = `{"isSidechain":true,"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_01LEU9","type":"tool_result","content":"12 <task-notification><task-id>bc0m5o2bg</task-id><status>completed</status></task-notification>"}]},"uuid":"q2","timestamp":"2026-10-13T11:39:30.000Z"}`
)

func bgTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, s)
	require.NoError(t, err)
	return at
}

func TestLiveBackgroundTasks(t *testing.T) {
	searchStarted := bgTime(t, "2026-10-13T11:37:41.120Z")
	movedStarted := bgTime(t, "2026-10-13T11:42:00Z")
	watchStarted := bgTime(t, "2026-10-13T12:00:00Z")
	search := backgroundTask{ID: "bc0m5o2bg", Command: "cd ~/.claude/projects; grep -rhoE 'denied' --include='*.jsonl' . | sort | uniq -c", Started: searchStarted, Output: "/private/tmp/claude-501/p/s/tasks/bc0m5o2bg.output"}
	moved := backgroundTask{ID: "bwu4rorj7", Command: "grep -rhoE 'git (rm|mv)' --include='*.jsonl' .", Started: movedStarted, Output: "/private/tmp/claude-501/p/s/tasks/bwu4rorj7.output", Moved: true}
	watch := backgroundTask{ID: "bpbnai1yv", Command: "until grep -q . /tmp/t.output; do sleep 3; done; echo done", Started: watchStarted, Expires: watchStarted.Add(10 * time.Minute)}
	persistent := strings.Replace(bgWatchCall, `"persistent":"false"`, `"persistent":true`, 1)
	noWatchExpiry := watch
	noWatchExpiry.Expires = time.Time{}
	heardWatch := watch
	heardWatch.Heard = bgTime(t, "2026-10-13T12:01:00Z")

	cases := []struct {
		name  string
		lines []string
		now   time.Time
		want  []backgroundTask
	}{
		{"a backgrounded call with no notice is live", []string{bgSearchCall, bgSearchResult}, searchStarted.Add(4 * time.Hour), []backgroundTask{search}},
		{"its completion notice ends it", []string{bgSearchCall, bgSearchResult, bgSearchDone}, searchStarted.Add(4 * time.Hour), nil},
		{"a backgrounded call with no result is not yet a task", []string{bgSearchCall}, searchStarted.Add(time.Hour), nil},
		{"a denied backgrounded call leaves no task", []string{bgSearchCall, bgSearchDenied}, searchStarted.Add(time.Hour), nil},
		{"an errored result that quotes an id starts no task", []string{bgSearchCall, bgSearchErrored}, searchStarted.Add(time.Hour), nil},
		{"a call moved to the background is live", []string{movedCall, movedResult}, movedStarted.Add(time.Hour), []backgroundTask{moved}},
		{"a stop call ends it", []string{movedCall, movedResult, movedStop}, movedStarted.Add(time.Hour), nil},
		{"a read that waits stops nothing", []string{movedCall, movedResult, movedRead}, movedStarted.Add(time.Hour), []backgroundTask{moved}},
		{"a foreground call that finished is not a task", []string{movedCall}, movedStarted.Add(time.Hour), nil},
		{"both live, in start order", []string{bgSearchCall, bgSearchResult, movedCall, movedResult}, movedStarted.Add(time.Hour), []backgroundTask{search, moved}},
		{"a root's queued and delivered notices end them", []string{bgSearchCall, bgSearchResult, movedCall, movedResult, rootNoticeQueued, rootNoticeDelivered}, movedStarted.Add(time.Hour), nil},
		{"a quoted or printed notice ends nothing", []string{bgSearchCall, bgSearchResult, quotedNotice, searchPrinted}, searchStarted.Add(time.Hour), []backgroundTask{search}},
		{"a watcher is live until it expires", []string{bgWatchCall, bgWatchResult, bgWatchEvent}, watchStarted.Add(5 * time.Minute), []backgroundTask{heardWatch}},
		{"a watcher past its expiry is not", []string{bgWatchCall, bgWatchResult}, watchStarted.Add(10 * time.Minute), nil},
		{"a watcher's stream ending ends it", []string{bgWatchCall, bgWatchResult, bgWatchEnded}, watchStarted.Add(5 * time.Minute), nil},
		{"a persistent watcher never expires", []string{persistent, bgWatchResult}, watchStarted.Add(24 * time.Hour), []backgroundTask{noWatchExpiry}},
		{"a malformed line is skipped", []string{bgSearchCall, `{"type":"user","message":`, bgSearchResult}, searchStarted.Add(time.Hour), []backgroundTask{search}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := liveBackgroundTasks(writeTranscript(t, tc.lines...), "", tc.now)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
		// Resumed from a checkpoint taken after any prefix, the answer is the full read's.
		t.Run(tc.name+", resumed", func(t *testing.T) {
			for split := range len(tc.lines) + 1 {
				cacheDir := t.TempDir()
				transcript := writeTranscript(t, tc.lines[:split]...)
				_, err := liveBackgroundTasks(transcript, cacheDir, tc.now)
				require.NoError(t, err)
				appendTranscript(t, transcript, tc.lines[split:]...)
				got, err := liveBackgroundTasks(transcript, cacheDir, tc.now)
				require.NoError(t, err)
				assert.Equal(t, tc.want, got, "checkpoint after %d line(s)", split)
			}
		})
	}

	_, err := liveBackgroundTasks("agent-a1b2c3.jsonl", "", time.Now())
	assert.Error(t, err, "a relative path is never read")
}

func appendTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	for _, line := range lines {
		_, err = f.WriteString(line + "\n")
		require.NoError(t, err)
	}
	require.NoError(t, f.Close())
}

// A checkpoint is read on from only while the transcript under it is the one it folded:
// one rewritten under the same path is read from its start, and so is one cut short.
func TestLiveBackgroundTasksRereadsAReplacedTranscript(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	cacheDir := t.TempDir()
	transcript := writeTranscript(t, bgSearchCall, bgSearchResult)
	got, err := liveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, got, 1)

	replaced := writeTranscript(t, movedCall, movedResult, bgSearchCall, bgSearchResult, bgSearchDone)
	require.NoError(t, os.Rename(replaced, transcript))
	got, err = liveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "bwu4rorj7", got[0].ID, "the new file's own task, not the old fold's")

	require.NoError(t, os.WriteFile(transcript, []byte(bgSearchCall+"\n"), 0o644))
	got, err = liveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, got, "a transcript cut short is read from its start")
}

// A background command shows on the job its session holds, with its stop call.
func TestJobBackgroundCommandsNamesWhatTheHolderStillRuns(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	checkout := t.TempDir()
	now := bgTime(t, "2026-10-13T11:40:00Z")
	stampHeartbeat(t.Context(), checkout, heartbeat{Session: "s", Lease: "live", Transcript: writeTranscript(t, bgSearchCall, bgSearchResult), At: now})
	stampHeartbeat(t.Context(), checkout, heartbeat{Session: "s", Lease: "done", Transcript: writeTranscript(t, bgSearchCall, bgSearchResult, bgSearchDone), At: now})

	got := JobBackgroundCommands(checkout, jobtypes.Job{ID: "live", CheckoutRoot: checkout}, now)
	assert.Contains(t, got, `stop it: TaskStop {"task_id":`)
	assert.Empty(t, JobBackgroundCommands(checkout, jobtypes.Job{ID: "done", CheckoutRoot: checkout}, now))
	assert.Empty(t, JobBackgroundCommands(checkout, jobtypes.Job{ID: "unstamped", CheckoutRoot: checkout}, now))
}

// A session's first checkpoint sweeps the stores no session has written for a week.
func TestLiveBackgroundTasksSweepsStaleCheckpoints(t *testing.T) {
	cacheDir := t.TempDir()
	dir := filepath.Join(cacheDir, "background-tasks")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	stale, fresh := filepath.Join(dir, "stale.jsonl"), filepath.Join(dir, "fresh.jsonl")
	for _, p := range []string{stale, fresh} {
		require.NoError(t, os.WriteFile(p, []byte("{}\n"), 0o644))
	}
	old := time.Now().Add(-checkpointRetention - time.Hour)
	require.NoError(t, os.Chtimes(stale, old, old))

	_, err := liveBackgroundTasks(writeTranscript(t, bgSearchCall, bgSearchResult), cacheDir, time.Now())
	require.NoError(t, err)
	assert.NoFileExists(t, stale)
	assert.FileExists(t, fresh)
}

// A line the host is still writing is judged but never checkpointed, so the next call
// reads it whole.
func TestLiveBackgroundTasksLeavesAPartialLineOutOfTheCheckpoint(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	cacheDir := t.TempDir()
	transcript := writeTranscript(t, bgSearchCall)
	half := len(bgSearchResult) / 2
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o644)
	require.NoError(t, err)
	_, err = f.WriteString(bgSearchResult[:half])
	require.NoError(t, err)
	got, err := liveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, got)

	_, err = f.WriteString(bgSearchResult[half:] + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	got, err = liveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "bc0m5o2bg", got[0].ID)
}

// A root transcript's background subagent spawn, shaped like Claude
// Code's of 2026-11-04: the call and the result that launches it.
const (
	spawnCall     = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01QCmx","name":"Agent","input":{"description":"root/worker naming-lint","prompt":"JOB ID: naming-lint","subagent_type":"general-purpose","model":"sonnet"}}]},"uuid":"s1","timestamp":"2026-11-04T10:00:00.000Z"}`
	spawnLaunched = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_01QCmx","type":"tool_result","content":[{"type":"text","text":"Async agent launched successfully. (This tool result is internal metadata.)\nagentId: a4dce34d9c86d3e46 (internal ID - do not mention to user.)\nThe agent is working in the background. You will be notified automatically when it completes."}]}]},"uuid":"s2","timestamp":"2026-11-04T10:00:01.000Z"}`
)

// A subagent is a job store try, never a shell task the transcript names.
func TestASpawnIsNoShellTask(t *testing.T) {
	tasks, err := liveBackgroundTasks(writeTranscript(t, spawnCall, spawnLaunched), "", bgTime(t, "2026-11-04T11:00:00Z"))
	require.NoError(t, err)
	assert.Empty(t, tasks)
}

// rootStop is Claude Code's Stop for the root session: no agent, and the session's own
// transcript.
func rootStop(t *testing.T, transcript string) string {
	t.Helper()
	return hookJSON(t, map[string]any{"session_id": "8f2c6a1e", "transcript_path": transcript, "cwd": "/Users/dev/repo", "permission_mode": "default", "hook_event_name": "Stop", "stop_hook_active": false})
}

func TestJudgeStopNamesLiveBackgroundTasks(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	live := []string{bgSearchCall, bgSearchResult}
	advise := Dependencies{Builtins: map[string]builtin.Setting{string(denyRuleBackgroundLeft): {Decision: builtin.Advise}}}
	off := Dependencies{Builtins: map[string]builtin.Setting{string(denyRuleBackgroundLeft): {Decision: builtin.Off}}}

	t.Run("a subagent with a live task is refused, the task named", func(t *testing.T) {
		v, ok := judgeStop(Dependencies{}, hint.Gate{}, subagentStop(t, "a05d44b006f8f68af", writeTranscript(t, live...)), "", started.Add(4*time.Hour))
		require.True(t, ok)
		assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleBackgroundLeft)}, judgedAs(v))
		assert.Contains(t, v.Reason, "bc0m5o2bg  started 11:37:41Z, 4h0m0s ago: cd ~/.claude/projects; grep -rhoE")
	})
	t.Run("set to advise, a subagent is advised", func(t *testing.T) {
		v, ok := judgeStop(advise, hint.Gate{}, subagentStop(t, "a05d44b006f8f68af", writeTranscript(t, live...)), "", started.Add(time.Hour))
		require.True(t, ok)
		assert.Equal(t, verdict.Advise, v.Decision)
		assert.Contains(t, v.Context, "bc0m5o2bg")
	})
	t.Run("set off, nothing is said", func(t *testing.T) {
		_, ok := judgeStop(off, hint.Gate{}, subagentStop(t, "a05d44b006f8f68af", writeTranscript(t, live...)), "", started.Add(time.Hour))
		assert.False(t, ok)
	})
	t.Run("a subagent whose tasks ended stops", func(t *testing.T) {
		_, ok := judgeStop(Dependencies{}, hint.Gate{}, subagentStop(t, "a05d44b006f8f68af", writeTranscript(t, bgSearchCall, bgSearchResult, bgSearchDone)), "", started.Add(time.Hour))
		assert.False(t, ok)
	})
	t.Run("a root is advised of an old task, never refused", func(t *testing.T) {
		v, ok := judgeStop(Dependencies{}, hint.Gate{}, rootStop(t, writeTranscript(t, live...)), "", started.Add(rootBackgroundAge))
		require.True(t, ok)
		assert.Equal(t, verdict.Advise, v.Decision)
		assert.Contains(t, v.Context, "bc0m5o2bg")
	})
	t.Run("a root's young task is one it waits on", func(t *testing.T) {
		_, ok := judgeStop(Dependencies{}, hint.Gate{}, rootStop(t, writeTranscript(t, live...)), "", started.Add(rootBackgroundAge-time.Second))
		assert.False(t, ok)
	})
	t.Run("a tool call is not a stop", func(t *testing.T) {
		_, ok := judgeStop(Dependencies{}, hint.Gate{}, finishedSpawn(t, "scout", "", "", "", "a1b2c3"), "", started)
		assert.False(t, ok)
	})
	t.Run("a stop with no readable transcript says nothing", func(t *testing.T) {
		_, ok := judgeStop(Dependencies{}, hint.Gate{}, subagentStop(t, "a05d44b006f8f68af", "/nonexistent/agent.jsonl"), "", started)
		assert.False(t, ok)
	})
}

func TestJudgeStopAdvisesARootOncePerTask(t *testing.T) {
	searchStarted := bgTime(t, "2026-10-13T11:37:41.120Z")
	now := searchStarted.Add(4 * time.Hour)
	said := hint.NewGate(t.TempDir(), "claude-code/8f2c6a1e")
	stop := func(lines ...string) (verdict.Judgment, bool) {
		return judgeStop(Dependencies{}, said, rootStop(t, writeTranscript(t, lines...)), "", now)
	}

	_, ok := judgeStop(Dependencies{}, said, rootStop(t, writeTranscript(t, bgSearchCall, bgSearchResult)), "", searchStarted.Add(rootBackgroundAge-time.Second))
	require.False(t, ok, "a young task is not advised")

	v, ok := stop(bgSearchCall, bgSearchResult)
	require.True(t, ok, "a young task's silence spent nothing")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Advise, Rule: string(denyRuleBackgroundLeft)}, judgedAs(v))
	assert.Equal(t, "magus workspace: a shell command this session ran in the background is still running; stop any nothing waits on:\n"+
		"  bc0m5o2bg  started 11:37:41Z, 4h0m0s ago: cd ~/.claude/projects; grep -rhoE 'denied' --include='*.jsonl' . | sort | uniq -c\n"+
		`    stop it: TaskStop {"task_id": "bc0m5o2bg"}`, v.Context)

	_, ok = stop(bgSearchCall, bgSearchResult)
	assert.False(t, ok, "the second stop says nothing of the same task")

	v, ok = stop(bgSearchCall, bgSearchResult, movedCall, movedResult)
	require.True(t, ok, "a task started after the first advice is named")
	assert.Equal(t, "magus workspace: a shell command this session ran in the background is still running; stop any nothing waits on:\n"+
		"  bwu4rorj7  started 11:42:00Z, 3h55m41s ago: grep -rhoE 'git (rm|mv)' --include='*.jsonl' .\n"+
		`    stop it: TaskStop {"task_id": "bwu4rorj7"}`, v.Context)
}

func TestDenyUnboundedBackground(t *testing.T) {
	cases := []struct {
		command string
		want    string // the program the refusal names; "" for none
	}{
		// The 10-13 runaway, and a scout's scan.
		{`exec </dev/null; cd ~/.claude/projects; grep -rhoE '(denied|refused)' --include='*.jsonl' -- -Users-dev* 2>/dev/null | sort | uniq -c | sort -rn | head -8`, "grep"},
		{`S=/tmp/scratch; python3 -I $S/scan.py $S/db/scan.json`, "python3"},
		{`sleep 540; echo tick`, "sleep"},
		{`sleep 1000`, "sleep"},
		{`while true; do sleep 5; done`, "while"},
		{`magus server status --watch=15s`, "magus"},
		{`bash -c 'grep -r x .'`, "grep"},
		{`timeout 0 grep -r x .`, "timeout"},
		{`timeout grep -r x .`, "timeout"},
		{`$RUNNER test`, "a command named by a parameter"},
		{`magus job exec -- rg x`, "magus"},
		{`magus job exec --timeout 0s -- rg x`, "magus"},
		{`magus job exec --timeout 10m --`, "magus"},
		{`magus job wait w --timeout 10m -- rg x`, "magus"},

		{`timeout 600 grep -r x .`, ""},
		{`timeout 600 x &`, ""},
		{`gtimeout --kill-after=10 300 rg x`, ""},
		{`timeout -k 5 1.5m python3 scan.py`, ""},
		{`cd /repo && timeout 60 make`, ""},
		{`timeout 300 grep -rh x . | sort | uniq -c`, ""},
		{`./magus run go-test .`, ""},
		{`BAGGAGE=magus.lease=x ./magus run test . -- -run TestX`, ""},
		{`bash -c 'timeout 5 grep -r x .'`, ""},
		{`magus job exec --timeout 10m -- rg x`, ""},
		{`./magus -C /repo job exec --timeout=90s -- python3 scan.py`, ""},
		{`BAGGAGE=magus.lease=w magus job exec --timeout 1h -- go test ./...`, ""},
		{`for f in a b; do timeout 5 grep x $f; done`, ""},
		{`export A=1`, ""},
		{`if (( 1 )`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.command, func(t *testing.T) {
			d := denyUnboundedBackground(tc.command, true, DialectBash, 30*time.Minute)
			if tc.want == "" {
				assert.False(t, d.refused(), d.Say)
				return
			}
			require.True(t, d.refused())
			assert.Contains(t, d.Say, fmt.Sprintf("`%s` runs in the background", tc.want))
			assert.Contains(t, d.Say, "bound it at the ceiling: `magus job exec --timeout 30m -- <command>`")
			assert.Contains(t, d.Why, "`timeout N` or `gtimeout N`", "the other remedy is behind the ref")
		})
	}
	assert.False(t, denyUnboundedBackground(`grep -r x .`, false, DialectBash, 30*time.Minute).refused(), "a foreground call is the host's to time out")
}

// The ceiling the refusal offers is the workspace's ceiling_minutes.
func TestJudgeOffersTheWorkspaceCeiling(t *testing.T) {
	ctx, _ := spawnFixture(t)
	deps := Dependencies{Builtins: map[string]builtin.Setting{string(denyRuleBackgroundUnbounded): {Decision: builtin.Deny, CeilingMinutes: 45}}}
	v := Judge(ctx, deps, Request{Input: "rsync -a src/ dst/", Session: "bg", Host: "claude-code", CallBackground: true})
	assert.Equal(t, string(denyRuleBackgroundUnbounded), v.Rule)
	assert.Contains(t, v.Reason, "bound it at the ceiling: `magus job exec --timeout 45m -- <command>`")
}

func TestSessionEndedIsOnlyASessionEnd(t *testing.T) {
	assert.False(t, sessionEnded(subagentStop(t, "a05d44b006f8f68af", "/x/agent.jsonl")), "its parent can continue it")
	assert.True(t, sessionEnded(hookJSON(t, map[string]any{"session_id": "8f2c6a1e", "hook_event_name": "SessionEnd", "reason": "prompt_input_exit"})))
	assert.False(t, sessionEnded(rootStop(t, "/x/root.jsonl")), "a root's Stop ends a turn")
	assert.False(t, sessionEnded(hookJSON(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}})))
	assert.False(t, sessionEnded("ls"))
}

func TestSubagentStoppedNeedsAnAgent(t *testing.T) {
	assert.True(t, subagentStopped(subagentStop(t, "a05d44b006f8f68af", "/x/agent.jsonl")))
	assert.False(t, subagentStopped(rootStop(t, "/x/root.jsonl")), "Cursor's stop names no agent, so it reads as this one")
	assert.False(t, subagentStopped("ls"))
}

// A stop that stands stamps the job. A refused one leaves it as it was.
func TestEndStoppedSessionStampsTheJobOnlyWhenTheStopStands(t *testing.T) {
	root := t.TempDir()
	commitCheckout(t, root)
	store := job.NewStore(job.Location{StateBase: fixture.StateBase(t), Root: root, CacheDir: t.TempDir(), Actor: &jobtypes.Actor{}})
	_, err := store.Update(t.Context(), "w", func(row *jobtypes.Job) { *row = jobtypes.Job{ID: "w", State: jobtypes.StateDeclared} })
	require.NoError(t, err)
	_, err = store.Exec(t.Context(), "w")
	require.NoError(t, err)
	worker := job.Caller{Host: "claude-code", Session: "8f2c6a1e", Agent: "a05d44b006f8f68af"}
	require.NoError(t, store.Bind(worker, "w"))
	stop := subagentStop(t, worker.Agent, "/x/agent.jsonl")

	ended, err := endStoppedSession(t.Context(), store, worker, stop, "", verdict.Judgment{Decision: verdict.Deny})
	require.NoError(t, err)
	assert.False(t, ended)
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Zero(t, rows[0].HolderStopped, "a refused stop leaves the agent running")

	ended, err = endStoppedSession(t.Context(), store, worker, stop, "", verdict.Judgment{})
	require.NoError(t, err)
	assert.False(t, ended)
	rows, err = store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, jobtypes.StateRunning, rows[0].State, rows[0].EndReason)
	assert.NotZero(t, rows[0].HolderStopped)
	assert.False(t, store.Binding(worker).Gone)
}

func TestEndStoppedSessionEndsTheJobAtASessionEnd(t *testing.T) {
	root := t.TempDir()
	commitCheckout(t, root)
	store := job.NewStore(job.Location{StateBase: fixture.StateBase(t), Root: root, CacheDir: t.TempDir(), Actor: &jobtypes.Actor{}})
	_, err := store.Update(t.Context(), "w", func(row *jobtypes.Job) { *row = jobtypes.Job{ID: "w", State: jobtypes.StateDeclared} })
	require.NoError(t, err)
	_, err = store.Exec(t.Context(), "w")
	require.NoError(t, err)
	holder := job.Caller{Host: "claude-code", Session: "8f2c6a1e"}
	require.NoError(t, store.Bind(holder, "w"))
	end := hookJSON(t, map[string]any{"session_id": "8f2c6a1e", "hook_event_name": "SessionEnd", "reason": "prompt_input_exit"})

	ended, err := endStoppedSession(t.Context(), store, holder, end, "", verdict.Judgment{})
	require.NoError(t, err)
	assert.True(t, ended)
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.True(t, rows[0].EndedWithSession(), rows[0].EndReason)
	assert.True(t, store.Binding(holder).Gone, "#587: nothing is graded as a session that is over")
}

// A continued child is still bound, and its next call clears the stamp.
func TestJudgeStampsTheJobASubagentStopReleasesAndItsNextCallClears(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	at := hookLocation(ctx, Dependencies{})
	commitCheckout(t, at.workspace)
	store := job.NewStore(job.Location{StateBase: fixture.StateBase(t), Root: at.workspace, CacheDir: cacheDir, Actor: &jobtypes.Actor{}})
	_, err := store.Update(t.Context(), "w", func(row *jobtypes.Job) { *row = jobtypes.Job{ID: "w", State: jobtypes.StateDeclared} })
	require.NoError(t, err)
	_, err = store.Exec(t.Context(), "w")
	require.NoError(t, err)
	worker := job.Caller{Host: "claude-code", Session: "8f2c6a1e", Agent: "a05d44b006f8f68af"}
	require.NoError(t, store.Bind(worker, "w"))

	// A stop that stands: stop-unfiled would refuse this unfiled row's first.
	standing := Dependencies{Builtins: map[string]builtin.Setting{string(denyRuleStopUnfiled): {Decision: builtin.Off}}}
	v := Judge(ctx, standing, Request{Input: subagentStop(t, worker.Agent, writeTranscript(t)), Host: "claude-code"})
	assert.Equal(t, verdict.Defer, v.Decision, v.Reason+v.Context)
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, jobtypes.StateRunning, rows[0].State, rows[0].EndReason)
	assert.NotZero(t, rows[0].HolderStopped)
	assert.Equal(t, job.Binding{Job: "w"}, store.Binding(worker), "no tombstone")

	Judge(ctx, Dependencies{}, Request{Input: hookJSON(t, map[string]any{
		"session_id": worker.Session, "agent_id": worker.Agent, "hook_event_name": "PreToolUse",
		"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"},
	}), Host: "claude-code"})
	rows, err = store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Zero(t, rows[0].HolderStopped)
	assert.Equal(t, jobtypes.StateRunning, rows[0].State)
}

// A host whose stop names no agent never stamps, so its row reads as running.
func TestJudgeLeavesTheJobOfAStopNamingNoAgent(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	at := hookLocation(ctx, Dependencies{})
	commitCheckout(t, at.workspace)
	store := job.NewStore(job.Location{StateBase: fixture.StateBase(t), Root: at.workspace, CacheDir: cacheDir, Actor: &jobtypes.Actor{}})
	_, err := store.Update(t.Context(), "w", func(row *jobtypes.Job) { *row = jobtypes.Job{ID: "w", State: jobtypes.StateDeclared} })
	require.NoError(t, err)
	_, err = store.Exec(t.Context(), "w")
	require.NoError(t, err)
	holder := job.Caller{Host: "cursor", Session: "8f2c6a1e"}
	require.NoError(t, store.Bind(holder, "w"))

	Judge(ctx, Dependencies{}, Request{Input: rootStop(t, writeTranscript(t)), Host: "cursor"})
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, jobtypes.StateRunning, rows[0].State, rows[0].EndReason)
	assert.Zero(t, rows[0].HolderStopped)
}

// A backgrounded call nothing bounds is refused, unless it is a waiter: the waiter rules
// judge that one, though it is unbounded too.
func TestJudgeRefusesAnUnboundedBackgroundedCall(t *testing.T) {
	ctx, _ := spawnFixture(t)
	judge := func(line string) verdict.Judgment {
		return Judge(ctx, Dependencies{}, Request{Input: line, Session: "bg", Host: "claude-code", CallBackground: true})
	}
	v := judge("rsync -a src/ dst/")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleBackgroundUnbounded)}, judgedAs(v))
	assert.NotEqual(t, verdict.Deny, judge("timeout 600 rsync -a src/ dst/").Decision)

	timer := judge("sleep 540")
	assert.Equal(t, string(denyRuleSleepPoll), timer.Rule, timer.Reason)
}

func TestJudgeBackgroundSilent(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	live := writeTranscript(t, bgSearchCall, bgSearchResult)
	limits := configuredBackgroundLimits(Dependencies{})

	t.Run("a task silent past the advisory threshold is advised once", func(t *testing.T) {
		said := hint.NewGate(t.TempDir(), "claude-code/8f2c6a1e")
		d, a := judgeBackgroundSilent(live, limits, said, started.Add(31*time.Minute))
		assert.False(t, d.refused())
		assert.Equal(t, "magus workspace: a shell command this session ran in the background has written nothing for over 30m0s; stop any that is stuck:\n"+
			"  bc0m5o2bg  started 11:37:41Z, 31m0s ago: cd ~/.claude/projects; grep -rhoE 'denied' --include='*.jsonl' . | sort | uniq -c (silent 31m0s)\n"+
			`    stop it: TaskStop {"task_id": "bc0m5o2bg"}`+"\n"+
			"    output: /private/tmp/claude-501/p/s/tasks/bc0m5o2bg.output\n"+
			"Stopping ends only the process: its output file stays on disk, and reads still pass, so read it first if you need it. "+
			"A magus run keeps its output ref and run history (`magus query output <ref>`). "+
			"To pick the work back up, rerun the command bounded: `timeout 30m <command>` or `magus job exec --timeout 30m -- <command>`.", a.Say)
		_, again := judgeBackgroundSilent(live, limits, said, started.Add(32*time.Minute))
		assert.Empty(t, again.Say, "the same task is advised once per session")
	})
	t.Run("past the deny threshold every call is refused", func(t *testing.T) {
		said := hint.NewGate(t.TempDir(), "claude-code/8f2c6a1e")
		for range 2 {
			d, a := judgeBackgroundSilent(live, limits, said, started.Add(61*time.Minute))
			require.True(t, d.refused())
			assert.Empty(t, a.Say)
			assert.Contains(t, d.Say, "has written nothing for over 1h0m0s; stop it before anything else")
			assert.Contains(t, d.Say, "bc0m5o2bg  started 11:37:41Z, 1h1m0s ago")
			assert.Contains(t, d.Say, `TaskStop {"task_id": "bc0m5o2bg"}`)
			assert.Contains(t, d.Say, "output: /private/tmp/claude-501/p/s/tasks/bc0m5o2bg.output")
			assert.Contains(t, d.Say, "`magus job exec --timeout 30m -- <command>`")
		}
	})
	t.Run("the workspace's minutes move both thresholds", func(t *testing.T) {
		tuned := configuredBackgroundLimits(Dependencies{Builtins: map[string]builtin.Setting{
			string(denyRuleBackgroundSilent):    {Decision: builtin.Deny, AdviseMinutes: 10, DenyMinutes: 20},
			string(denyRuleBackgroundUnbounded): {Decision: builtin.Deny, CeilingMinutes: 15},
		}})
		d, a := judgeBackgroundSilent(live, tuned, hint.NewGate(t.TempDir(), "s"), started.Add(11*time.Minute))
		assert.False(t, d.refused())
		assert.Contains(t, a.Say, "written nothing for over 10m0s")
		d, _ = judgeBackgroundSilent(live, tuned, hint.NewGate(t.TempDir(), "s"), started.Add(21*time.Minute))
		require.True(t, d.refused())
		assert.Contains(t, d.Say, "written nothing for over 20m0s")
		assert.Contains(t, d.Say, "`timeout 15m <command>`")
	})
	t.Run("a young task says nothing", func(t *testing.T) {
		d, a := judgeBackgroundSilent(live, limits, hint.Gate{}, started.Add(29*time.Minute))
		assert.False(t, d.refused())
		assert.Empty(t, a.Say)
	})
	t.Run("an output file written lately is not silence", func(t *testing.T) {
		output := filepath.Join(t.TempDir(), "bc0m5o2bg.output")
		require.NoError(t, os.WriteFile(output, []byte("x\n"), 0o644))
		now := started.Add(2 * time.Hour)
		require.NoError(t, os.Chtimes(output, now.Add(-time.Minute), now.Add(-time.Minute)))
		result := strings.Replace(bgSearchResult, "/private/tmp/claude-501/p/s/tasks/bc0m5o2bg.output", output, 1)
		d, a := judgeBackgroundSilent(writeTranscript(t, bgSearchCall, result), limits, hint.Gate{}, now)
		assert.False(t, d.refused(), d.Say)
		assert.Empty(t, a.Say)
	})
	t.Run("a watcher with an expiry is the host's to end", func(t *testing.T) {
		watchStarted := bgTime(t, "2026-10-13T12:00:00Z")
		long := strings.Replace(bgWatchCall, `"timeout_ms":600000`, `"timeout_ms":36000000`, 1)
		d, a := judgeBackgroundSilent(writeTranscript(t, long, bgWatchResult), limits, hint.Gate{}, watchStarted.Add(2*time.Hour))
		assert.False(t, d.refused())
		assert.Empty(t, a.Say)
	})
	t.Run("an ended task is not judged", func(t *testing.T) {
		d, a := judgeBackgroundSilent(writeTranscript(t, bgSearchCall, bgSearchResult, bgSearchDone), limits, hint.Gate{}, started.Add(2*time.Hour))
		assert.False(t, d.refused())
		assert.Empty(t, a.Say)
	})
}

// Past the deny threshold a root's shell call is refused, naming the task's output file,
// and a read of that file still passes: the refusal stops nothing and leaves the output
// where the host wrote it.
func TestJudgeSilentDenyLeavesTheOutputReadable(t *testing.T) {
	ctx, _ := spawnFixture(t)
	started := time.Now().Add(-2 * time.Hour).UTC()
	output := filepath.Join(t.TempDir(), "bc0m5o2bg.output")
	require.NoError(t, os.WriteFile(output, []byte("partial result\n"), 0o644))
	require.NoError(t, os.Chtimes(output, started, started))
	call := strings.Replace(bgSearchCall, "2026-10-13T11:37:41.120Z", started.Format(time.RFC3339Nano), 1)
	result := strings.Replace(strings.Replace(bgSearchResult, "2026-10-13T11:37:42.674Z", started.Format(time.RFC3339Nano), 1),
		"/private/tmp/claude-501/p/s/tasks/bc0m5o2bg.output", output, 1)
	transcript := writeTranscript(t, call, result)
	judge := func(input string) verdict.Judgment {
		return Judge(ctx, Dependencies{}, Request{Input: input, Session: "s1", Host: "claude-code", Transcript: transcript})
	}

	v := judge("ls")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleBackgroundSilent)}, judgedAs(v))
	assert.Contains(t, v.Reason, "output: "+output)
	assert.Contains(t, v.Reason, "its output file stays on disk")

	read := fmt.Sprintf("{\"hook_event_name\":\"PreToolUse\",\"session_id\":\"s1\",\"tool_name\":\"Read\",\"tool_input\":{\"file_path\":\"%s\"}}", output)
	assert.NotEqual(t, verdict.Deny, judge(read).Decision, "a read of the output passes")
	got, err := os.ReadFile(output)
	require.NoError(t, err)
	assert.Equal(t, "partial result\n", string(got))
}

// stampVersion gives a transcript line the host version Claude Code writes on each line.
func stampVersion(line, version string) string {
	return strings.Replace(line, "{", fmt.Sprintf(`{"version":%q,`, version), 1)
}

func TestHostResumes(t *testing.T) {
	cases := []struct {
		from, version string
		resumes       bool
		why           string
	}{
		{"2.1.299", "2.1.299", true, "host version 2.1.299 resumes this subagent when each task completes"},
		{"2.1.299", "2.2.0", true, "host version 2.2.0 resumes this subagent when each task completes"},
		{"2.1.299", "2.1.299-beta.1", true, "host version 2.1.299-beta.1 resumes this subagent when each task completes"},
		{"2.1", "2.1.0", true, "host version 2.1.0 resumes this subagent when each task completes"},
		{"2.1.299", "2.1.298", false, "host version 2.1.298 is below 2.1.299, the first that resumes a subagent when its background task completes"},
		{"2.1.299", "", false, "the transcript names no host version to compare with 2.1.299, the first that resumes a subagent when its background task completes"},
		{"2.1.299", "two", false, `the transcript's host version "two" is not a dotted version to compare with 2.1.299`},
		{"", "9.9.9", false, "the wiring declares no host version that resumes a subagent when its background task completes"},
		{"latest", "9.9.9", false, `the wiring's resume version "latest" is not a dotted version`},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s at %s", tc.version, tc.from), func(t *testing.T) {
			resumes, why := hostResumes(tc.from, tc.version)
			assert.Equal(t, tc.resumes, resumes)
			assert.Equal(t, tc.why, why)
		})
	}
}

// stopEachTask is a subagent's refused stop: the tasks to stop, then why the stop is not let
// through.
const stopEachTask = "magus workspace: this stop is refused while background tasks still run\nStop each, or background a wait as `magus job exec --timeout <d> -- <command>`:\n%s\n%s."

// A subagent whose only live task is a run it bounded with `magus job exec --timeout` stops
// to wait for it, on any host version: the stop stands, and its job stays bound for the turn
// the completion notice starts.
func TestASubagentWaitingOnItsBoundedRunKeepsItsJob(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	const search = `cd ~/.claude/projects; grep -rhoE 'denied' --include='*.jsonl' . | sort | uniq -c`
	const check = `./magus --root /repos/w job exec --timeout 30m -- ./magus run go-test .`
	transcript := writeTranscript(t, strings.Replace(bgSearchCall, search, check, 1), bgSearchResult)

	root := t.TempDir()
	commitCheckout(t, root)
	store := job.NewStore(job.Location{StateBase: fixture.StateBase(t), Root: root, CacheDir: t.TempDir(), Actor: &jobtypes.Actor{}})
	_, err := store.Update(t.Context(), "w", func(row *jobtypes.Job) { *row = jobtypes.Job{ID: "w", State: jobtypes.StateDeclared} })
	require.NoError(t, err)
	_, err = store.Exec(t.Context(), "w")
	require.NoError(t, err)
	worker := job.Caller{Host: "claude-code", Session: "8f2c6a1e", Agent: "a05d44b006f8f68af"}
	require.NoError(t, store.Bind(worker, "w"))
	stop := subagentStop(t, worker.Agent, transcript)

	said := hint.NewGate(t.TempDir(), "claude-code/8f2c6a1e")
	v, judged := judgeStop(Dependencies{}, said, stop, "", started.Add(time.Hour))
	assert.Equal(t, []any{verdict.Judgment{}, false}, []any{v, judged})
	_, recorded := said.LastSeen(stoppedAgentKind(worker.Agent))
	assert.False(t, recorded, "the subagent still holds its job, so its stop is not recorded")

	ended, err := endStoppedSession(t.Context(), store, worker, stop, "", v)
	require.NoError(t, err)
	assert.False(t, ended)
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, jobtypes.StateRunning, rows[0].State, rows[0].EndReason)
	assert.False(t, store.Binding(worker).Gone)
}

// At or past the version the wiring declares, a subagent's stop with a live background task
// stands with advice; below it, or with no version recorded, it is refused and says why.
func TestJudgeStopLetsAResumedSubagentStop(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	now := started.Add(time.Hour)
	const from = "2.1.299"
	cases := []struct {
		name    string
		version string
		from    string
		want    func(listing string) verdict.Judgment
	}{
		{"at the floor", "2.1.299", from, func(listing string) verdict.Judgment {
			return verdict.Judgment{
				APIVersion: agent.GuardAPIVersion, Decision: verdict.Advise, Rule: string(denyRuleBackgroundLeft),
				Context: fmt.Sprintf("magus workspace: this stop stands and the job stays yours: host version 2.1.299 resumes this subagent when each task completes.\nA shell command you ran in the background is still running:\n%s", listing),
			}
		}},
		{"below the floor", "2.1.298", from, func(listing string) verdict.Judgment {
			return verdict.Judgment{
				APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Rule: string(denyRuleBackgroundLeft),
				Reason: fmt.Sprintf(stopEachTask, listing, "host version 2.1.298 is below 2.1.299, the first that resumes a subagent when its background task completes"),
			}
		}},
		{"no version recorded", "", from, func(listing string) verdict.Judgment {
			return verdict.Judgment{
				APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Rule: string(denyRuleBackgroundLeft),
				Reason: fmt.Sprintf(stopEachTask, listing, "the transcript names no host version to compare with 2.1.299, the first that resumes a subagent when its background task completes"),
			}
		}},
		{"no floor declared", "2.1.299", "", func(listing string) verdict.Judgment {
			return verdict.Judgment{
				APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Rule: string(denyRuleBackgroundLeft),
				Reason: fmt.Sprintf(stopEachTask, listing, "the wiring declares no host version that resumes a subagent when its background task completes"),
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := []string{bgSearchCall, bgSearchResult}
			if tc.version != "" {
				lines = []string{stampVersion(bgSearchCall, tc.version), stampVersion(bgSearchResult, tc.version)}
			}
			transcript := writeTranscript(t, lines...)
			tasks, err := liveBackgroundTasks(transcript, "", now)
			require.NoError(t, err)

			v, ok := judgeStop(Dependencies{}, hint.Gate{}, subagentStop(t, "a05d44b006f8f68af", transcript), tc.from, now)
			require.True(t, ok)
			assert.Equal(t, tc.want(stoppableTasks(tasks, now)), v)
		})
	}
}

// The host version survives a read resumed from a checkpoint whose later lines name none.
func TestReadBackgroundTranscriptKeepsTheVersionAcrossACheckpoint(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	cacheDir := t.TempDir()
	transcript := writeTranscript(t, stampVersion(bgSearchCall, "2.1.299"))
	_, err := readBackgroundTranscript(transcript, cacheDir, started.Add(time.Minute))
	require.NoError(t, err)
	appendTranscript(t, transcript, bgSearchResult)
	read, err := readBackgroundTranscript(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, "2.1.299", read.hostVersion)
	assert.Len(t, read.tasks, 1)
}

func waitingStore(t *testing.T) (*job.Store, job.Caller) {
	root := t.TempDir()
	commitCheckout(t, root)
	store := job.NewStore(job.Location{StateBase: fixture.StateBase(t), Root: root, CacheDir: t.TempDir(), Actor: &jobtypes.Actor{}})
	_, err := store.Update(t.Context(), "w", func(row *jobtypes.Job) { *row = jobtypes.Job{ID: "w", State: jobtypes.StateDeclared} })
	require.NoError(t, err)
	_, err = store.Exec(t.Context(), "w")
	require.NoError(t, err)
	worker := job.Caller{Host: "claude-code", Session: "8f2c6a1e", Agent: "a05d44b006f8f68af"}
	require.NoError(t, store.Bind(worker, "w"))
	_, err = store.StartAttempt(t.Context(), "w", time.Now())
	require.NoError(t, err)
	return store, worker
}

// A stop that leaves a task running ends nothing, on any host version.
func TestASubagentStopWithALiveTaskLeavesItsTryRunning(t *testing.T) {
	store, worker := waitingStore(t)
	transcript := writeTranscript(t, bgSearchCall, bgSearchResult)

	_, err := endStoppedSession(t.Context(), store, worker, subagentStop(t, worker.Agent, transcript), "", verdict.Judgment{})
	require.NoError(t, err)

	tries, err := store.Attempts(t.Context())
	require.NoError(t, err)
	require.Len(t, tries, 1)
	assert.Zero(t, tries[0].Status.Ended)
}

func TestASubagentStopWithNoLiveTaskEndsItsTry(t *testing.T) {
	store, worker := waitingStore(t)
	transcript := writeTranscript(t, `{"type":"user"}`)

	_, err := endStoppedSession(t.Context(), store, worker, subagentStop(t, worker.Agent, transcript), "", verdict.Judgment{})
	require.NoError(t, err)

	tries, err := store.Attempts(t.Context())
	require.NoError(t, err)
	require.Len(t, tries, 1)
	assert.Equal(t, jobtypes.AttemptEndStop, tries[0].Status.End)
}

// A stop its host resumes leaves the row as it was, since a wake is
// coming. Below the declared version, or with none, the stop stamps it.
func TestEndStoppedSessionKeepsTheJobOfAResumedSubagent(t *testing.T) {
	for _, tc := range []struct {
		version, from string
		stamped       bool
	}{{"2.1.299", "2.1.299", false}, {"2.1.298", "2.1.299", true}, {"2.1.299", "", true}} {
		t.Run(fmt.Sprintf("%s at %q", tc.version, tc.from), func(t *testing.T) {
			root := t.TempDir()
			commitCheckout(t, root)
			store := job.NewStore(job.Location{StateBase: fixture.StateBase(t), Root: root, CacheDir: t.TempDir(), Actor: &jobtypes.Actor{}})
			_, err := store.Update(t.Context(), "w", func(row *jobtypes.Job) { *row = jobtypes.Job{ID: "w", State: jobtypes.StateDeclared} })
			require.NoError(t, err)
			_, err = store.Exec(t.Context(), "w")
			require.NoError(t, err)
			worker := job.Caller{Host: "claude-code", Session: "8f2c6a1e", Agent: "a05d44b006f8f68af"}
			require.NoError(t, store.Bind(worker, "w"))
			transcript := writeTranscript(t, stampVersion(bgSearchCall, tc.version), stampVersion(bgSearchResult, tc.version))

			ended, err := endStoppedSession(t.Context(), store, worker, subagentStop(t, worker.Agent, transcript), tc.from, verdict.Judgment{Decision: verdict.Advise})
			require.NoError(t, err)
			assert.False(t, ended)
			rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Equal(t, jobtypes.StateRunning, rows[0].State, rows[0].EndReason)
			assert.Equal(t, tc.stamped, rows[0].HolderStopped != 0)
		})
	}
}

// heldSubagentStopSuite pins background-left on a subagent's second stop: the host marks
// it held, so the refusal passes as advice the way a workspace stop rule's does.
type heldSubagentStopSuite struct{ suite.Suite }

func TestHeldSubagentStop(t *testing.T) { suite.Run(t, new(heldSubagentStopSuite)) }

func (s *heldSubagentStopSuite) TestPassesWithTheRefusalAsAdvice() {
	t := s.T()
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	held := hookJSON(t, map[string]any{"session_id": "8f2c6a1e", "transcript_path": "/Users/dev/.claude/projects/p/8f2c6a1e.jsonl", "cwd": "/Users/dev/repo",
		"permission_mode": "default", "hook_event_name": "SubagentStop", "stop_hook_active": true, "agent_id": "a05d44b006f8f68af", "agent_type": "general-purpose",
		"agent_transcript_path": writeTranscript(t, bgSearchCall, bgSearchResult)})
	v, ok := judgeStop(Dependencies{}, hint.Gate{}, held, "", started.Add(4*time.Hour))
	s.Require().True(ok)
	s.Equal(verdict.Judgment{Decision: verdict.Advise, Rule: string(denyRuleBackgroundLeft)}, judgedAs(v))
	s.Empty(v.Reason)
	s.Contains(v.Context, "magus workspace: the host marks this as a second stop, so background-left lets it through.\nmagus workspace: this stop is refused while background tasks still run")
	s.Contains(v.Context, "bc0m5o2bg")
}

func (s *heldSubagentStopSuite) TestAFirstStopStandsRefused() {
	t := s.T()
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	v, ok := judgeStop(Dependencies{}, hint.Gate{}, subagentStop(t, "a05d44b006f8f68af", writeTranscript(t, bgSearchCall, bgSearchResult)), "", started.Add(4*time.Hour))
	s.Require().True(ok)
	s.Equal(verdict.Deny, v.Decision)
}

// MovedUnboundedSuite pins background-unbounded's word on a foreground call the host
// moved to the background at its timeout.
type MovedUnboundedSuite struct {
	suite.Suite
	started time.Time
	ceiling time.Duration
}

func TestMovedUnbounded(t *testing.T) {
	suite.Run(t, new(MovedUnboundedSuite))
}

func (s *MovedUnboundedSuite) SetupTest() {
	s.started = bgTime(s.T(), "2026-10-13T11:42:00Z")
	s.ceiling = configuredBackgroundLimits(Dependencies{}).ceiling
}

func (s *MovedUnboundedSuite) advise(transcript string, said hint.Gate) advice {
	return adviseMovedUnbounded(transcript, s.ceiling, DialectBash, said, s.started.Add(time.Minute))
}

func (s *MovedUnboundedSuite) TestAMovedUnboundedCallIsAdvisedOnceWithTheBoundForm() {
	said := hint.NewGate(s.T().TempDir(), "claude-code/8f2c6a1e")
	transcript := writeTranscript(s.T(), movedCall, movedResult)
	a := s.advise(transcript, said)
	s.Contains(a.Say, "the host moved a foreground shell command to the background at its timeout")
	s.Contains(a.Say, "bwu4rorj7")
	s.Contains(a.Say, `TaskStop {"task_id": "bwu4rorj7"}`)
	s.Contains(a.Say, "`magus job exec --timeout 30m -- <command>`")
	s.Empty(s.advise(transcript, said).Say, "the same task is advised once per session")
}

func (s *MovedUnboundedSuite) TestAnAskedForBackgroundRunIsNotNamed() {
	s.Empty(s.advise(writeTranscript(s.T(), bgSearchCall, bgSearchResult), hint.NewGate(s.T().TempDir(), "s")).Say)
}

func (s *MovedUnboundedSuite) TestAMovedBoundedRunIsNotNamed() {
	call := strings.Replace(movedCall, `"command":"grep`, `"command":"./magus job exec --timeout 30m -- grep`, 1)
	s.Empty(s.advise(writeTranscript(s.T(), call, movedResult), hint.NewGate(s.T().TempDir(), "s")).Say)
}

func (s *MovedUnboundedSuite) TestAStoppedMovedRunIsNotNamed() {
	s.Empty(s.advise(writeTranscript(s.T(), movedCall, movedResult, movedStop), hint.NewGate(s.T().TempDir(), "s")).Say)
}

func (s *MovedUnboundedSuite) TestTheShorterMovedWordingIsReadToo() {
	result := strings.Replace(movedResult, "Command did not complete within its 120s timeout and was moved to the background (ID: bwu4rorj7).",
		"Command was moved to the background (ID: bwu4rorj7) after running for 180s.", 1)
	s.Require().NotEqual(movedResult, result)
	s.Contains(s.advise(writeTranscript(s.T(), movedCall, result), hint.NewGate(s.T().TempDir(), "s")).Say, "bwu4rorj7")
}

// HostedRunWaitSuite pins that a refusal of a wait on a hosted CI run names the wait form.
type HostedRunWaitSuite struct {
	suite.Suite
}

func TestHostedRunWait(t *testing.T) {
	suite.Run(t, new(HostedRunWaitSuite))
}

func (s *HostedRunWaitSuite) TestBusyWaitOnPRChecksNamesTheWatch() {
	v := Evaluate(s.T().Context(), strict(testDependencies()), `until gh pr checks 1075; do sleep 60; done`)
	s.Equal(denyRuleBusyWait, v.Rule.Name)
	s.Contains(v.Deny, "`magus job exec --timeout 30m -- gh run watch <run-id> --exit-status`")
	s.Contains(v.Deny, "gh pr checks <pr> --watch")
}

func (s *HostedRunWaitSuite) TestUnboundedBackgroundGhRunNamesTheWatch() {
	d := denyUnboundedBackground("gh run watch 123", true, DialectBash, 30*time.Minute)
	s.True(d.refused())
	s.Contains(d.Say, "gh run watch <run-id> --exit-status")
}

func (s *HostedRunWaitSuite) TestAnotherCommandGetsNoHostedWait() {
	d := denyUnboundedBackground("rsync -a src/ dst/", true, DialectBash, 30*time.Minute)
	s.True(d.refused())
	s.NotContains(d.Say, "gh run watch")
}
