package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type LoadSuite struct{ suite.Suite }

func TestLoad(t *testing.T) { suite.Run(t, new(LoadSuite)) }

// firstWordRejudge stands in for the guard's rules, which this package cannot import: it
// names the first word as the program and passes every command.
func firstWordRejudge(text string) (program string, decision verdict.Decision, rule string) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", verdict.Defer, ""
	}
	return fields[0], verdict.Defer, ""
}

// loadStream does what `magus session load --file` does: read the stream, then store
// what it held. The summary reports what the store did, as the command prints it.
func loadStream(t *testing.T, root string, lines ...string) (LoadSummary, error) {
	t.Helper()
	dir, err := Dir(root)
	require.NoError(t, err)

	summary, err := ReadLoadStream(strings.NewReader(strings.Join(lines, "\n")+"\n"), dir, firstWordRejudge)
	if err != nil {
		return summary, err
	}
	result, err := session.LoadEvents(t.Context(), StoreConfig(dir, "", session.InvocationStart{Workspace: root, Command: "session load"}), summary.Events)
	require.NoError(t, err)
	summary.Loaded, summary.Deduped, summary.Store = result.Loaded, result.Deduped, dir
	summary.ByKind = result.ByKind
	if len(summary.Rejects) > 0 {
		return summary, fmt.Errorf("%d line(s) rejected and not loaded: %s", len(summary.Rejects), strings.Join(summary.Rejects, ", "))
	}
	return summary, nil
}

// storeBytes is every byte the store holds, which is what the never-store-a-command
// rule has to hold over: a field that leaks the text leaks it into one of these files.
func storeBytes(t *testing.T, root string) string {
	t.Helper()
	dir, err := Dir(root)
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	var b strings.Builder
	for _, e := range entries {
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		b.Write(body)
	}
	return b.String()
}

func loadedEvent(t *testing.T, root, hostSession string, i int) session.AgentEvent {
	t.Helper()
	dir, err := Dir(root)
	require.NoError(t, err)
	fold, err := session.ReadAll(t.Context(), dir)
	require.NoError(t, err)
	events := session.AgentEvents(fold, hostSession)
	require.Greater(t, len(events), i)
	return events[i]
}

