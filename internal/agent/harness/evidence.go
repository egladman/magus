//go:build e2e

package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/types"
)

// hookRequest is what the host sent, restated by magus. Tool is magus's normalized name
// for the call (shell.command, file.write), not the host's tool name.
type hookRequest struct {
	Tool    string `json:"tool"`
	Command string `json:"command"`
	Path    string `json:"path"`
}

// hookResponse is what the guard answered.
type hookResponse struct {
	Decision string `json:"decision"`
}

// record is one hook observation from the workspace's activity trail with both of its
// blobs decoded.
type record struct {
	journal.Call
	Request  hookRequest
	Response hookResponse
}

// subject is what the call acted on, the key two judgments of one call share.
func (r record) subject() string {
	return strings.Join([]string{r.Request.Tool, r.Request.Command, r.Request.Path}, "\x00")
}

// records reads every agent_command and agent_spawn event the host's own hooks wrote
// after setup, oldest first. Setup's own records (the rule probe, and the synthetic
// events `magus agent harness verify` sends under the host's name) predate w.ready.
func (w *workspace) records(t *testing.T) []record {
	t.Helper()
	var events []journal.Call
	for c, err := range journal.Calls(t.Context(), recorder.CallsDir(w.cacheDir()), 100000) {
		if err != nil {
			t.Fatalf("read the activity log: %v", err)
		}
		events = append(events, c)
	}
	var out []record
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Host != w.host || e.Time.UnixMilli() < w.ready || (e.Kind != journal.CallKindAgentCommand && e.Kind != journal.CallKindAgentSpawn) {
			continue
		}
		out = append(out, record{Call: e, Request: readBlob[hookRequest](t, w, e.Request.Ref), Response: readBlob[hookResponse](t, w, e.Response.Ref)})
	}
	return out
}

// readBlob decodes a trail blob into T; a missing or unreadable blob is T's zero value,
// logged, since a record without one still carries its kind and lease.
func readBlob[T any](t *testing.T, w *workspace, ref string) T {
	t.Helper()
	var v T
	if ref == "" {
		return v
	}
	body, err := journal.Payload{Ref: ref}.Read(recorder.CallsDir(w.cacheDir()))
	if err != nil {
		t.Logf("trail blob %s: %v", ref, err)
		return v
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Logf("trail blob %s: %v", ref, err)
	}
	return v
}

func hasRecord(t *testing.T, s *session, match func(record) bool) bool {
	t.Helper()
	if slices.ContainsFunc(s.w.records(t), match) {
		return true
	}
	s.w.dumpRecords(t)
	return false
}

func (w *workspace) dumpRecords(t *testing.T) {
	t.Helper()
	for _, r := range w.records(t) {
		t.Logf("  %d %s %s tool=%q cmd=%q path=%q decision=%q lease=%q decided_by=%q",
			r.Time.UnixMilli(), r.Kind, r.Session, r.Request.Tool, clip(r.Request.Command), filepath.Base(r.Request.Path), r.Response.Decision, r.Lease, decidedBy(r.Call))
	}
}

// markers lists the guard's per-session marker files whose kind starts with kind.
func (w *workspace) markers(t *testing.T, kind string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(w.cacheDir(), "advisories", fmt.Sprintf("*.%s*", kind)))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// spawnedAgent is the record the guard files under a subagent's id once the spawn call
// returns; ContextTokens is set when a later hook saw the child's transcript.
type spawnedAgent struct {
	Description   string `json:"description"`
	ContextTokens *int64 `json:"context_tokens"`
}

func (w *workspace) spawnedAgents(t *testing.T) []spawnedAgent {
	t.Helper()
	paths := w.markers(t, "agent-spawned-")
	out := make([]spawnedAgent, 0, len(paths))
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var rec spawnedAgent
		if err := json.Unmarshal(body, &rec); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out = append(out, rec)
	}
	return out
}

type checkpoint struct {
	Host      string `json:"host"`
	Session   string `json:"host_session"`
	Workspace string `json:"workspace"`
}

// checkpoints reads `magus session -o json` against the workspace's own state.
func (w *workspace) checkpoints(t *testing.T) []checkpoint {
	t.Helper()
	var listing struct {
		Checkpoints []checkpoint `json:"checkpoints"`
	}
	if err := json.Unmarshal([]byte(w.magus(t, "session", "-o", "json", "--limit", "0")), &listing); err != nil {
		t.Fatalf("magus session -o json: %v", err)
	}
	return listing.Checkpoints
}

// jobRow reads one row from the workspace's own `magus ls jobs`.
func (w *workspace) jobRow(t *testing.T, id string) job.Job {
	t.Helper()
	var listing job.List
	if err := json.Unmarshal([]byte(w.magus(t, "ls", "jobs", "-o", "json")), &listing); err != nil {
		t.Fatalf("magus ls jobs -o json: %v", err)
	}
	i := slices.IndexFunc(listing.Jobs, func(r job.Job) bool { return r.ID == id })
	if i < 0 {
		t.Fatalf("magus ls jobs lists no row %s", id)
	}
	return listing.Jobs[i]
}

// proofreadReplies are the replies the stub proofread received from proofread-reply.buzz.
func (w *workspace) proofreadReplies(t *testing.T) []string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(w.proofreadCalls(), "*.reply"))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		body, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(body))
	}
	return out
}

// askProbeRan reports whether a run log records the person-only target. Setup
// judges the command and never runs it.
func (w *workspace) askProbeRan(t *testing.T) bool {
	t.Helper()
	logs, err := filepath.Glob(filepath.Join(w.cacheDir(), "runs", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range logs {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ReplaceAll(string(body), " ", ""), `"run","`+askTarget+`"`) {
			return true
		}
	}
	return false
}

func decidedBy(c journal.Call) string {
	if c.Guard == nil {
		return ""
	}
	return c.Guard.DecidedBy
}

func clip(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}
