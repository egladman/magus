package session

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/libs/codec"
	"github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/reagent/object"
	"github.com/egladman/magus/libs/safetyscissors/internal/apigroup"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// APIVersion stamps every record this build writes. Readers ignore what they cannot
// interpret, so an old binary reading a newer store shows less instead of refusing. An
// older record is counted in [Fold.Legacy] and never read; one stamped with
// [retiredGroup] refuses the store as a [*RetiredGroupError].
const APIVersion object.Version = apigroup.Session

// olderVersion reports whether line is a record stamped older than APIVersion, an
// integer from an older writer included, but for preFoldVersion.
func olderVersion(line []byte) bool {
	var stamp struct {
		V json.RawMessage `json:"v"`
	}
	if json.Unmarshal(line, &stamp) != nil || stamp.V == nil || string(stamp.V) == preFoldVersion {
		return false
	}
	var v object.Version
	return json.Unmarshal(stamp.V, &v) != nil || v.Compare(APIVersion) < 0
}

// preFoldVersion is the integer an older magus stamped APIVersion's records with.
// compat(until: the next release): every worktree appends to one store, and a binary
// built before the rename keeps writing it.
const preFoldVersion = "2"

// compat: see preFoldVersion. An older magus marshaled Record with v first, so the
// prefix is the whole test.
var preFoldPrefix = []byte(`{"v":` + preFoldVersion + `,`)

// readForward is line with a preFoldVersion stamp named APIVersion.
// compat: see preFoldVersion.
func readForward(line []byte) []byte {
	rest, ok := bytes.CutPrefix(line, preFoldPrefix)
	if !ok {
		return line
	}
	return slices.Concat([]byte(`{"v":"`+string(APIVersion)+`",`), rest)
}

// Kinds of fact an invocation records. A reader must tolerate a kind it does not know:
// the set grows.
const (
	KindInvocationStart = "invocation_start"
	KindTargetResult    = "target_result"
)

// Outcome values on a [TargetResult].
const (
	OutcomePass = "pass"
	OutcomeFail = "fail"
	// OutcomeCancelled is a target a signal stopped; it is neither green nor a failure of the code.
	OutcomeCancelled = "cancelled"
)

// Record is one fact, and one JSONL line. Payload stays raw so a reader can pass through
// a record it does not understand; decoding it eagerly would turn an unknown kind into a
// parse error.
type Record struct {
	V          object.Version  `json:"v"`
	Invocation string          `json:"invocation"`
	Seq        uint64          `json:"seq"` // monotonic within an invocation, from 1
	Kind       string          `json:"kind"`
	Ts         int64           `json:"ts"` // unix milliseconds
	Payload    json.RawMessage `json:"payload,omitzero"`
}

// InvocationStart is the payload of the first fact an invocation writes: who is running,
// and against what. Its origin's Session is the host's conversation, when a host
// delivered one.
//
// Lease, TraceID, ParentSpanID and Spawner are what the spawning tool claimed, recorded
// verbatim and uncorroborated; empty means the invocation claimed nothing, and the
// origin's User still says whose account ran it.
//
// SpanID is minted by the invocation. A child reporting it as its ParentSpanID makes
// ancestry readable across invocations, so no chain is stored: the relation is derived
// from records, as a process tree is from PPIDs.
type InvocationStart struct {
	job.Origin `json:",inline"`
	Workspace  string `json:"workspace,omitempty"`
	Command    string `json:"command,omitempty"`
	Version    string `json:"version,omitempty"`
	Lease      string `json:"lease,omitempty"`
	// LeaseFrom is which source answered Lease; see job.LeaseSource.
	LeaseFrom    job.LeaseSource `json:"lease_from,omitempty"`
	TraceID      string          `json:"trace_id,omitempty"`
	SpanID       string          `json:"span_id,omitempty"`
	ParentSpanID string          `json:"parent_span_id,omitempty"`
	Spawner      string          `json:"spawner,omitempty"`
}

// TargetResult is the payload of one target finishing. Replayed distinguishes a cache
// hit from work that ran. Lease repeats the producing invocation's
// [InvocationStart.Lease] because a fact is routinely read without the start record.
type TargetResult struct {
	Target     string `json:"target"`
	Project    string `json:"project,omitempty"`
	Outcome    string `json:"outcome"`
	DurationMs int64  `json:"duration_ms,omitzero"`
	Replayed   bool   `json:"replayed,omitzero"`
	// Permitted says a deviation ledger let this pass. Outcome stays pass, which a push gate
	// and a job's owed check compare on.
	Permitted bool   `json:"permitted,omitzero"`
	Ref       string `json:"ref,omitempty"`
	// DiagnosticCode is the caller's code for a failure that never ran, such as an
	// admission refusal.
	DiagnosticCode string `json:"diagnostic_code,omitempty"`
	Lease          string `json:"lease,omitempty"`
	// LeaseFrom repeats the start's, for the reason Lease does.
	LeaseFrom job.LeaseSource `json:"lease_from,omitempty"`
	// What the target claimed and cost, each omitted when zero. Sizing names how the claim
	// was sized, empty on a record older than these fields.
	StartedMs   int64  `json:"started_ms,omitzero"`
	Slots       int    `json:"slots,omitzero"`
	MemoryMB    int    `json:"memory_mb,omitzero"`
	Sizing      string `json:"sizing,omitzero"`
	WaitedMs    int64  `json:"waited_ms,omitzero"`
	MaxRSSBytes int64  `json:"max_rss_bytes,omitzero"`
	CPUMs       int64  `json:"cpu_ms,omitzero"`
}