// TestLoadIsIdempotent is the property every adapter is built on: an adapter
// re-reads whole transcript files rather than tracking where it stopped, so the
// second pass over the same file has to be free.
func (s *LoadSuite) TestLoadIsIdempotent() {
	t := s.T()
	testkit.Isolate(t)
	root := t.TempDir()

	lines := []string{
		`{"host":"h1","session":"s1","ts":1757430000000,"kind":"shell.command","ref":"r1","text":"ls -la"}`,
		`{"host":"h1","session":"s1","ts":1757430001000,"kind":"skill.load","ref":"r2","text":"magus-run"}`,
		`{"host":"h1","session":"s1","ts":1757430002000,"kind":"file.write","ref":"r3","text":"internal/foo.go"}`,
	}
	first, err := loadStream(t, root, lines...)
	require.NoError(t, err)
	assert.Equal(t, 3, first.Loaded)
	assert.Zero(t, first.Deduped)

	second, err := loadStream(t, root, lines...)
	require.NoError(t, err)
	assert.Zero(t, second.Loaded)
	assert.Equal(t, 3, second.Deduped)

	dir, err := Dir(root)
	require.NoError(t, err)
	fold, err := session.ReadAll(t.Context(), dir)
	require.NoError(t, err)
	assert.Len(t, session.AgentEvents(fold, "s1"), 3, "a second load must not double the history")

	usage := []string{
		`{"host":"h1","session":"s1","kind":"model.usage","ref":"r1","agent":{"model":"claude-haiku-5-5"},"usage":{"input":1,"cache_read":100000,"output":2}}`,
		`{"host":"h1","session":"child","kind":"model.usage","ref":"r1","agent":{"model":"claude-haiku-5-5"},"usage":{"parent":"s1","input":1,"cache_read":100000,"output":2,"job":"build","attempt":2,"submission":1,"phase":"rework"}}`,
		`{"host":"h1","session":"child","kind":"model.usage","ref":"r2","usage":{"parent":"s1","input":3,"gap":true}}`,
	}
	_, err = loadStream(t, root, usage...)
	require.NoError(t, err)
	replay, err := loadStream(t, root, usage...)
	require.NoError(t, err)
	assert.Equal(t, len(usage), replay.Deduped)
	fold, err = session.ReadAll(t.Context(), dir)
	require.NoError(t, err)
	report := SummarizeUsage(fold, "s1", fixtureModels())
	require.NotNil(t, report)
	totals := *report
	totals.Children, totals.EstimatedUSD = nil, 0
	assert.Equal(t, UsageReport{
		PriceSource: "current model table", Observations: 3, Input: 5, CacheRead: 200000, Output: 4, Unpriced: 1, Gaps: 1,
	}, totals)
	assert.InDelta(t, 0.010011, report.EstimatedUSD, 1e-12)
	child := SummarizeUsage(fold, "child", fixtureModels())
	require.NotNil(t, child)
	assert.Equal(t, 2, child.Observations)
	unattributed := report.Children["host h1"].Children["unattributed"]
	require.NotNil(t, unattributed)
	assert.Equal(t, report.Input, unattributed.Input)
	rework := unattributed.Children["session child"].Children["phase rework"]
	assert.InDelta(t, report.EstimatedUSD/2, rework.EstimatedUSD, 1e-12)

	claimed := session.AgentEvent{
		Host: "h1", Kind: session.EventUsage, Ref: "r3",
		Usage:      &session.Usage{Parent: "s1", Input: 9, Job: "build", Attempt: 2},
		Assignment: &session.SpawnAssignment{Job: "review", Attempt: 1, Generation: 3, Submission: 1, ExecutionID: "run-a"},
	}
	matched := claimed
	matched.Ref = "r4"
	matched.Usage = &session.Usage{Parent: "s1", Input: 7, CacheWrite5m: 2, CacheWrite1h: 1}
	wrongGeneration, wrongSubmission, legacy := matched, matched, matched
	wrongGeneration.Ref, wrongSubmission.Ref, legacy.Ref = "r5", "r6", "r7"
	wrongGeneration.Usage = &session.Usage{Parent: "s1", Input: 5, Job: "review", Generation: 4}
	wrongSubmission.Usage = &session.Usage{Parent: "s1", Input: 3, Job: "review", Attempt: 1, Submission: 2}
	legacy.Assignment = &session.SpawnAssignment{Job: "review", Generation: 3, Attempt: 1}
	events := []session.LoadEvent{
		{Session: "child", Event: claimed}, {Session: "child", Event: matched},
		{Session: "child", Event: wrongGeneration}, {Session: "child", Event: wrongSubmission},
		{Session: "child", Event: legacy},
	}
	cfg := StoreConfig(dir, "", session.InvocationStart{Workspace: root, Command: "session load"})
	_, err = session.LoadEvents(t.Context(), cfg, events)
	require.NoError(t, err)
	events[1].Event.Assignment = &session.SpawnAssignment{Job: "review", Generation: 3, Attempt: 2, Submission: 1, ExecutionID: "run-b"}
	reloaded, err := session.LoadEvents(t.Context(), cfg, events)
	require.NoError(t, err)
	assert.Equal(t, len(events), reloaded.Deduped)
	fold, err = session.ReadAll(t.Context(), dir)
	require.NoError(t, err)
	host := SummarizeUsage(fold, "s1", fixtureModels()).Children["host h1"]
	conflict := host.Children["assignment conflict"]
	assert.Equal(t, int64(17), conflict.Input)
	job := host.Children["spawn job review"].Children["generation 3"].Children["attempt 1"]
	execution := job.Children["submission 1"].Children["execution run-a"]
	totals = *execution
	totals.Children = nil
	assert.Equal(t, UsageReport{Observations: 1, Input: 7, CacheWrite5m: 2, CacheWrite1h: 1, Unpriced: 1}, totals)
	assert.Equal(t, int64(12), host.Children["unattributed"].Input)
	assert.Equal(t, host.Input, conflict.Input+execution.Input+host.Children["unattributed"].Input)
}

