package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Transcript lines shaped like Claude Code 2.1.295's, cut from a subagent log and a root
// log. They hold the calls that start a background task, the results that name its id,
// and the records that end it.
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

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent-a1b2c3.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644))
	return path
}

func TestLiveBackgroundTasks(t *testing.T) {
	searchStarted := bgTime(t, "2026-10-13T11:37:41.120Z")
	movedStarted := bgTime(t, "2026-10-13T11:42:00Z")
	watchStarted := bgTime(t, "2026-10-13T12:00:00Z")
	search := BackgroundTask{ID: "bc0m5o2bg", Command: "cd ~/.claude/projects; grep -rhoE 'denied' --include='*.jsonl' . | sort | uniq -c", Started: searchStarted, Output: "/private/tmp/claude-501/p/s/tasks/bc0m5o2bg.output"}
	moved := BackgroundTask{ID: "bwu4rorj7", Command: "grep -rhoE 'git (rm|mv)' --include='*.jsonl' .", Started: movedStarted, Output: "/private/tmp/claude-501/p/s/tasks/bwu4rorj7.output", Moved: true}
	watch := BackgroundTask{ID: "bpbnai1yv", Command: "until grep -q . /tmp/t.output; do sleep 3; done; echo done", Started: watchStarted, Expires: watchStarted.Add(10 * time.Minute)}
	persistent := strings.Replace(bgWatchCall, `"persistent":"false"`, `"persistent":true`, 1)
	noWatchExpiry := watch
	noWatchExpiry.Expires = time.Time{}
	heardWatch := watch
	heardWatch.Heard = bgTime(t, "2026-10-13T12:01:00Z")

	cases := []struct {
		name  string
		lines []string
		now   time.Time
		want  []BackgroundTask
	}{
		{"a backgrounded call with no notice is live", []string{bgSearchCall, bgSearchResult}, searchStarted.Add(4 * time.Hour), []BackgroundTask{search}},
		{"its completion notice ends it", []string{bgSearchCall, bgSearchResult, bgSearchDone}, searchStarted.Add(4 * time.Hour), nil},
		{"a backgrounded call with no result is not yet a task", []string{bgSearchCall}, searchStarted.Add(time.Hour), nil},
		{"a denied backgrounded call leaves no task", []string{bgSearchCall, bgSearchDenied}, searchStarted.Add(time.Hour), nil},
		{"an errored result that quotes an id starts no task", []string{bgSearchCall, bgSearchErrored}, searchStarted.Add(time.Hour), nil},
		{"a call moved to the background is live", []string{movedCall, movedResult}, movedStarted.Add(time.Hour), []BackgroundTask{moved}},
		{"a stop call ends it", []string{movedCall, movedResult, movedStop}, movedStarted.Add(time.Hour), nil},
		{"a read that waits stops nothing", []string{movedCall, movedResult, movedRead}, movedStarted.Add(time.Hour), []BackgroundTask{moved}},
		{"a foreground call that finished is not a task", []string{movedCall}, movedStarted.Add(time.Hour), nil},
		{"both live, in start order", []string{bgSearchCall, bgSearchResult, movedCall, movedResult}, movedStarted.Add(time.Hour), []BackgroundTask{search, moved}},
		{"a root's queued and delivered notices end them", []string{bgSearchCall, bgSearchResult, movedCall, movedResult, rootNoticeQueued, rootNoticeDelivered}, movedStarted.Add(time.Hour), nil},
		{"a quoted or printed notice ends nothing", []string{bgSearchCall, bgSearchResult, quotedNotice, searchPrinted}, searchStarted.Add(time.Hour), []BackgroundTask{search}},
		{"a watcher is live until it expires", []string{bgWatchCall, bgWatchResult, bgWatchEvent}, watchStarted.Add(5 * time.Minute), []BackgroundTask{heardWatch}},
		{"a watcher past its expiry is not", []string{bgWatchCall, bgWatchResult}, watchStarted.Add(10 * time.Minute), nil},
		{"a watcher's stream ending ends it", []string{bgWatchCall, bgWatchResult, bgWatchEnded}, watchStarted.Add(5 * time.Minute), nil},
		{"a persistent watcher never expires", []string{persistent, bgWatchResult}, watchStarted.Add(24 * time.Hour), []BackgroundTask{noWatchExpiry}},
		{"a malformed line is skipped", []string{bgSearchCall, `{"type":"user","message":`, bgSearchResult}, searchStarted.Add(time.Hour), []BackgroundTask{search}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LiveBackgroundTasks(writeTranscript(t, tc.lines...), "", tc.now)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
		// Resumed from a checkpoint taken after any prefix, the answer is the full read's.
		t.Run(tc.name+", resumed", func(t *testing.T) {
			for split := range len(tc.lines) + 1 {
				cacheDir := t.TempDir()
				transcript := writeTranscript(t, tc.lines[:split]...)
				_, err := LiveBackgroundTasks(transcript, cacheDir, tc.now)
				require.NoError(t, err)
				appendTranscript(t, transcript, tc.lines[split:]...)
				got, err := LiveBackgroundTasks(transcript, cacheDir, tc.now)
				require.NoError(t, err)
				assert.Equal(t, tc.want, got, "checkpoint after %d line(s)", split)
			}
		})
	}

	_, err := LiveBackgroundTasks("agent-a1b2c3.jsonl", "", time.Now())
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

// A checkpoint is read on from only while the transcript under it is the one it folded.
// One rewritten under the same path is read from its start, and so is one cut short.
func TestLiveBackgroundTasksRereadsAReplacedTranscript(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	cacheDir := t.TempDir()
	transcript := writeTranscript(t, bgSearchCall, bgSearchResult)
	got, err := LiveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, got, 1)

	replaced := writeTranscript(t, movedCall, movedResult, bgSearchCall, bgSearchResult, bgSearchDone)
	require.NoError(t, os.Rename(replaced, transcript))
	got, err = LiveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "bwu4rorj7", got[0].ID, "the new file's own task, not the old fold's")

	require.NoError(t, os.WriteFile(transcript, []byte(bgSearchCall+"\n"), 0o644))
	got, err = LiveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, got, "a transcript cut short is read from its start")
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

	_, err := LiveBackgroundTasks(writeTranscript(t, bgSearchCall, bgSearchResult), cacheDir, time.Now())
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
	got, err := LiveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, got)

	_, err = f.WriteString(bgSearchResult[half:] + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	got, err = LiveBackgroundTasks(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "bc0m5o2bg", got[0].ID)
}