// UnmarshalJSON decodes a result, reading a duration written under either spelling.
//
// compat(until: no session file under the session store still carries "dur_ms"): the
// duration was spelled `dur_ms` before [TargetResult.DurationMs]. Session files are
// append-only and rotate, so check that none is left:
//
//	grep -l '"dur_ms"' <store>/*.jsonl
//
// Dropping it early is silent: a session summary reports every target recorded before
// the rename as instant.
func (r *TargetResult) UnmarshalJSON(b []byte) error {
	type result TargetResult // no method set, so this does not recurse
	var decoded struct {
		result
		LegacyDurationMs int64 `json:"dur_ms"`
	}
	err := json.Unmarshal(b, &decoded)
	decoded.DurationMs = cmp.Or(decoded.DurationMs, decoded.LegacyDurationMs)
	*r = TargetResult(decoded.result)
	return err
}

// FileExt ends every invocation file's name and nothing else in a store, so a reader
// skips any other file.
const FileExt = ".jsonl"

// Bounder is a payload that clamps itself before [Writer.Append] stores it. The bound
// applies at write time because it protects the store: unbounded text a producer piped
// in is a line every later reader pays for.
type Bounder interface {
	Bound() any
}

// Writer appends facts for one invocation and is safe for concurrent use. Concurrent
// writers rely on atomic appends on a local filesystem.
type Writer struct {
	path       string
	invocation string
	now        func() time.Time

	mu    sync.Mutex
	seq   uint64
	start InvocationStart
	begun bool
}

// Open prepares a writer for cfg.Invocation under cfg.Dir, which is created if absent.
//
// It writes nothing: the invocation's file appears with the first fact, with cfg.Start
// emitted as the KindInvocationStart record just ahead of it, so a command that produces
// no facts leaves no entry.
//
// Opening also prunes the store at cfg.Retention with the options' [Tie], which keeps a
// grow-only store bounded without a server or cron. It cannot fail the open: each error
// goes to cfg.PruneErrors (see [Prune]). It runs at most once per [pruneInterval],
// since reading a store of ten thousand invocations cost every run 17ms to delete
// nothing.
//
// An id that already has a file is resumed, not restarted: see [Writer.resume].
//
// It fails with every configuration problem found, joined: an *[OptionError] for each
// refused option, a *[ConfigError] for an empty Dir, a Retention that is not positive and
// a nil PruneErrors, and an [*InvalidIDError] for an Invocation [ValidFileID] refuses. It
// returns ctx.Err() as is once ctx is done.
func Open(ctx context.Context, cfg Config, opts ...Option) (*Writer, error) {
	c, errs := cfg.checked(opts)
	if !ValidFileID(c.Invocation) {
		errs = append(errs, &InvalidIDError{Field: "invocation id", ID: c.Invocation})
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return open(ctx, c)
}

// open is [Open] over a Config [Config.checked] accepted and a valid invocation id.
func open(ctx context.Context, c Config) (*Writer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return nil, &StoreError{Op: "create store", Path: c.Dir, Err: err}
	}
	stamp := filepath.Join(c.Dir, pruneStamp)
	if fi, err := os.Stat(stamp); err != nil || c.now().Sub(fi.ModTime()) >= pruneInterval {
		claimStalePruneStamp(ctx, stamp, c.Invocation+FileExt, c)
	}
	w := &Writer{path: filepath.Join(c.Dir, c.Invocation+FileExt), invocation: c.Invocation, now: c.now, start: c.Start}
	w.resume()
	return w, nil
}

// resume continues the numbering an earlier writer left in the file. Two processes reach
// one file whenever an id is reused (a retried command, a server and a CLI sharing an
// invocation id); restarting at seq 1 would make (Invocation, Seq) stop identifying a
// record and the fold would interleave two runs' facts arbitrarily.
//
// It seeds the sequence only: the resumed writer still emits its own start record,
// being a different process with its own command line. A fresh invocation costs one
// failed open.
func (w *Writer) resume() {
	for _, rec := range decodeFile(w.path).records {
		if rec.Seq > w.seq {
			w.seq = rec.Seq
		}
	}
}

