package sessions

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
)

// HostResumes reports whether a host at version resumes a stopped subagent when a background
// task it left running completes, and says why in a clause. from is the first version that
// does, as the wiring declares it (types.Limits.ResumesOnBackgroundFrom), "" when none
// does. The hook input names no host version, so version is the one the transcript records.
func HostResumes(from, version string) (bool, string) {
	if from == "" {
		return false, "the wiring declares no host version that resumes a subagent when its background task completes"
	}
	floor, ok := parseVersion(from)
	if !ok {
		return false, fmt.Sprintf("the wiring's resume version %q is not a dotted version", from)
	}
	if version == "" {
		return false, fmt.Sprintf("the transcript names no host version to compare with %s, the first that resumes a subagent when its background task completes", from)
	}
	got, ok := parseVersion(version)
	if !ok {
		return false, fmt.Sprintf("the transcript's host version %q is not a dotted version to compare with %s", version, from)
	}
	if compareVersions(got, floor) < 0 {
		return false, fmt.Sprintf("host version %s is below %s, the first that resumes a subagent when its background task completes", version, from)
	}
	return true, fmt.Sprintf("host version %s resumes this subagent when each task completes", version)
}

// parseVersion reads a dotted version such as 2.1.299; a suffix after "-" or "+" is
// dropped, so 2.1.299-beta compares as 2.1.299.
func parseVersion(s string) ([]int, bool) {
	core, _, _ := strings.Cut(s, "-")
	core, _, _ = strings.Cut(core, "+")
	var out []int
	for part := range strings.SplitSeq(core, ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// compareVersions orders a and b with a missing part read as 0, so 2.1 equals 2.1.0.
func compareVersions(a, b []int) int {
	for i := range max(len(a), len(b)) {
		if c := cmp.Compare(partAt(a, i), partAt(b, i)); c != 0 {
			return c
		}
	}
	return 0
}

func partAt(v []int, i int) int {
	if i < len(v) {
		return v[i]
	}
	return 0
}

// BackgroundTask is one task a host runs in the background for
// an agent: a backgrounded shell call or a watcher's command.
type BackgroundTask struct {
	// ID is the host's task id, "" when the transcript never named one.
	ID      string    `json:"id,omitzero"`
	Command string    `json:"command"`
	Started time.Time `json:"started"`
	// Expires is when the host ends the task on its own, zero when it never does.
	Expires time.Time `json:"expires,omitzero"`
	// Output is the file the host writes the task's output to, "" when it named none.
	Output string `json:"output,omitzero"`
	// Heard is the newest event notice the task sent, zero for none.
	Heard time.Time `json:"heard,omitzero"`
	// Moved marks a foreground call the host moved to the background at its timeout.
	// The guard judged it as a foreground call, so nothing bounded it then.
	Moved bool `json:"moved,omitzero"`
}

// The host's words for a background shell command: asked for, timed out in the foreground,
// or a watcher started. The call's result is the one record of the id. Anchored, so a
// result that merely prints one starts nothing.
var backgroundIDPattern = regexp.MustCompile(`^(?:Command running in background with ID: |` + movedWords + `|Monitor started \(task )([A-Za-z0-9_-]+)`)

// movedWords open the result of a foreground call the host moved at its timeout, in
// both wordings hosts have used.
const movedWords = `Command (?:did not complete[^\n]*? |was )moved to the background \(ID: `

var movedOpening = regexp.MustCompile(`^` + movedWords)

// backgroundOutputPattern is the file the same result says the task writes to.
var backgroundOutputPattern = regexp.MustCompile(`Output is being written to: (\S+)\.(?:\s|$)`)

// A task's completion notice. Only one carrying a status reports the task ended: a
// watcher's event notices carry none.
var (
	taskNoticePattern = regexp.MustCompile(`(?s)<task-notification>(.*?)</task-notification>`)
	noticeTaskID      = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
	noticeToolUseID   = regexp.MustCompile(`<tool-use-id>([^<]+)</tool-use-id>`)
	noticeStatus      = regexp.MustCompile(`<status>([^<]+)</status>`)
)

// backgroundMarkers are the bytes a line that starts or ends a task holds. A line without
// one is never decoded, which keeps a huge root transcript inside a hook's time.
var backgroundMarkers = [][]byte{[]byte(`"command"`), []byte(`background`), []byte(`started (task `), []byte(`task-notification`), []byte(`"task_id"`), []byte(`"shell_id"`)}

var errNotATranscript = errors.New("transcript path is not absolute")

// transcriptRecord is the part of one transcript line the task reader needs.
type transcriptRecord struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	// Version is the host's own version, which the host writes on every line.
	Version string `json:"version"`
	// Content is a queued notice's text, on a queue line.
	Content    any `json:"content"`
	Attachment struct {
		Prompt string `json:"prompt"`
	} `json:"attachment"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type transcriptBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Input     map[string]any  `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	Text      string          `json:"text"`
}

// LiveBackgroundTasks lists the background shell commands a transcript's agent still runs
// at now, in start order. A result naming the task starts one. A status notice, a stop
// call or a watcher's expiry ends it. With a cacheDir, the fold is checkpointed and the
// next call reads only new bytes. A failed save costs a full read.
func LiveBackgroundTasks(transcript, cacheDir string, now time.Time) ([]BackgroundTask, error) {
	read, err := ReadBackgroundTranscript(transcript, cacheDir, now)
	return read.Tasks, err
}

// TranscriptTasks is what one read of a transcript found: the tasks still running, and the
// host version its newest line names. HostVersion is "" when none named one.
type TranscriptTasks struct {
	Tasks       []BackgroundTask
	HostVersion string
}

// ReadBackgroundTranscript is LiveBackgroundTasks with the host version the transcript
// records.
func ReadBackgroundTranscript(transcript, cacheDir string, now time.Time) (TranscriptTasks, error) {
	if !filepath.IsAbs(transcript) {
		return TranscriptTasks{}, errNotATranscript
	}
	f, err := os.Open(transcript)
	if err != nil {
		return TranscriptTasks{}, err
	}
	defer f.Close()
	storePath := taskCheckpointPath(cacheDir, transcript)
	store := file.Log[taskCheckpoint]{Path: storePath, Perm: 0o644, Keep: 1, SkipSync: true}
	r, start, saved := resumeTaskReader(store, transcript, f)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return TranscriptTasks{}, err
	}
	reader := bufio.NewReaderSize(f, 1<<20)
	offset := start
	var tail []byte
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// A line with no newline yet may be one the host is still writing, so it is
			// judged now but left out of the checkpoint.
			tail = line
			break
		}
		if err != nil {
			return TranscriptTasks{}, err
		}
		offset += int64(len(line))
		r.fold(line)
	}
	if storePath != "" && offset > start {
		r.prune()
		if head, err := transcriptHead(f, offset); err == nil {
			r.save(store, saved, taskCheckpoint{Transcript: transcript, Offset: offset, Head: head})
		}
	}
	r.fold(tail)
	return TranscriptTasks{Tasks: r.result(now), HostVersion: r.version}, nil
}

