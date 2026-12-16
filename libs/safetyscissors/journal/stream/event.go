package stream

import (
	"bytes"
	"fmt"

	"github.com/egladman/magus/libs/apiversion"
	"github.com/egladman/magus/libs/codec/json"
)

// Event is one fact about a workspace, addressed to a program: the record an editor
// plugin, a status bar or a notifier subscribes to. It is the single envelope magus's
// internal producers are mapped onto.
//
// It is the sibling of an attention request, which is for a person and carries an
// urgency tier; an Event carries none, since a program decides relevance by
// [EventType]. The stream is outbound only: nothing a subscriber does can change a
// magus verdict (docs/scope.md). The inbound counterpart is `magus shell`.
//
// Every field carries `json:"-"`: the wire shape comes from [Event.MarshalJSON] and
// streamHead, so a tag here would be a second source of truth.
//
// On the wire it is one JSON object per line, envelope fields first and the body's
// fields spliced in flat beside them, the shape internal/report ships on `magus run -o
// jsonl`:
//
//	{"api_version":"safetyscissors.journal-stream/v1alpha1","type":"target.result","ts":1756312800000,"workspace":"/repo",
//	 "inv":"inv1a2b3c","project":"cmd/magus","target":"build","status":"fail",...}
type Event struct {
	// Ts is the journal record's time in unix milliseconds, not the time the mapping ran.
	Ts int64 `json:"-"`
	// Workspace is the absolute repository root, present on every event because a
	// subscriber may watch several workspaces over one connection.
	Workspace string `json:"-"`
	// Inv groups every event belonging to one magus invocation. Empty for events that belong
	// to no run.
	Inv string `json:"-"`
	// Body carries the per-type fields and determines [Body.EventType]. A nil Body marshals
	// as an error.
	Body Body `json:"-"`
}

// APIVersion is the envelope version, stamped on every line as "api_version". Move it
// when a field is renamed or removed or changes meaning. A new [EventType] or optional
// body field is additive and does not bump it: a subscriber must ignore types and fields
// it does not recognize.
const APIVersion apiversion.APIVersion = "safetyscissors.journal-stream/v1alpha1"

// EventType names the class of fact an event carries. A subscriber switches on it and
// skips a value it does not recognize.
type EventType string

// The taxonomy, all four mapped from the journal by [Follower]. Diagnostics, file
// changes, attention requests and guard verdicts have stores but no adapter, and are
// absent rather than silent: a type a subscriber can name and never receive is
// indistinguishable from a broken filter. See docs/guides/integrations/editor/design.md.
const (
	// RunStarted opens an invocation. It carries the command lineage.
	RunStarted EventType = "run.started"
	// RunFinished closes the invocation opened by RunStarted with the same Inv.
	RunFinished EventType = "run.finished"
	// TargetResult reports one target's outcome, cached replays included. It carries the
	// output ref, so a subscriber fetches the log on demand.
	TargetResult EventType = "target.result"
	// TargetOutput is one line of a subprocess's stdout or stderr. It is the only
	// high-volume type and is off unless a subscriber asks; see [Filter].
	TargetOutput EventType = "target.output"
)

// Body is the per-type payload of an [Event]. The interface is closed in practice, and
// [Event.UnmarshalJSON] fails on a type it does not know. Every implementation marshals
// to a JSON object: [Event.MarshalJSON] reports an array or scalar as an error, since
// it cannot be spliced flat into the envelope.
type Body interface {
	// EventType reports the type stamped on the wire, derived from the body so the two
	// cannot disagree.
	EventType() EventType
}

// Run is the body of [RunStarted] and [RunFinished]. They share one body because a
// subscriber correlates them by Inv: Command and MagusVersion are set on the started
// event, Status and DurationMs on the finished one.
type Run struct {
	// Phase is "started" or "finished".
	Phase string `json:"phase"`
	// Command is the full argument vector, subcommand included. Set on the started phase.
	Command []string `json:"command,omitempty"`
	// Trigger is how the run was spawned: one of journal's Trigger constants (run, affected,
	// ci, x, watch, direct). Set on the started phase.
	Trigger string `json:"trigger,omitempty"`
	// MagusVersion is the binary that produced the run. Set on the started phase.
	MagusVersion string `json:"magus_version,omitempty"`
	// Status is the overall outcome, "pass", "fail" or "cancelled". Set on the finished
	// phase. There is no duration: a subscriber subtracts the started event's Ts.
	Status string `json:"status,omitempty"`
	// Signal names the signal that stopped a cancelled run, such as "SIGTERM". Set on the
	// finished phase, and only when Status is "cancelled".
	Signal string `json:"signal,omitempty"`
}

// EventType reports [RunStarted] or [RunFinished] from Phase. An unset or unrecognized
// Phase reports RunFinished, so a malformed body still closes a run a subscriber has
// open.
func (b Run) EventType() EventType {
	if b.Phase == "started" {
		return RunStarted
	}
	return RunFinished
}