// Append records one fact. payload is marshaled as the record's payload object; a nil
// payload writes the fact with none, and a [Bounder] is stored as it bounds itself.
//
// The first call also writes the start record, so seq 1 is always the start. Errors are
// returned, but callers on a run path must not fail a build over one. It returns
// ctx.Err() as is once ctx is done.
func (w *Writer) Append(ctx context.Context, kind string, payload any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b, ok := payload.(Bounder); ok {
		payload = b.Bound()
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.begun {
		if err := w.write(KindInvocationStart, w.start); err != nil {
			return err
		}
		w.begun = true
	}
	return w.write(kind, payload)
}

// write appends one line. The caller holds w.mu, which keeps seq in step with the order
// lines land in the file.
func (w *Writer) write(kind string, payload any) error {
	rec := Record{V: APIVersion, Invocation: w.invocation, Seq: w.seq + 1, Kind: kind, Ts: w.now().UnixMilli()}
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return &StoreError{Op: "encode " + kind + " payload", Path: w.path, Err: err}
		}
		rec.Payload = raw
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return &StoreError{Op: "encode " + kind + " record", Path: w.path, Err: err}
	}

	// Opened and closed per append: an invocation's facts are low-frequency, and a
	// long-lived handle would need a close nobody on a CLI path can run.
	lines := [][]byte{line}
	if unfinishedTail(w.path) {
		// A writer died mid-line: end that line, so this record is not glued onto it.
		lines = [][]byte{nil, line}
	}
	if err := codeclines.Append(w.path, lines, 0o600, codeclines.WithoutSync()); err != nil {
		return &StoreError{Op: "append " + kind + " record", Path: w.path, Err: err}
	}
	w.seq++
	return nil
}

// unfinishedTail reports whether the file at path ends in bytes no newline closes. An
// absent or unreadable file reports false; the append says what is wrong.
func unfinishedTail(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, info.Size()-1); err != nil {
		return false
	}
	return last[0] != '\n'
}

// Fold is the union of every invocation file in one store, ordered.
type Fold struct {
	// Records are ordered by (Ts, Invocation, Seq): wall-clock alone cannot break a tie
	// between two writers appending in the same millisecond.
	Records []Record

	// Invocations counts the files read, including any that contributed no usable record,
	// to tell "no invocations" from "invocations nobody could parse".
	Invocations int

	// Skipped counts lines that were not a decodable record. A process killed mid-line
	// leaves a truncated tail, which is expected. A line longer than the reader's budget
	// counts here too, and costs only itself.
	Skipped int

	// Legacy counts schema-1 lines written before a per-process id was called an
	// invocation, keyed `session`. This build does not read them; they are counted apart
	// from Skipped, and [Prune] ages their files by the timestamps they carry.
	Legacy int
}

// ReadAll folds every invocation file under dir. A missing store is an empty Fold and no
// error. An undecodable line is skipped and counted in Skipped, so one killed process
// cannot make the history unreadable. A file pruned by another process mid-fold counts
// as neither an invocation nor damage.
//
// These are a [*StoreError]: an unreadable directory, and a file that cannot be opened
// or read to its end, since a fold missing a file's records is not the history. A line
// stamped with the retired group is a [*RetiredGroupError], and a loaded event holding a
// retired guard decision a [*RetiredDecisionError]. It returns ctx.Err() as is once ctx
// is done.
func ReadAll(ctx context.Context, dir string) (Fold, error) {
	var fold Fold
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return fold, nil
		}
		return fold, &StoreError{Op: "read store", Path: dir, Err: err}
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return Fold{}, err
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), FileExt) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		read := decodeFile(path)
		if read.vanished {
			continue
		}
		if read.err != nil {
			return Fold{}, &StoreError{Op: "read invocation", Path: path, Err: read.err}
		}
		if err := read.refusal(path); err != nil {
			return Fold{}, err
		}
		fold.Invocations++
		fold.Records = append(fold.Records, read.records...)
		fold.Skipped += read.skipped
		fold.Legacy += read.legacy
	}
	sortRecords(fold.Records)
	return fold, nil
}

// ReadInvocation returns the records one invocation's file holds, in file order, or none
// when it has no file, so a caller that knows which invocation holds its answer need not
// fold the store. An id [ValidFileID] refuses, which could name a file outside dir, is
// an [*InvalidIDError] before anything is opened.
//
// It refuses the file as [ReadAll] refuses the store: a [*RetiredGroupError] or a
// [*RetiredDecisionError]. A file that cannot be opened or read to its end is a
// [*StoreError]; an undecodable line is skipped. It returns ctx.Err() as is once ctx is
// done.
func ReadInvocation(ctx context.Context, dir, invocation string) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !ValidFileID(invocation) {
		return nil, &InvalidIDError{Field: "invocation id", ID: invocation}
	}
	path := filepath.Join(dir, invocation+FileExt)
	read := decodeFile(path)
	if read.err != nil {
		return nil, &StoreError{Op: "read invocation", Path: path, Err: read.err}
	}
	if err := read.refusal(path); err != nil {
		return nil, err
	}
	return read.records, nil
}