// pendingCallWindow is how long a shell call waits in a checkpoint for a result that moves
// it to the background. Hosts move a call within 10 minutes, so twice that suffices.
const pendingCallWindow = 20 * time.Minute

// headBytes is how much of a transcript's start a checkpoint fingerprints.
const headBytes = 4096

// taskCheckpoint is a transcript's fold up to Offset. Head fingerprints the transcript's
// first bytes, so a file replaced or truncated under the same path is read from its start.
type taskCheckpoint struct {
	Transcript string                    `json:"transcript"`
	Offset     int64                     `json:"offset"`
	Head       string                    `json:"head"`
	Pending    map[string]BackgroundTask `json:"pending,omitzero"`
	Live       []checkpointTask          `json:"live,omitzero"`
	Heard      map[string]time.Time      `json:"heard,omitzero"`
	// HostVersion is the newest host version read, so a resumed read still knows it when
	// no line written since names one.
	HostVersion string `json:"host_version,omitzero"`
}

// checkpointTask is one backgrounded call, keyed by the call id a notice may end it by.
type checkpointTask struct {
	CallID string         `json:"call_id"`
	Task   BackgroundTask `json:"task"`
}

// taskCheckpointPath is transcript's checkpoint store under cacheDir, "" with no cacheDir.
// The path is hashed so the file name holds no part of the host's directory layout.
func taskCheckpointPath(cacheDir, transcript string) string {
	if cacheDir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(transcript))
	return filepath.Join(cacheDir, "background-tasks", hex.EncodeToString(sum[:8])+".jsonl")
}

// transcriptHead fingerprints the first headBytes of f, or its first n when shorter.
func transcriptHead(f *os.File, n int64) (string, error) {
	buf := make([]byte, min(n, headBytes))
	if _, err := f.ReadAt(buf, 0); err != nil {
		return "", err
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:]), nil
}

