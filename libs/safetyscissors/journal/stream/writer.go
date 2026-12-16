package stream

import (
	"errors"
	"io"
	"sync"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/journal"
)

// fromJournal maps one journal record onto the stream envelope. It reports
// false for exec, scope and secret records, which no subscriber consumes.
// workspace rides every event: a record names its invocation, not its root.
func fromJournal(workspace string, r journal.Record) (Event, bool) {
	out := Event{Ts: r.Time.UnixMilli(), Workspace: workspace, Inv: r.Invocation}
	if b, ok := r.Started(); ok {
		out.Body = Run{Phase: "started", MagusVersion: b.Version, Command: b.Command.Arguments, Trigger: string(b.Command.Trigger)}
		return out, true
	}
	if b, ok := r.Finished(); ok {
		out.Body = Run{Phase: "finished", Status: string(b.Status), Signal: b.Signal}
		return out, true
	}
	if b, ok := r.Run(); ok {
		status, cached := targetStatus(b.Status)
		out.Body = Target{
			Project:    b.Project,
			Target:     b.Target,
			Status:     status,
			CacheHit:   cached,
			Ref:        b.Ref,
			DurationMs: b.Duration.Milliseconds(),
			Error:      b.Error,
		}
		return out, true
	}
	if b, ok := r.Output(); ok {
		out.Body = Output{Project: b.Project, Target: b.Target, Stream: string(b.Stream), Text: b.Text}
		return out, true
	}
	return Event{}, false
}

// targetStatus splits the journal's three-valued status into the envelope's two
// independent axes.
//
// The journal spells a cached replay as a third status alongside pass and fail,
// which conflates "did it succeed" with "did it run". The stream keeps those
// apart because a subscriber asks them separately: a red buffer keys on success,
// a "replayed from cache" badge keys on execution. An unrecognized status maps to
// failed rather than ok, so a status magus grows later cannot present as a
// silent green.
func targetStatus(journalStatus journal.Status) (status string, cacheHit bool) {
	switch journalStatus {
	case journal.StatusPass:
		return "ok", false
	case journal.StatusCached:
		return "ok", true
	case journal.StatusPermitted:
		return string(journal.StatusPermitted), false
	case journal.StatusFail, journal.StatusCancelled:
	}
	return "failed", false
}

// Writer serializes stream events as JSONL onto an [io.Writer], dropping what the
// filter excludes.
//
// It is safe for concurrent use: a run fans out one goroutine per project, so
// events arrive from several at once and an unsynchronized write would interleave
// two JSON objects on one line.
type Writer struct {
	mu     sync.Mutex
	dst    io.Writer
	filter Filter
}

// NewWriter returns a Writer emitting to dst under filter. The caller owns
// dst; a Writer buffers nothing, so there is nothing to flush or close.
func NewWriter(dst io.Writer, filter Filter) *Writer {
	return &Writer{dst: dst, filter: filter}
}

// Write writes one event as one line in one write to dst, or nothing when the
// filter excludes its type. An event with no Body is an error: it has no type
// to filter on and no line a subscriber could parse.
func (w *Writer) Write(e Event) error {
	if e.Body == nil {
		return errors.New("write stream event: no body")
	}
	if !w.filter.Allows(e.Body.EventType()) {
		return nil
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.dst.Write(append(line, '\n'))
	return err
}