func (s *LoadSuite) TestLoadDropsAnotherRepositorysEvents() {
	t := s.T()
	testkit.Isolate(t)
	root := t.TempDir()
	elsewhere := t.TempDir()

	summary, err := loadStream(t, root,
		fmt.Sprintf("{\"host\":\"h1\",\"session\":\"s1\",\"ts\":1,\"cwd\":\"%s\",\"kind\":\"file.read\",\"ref\":\"r1\",\"text\":\"a.go\"}", root),
		fmt.Sprintf("{\"host\":\"h1\",\"session\":\"s1\",\"ts\":2,\"cwd\":\"%s\",\"kind\":\"file.read\",\"ref\":\"r2\",\"text\":\"b.go\"}", elsewhere))
	require.NoError(t, err)

	var out strings.Builder
	RenderLoadSummary(&out, summary)
	assert.Contains(t, out.String(), "loaded 1, deduped 0, dropped 1")
}

// TestLoadNeverStoresTheCommandText pins the rule the trail already settled:
// a command line is content, and content stays in the host's own transcript. The
// assertion is over the FILES rather than over the struct, because a field added
// later would satisfy a struct-shaped test and still write the line to disk.
func (s *LoadSuite) TestLoadNeverStoresTheCommandText() {
	t := s.T()
	testkit.Isolate(t)
	root := t.TempDir()

	const secret = "curl -H 'Authorization: Bearer sk-not-a-real-token' https://example.com"
	_, err := loadStream(t, root,
		`{"host":"h1","session":"s1","ts":1,"kind":"shell.command","ref":"r1","text":"`+secret+`"}`)
	require.NoError(t, err)

	body := storeBytes(t, root)
	assert.NotContains(t, body, "Bearer", "a stored command line is a stored credential")
	assert.NotContains(t, body, "example.com")

	ev := loadedEvent(t, root, "s1", 0)
	assert.Equal(t, "curl", ev.Program)
	assert.Len(t, ev.Digest, 64, "the digest is what compares two commands nobody may read")
	assert.Empty(t, ev.Text)

	_, err = loadStream(t, root,
		`{"host":"h1","session":"worker","kind":"model.usage","ref":"u1","text":"`+secret+`","usage":{"input":1}}`)
	require.Error(t, err)
	assert.NotContains(t, storeBytes(t, root), "Bearer")
	_, err = loadStream(t, root,
		`{"host":"h1","session":"worker","kind":"model.usage","ref":"u2","transcript":"private-path","usage":{"input":2,"job":"reported","generation":4},"assignment":{"job":"forged","execution_id":"spoof","attempt":1,"generation":4,"submission":1}}`)
	require.NoError(t, err)
	event := loadedEvent(t, root, "worker", 0)
	assert.Nil(t, event.Assignment)
	assert.Equal(t, 4, event.Usage.Generation)
	dir, err := Dir(root)
	require.NoError(t, err)
	fold, err := session.ReadAll(t.Context(), dir)
	require.NoError(t, err)
	assert.Nil(t, SummarizeUsage(fold, "s1", fixtureModels()), "a missing parent never implies the root")
	report := SummarizeUsage(fold, "worker", fixtureModels())
	require.NotNil(t, report)
	assert.Equal(t, 1, report.Unpriced)
	assert.Equal(t, int64(2), report.Children["host h1"].Children["unattributed"].Input)
	bodyJSON, err := json.Marshal(report)
	require.NoError(t, err)
	for _, text := range []string{"Bearer", "private-path", "spoof", "forged"} {
		assert.NotContains(t, string(bodyJSON), text)
	}
}

// A rejected line names what is wrong with it and does not take the rest of the
// stream down: an adapter emitting one bad shape emits it for a whole transcript.
func (s *LoadSuite) TestLoadRejectsAnUnknownKind() {
	t := s.T()
	testkit.Isolate(t)
	root := t.TempDir()

	summary, err := loadStream(t, root,
		`{"host":"h1","session":"s1","ts":1,"kind":"tool.use","ref":"r1","text":"x"}`,
		`{"host":"h1","session":"s1","ts":2,"kind":"file.read","ref":"r2","text":"a.go"}`,
		`{"host":"h1","ts":3,"kind":"file.read","ref":"r3","text":"b.go"}`)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "shell.command", "the diagnostic names the set it accepts")
	assert.Contains(t, err.Error(), "no session")
	assert.Equal(t, 1, summary.Loaded, "the usable lines still load")
}