// resumeTaskReader is a reader holding store's newest checkpoint of transcript and the
// offset to read on from. With no checkpoint matching f, it is empty and the offset is 0.
// It also returns the store's lines, which save needs.
func resumeTaskReader(store file.Log[taskCheckpoint], transcript string, f *os.File) (*taskReader, int64, savedCheckpoints) {
	r := &taskReader{
		commands: map[string]BackgroundTask{},
		live:     map[string]*BackgroundTask{},
		endedIDs: map[string]bool{},
		heard:    map[string]time.Time{},
	}
	if store.Path == "" {
		return r, 0, savedCheckpoints{}
	}
	entries, err := store.Load()
	if err != nil {
		// The next save starts the store over and says so.
		return r, 0, savedCheckpoints{loadErr: err}
	}
	saved := savedCheckpoints{entries: entries}
	info, err := f.Stat()
	if err != nil {
		return r, 0, saved
	}
	for _, cp := range slices.Backward(entries) {
		if cp.Transcript != transcript || cp.Offset > info.Size() {
			continue
		}
		if head, err := transcriptHead(f, cp.Offset); err != nil || head != cp.Head {
			return r, 0, saved
		}
		maps.Copy(r.commands, cp.Pending)
		for _, t := range cp.Live {
			r.start(t.CallID, t.Task)
		}
		maps.Copy(r.heard, cp.Heard)
		r.version = cp.HostVersion
		return r, cp.Offset, saved
	}
	return r, 0, saved
}

// save appends r's fold, as of cp, to store and compacts it once due. A failed write is
// dropped: the next call reads from the last checkpoint that landed, slower and never
// wrong.
func (r *taskReader) save(store file.Log[taskCheckpoint], saved savedCheckpoints, cp taskCheckpoint) {
	cp.Pending = r.commands
	cp.Heard = r.heard
	cp.HostVersion = r.version
	for _, callID := range r.order {
		cp.Live = append(cp.Live, checkpointTask{CallID: callID, Task: *r.live[callID]})
	}
	ctx := context.Background()
	if saved.loadErr != nil {
		slog.With(attr.Component("magus")).WarnContext(ctx, "background task checkpoint store is corrupt; reset it, so this read folded its transcript from the start",
			slog.String("path", store.Path), attr.Error(saved.loadErr))
		_ = os.Remove(store.Path) // a stale store only costs a slower read
	}
	if len(saved.entries) == 0 {
		sweepCheckpoints(filepath.Dir(store.Path))
	}
	if store.Append(ctx, cp) != nil {
		return
	}
	_, _ = store.Compact(ctx) // an uncompacted store still reads whole
}

// savedCheckpoints is a store as resumeTaskReader read it.
type savedCheckpoints struct {
	entries []taskCheckpoint
	loadErr error
}

// checkpointRetention is how long a session's checkpoint store outlives its last write,
// as long as a resumed session's advice stays held (see hint's markerRetention).
const checkpointRetention = 7 * 24 * time.Hour

// sweepCheckpoints removes the stores in dir past checkpointRetention. It runs only when a
// session writes its first checkpoint, so an ordinary call never lists the directory.
func sweepCheckpoints(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-checkpointRetention)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name())) // the next sweep retries
		}
	}
}

// prune drops what no later line can change: tasks a notice or a stop ended, expired
// watchers, and calls too old to still move. Age is measured against the newest timestamp
// read, so a late read keeps what was live.
func (r *taskReader) prune() {
	order := r.order[:0]
	for _, callID := range r.order {
		t, ok := r.live[callID]
		ended := ok && ((t.ID != "" && r.endedIDs[t.ID]) || (!t.Expires.IsZero() && !r.latest.Before(t.Expires)))
		if ended {
			delete(r.live, callID)
		}
		if ok && !ended {
			order = append(order, callID)
		}
	}
	r.order = order
	// A stop or notice follows the result that names its task, so an id ended here is
	// never needed again.
	clear(r.endedIDs)
	ids := map[string]bool{}
	for _, t := range r.live {
		ids[t.ID] = true
	}
	maps.DeleteFunc(r.heard, func(id string, _ time.Time) bool { return !ids[id] })
	if !r.latest.IsZero() {
		maps.DeleteFunc(r.commands, func(_ string, t BackgroundTask) bool { return r.latest.Sub(t.Started) > pendingCallWindow })
	}
}

// taskReader folds transcript lines into the tasks still running.
type taskReader struct {
	// commands is every shell call and spawn by its call id,
	// for a result that moves it to the background.
	commands map[string]BackgroundTask
	// live is every backgrounded call by its call id, in order.
	live  map[string]*BackgroundTask
	order []string
	// endedIDs holds the task ids a notice or a stop ended.
	endedIDs map[string]bool
	// heard is each task id's newest event notice.
	heard map[string]time.Time
	// latest is the newest timestamp read.
	latest time.Time
	// version is the host version the newest decoded line names.
	version string
}