// Target is the body of [TargetResult]: one target's outcome. It is emitted for cached
// targets too: Status reports whether the target succeeded, CacheHit whether it ran.
type Target struct {
	// Project is the workspace-relative project path.
	Project string `json:"project"`
	// Target is the target name as the CLI spells it, charms included.
	Target string `json:"target"`
	// Status is "ok", "failed" or "permitted": green only because a deviation ledger
	// permitted the findings. It does not distinguish a replay from a run; CacheHit does.
	Status string `json:"status"`
	// CacheHit reports that the result was replayed from cache rather than executed.
	CacheHit bool `json:"cache_hit"`
	// Ref addresses this execution's captured output, fetched with `magus query output
	// <ref>`, which is why TargetOutput can stay opt-in.
	Ref string `json:"ref,omitempty"`
	// DurationMs is the target's wall-clock span in milliseconds.
	DurationMs int64 `json:"duration_ms,omitzero"`
	// Error is the failure message when Status is "failed".
	Error string `json:"error,omitempty"`
}

// EventType implements [Body].
func (Target) EventType() EventType { return TargetResult }

// Output is the body of [TargetOutput]: one line a subprocess wrote. It scales with
// build size, and a busy `affected ci` emits tens of thousands, so it is off unless a
// subscriber names it in a [Filter].
type Output struct {
	Project string `json:"project,omitempty"`
	Target  string `json:"target,omitempty"`
	// Stream is "stdout" or "stderr".
	Stream string `json:"stream"`
	// Text is the line, without its trailing newline.
	Text string `json:"text"`
}

// EventType implements [Body].
func (Output) EventType() EventType { return TargetOutput }

// streamHead is the envelope half of a marshalled line, so [Event.MarshalJSON] can
// splice the body beside it rather than hand-write JSON.
type streamHead struct {
	APIVersion apiversion.APIVersion `json:"api_version"`
	Type       EventType             `json:"type"`
	Ts         int64                 `json:"ts"`
	Workspace  string                `json:"workspace"`
	Inv        string                `json:"inv,omitempty"`
}

// MarshalJSON encodes the event as one flat JSON object: the envelope fields followed by
// the body's own fields. It fails rather than emit a partial line when Body is nil or
// marshals to anything but an object, which a subscriber could not diagnose.
func (e Event) MarshalJSON() ([]byte, error) {
	if e.Body == nil {
		return nil, fmt.Errorf("marshal event: no body")
	}
	head, err := json.Marshal(streamHead{
		APIVersion: APIVersion,
		Type:       e.Body.EventType(),
		Ts:         e.Ts,
		Workspace:  e.Workspace,
		Inv:        e.Inv,
	})
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(e.Body)
	if err != nil {
		return nil, fmt.Errorf("marshal event body %T: %w", e.Body, err)
	}
	if len(body) < 2 || body[0] != '{' || body[len(body)-1] != '}' {
		return nil, fmt.Errorf("marshal event body %T to %q: want a JSON object", e.Body, body)
	}
	var buf bytes.Buffer
	buf.Grow(len(head) + len(body))
	buf.Write(head[:len(head)-1])
	if len(body) > 2 {
		buf.WriteByte(',')
		buf.Write(body[1 : len(body)-1])
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// UnmarshalJSON decodes one wire line, the counterpart to [Event.MarshalJSON]. An
// unknown type is an error, since a silent zero body would be worse. A newer schema is
// read: additive changes keep old fields meaning what they meant.
func (e *Event) UnmarshalJSON(line []byte) error {
	var head streamHead
	if err := json.Unmarshal(line, &head); err != nil {
		return fmt.Errorf("decode stream event: %w", err)
	}
	var body Body
	switch head.Type {
	case RunStarted, RunFinished:
		var b Run
		if err := json.Unmarshal(line, &b); err != nil {
			return err
		}
		body = b
	case TargetResult:
		var b Target
		if err := json.Unmarshal(line, &b); err != nil {
			return err
		}
		body = b
	case TargetOutput:
		var b Output
		if err := json.Unmarshal(line, &b); err != nil {
			return err
		}
		body = b
	}
	if body == nil {
		return fmt.Errorf("decode stream event: unknown type %q", head.Type)
	}
	*e = Event{Ts: head.Ts, Workspace: head.Workspace, Inv: head.Inv, Body: body}
	return nil
}

// EventTypes lists the taxonomy in wire order for `magus events --help` and flag
// validation. It returns a fresh slice so a caller cannot reorder the canonical list.
func EventTypes() []EventType {
	return []EventType{
		RunStarted,
		RunFinished,
		TargetResult,
		TargetOutput,
	}
}

// Filter selects which types a subscriber receives. The zero value is everything except
// [TargetOutput], which outnumbers all other types together on a real build.
type Filter struct {
	// Types restricts the stream to these types. Empty means the default set.
	Types []EventType
}

// Allows reports whether t passes the filter.
func (f Filter) Allows(t EventType) bool {
	if len(f.Types) == 0 {
		return t != TargetOutput
	}
	for _, want := range f.Types {
		if want == t {
			return true
		}
	}
	return false
}

// ParseEventType refuses a name that is not a type: a typo in `--type target.reslut`
// would read as a quiet stream.
func ParseEventType(s string) (EventType, error) {
	for _, t := range EventTypes() {
		if string(t) == s {
			return t, nil
		}
	}
	return "", fmt.Errorf("parse stream event type: unknown event type %q", s)
}