// StoreError is a store operation that failed on the filesystem or in encoding: Op says
// what, Path where.
type StoreError struct {
	Op   string
	Path string
	Err  error
}

func (e *StoreError) Error() string { return fmt.Sprintf("session: %s %s: %v", e.Op, e.Path, e.Err) }

func (e *StoreError) Unwrap() error { return e.Err }

// retiredGroup is the API group a session record carried before the module took the
// store. A record stamped with it is refused, never read forward.
const retiredGroup = "magus.sessions"

// retiredStamp is line's version when its group is [retiredGroup], and empty otherwise.
func retiredStamp(line []byte) object.Version {
	var stamp struct {
		V object.Version `json:"v"`
	}
	if json.Unmarshal(line, &stamp) != nil || stamp.V.Group() != retiredGroup {
		return ""
	}
	return stamp.V
}

// RetiredGroupError is an invocation file holding a record stamped with the group
// session records had before they moved to the module, magus.sessions/v1alpha1. The
// store is refused rather than read around it.
type RetiredGroupError struct {
	// Path is the invocation file holding the record.
	Path    string
	Version object.Version
}

func (e *RetiredGroupError) Error() string {
	return fmt.Sprintf("session: %s holds a record stamped %s, a group this build no longer reads (it reads %s)", e.Path, e.Version, APIVersion)
}

// SetAsideRetired renames each invocation file under dir stamped [retiredGroup] to
// <id>.retired-<group>, and each holding a retired guard decision to
// <id>.retired-decision, and returns the new paths. They drop [FileExt] because readers
// list by that suffix. A file it cannot rename is a [*StoreError] and the rest are still
// tried. It returns ctx.Err() as is once ctx is done.
func SetAsideRetired(ctx context.Context, dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, &StoreError{Op: "read store", Path: dir, Err: err}
	}
	var aside []string
	var errs []error
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return aside, err
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), FileExt) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		suffix := ".retired-" + retiredGroup
		switch decodeFile(path).refusal(path).(type) {
		case nil:
			continue
		case *RetiredDecisionError:
			suffix = ".retired-decision"
		}
		to := filepath.Join(dir, strings.TrimSuffix(e.Name(), FileExt)+suffix)
		if err := os.Rename(path, to); err != nil {
			if !os.IsNotExist(err) {
				errs = append(errs, &StoreError{Op: "set aside retired", Path: path, Err: err})
			}
			continue
		}
		aside = append(aside, to)
	}
	return aside, errors.Join(errs...)
}

// RetiredDecisionError is a loaded event whose verdict is "pass" or "allow", the names
// the guard's defer had before its decisions became defer, advise, ask and deny. The
// store is refused rather than read around it: a skipped event would drop out of every
// count silently.
type RetiredDecisionError struct {
	// Path is the invocation file holding the event.
	Path     string
	Decision string
}

func (e *RetiredDecisionError) Error() string {
	return fmt.Sprintf("session: %s holds the retired guard decision %q, which this build no longer reads", e.Path, e.Decision)
}

// retiredDecisions are the decision names no build after the defer rename writes.
func retiredDecisions() []string { return []string{"pass", "allow"} }

// refuseRetiredDecision returns a [*RetiredDecisionError] for the first loaded event in
// records, read from path, that holds a retired decision.
func refuseRetiredDecision(path string, records []Record) error {
	for _, rec := range records {
		if rec.Kind != KindAgentEvent {
			continue
		}
		var ev AgentEvent
		var unknown *verdict.UnknownDecisionError
		if err := json.Unmarshal(rec.Payload, &ev); errors.As(err, &unknown) && slices.Contains(retiredDecisions(), unknown.Decision) {
			return &RetiredDecisionError{Path: path, Decision: unknown.Decision}
		}
	}
	return nil
}

// sortRecords puts a fold in the (Ts, Invocation, Seq) order every reader downstream is
// specified against; anything that assembles a [Fold] outside [ReadAll] must apply it.
func sortRecords(records []Record) {
	slices.SortStableFunc(records, func(a, b Record) int {
		if c := cmp.Compare(a.Ts, b.Ts); c != 0 {
			return c
		}
		if c := strings.Compare(a.Invocation, b.Invocation); c != 0 {
			return c
		}
		return cmp.Compare(a.Seq, b.Seq)
	})
}

// maxLineBytes is the longest line decodeFile will try to decode. A record carries no
// bodies and a [Bounder] bounds the free text, so a longer line came from an older
// writer or a hand-edited file and is skipped like any unusable line.
const maxLineBytes = 1 << 20