// fold reads line when it holds one of backgroundMarkers; most lines hold none and are
// never decoded.
func (r *taskReader) fold(line []byte) {
	if len(line) > 0 && slices.ContainsFunc(backgroundMarkers, func(m []byte) bool { return bytes.Contains(line, m) }) {
		r.read(line)
	}
}

func (r *taskReader) read(line []byte) {
	var rec transcriptRecord
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if at.After(r.latest) {
		r.latest = at
	}
	r.version = cmp.Or(rec.Version, r.version)
	r.notices(rec.Attachment.Prompt, at)
	if s, ok := rec.Content.(string); ok {
		r.notices(s, at)
	}
	var text string
	if json.Unmarshal(rec.Message.Content, &text) == nil {
		if rec.Type != "assistant" {
			r.notices(text, at)
		}
		return
	}
	var blocks []transcriptBlock
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			r.call(b, at)
		case "tool_result":
			r.callResult(b)
		case "text":
			// An agent quoting a notice in its own reply ended nothing.
			if rec.Type != "assistant" {
				r.notices(b.Text, at)
			}
		}
	}
}

func (r *taskReader) call(b transcriptBlock, at time.Time) {
	if id, ok := stoppedTask(b.Input); ok {
		r.endedIDs[id] = true
		return
	}
	command, ok := b.Input["command"].(string)
	if !ok || command == "" {
		return
	}
	task := BackgroundTask{Command: command, Started: at}
	// A watcher names how long it runs; one marked persistent runs until stopped.
	if ms, ok := b.Input["timeout_ms"].(float64); ok && ms > 0 && !truthy(b.Input["persistent"]) {
		task.Expires = at.Add(time.Duration(ms) * time.Millisecond)
	}
	r.commands[b.ID] = task
}

// truthy reads a boolean a host may send as a JSON boolean or as a string.
func truthy(v any) bool {
	return v == true || v == "true"
}

// stoppedTask is the task a stop call names: an input holding task_id or shell_id and
// nothing else.
func stoppedTask(input map[string]any) (string, bool) {
	var id string
	for key, value := range input {
		s, ok := value.(string)
		if !ok || (key != "task_id" && key != "shell_id") {
			return "", false
		}
		id = cmp.Or(id, s)
	}
	return id, id != ""
}

func (r *taskReader) start(callID string, task BackgroundTask) {
	if _, ok := r.live[callID]; ok {
		return
	}
	r.live[callID] = &task
	r.order = append(r.order, callID)
}

// callResult reads a call's result for the id the host gave its background task.
// An errored result starts nothing, whatever id it quotes.
func (r *taskReader) callResult(b transcriptBlock) {
	if b.IsError {
		return
	}
	task, known := r.commands[b.ToolUseID]
	if t, ok := r.live[b.ToolUseID]; ok {
		task, known = *t, true
	}
	if !known {
		return
	}
	text := blockText(b.Content)
	m := backgroundIDPattern.FindStringSubmatch(text)
	if m == nil {
		return
	}
	r.start(b.ToolUseID, task)
	r.live[b.ToolUseID].ID = m[1]
	r.live[b.ToolUseID].Moved = movedOpening.MatchString(text)
	if out := backgroundOutputPattern.FindStringSubmatch(text); out != nil {
		r.live[b.ToolUseID].Output = out[1]
	}
}

// blockText is a result's text, whether the host wrote it as a string or as text blocks.
func blockText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []transcriptBlock
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func (r *taskReader) notices(text string, at time.Time) {
	if !strings.Contains(text, "<task-notification>") {
		return
	}
	for _, m := range taskNoticePattern.FindAllStringSubmatch(text, -1) {
		if noticeStatus.FindStringSubmatch(m[1]) == nil {
			// A watcher's event: the task is alive and was heard from.
			if id := noticeTaskID.FindStringSubmatch(m[1]); id != nil {
				if key := strings.TrimSpace(id[1]); at.After(r.heard[key]) {
					r.heard[key] = at
				}
			}
			continue
		}
		if id := noticeTaskID.FindStringSubmatch(m[1]); id != nil {
			r.endedIDs[strings.TrimSpace(id[1])] = true
		}
		if use := noticeToolUseID.FindStringSubmatch(m[1]); use != nil {
			delete(r.live, strings.TrimSpace(use[1]))
		}
	}
}

func (r *taskReader) result(now time.Time) []BackgroundTask {
	var out []BackgroundTask
	for _, callID := range r.order {
		t, ok := r.live[callID]
		if !ok || (t.ID != "" && r.endedIDs[t.ID]) || (!t.Expires.IsZero() && !now.Before(t.Expires)) {
			continue
		}
		task := *t
		task.Heard = r.heard[t.ID]
		out = append(out, task)
	}
	return out
}