// A root transcript's background subagent spawn, shaped like Claude Code's: the call and
// the result that launches it.
const (
	spawnCall     = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01QCmx","name":"Agent","input":{"description":"root/worker naming-lint","prompt":"JOB ID: naming-lint","subagent_type":"general-purpose","model":"sonnet"}}]},"uuid":"s1","timestamp":"2026-11-04T10:00:00.000Z"}`
	spawnLaunched = `{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_01QCmx","type":"tool_result","content":[{"type":"text","text":"Async agent launched successfully. (This tool result is internal metadata.)\nagentId: a4dce34d9c86d3e46 (internal ID - do not mention to user.)\nThe agent is working in the background. You will be notified automatically when it completes."}]}]},"uuid":"s2","timestamp":"2026-11-04T10:00:01.000Z"}`
)

// A subagent is a job store try, never a shell task the transcript names.
func TestASpawnIsNoShellTask(t *testing.T) {
	tasks, err := LiveBackgroundTasks(writeTranscript(t, spawnCall, spawnLaunched), "", bgTime(t, "2026-11-04T11:00:00Z"))
	require.NoError(t, err)
	assert.Empty(t, tasks)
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
			resumes, why := HostResumes(tc.from, tc.version)
			assert.Equal(t, tc.resumes, resumes)
			assert.Equal(t, tc.why, why)
		})
	}
}
// The host version survives a read resumed from a checkpoint whose later lines name none.
func TestReadBackgroundTranscriptKeepsTheVersionAcrossACheckpoint(t *testing.T) {
	started := bgTime(t, "2026-10-13T11:37:41.120Z")
	cacheDir := t.TempDir()
	transcript := writeTranscript(t, stampVersion(bgSearchCall, "2.1.299"))
	_, err := ReadBackgroundTranscript(transcript, cacheDir, started.Add(time.Minute))
	require.NoError(t, err)
	appendTranscript(t, transcript, bgSearchResult)
	read, err := ReadBackgroundTranscript(transcript, cacheDir, started.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, "2.1.299", read.HostVersion)
	assert.Len(t, read.Tasks, 1)
}