// fileRead is what [decodeFile] made of one invocation file.
type fileRead struct {
	records []Record
	// skipped counts the lines it could not use.
	skipped int
	// legacy counts schema-1 lines keyed `session`, which decode but name no invocation,
	// and lines stamped with [retiredGroup].
	legacy int
	// retired is the first [retiredGroup] stamp, empty when no line carries one.
	retired object.Version
	// vanished says the file was not there at all.
	vanished bool
	// err is the open or read failure that ended the file early, nil when read to the end.
	// It is also counted in skipped.
	err error
}

// refusal is the error a reader refuses the file read from path with, nil when it holds
// neither a retired group nor a retired decision.
func (r fileRead) refusal(path string) error {
	if r.retired != "" {
		return &RetiredGroupError{Path: path, Version: r.retired}
	}
	return refuseRetiredDecision(path, r.records)
}

// readFile is [decodeFile]'s result as pruning reads it, without the failure that ended
// the file: a file it cannot read dates nothing, so pruning keeps it.
func readFile(path string) (records []Record, skipped, legacy int, retired object.Version, vanished bool) {
	r := decodeFile(path)
	return r.records, r.skipped, r.legacy, r.retired, r.vanished
}

// decodeFile decodes one invocation file, returning what it could read, how many lines
// it could not, and whether the file was not there at all. A vanished file is separate
// from an unreadable one because pruning can delete a file between a caller's listing
// and this open; counting it as damage would report corruption whenever housekeeping
// ran. Any other open or read failure is real and is err, which every reader returns.
func decodeFile(path string) fileRead {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fileRead{vanished: true}
		}
		return fileRead{skipped: 1, err: err}
	}
	defer func() { _ = f.Close() }()

	var out fileRead
	br := bufio.NewReader(f)
	for {
		line, over, err := readLine(br, maxLineBytes)
		if over {
			// One oversized line costs one record and nothing else. Stopping the file here, as a
			// bufio.Scanner does on ErrTooLong, would hide every later record.
			out.skipped++
		} else if trimmed := readForward(bytes.TrimSpace(line)); len(trimmed) > 0 {
			var rec Record
			switch {
			case retiredStamp(trimmed) != "":
				out.legacy++
				out.retired = cmp.Or(out.retired, retiredStamp(trimmed))
			case olderVersion(trimmed):
				out.legacy++
			case json.Unmarshal(trimmed, &rec) != nil || rec.Kind == "":
				out.skipped++
			case rec.Invocation == "":
				out.skipped++
			default:
				out.records = append(out.records, rec)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				out.skipped++
				out.err = err
			}
			return out
		}
	}
}