// TestReadLoadStreamSkipsAnOverlongLineInBoundedMemory is the bound: a line longer than
// any event is rejected by number and skipped, and the lines after it still load.
func (s *LoadSuite) TestReadLoadStreamSkipsAnOverlongLineInBoundedMemory() {
	t := s.T()
	long := fmt.Sprintf("{\"event\":\"command\",\"host\":\"claude-code\",\"session\":\"s1\",\"cwd\":\"/nowhere\",\"command\":\"%s\"}", strings.Repeat("x", loadMaxLineBytes+1))

	summary, err := ReadLoadStream(strings.NewReader(fmt.Sprintf(`%s

%s
`, long, long)), t.TempDir(), firstWordRejudge)

	require.NoError(t, err)
	require.Len(t, summary.Rejects, 2)
	assert.Contains(t, summary.Rejects[0], "line 1: longer than any event")
	assert.Contains(t, summary.Rejects[1], "line 3: longer than any event")
}

// adapterCases holds one line per event kind, each the shape a shipped session-load
// adapter emitted against a synthetic host store. The fixture stays synthetic: a real
// transcript carries a person's own commands, paths and prompts, and a fixture is
// committed forever.
var adapterCases = map[string]string{
	session.EventUsage:        `{"host":"codex","session":"s1","ts":1788955209000,"kind":"model.usage","ref":"line-8","agent":{"model":"m"},"usage":{"input":20,"cache_read":40,"output":5}}`,
	session.EventSkillLoad:    `{"host":"claude-code","session":"s1","ts":1788955200100,"kind":"skill.load","ref":"t1","text":"magus-run","outcome":{"exit":null,"denied":false,"interrupted":false}}`,
	session.EventShellCommand: `{"host":"claude-code","session":"s1","ts":1788955202000,"kind":"shell.command","ref":"t2","text":"blocked-command","outcome":{"exit":null,"denied":true,"interrupted":false}}`,
	session.EventHookOutput:   `{"host":"claude-code","session":"s1","ts":1788955202500,"kind":"hook.output","ref":"t2","text":"the guard said so"}`,
	session.EventSpawn:        `{"host":"claude-code","session":"s1","ts":1788955204000,"kind":"spawn","ref":"t3","text":"Explore"}`,
	session.EventFileRead:     `{"host":"claude-code","session":"s1","ts":1788955206000,"kind":"file.read","ref":"t5","text":"README.md"}`,
	session.EventFileWrite:    `{"host":"claude-code","session":"s1","ts":1788955207000,"kind":"file.write","ref":"t6","text":"AGENTS.md"}`,
	session.EventMagusCall:    `{"host":"claude-code","session":"s1","ts":1788955208000,"kind":"magus.call","ref":"t7","text":"mcp__magus__magus_query"}`,
}

// A kind the session contract gains with no adapter case is a kind no load has
// ever been shown to store.
func (s *LoadSuite) TestSessionAdapterCasesCoverEveryKind() {
	t := s.T()
	for _, kind := range session.EventKinds() {
		assert.Contains(t, adapterCases, kind,
			"adapterCases has no line for %q: every kind in the session contract needs one", kind)
	}
}

func (s *LoadSuite) TestLoadStoresEveryAdapterCase() {
	t := s.T()
	testkit.Isolate(t)
	root := t.TempDir()

	lines := make([]string, 0, len(adapterCases))
	for _, kind := range session.EventKinds() {
		lines = append(lines, adapterCases[kind])
	}
	summary, err := loadStream(t, root, lines...)
	require.NoError(t, err)

	want := map[string]int{}
	for _, kind := range session.EventKinds() {
		want[kind] = 1
	}
	assert.Equal(t, want, summary.ByKind, "each adapter line loads as the kind it names")
	command := loadedEvent(t, root, "s1", 0)
	require.Equal(t, session.EventShellCommand, command.Kind)
	assert.True(t, command.Denied, "the denial rides on the command it belongs to")
}