// readLine reads one newline-terminated line, discarding whatever it holds past limit.
// over reports that the line was cut; err is io.EOF at the end of the file, or the read
// failure that ended it. Discarding the remainder bounds the reader's memory against a
// line nobody can use and leaves the file positioned at the next line.
func readLine(br *bufio.Reader, limit int) ([]byte, bool, error) {
	var line []byte
	var over bool
	for {
		chunk, err := br.ReadSlice('\n')
		if room := limit - len(line); len(chunk) > room {
			over = true
			line = append(line, chunk[:room]...)
		} else {
			line = append(line, chunk...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, over, err
	}
}

// Summary is one invocation as a reader meets it: who, when, and what it ran. Session is
// the host's conversation it ran in, empty when no host delivered one.
type Summary struct {
	Invocation string `json:"invocation"`
	// Origin is the start record's, whole: the host session, OS account, entry point and the
	// rest.
	job.Origin   `json:",inline"`
	Lease        string          `json:"lease,omitempty"`
	LeaseFrom    job.LeaseSource `json:"lease_from,omitempty"`
	TraceID      string          `json:"trace_id,omitempty"`
	SpanID       string          `json:"span_id,omitempty"`
	ParentSpanID string          `json:"parent_span_id,omitempty"`
	Spawner      string          `json:"spawner,omitempty"`
	Workspace    string          `json:"workspace,omitempty"`
	Command      string          `json:"command,omitempty"`
	StartedMs    int64           `json:"started_ms"`
	LastMs       int64           `json:"last_ms"`
	Facts        int             `json:"facts"`
	Events       int             `json:"events"` // of Facts, the ones a load put here
	Targets      []TargetResult  `json:"targets,omitempty"`
	// Model is the [Agent] pair off the newest loaded [AgentEvent] that named one, so a
	// session spanning a model or host switch reports what it ended on. Zero when no loaded
	// event named either. Its key is not "agent", which the inlined Origin's subagent id
	// already spells.
	Model Agent `json:"model,omitzero"`
	// pairAtMs is the AtMs of the event Model came from, never serialized.
	pairAtMs int64
}

// Summarize groups a fold into one entry per invocation, most recent activity first. A
// record whose kind this build does not know still counts toward Facts and advances
// LastMs: hiding an active invocation would be a worse lie than an empty target list.
func Summarize(fold Fold) []Summary {
	order := make([]string, 0, fold.Invocations)
	byID := make(map[string]*Summary, fold.Invocations)

	for _, rec := range fold.Records {
		s := byID[rec.Invocation]
		if s == nil {
			s = &Summary{Invocation: rec.Invocation, StartedMs: rec.Ts}
			byID[rec.Invocation] = s
			order = append(order, rec.Invocation)
		}
		s.Facts++
		if rec.Ts > s.LastMs {
			s.LastMs = rec.Ts
		}
		switch rec.Kind {
		case KindInvocationStart:
			var start InvocationStart
			if json.Unmarshal(rec.Payload, &start) == nil {
				s.Origin, s.Workspace, s.Command, s.Lease, s.LeaseFrom = start.Origin, start.Workspace, start.Command, start.Lease, start.LeaseFrom
				s.TraceID, s.SpanID, s.ParentSpanID, s.Spawner = start.TraceID, start.SpanID, start.ParentSpanID, start.Spawner
			}
		case KindTargetResult:
			var result TargetResult
			if json.Unmarshal(rec.Payload, &result) == nil {
				s.Targets = append(s.Targets, result)
			}
		case KindAgentEvent:
			s.Events++
			var ev AgentEvent
			if json.Unmarshal(rec.Payload, &ev) == nil && ev.Agent != (Agent{}) && ev.AtMs >= s.pairAtMs {
				s.Model, s.pairAtMs = ev.Agent, ev.AtMs
			}
		}
	}

	out := make([]Summary, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	slices.SortStableFunc(out, func(a, b Summary) int { return cmp.Compare(b.LastMs, a.LastMs) })
	return out
}

// KindAgentEvent is one normalized event from a host's own record of a session.
const KindAgentEvent = "agent_event"

// The events a load accepts. They are this package's vocabulary, not any host's: a
// loader maps its host's tool names onto these.
const (
	EventShellCommand = "shell.command"
	EventFileRead     = "file.read"
	EventFileWrite    = "file.write"
	EventSkillLoad    = "skill.load"
	EventHookOutput   = "hook.output"
	EventSpawn        = "spawn"
	EventMagusCall    = "magus.call"
	EventUsage        = "model.usage"
)

// EventKinds is the accepted set, in the order a diagnostic lists it, as a fresh slice.
func EventKinds() []string {
	return []string{
		EventShellCommand, EventFileRead, EventFileWrite,
		EventSkillLoad, EventHookOutput, EventSpawn, EventMagusCall, EventUsage,
	}
}

// ValidEventKind reports whether kind is one a store keeps.
func ValidEventKind(kind string) bool { return slices.Contains(EventKinds(), kind) }

// Agent is which model produced an event and which release of its host ran it. Both are
// opaque strings, compared for change only.
type Agent struct {
	// Model is the model that produced this event, as the host's record names it; empty when
	// it carries none.
	Model string `json:"model,omitempty"`
	// HostVersion is the agent host's own release at this event, as distinct from
	// AgentEvent.Host, which names the program.
	HostVersion string `json:"host_version,omitempty"`
}

// SpawnAssignment is the local guard's observation, separate from an
// imported usage event's job claim. It grants no lease.
type SpawnAssignment struct {
	// ExecutionID identifies one observed worker execution across transcript
	// imports. Older records without a key cannot identify an execution.
	ExecutionID string `json:"execution_id,omitempty"`
	Submission  int    `json:"submission,omitzero"`
	Job         string `json:"job"`
	Attempt     int    `json:"attempt,omitzero"`
	Generation  int    `json:"generation,omitzero"`
}

// Usage is one response with disjoint token counts. Adapters leave unobserved
// attribution empty and mark discontinuities rather than inventing a response.
type Usage struct {
	Input        int64  `json:"input"`
	CacheRead    int64  `json:"cache_read"`
	CacheWrite5m int64  `json:"cache_write_5m,omitzero"`
	CacheWrite1h int64  `json:"cache_write_1h,omitzero"`
	Output       int64  `json:"output"`
	Parent       string `json:"parent,omitempty"`
	// These are adapter claims only. The guard supplies AgentEvent.Assignment.
	Job        string `json:"job,omitempty"`
	Generation int    `json:"generation,omitzero"`
	Attempt    int    `json:"attempt,omitzero"`
	Submission int    `json:"submission,omitzero"`
	Phase      string `json:"phase,omitempty"`
	Gap        bool   `json:"gap,omitzero"`
}

// AgentEvent is the payload of a [KindAgentEvent] record: one thing a host observed its
// session do.
//
// A shell command's own text is never stored: a load ingests a whole session's history
// unattended, where storing a secret would cost most. Program, Verdict, Rule and Digest
// survive, and Ref plus Transcript open the original where the host put it. Every other
// kind stores Text as given: a path, a skill name, or a hook's own output.
type AgentEvent struct {
	Host string `json:"host"`
	// Agent is the model and host-version pair, zero when the host carries neither.
	Agent      Agent            `json:"agent,omitzero"`
	Usage      *Usage           `json:"usage,omitzero"`
	Assignment *SpawnAssignment `json:"assignment,omitzero"`
	// Kind is one of [EventKinds]. The wire name stays "event" so stored payloads keep
	// decoding.
	Kind string `json:"event"`
	// Ref is the host's id for the thing this event is about, and with Host, the session
	// and Kind the dedup key. Kind is in the key because a hook.output shares its ref with
	// the shell.command it judged. It makes a re-run of a load idempotent.
	Ref string `json:"ref"`
	// AtMs is when the host saw the event, in unix milliseconds. The record's Ts is when the
	// load ran, the wrong fact to age against.
	AtMs       int64  `json:"at"`
	Text       string `json:"text,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	// Program is the command's resolved program name, arguments dropped.
	Program string `json:"program,omitempty"`
	// Verdict is what today's rules say about the command: defer, advise or deny. It is
	// re-judged at load time rather than read off the transcript.
	Verdict verdict.Decision `json:"verdict,omitzero"`
	// Rule names the deny rule or advisory kind behind Verdict. The rule's own argument is
	// absent: it renders the resolved argv, which Text is barred from carrying.
	Rule string `json:"rule,omitempty"`
	// Digest is the sha256 of the command text, so two events compare for sameness without
	// either being readable.
	Digest string `json:"digest,omitempty"`
	// Exit is the command's status where the host records one; hosts that report none leave
	// it zero, which is why Denied and Interrupted are separate fields.
	Exit        int  `json:"exit"`
	Denied      bool `json:"denied"`
	Interrupted bool `json:"interrupted"`
	// NextServed are the hint ids this call's result served, and NextFollowed the ids this
	// call's command took up from a result served before it. The loader joins both.
	NextServed   []string `json:"next_served,omitempty"`
	NextFollowed []string `json:"next_followed,omitempty"`
}

// LoadEvent is one event with the session it belongs to, as [LoadEvents] takes it.
type LoadEvent struct {
	Session string
	Event   AgentEvent
}

// LoadResult reports what one load did. ByKind counts what was written, not what
// arrived, so a re-run that dedups everything reports no kinds.
type LoadResult struct {
	Loaded  int `json:"loaded"`
	Deduped int `json:"deduped"`
	// Attributed counts the appends that only filled a stored event's missing
	// Assignment. They are in none of Loaded, Deduped and ByKind.
	Attributed int            `json:"attributed,omitzero"`
	ByKind     map[string]int `json:"by_kind,omitempty"`
}

// LoadEvents appends every event dir does not already hold, keyed on (session, host,
// kind, ref), so re-loading a transcript writes nothing. New hint ids, or a first
// Assignment, append a held event again. A stored Assignment is never changed.
//
// Events are filed in cfg.Dir under their own session id, so cfg.Invocation is ignored,
// as are cfg.Start's Host and Session. Events are written in the order given. ctx bounds
// only the wait for another loader's lock.
//
// It fails as [Open] does on a configuration Open refuses, before reading anything, and
// with an [*InvalidIDError] at a session id [ValidFileID] refuses.
func LoadEvents(ctx context.Context, cfg Config, events []LoadEvent, opts ...Option) (LoadResult, error) {
	c, errs := cfg.checked(opts)
	if err := errors.Join(errs...); err != nil {
		return LoadResult{}, err
	}
	// The one operation in this package that is not append-only, and so needs a lock: it
	// reads the whole store to build a dedup set and then appends against it, so two loaders
	// that both read before either writes would store each other's events twice,
	// permanently. The store is made first, owner-only as Open makes it, because the lock
	// would create it world-searchable.
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return LoadResult{}, &StoreError{Op: "create store", Path: c.Dir, Err: err}
	}
	var result LoadResult
	err := codec.WithLock(ctx, filepath.Join(c.Dir, loadLockName), loadLockTimeout, func() error {
		var err error
		result, err = loadEvents(ctx, c, events)
		return err
	})
	return result, err
}

// loadEvents is LoadEvents' body, run under the load lock with a Config [Config.checked]
// accepted.
func loadEvents(ctx context.Context, c Config, events []LoadEvent) (LoadResult, error) {
	fold, err := ReadAll(ctx, c.Dir)
	if err != nil {
		return LoadResult{}, err
	}
	seen := loadedKeys(fold)

	result := LoadResult{ByKind: map[string]int{}}
	writers := map[string]*Writer{}
	for _, ev := range events {
		key := eventKey(ev.Session, ev.Event)
		stored, held := seen[key]
		hints := held && addsNext(stored, ev.Event)
		assigns := held && stored.Assignment == nil && ev.Event.Assignment != nil
		if held && !hints && !assigns {
			result.Deduped++
			continue
		}
		w := writers[ev.Session]
		if w == nil {
			if !ValidFileID(ev.Session) {
				return result, &InvalidIDError{Field: "invocation id", ID: ev.Session}
			}
			sc := c
			sc.Invocation = ev.Session
			sc.Start.Harness, sc.Start.Session = ev.Event.Host, ev.Session
			if w, err = open(ctx, sc); err != nil {
				return result, err
			}
			writers[ev.Session] = w
		}
		if err := w.Append(ctx, KindAgentEvent, ev.Event); err != nil {
			return result, err
		}
		if held {
			seen[key] = foldEvent(stored, ev.Event)
		} else {
			seen[key] = ev.Event
		}
		if assigns && !hints {
			result.Attributed++
			continue
		}
		result.Loaded++
		result.ByKind[ev.Event.Kind]++
	}
	return result, nil
}

// loadedKeys is the dedup set: every event the store already holds, by eventKey.
func loadedKeys(fold Fold) map[string]AgentEvent {
	seen := make(map[string]AgentEvent)
	for session, ev := range EachAgentEvent(fold) {
		seen[eventKey(session, ev)] = ev
	}
	return seen
}

// addsNext reports whether next carries a hint id stored does not. A transcript loaded
// before its hint ids were known stores the call with none, and without a re-append
// every later id about that call would stay uncountable.
func addsNext(stored, next AgentEvent) bool {
	return !isSubset(next.NextServed, stored.NextServed) || !isSubset(next.NextFollowed, stored.NextFollowed)
}

func isSubset(ids, of []string) bool {
	for _, id := range ids {
		if !slices.Contains(of, id) {
			return false
		}
	}
	return true
}

// eventKey is the identity a load dedups on: (session, host, kind, ref).
func eventKey(session string, ev AgentEvent) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%s", session, ev.Host, ev.Kind, ev.Ref)
}

// EachAgentEvent yields every loaded event in the fold with its session, in fold order.
// A payload this build cannot decode is skipped.
//
// It yields once per eventKey, at its first position, with every record's hint ids and
// the first Assignment among them: a re-load that recovered either appends a second
// record of the call.
func EachAgentEvent(fold Fold) iter.Seq2[string, AgentEvent] {
	return func(yield func(string, AgentEvent) bool) {
		merged := map[string]LoadEvent{}
		var order []string
		for _, rec := range fold.Records {
			if rec.Kind != KindAgentEvent {
				continue
			}
			var ev AgentEvent
			if json.Unmarshal(rec.Payload, &ev) != nil {
				continue
			}
			// A load files each host session under its own id, so the invocation IS the session.
			key := eventKey(rec.Invocation, ev)
			prev, dup := merged[key]
			if !dup {
				merged[key], order = LoadEvent{Session: rec.Invocation, Event: ev}, append(order, key)
				continue
			}
			prev.Event = foldEvent(prev.Event, ev)
			merged[key] = prev
		}
		for _, key := range order {
			if !yield(merged[key].Session, merged[key].Event) {
				return
			}
		}
	}
}

// foldEvent is into with what a later record of the same call may add to it: hint ids,
// and an Assignment when into has none.
func foldEvent(into, later AgentEvent) AgentEvent {
	into.NextServed = mergeIDs(into.NextServed, later.NextServed)
	into.NextFollowed = mergeIDs(into.NextFollowed, later.NextFollowed)
	into.Assignment = cmp.Or(into.Assignment, later.Assignment)
	return into
}

// mergeIDs is the union of two hint id lists, order preserved.
func mergeIDs(into, from []string) []string {
	for _, id := range from {
		if !slices.Contains(into, id) {
			into = append(into, id)
		}
	}
	return into
}

// AgentEvents returns the loaded events for one session, in the order the fold holds
// them. An unknown session is an empty slice, not an error.
func AgentEvents(fold Fold, session string) []AgentEvent {
	var out []AgentEvent
	for s, ev := range EachAgentEvent(fold) {
		if s == session {
			out = append(out, ev)
		}
	}
	return out
}

// NewestEventMs is the newest host timestamp any loaded event carries, or zero when
// nothing has been loaded. It reads [AgentEvent.AtMs] rather than the record's Ts, so a
// store loaded today from a month-old transcript reports the month-old event: the age a
// staleness check asks about.
func NewestEventMs(fold Fold) int64 {
	var newest int64
	for _, ev := range EachAgentEvent(fold) {
		newest = max(newest, ev.AtMs)
	}
	return newest
}
