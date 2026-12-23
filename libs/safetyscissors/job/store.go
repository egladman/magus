package job

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/reagent/object"
	"github.com/egladman/magus/libs/safetyscissors/job/internal/gen/schema"
)

// ErrNoID reports a lease with no id. The id is what Update upserts on, so a row without
// one is unaddressable.
var ErrNoID = errors.New("job: a lease needs an id")

// ErrMaxAttempts is a fork of an ended job that would start an attempt past its
// max_attempts. Forking again unchanged meets the same cap.
var ErrMaxAttempts = errors.New("job: max_attempts reached")

// ErrUnknownJob is a write or a read naming a job the store does not hold.
var ErrUnknownJob = errors.New("job: unknown lease")

// ErrSkipWrite, returned by a [Store.Rewrite] fn, ends the rewrite without writing and
// without an error: the fn looked and found nothing to change.
var ErrSkipWrite = errors.New("job: skip this write")

const (
	jobsFileName     = "jobs.jsonl"
	attemptsFileName = "attempts.jsonl"
	// grantsFileName sits beside jobsFileName so a grant lives and dies with its plan.
	grantsFileName = "grants.jsonl"
	// gradesFileName holds the runs the store recorded and the grades it gave from them.
	gradesFileName = "grades.jsonl"
	// documentFileName is the one JSON document an older writer kept the plan in.
	documentFileName = "jobs.json"
)

// Store is a job ledger, one JSON Lines file in the directory [Open] names. Every
// operation reads the file, acts, and writes what changed, so a Store holds no state
// between calls beyond its options and its locks.
//
// Writers take two locks for the span of one call: a mutex for writers in this process
// and an OS file lock beside jobs.jsonl for other processes. A caller that merges fields
// by List then a whole-row write takes them twice and can lose a field; [Store.Update]
// does that merge under one acquisition.
//
// Reads take neither lock. A write appends whole lines or replaces the file by rename,
// so a reader sees a row's previous line or its next, waiting [tailWait] out an append
// it caught mid-write.
type Store struct {
	mu sync.Mutex
	storeConfig
	// dryEnded are the rows a dry run ended, so a dry run ending a tree ends descendants
	// before ancestors, as a real one.
	dryEnded map[string]Job
}

// Denials reads the denials recorded against the holder of job id since the unix second
// since, from the checkout holderCheckout names ("" for the store's own), and whether
// the record reaches back that far.
type Denials func(ctx context.Context, holderCheckout, id string, since int64) ([]Denial, bool, error)

// Notice is something a store did that its caller did not ask about, such as a rewrite
// dropping a line no writer finished.
type Notice struct {
	// Path is the file the notice is about.
	Path string
	// Text says what happened.
	Text string
}

func (n Notice) String() string { return fmt.Sprintf("%s: %s", n.Path, n.Text) }

// Unopened is a store every operation of which fails with err, for a caller that holds
// the reason it could not place a store rather than return it.
func Unopened(err error) *Store {
	return &Store{storeConfig: storeConfig{err: err, creds: newWireEnum[CredentialKind]()}}
}

// As returns a Store over s's file that writes as a, for a door serving a caller other
// than this process. The view takes its own mutex.
func (s *Store) As(a Actor) *Store {
	v := &Store{storeConfig: s.storeConfig}
	v.pinned = &a
	return v
}

// Actor is who this Store writes as right now. Resolved per call unless [Store.As]
// pinned one.
func (s *Store) Actor() Actor {
	switch {
	case s.pinned != nil:
		return *s.pinned
	case s.actor != nil:
		return s.actor()
	}
	return Actor{}
}

// Path is the JSON Lines file this Store reads and writes. A file that does not exist
// yet is an empty ledger.
func (s *Store) Path() (string, error) { return s.path, s.err }

// Now is the Store's clock.
func (s *Store) Now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

func (s *Store) callerOrigin(ctx context.Context) Origin {
	if s.origin == nil {
		return Origin{}
	}
	return s.origin(ctx)
}

func (s *Store) notice(n Notice) {
	if s.notices != nil {
		s.notices(n)
	}
}

// dropped is the [codeclines.Store] OnDrop of every log beside the rows: a rewrite that dropped
// a line no writer finished is reported as a notice rather than refused.
func (s *Store) dropped(_ context.Context, d codeclines.Dropped) {
	s.notice(Notice{Path: d.Path, Text: fmt.Sprintf("line %d was one no writer finished; the rewrite dropped it", d.Line)})
}

// wrap is err through the caller's [WithErrorWrap].
func (s *Store) wrap(err error) error {
	if err == nil || s.wrapErr == nil {
		return err
	}
	return s.wrapErr(err)
}

// UnconfiguredError is a write on a store opened without an option every write needs.
type UnconfiguredError struct {
	// Op is the call, such as "Update", and Option the store option it needs, such as
	// "WithActor".
	Op, Option string
}

func (e *UnconfiguredError) Error() string {
	return fmt.Sprintf("job: %s writes through a store opened with %s, and this one was opened without it", e.Op, e.Option)
}

// needWriter refuses write op on a store that cannot say who writes or what it noticed.
func (s *Store) needWriter(op string) error {
	switch {
	case s.err != nil:
		return s.err
	case s.pinned == nil && s.actor == nil:
		return s.wrap(&UnconfiguredError{Op: op, Option: "WithActor"})
	case s.notices == nil:
		return s.wrap(&UnconfiguredError{Op: op, Option: "WithNotices"})
	}
	return nil
}

// refuseDocument fails when the directory still holds the plan an older writer kept as
// one JSON document.
func (s *Store) refuseDocument() error {
	old := filepath.Join(filepath.Dir(s.path), documentFileName)
	if err := codeclines.RefuseOld(old); err != nil {
		return s.wrap(&LegacyDocumentError{Path: s.path, Document: old, Err: err})
	}
	return nil
}

// Rows is the ledger as read: the header and the rows.
//
// The header is the line without an id, written first by every rewrite. A row's last
// line is the row, and it keeps the place its first line had. The header's api_version
// is the store version [WithMigrations] names, and its requires annotation refuses the
// file to a reader lacking a feature it names.
type Rows struct {
	object.Header
	Metadata object.Meta `json:"metadata,omitzero"`
	// Retained is when the last retention pass ran, in unix seconds; see [WithRetention].
	Retained int64 `json:"retained"`
	Jobs     []Job `json:"-"`
	// unknown holds every header member Rows does not declare, written back unchanged;
	// [Rows.Unknown] names them and [Rows.WithMember] adds one.
	unknown map[string]json.RawMessage `codec:"unknown"`
	// stored are the rows' records as read, by id, so a rewrite keeps what this build does
	// not declare.
	stored map[string]jobRecord
}

// Unknown names the header members Rows does not declare, sorted, which a rewrite
// carries back out unchanged.
func (f Rows) Unknown() []string { return slices.Sorted(maps.Keys(f.unknown)) }

// WithMember is f with the header member name set to raw, a member Rows does not
// declare, such as a host's stamp of the build that wrote the store.
func (f Rows) WithMember(name string, raw json.RawMessage) Rows {
	f.unknown = maps.Clone(f.unknown)
	if f.unknown == nil {
		f.unknown = map[string]json.RawMessage{}
	}
	f.unknown[name] = raw
	return f
}

// MarshalJSON writes the header with the members it does not declare that it kept.
func (f Rows) MarshalJSON() ([]byte, error) {
	type plain Rows
	return json.MarshalWithUnknown(plain(f), f.unknown)
}

// UnmarshalJSON reads the header, keeping the members it does not declare.
func (f *Rows) UnmarshalJSON(data []byte) error {
	type plain Rows
	var p plain
	unknown, err := json.UnmarshalWithUnknown(data, &p)
	if err != nil {
		return err
	}
	*f = Rows(p)
	f.unknown = unknown
	return nil
}

// WithoutRows is f without its rows.
func (f Rows) WithoutRows() Rows {
	return Rows{Header: f.Header, Metadata: f.Metadata, Retained: f.Retained, unknown: f.unknown, stored: f.stored}
}

// jobsLog is the file a write read, so the write appends only the lines that changed.
type jobsLog struct {
	header []byte
	// rows is the last line of each row, by id.
	rows    map[string][]byte
	lines   int
	partial bool
}

type jobLedger struct {
	rows Rows
	log  jobsLog
	// An older version must reach the migration with its original row bytes.
	migrationLines []codeclines.Entry
}

// tailWait is how long a reader waits for an append caught mid-write before it reports
// the file's last line as unfinished.
const tailWait = 50 * time.Millisecond

// Unwritable refuses a write to row when it requires a feature this build lacks. The
// row stays listed and graded; a write by a reader that cannot act on its content could
// corrupt it.
func Unwritable(row Job) error {
	lacks := row.Unmet()
	if lacks == nil {
		return nil
	}
	return &NewerRecordsError{Record: row.ID, Lacks: lacks}
}

// requiredFeatures are the JobSchema features row's content needs a reader to
// implement, sorted. Derived on every write, so a row that drops its last claim is
// writable again.
func requiredFeatures(row Job) []string {
	var out []string
	if slices.ContainsFunc(slices.Concat(row.Paths.Write, row.Paths.Deny), HasClaim) {
		out = append(out, "claim-declarations")
	}
	if slices.ContainsFunc(row.Postconditions, func(g Postcondition) bool { return g.Resolve().Expect == ExpectSignature }) {
		out = append(out, "signature-postconditions")
	}
	// Every row has a generation, so a row carrying only that is not stamped: it would make
	// every row read-only to an older reader.
	if row.MaxAttempts > 0 {
		out = append(out, "job-generations")
	}
	slices.Sort(out)
	return out
}

// Update applies apply to the row with this id and writes the result back under both
// locks held once. A merge spread across List and a whole-row write releases them in
// between, and the second write reverts the first.
//
// To replace a row whole, apply does `*cur = row`; the timestamps and everything else
// the store computes are ignored on the way in and returned on the way out. The row is
// created when absent, and the id is the key: whatever apply writes into ID is
// overwritten. A write that drops a path from the write paths stamps its release here.
//
// apply runs under the lock, so it must not touch the store and cannot fail. ctx reaches
// the release digests and the hooks; a cancelled call still writes the merged row but
// stops hashing files.
func (s *Store) Update(ctx context.Context, id string, apply func(*Job)) (Job, error) {
	return s.Mutate(ctx, id, AsDeclaration, func(cur *Job, _ bool, _ int64) error {
		apply(cur)
		return nil
	})
}

// maxUnattributedWrites bounds how many outside-written paths one row keeps. The newest
// are kept.
const maxUnattributedWrites = 32

// errNoSuchJob is how an observation's apply declines a missing row without inventing a
// lease.
var errNoSuchJob = errors.New("job: no such lease")

// RecordUnattributedWrite notes that somebody outside lease id wrote one of its write
// paths, with the content they left. One row per path, newest wins. A missing row is not
// an error: the lease may have ended in between.
func (s *Store) RecordUnattributedWrite(ctx context.Context, id, path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	// An observation, and ungraded: the row is somebody else's, so grading would throw the
	// notice away when it matters.
	_, err := s.Mutate(ctx, id, AsObservation, func(cur *Job, exists bool, now int64) error {
		if !exists {
			return fmt.Errorf("job: no such lease %q: %w", id, errNoSuchJob)
		}
		next := make([]UnattributedWrite, 0, len(cur.Unattributed)+1)
		for _, w := range cur.Unattributed {
			if w.Path != path {
				next = append(next, w)
			}
		}
		next = append(next, UnattributedWrite{Path: path, Digest: s.fileDigest(ctx, path), At: now})
		if len(next) > maxUnattributedWrites {
			next = next[len(next)-maxUnattributedWrites:]
		}
		cur.Unattributed = next
		return nil
	})
	if errors.Is(err, errNoSuchJob) {
		return nil
	}
	return err
}

// MaxJobEntries is how many entries one job takes. Past it, resume the holder or end the
// lease.
const MaxJobEntries = 2

// Enter records that the caller will write rel, inside the write paths of live job id,
// once. A guard then lets one write by somebody other than the holder through and stamps
// it consumed; see [Store.ConsumeEntry].
//
// It refuses, writing nothing, when the job is not live, the caller is its holder, rel
// is outside its write paths, an entry for rel is still open, or the job already took
// [MaxJobEntries].
func (s *Store) Enter(ctx context.Context, id, rel string) (Job, error) {
	rel, err := EntryPath(rel)
	if err != nil {
		return Job{}, err
	}
	return s.Update(ctx, id, func(u *Job) { u.Entries = append(u.Entries, Entry{Path: rel}) })
}

// requestsEntry reports a write whose only change is one unstamped entry appended to
// prev's.
func requestsEntry(prev, next Job) bool {
	n := len(prev.Entries)
	if len(next.Entries) != n+1 || next.Entries[n].At != 0 {
		return false
	}
	for k := range n {
		if !reflect.DeepEqual(next.Entries[k], prev.Entries[k]) {
			return false
		}
	}
	return true
}

// authorizeEntry grades an entry: prev is the row before it and next carries the entry.
func authorizeEntry(actor Actor, id string, prev, next Job, exists bool, rows []Job, spec CheckSpec) error {
	entry := next.Entries[len(next.Entries)-1]
	if !exists {
		return fmt.Errorf("%q: there is nothing to enter: %w", id, ErrUnknownJob)
	}
	changed, err := ChangedFields(prev, next, spec)
	switch {
	case err != nil:
		return err
	case len(changed) > 0:
		return fmt.Errorf("job: an entry declares nothing, and this write also changes %s", strings.Join(changed, ", "))
	case actor.Lease == id:
		return refuse(actor, id, "a holder writes its own paths and never enters them")
	case actor.Bound() && !slices.ContainsFunc(Ancestors(rows, id), func(r Job) bool { return r.ID == actor.Lease }):
		return refuse(actor, id, "a worker enters only a job forked beneath its own")
	case !prev.State.Live():
		return fmt.Errorf("job: %s is %s, so its paths are free to write and there is nothing to enter", id, prev.State)
	}
	if _, ok := Matching(prev.Paths.Write, entry.Path); !ok {
		return fmt.Errorf("job: %s is outside the write paths of %s (%s), a path the job does not own is widened into it, never entered",
			entry.Path, id, strings.Join(prev.Paths.Write, ", "))
	}
	if open, ok := OpenEntry(prev, entry.Path); ok {
		return fmt.Errorf("job: %s already has an entry for %s, recorded at %s and not yet written, write it before entering again",
			id, open.Path, time.Unix(open.At, 0).UTC().Format(time.RFC3339))
	}
	if len(prev.Entries) >= MaxJobEntries {
		return fmt.Errorf("job: %s has taken its %d entries, resume its holder to make the change, or end its lease",
			id, MaxJobEntries)
	}
	return nil
}

// OpenEntry is the first entry on row that covers rel and has not been consumed.
func OpenEntry(row Job, rel string) (Entry, bool) {
	for _, e := range row.Entries {
		if e.Consumed == 0 && Covers(e.Path, rel) {
			return e, true
		}
	}
	return Entry{}, false
}

// ConsumeEntry stamps the open entry on job id covering rel as used. An observation. It
// returns an error when the job is unknown or not live, or holds no open entry for rel.
func (s *Store) ConsumeEntry(ctx context.Context, id, rel string) error {
	_, err := s.Mutate(ctx, id, AsObservation, func(cur *Job, exists bool, now int64) error {
		if !exists {
			return fmt.Errorf("%w: %q", errNoSuchJob, id)
		}
		if !cur.State.Live() {
			return fmt.Errorf("job: lease %q is %s", id, cur.State)
		}
		for i, e := range cur.Entries {
			if e.Consumed == 0 && Covers(e.Path, rel) {
				cur.Entries[i].Consumed = now
				return nil
			}
		}
		return fmt.Errorf("job: lease %q has no open entry covering %q", id, rel)
	})
	return err
}

// ReasonIntegratorRegenerates is the reason of a deviation a fork derives for an output
// outside the write paths that the integrator regenerates (see keepDerived).
const ReasonIntegratorRegenerates = "the integrator regenerates it"

// keepDerived carries what the fork derived for prev onto a whole-row record that omits
// it: prev's soft paths unless row names paths.soft, and the integrator deviations.
func keepDerived(row *Job, prev Job) {
	if !slices.ContainsFunc(row.Paths.Soft, func(p string) bool { return slices.Contains(prev.Paths.Write, p) }) {
		for _, p := range prev.Paths.Soft {
			if slices.Contains(row.Paths.Write, p) && !slices.Contains(row.Paths.Soft, p) {
				row.Paths.Soft = append(row.Paths.Soft, p)
			}
		}
	}
	for _, w := range prev.Deviations {
		if w.Reason == ReasonIntegratorRegenerates && !slices.ContainsFunc(row.Deviations, func(have Deviation) bool {
			return have.Code == w.Code && have.Subject == w.Subject
		}) {
			row.Deviations = append(row.Deviations, w)
		}
	}
}

// AttemptStart is when row's live attempt began, unix seconds: when the last prior attempt
// ended, else when the row was created.
func AttemptStart(row Job, tries Attempts) int64 {
	if prior := tries.Prior(row.ID); len(prior) > 0 {
		return prior[len(prior)-1].Status.Ended
	}
	return row.Created
}

// endedAttemptDenials are the denials of the holder of job id since its last attempt
// began, and whether the record still reaches back to that start. Only an ended row is
// read; a store with no [WithDenials], or an unreadable record, gives none and unknown.
func (s *Store) endedAttemptDenials(ctx context.Context, id string) ([]Denial, bool) {
	if s.denials == nil {
		return nil, false
	}
	f, err := s.Read(ctx)
	if err != nil {
		return nil, false
	}
	i := slices.IndexFunc(f.Jobs, func(r Job) bool { return r.ID == id })
	if i < 0 || !f.Jobs[i].State.Terminal() {
		return nil, false
	}
	row := f.Jobs[i]
	all, err := s.Attempts(ctx)
	if err != nil {
		return nil, false
	}
	denials, known, err := s.denials(ctx, row.CheckoutRoot, id, AttemptStart(row, NewAttempts(all)))
	if err != nil {
		return nil, false
	}
	return denials, known
}

// ListOption widens what [Store.List] reads.
type ListOption func(*listOptions)

type listOptions struct {
	ended bool
	named bool
	swept bool
}

// IncludingNamed keeps each ended row a live row names as its parent or a dependency.
// A reader that derives blocks and trees from the live rows needs what they point at.
func IncludingNamed() ListOption {
	return func(o *listOptions) { o.named = true }
}

// IncludingEnded keeps the rows that ended. A reader that looks a row up by id after it
// ended needs it.
func IncludingEnded() ListOption {
	return func(o *listOptions) { o.ended = true }
}

// Swept runs the [WithSweep] sweep first. The sweep may end a row it can prove dead, and
// may run VCS probes.
func Swept() ListOption {
	return func(o *listOptions) { o.swept = true }
}

// List returns the live rows in the order they were first recorded, as copies. Without
// [Swept] no sweep runs, so a hot caller pays for one read. A row [Store.EndDry] ended
// reads as ended. ctx bounds the lock a migration or the sweep write waits on.
func (s *Store) List(ctx context.Context, opts ...ListOption) ([]Job, error) {
	var o listOptions
	for _, opt := range opts {
		opt(&o)
	}
	f, err := s.Read(ctx)
	if err != nil {
		return nil, err
	}
	if o.swept && s.sweep != nil {
		if f, err = s.sweep(ctx, f); err != nil {
			return nil, err
		}
	}
	rows := cloneRows(f.Jobs)
	s.mu.Lock()
	for i, row := range rows {
		if ended, ok := s.dryEnded[row.ID]; ok {
			rows[i] = ended.Clone()
		}
	}
	s.mu.Unlock()
	if !o.ended {
		named := map[string]bool{}
		for _, r := range rows {
			if !o.named || r.State.Terminal() {
				continue
			}
			named[r.Parent] = true
			for _, id := range r.DependsOn {
				named[id] = true
			}
		}
		rows = slices.DeleteFunc(rows, func(r Job) bool { return r.State.Terminal() && !named[r.ID] })
	}
	return rows, nil
}

// EndDry records row as a dry run ended it; nothing is written.
func (s *Store) EndDry(row Job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dryEnded == nil {
		s.dryEnded = map[string]Job{}
	}
	s.dryEnded[row.ID] = row.Clone()
}

func cloneRows(rows []Job) []Job {
	out := make([]Job, len(rows))
	for i, row := range rows {
		out[i] = row.Clone()
	}
	return out
}

// Clear drops every row, archiving them first to a timestamped sibling file
// (jobs-<UTC time>.jsonl), and returns how many it dropped. Clearing an empty or absent
// ledger archives nothing. The count comes from inside the lock, so a concurrent
// registrant is not undercounted. A bound worker is refused.
func (s *Store) Clear(ctx context.Context) (count int, err error) {
	result := WriteResult{action: "clear", Actor: s.Actor()}
	defer s.reportWrite(ctx, &result, &err)
	if err := authorizeClear(result.Actor); err != nil {
		return 0, err
	}
	var dropped int
	err = s.replaceRows(ctx, &result, func(f *Rows) error {
		if len(f.Jobs) > 0 {
			if err := s.archive(ctx, *f); err != nil {
				return err
			}
		}
		dropped = len(f.Jobs)
		*f = f.WithoutRows()
		return nil
	})
	if err != nil {
		return 0, err
	}
	return dropped, nil
}

// archive writes the rows a clear or a delete is about to drop beside the ledger, with
// their attempts, named for the moment they were dropped. A second drop within the
// second takes the next free "-<n>" suffix, since an archive is a forced delete's only
// record. The caller holds the store's lock.
func (s *Store) archive(ctx context.Context, f Rows) error {
	lines, err := s.encodeJobs(f)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	stem, err := reserveArchive(dir, s.Now().UTC().Format("20060102T150405Z"))
	if err != nil {
		return err
	}
	if err := s.archiveAttempts(ctx, filepath.Join(dir, stem+".attempts.jsonl"), f.Jobs); err != nil {
		return err
	}
	return codeclines.Rewrite(filepath.Join(dir, stem+".jsonl"), lines, 0o600)
}

// reserveArchive creates an empty jobs-<stamp>.jsonl, or jobs-<stamp>-<n>.jsonl for the
// first n free, exclusively, and returns its name without the extension.
func reserveArchive(dir, stamp string) (string, error) {
	for n := 1; ; n++ {
		stem := "jobs-" + stamp
		if n > 1 {
			stem = fmt.Sprintf("jobs-%s-%d", stamp, n)
		}
		f, err := os.OpenFile(filepath.Join(dir, stem+".jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("job: archive: %w", err)
		}
		return stem, f.Close()
	}
}

// Rewrite runs fn over the ledger under both locks and writes what fn leaves, after the
// [WithRetention] pass. An error from fn, [ErrSkipWrite] included, writes nothing;
// ErrSkipWrite is no error.
//
// fn must not touch the store and must leave each id once: a second row under an id is
// a [*DuplicateRowError]. The lock wait is bounded, since a ledger write is a small
// append and a longer wait means a stuck holder.
func (s *Store) Rewrite(ctx context.Context, fn func(*Rows) error) (err error) {
	result := WriteResult{action: "rewrite", Actor: s.Actor()}
	defer s.reportWrite(ctx, &result, &err)
	return s.replaceRows(ctx, &result, fn)
}

func (s *Store) replaceRows(ctx context.Context, result *WriteResult, fn func(*Rows) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rewrite(ctx, result, fn, nil)
}

// withLedger is every write's way to the files. It runs the [WithWriteFence] check first,
// then checks the on-disk version under the lock that protects migration and holds it
// through the last write. The caller holds s.mu.
func (s *Store) withLedger(ctx context.Context, write func(jobLedger) error) error {
	if s.fence != nil {
		if err := s.fence(ctx); err != nil {
			return err
		}
	}
	// Create the directory before the lock helper can make it world-readable.
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("job: create store %s: %w", filepath.Dir(s.path), err)
	}
	return s.locked(ctx, func() error {
		ledger, err := s.readFile(ctx, false)
		if err != nil {
			return err
		}
		return write(ledger)
	})
}

// writeLog takes the ledger lock before an attempt, grant or grade log's own lock,
// in the same order as a row rewrite that updates attempts.
func (s *Store) writeLog(ctx context.Context, write func(Rows) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.withLedger(ctx, func(ledger jobLedger) error { return write(ledger.rows) })
}

// rewrite is Rewrite for a caller holding s.mu. then, when not nil, runs after the rows
// are written, still under both locks.
func (s *Store) rewrite(ctx context.Context, result *WriteResult, fn func(*Rows) error, then func() error) error {
	if err := s.needWriter("Rewrite"); err != nil {
		return err
	}
	if s.checks == nil {
		return s.wrap(&UnconfiguredError{Op: "Rewrite", Option: "WithCheckSpec"})
	}
	return s.withLedger(ctx, func(ledger jobLedger) error {
		f, log := ledger.rows, ledger.log
		gone := make(map[string]bool, len(f.Jobs))
		ended := make(map[string]bool, len(f.Jobs))
		for _, row := range f.Jobs {
			gone[row.ID] = true
			ended[row.ID] = row.State.Terminal()
		}
		if err := fn(&f); err != nil {
			if errors.Is(err, ErrSkipWrite) {
				return nil
			}
			return err
		}
		if s.retain != nil {
			if err := s.retain(ctx, &f, s.Now()); err != nil {
				return err
			}
		}
		if err := refuseDuplicateRows(f.Jobs); err != nil {
			return s.wrap(err)
		}
		for _, row := range f.Jobs {
			delete(gone, row.ID)
		}
		// Before the rows: a dropped row's tries would outlive it and reach the next job forked
		// under its id.
		if err := s.dropAttempts(ctx, gone); err != nil {
			return err
		}
		var err error
		result.Committed, err = s.write(f, log)
		if err != nil {
			return err
		}
		var ending []string
		for _, row := range f.Jobs {
			if row.State.Terminal() && !ended[row.ID] {
				ending = append(ending, row.ID)
			}
		}
		if err := s.closeAttempts(ctx, ending, s.Now().Unix()); err != nil {
			return err
		}
		if then == nil {
			return nil
		}
		return then()
	})
}

// closeAttempts ends the running try of each job in ids at now as [AttemptEndJob]. An
// end observed later replaces it; see [Store.ChangeLiveAttempt].
func (s *Store) closeAttempts(ctx context.Context, ids []string, now int64) error {
	if len(ids) == 0 {
		return nil
	}
	log, err := s.attemptsLog()
	if err != nil {
		return err
	}
	var failed error
	err = log.Update(ctx, func(recs []attemptRecord) []attemptRecord {
		var all []Attempt
		if all, failed = decodeAttempts(recs); failed != nil {
			return nil
		}
		tries := NewAttempts(all)
		var out []attemptRecord
		for _, id := range ids {
			if live := tries.Live(id); live.Running() {
				live.Status.Ended, live.Status.End = now, AttemptEndJob
				out = append(out, recordAttempt(live))
			}
		}
		return out
	})
	if err == nil {
		err = failed
	}
	if err != nil {
		return fmt.Errorf("job: %s: closing the tries of ended rows: %w", attemptsFileName, s.wrap(err))
	}
	return nil
}

// write records f against log, the file it was read from. Changed rows are appended;
// the file is rewritten to one line per row when a row was dropped, the header changed,
// the file ended in an unfinished line, or the append would make it [codeclines.CompactDue].
func (s *Store) write(f Rows, log jobsLog) (bool, error) {
	if err := refuseDuplicateRows(f.Jobs); err != nil {
		return false, s.wrap(err)
	}
	lines, err := s.encodeJobs(f)
	if err != nil {
		return false, err
	}
	header, rows := lines[0], lines[1:]
	var changed [][]byte
	kept := 0
	for i, row := range f.Jobs {
		prev, ok := log.rows[row.ID]
		if ok {
			kept++
		}
		if !bytes.Equal(rows[i], prev) {
			changed = append(changed, rows[i])
		}
	}
	dropped := kept < len(log.rows)
	if len(changed) == 0 && !dropped && bytes.Equal(header, log.header) && !log.partial {
		return false, nil
	}
	sameHeader := bytes.Equal(header, log.header)
	if !dropped && sameHeader && !log.partial && !codeclines.CompactDue(log.lines+len(changed), len(f.Jobs)) {
		err = codeclines.Append(s.path, changed, 0o600)
		return err == nil, err
	}
	if log.partial {
		s.notice(Notice{Path: s.path, Text: "ended in a line no writer finished; the rewrite dropped it"})
	}
	err = codeclines.Rewrite(s.path, lines, 0o600)
	return err == nil, err
}

// DuplicateRowError is a rewrite leaving two rows under one id; the file would read
// back as the last.
type DuplicateRowError struct{ ID string }

func (e *DuplicateRowError) Error() string {
	return fmt.Sprintf("job: the rewrite leaves two rows named %q, and a row is keyed by its id, so nothing was written", e.ID)
}

func refuseDuplicateRows(rows []Job) error {
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if seen[row.ID] {
			return &DuplicateRowError{ID: row.ID}
		}
		seen[row.ID] = true
	}
	return nil
}

// Read loads the file. An absent file is an empty ledger. ctx bounds the wait for an
// append in flight and for the lock a migration takes.
func (s *Store) Read(ctx context.Context) (Rows, error) {
	ledger, err := s.readFile(ctx, true)
	return ledger.rows, err
}

// PinAuthorities reads the current ledger for checkout binary authorization only.
// It never migrates a store or returns evidence for grading. A row whose ownership
// this reader cannot establish must not turn a held checkout into an unheld one.
func (s *Store) PinAuthorities(ctx context.Context) ([]Job, error) {
	// Keep the generated schema closed everywhere it normally is, except for
	// captured runs. The open status envelope sets these aside as extensions.
	record := schema.Job
	record.Fields = maps.Clone(record.Fields)
	status := *record.Fields["status"]
	status.Fields = maps.Clone(status.Fields)
	delete(status.Fields, "attempt")
	delete(status.Fields, "postcondition_attempts")
	record.Fields["status"] = &status

	ledger, err := s.parseWithSchema(ctx, true, &record)
	if err != nil {
		return nil, err
	}
	if ledger.log.lines > 0 && !s.current(ledger) {
		return nil, s.refuseVersion(ledger.rows)
	}
	for _, row := range ledger.rows.Jobs {
		if err := validateID(row.ID); err != nil {
			return nil, s.wrap(err)
		}
		if !ValidState(row.State) {
			return nil, fmt.Errorf("job %s: no recognized lifecycle state", row.ID)
		}
		if err := Unwritable(row); err != nil {
			return nil, s.wrap(err)
		}
	}
	return ledger.rows.Jobs, nil
}

// readFile parses the ledger and the log a write compares against.
//
// A reader holding no lock may catch an append mid-write, so with wait it re-reads for
// up to [tailWait] while the file ends in an unfinished line. A writer holds the lock,
// so an unfinished line it finds was left by a dead writer, and the write drops it.
//
// A row newer than this build is read like any other: its undeclared members ride in
// its stored record. A row requiring a feature this build lacks is read too; only a
// write to it is refused (see [Unwritable]). A file at another store version is
// converted first, once, under the lock (see [WithMigrations]); without wait the caller
// already holds it.
func (s *Store) readFile(ctx context.Context, wait bool) (jobLedger, error) {
	ledger, err := s.parse(ctx, wait)
	if err != nil || s.current(ledger) || ledger.log.lines == 0 {
		return ledger, err
	}
	// The caller's migrations refuse a newer file in their own words; with none, the store
	// refuses any other version than its own.
	if s.migrate == nil {
		return jobLedger{}, s.refuseVersion(ledger.rows)
	}
	if wait {
		// Re-read under the lock, so a writer that migrated or appended in between is migrated
		// from what it left.
		err = s.locked(ctx, func() error {
			ledger, err := s.parse(ctx, false)
			if err != nil || s.current(ledger) {
				return err
			}
			return s.migrate(ctx, s.path, ledger.rows.Version, ledger.migrationLines)
		})
	} else {
		err = s.migrate(ctx, s.path, ledger.rows.Version, ledger.migrationLines)
	}
	if err != nil {
		return jobLedger{}, err
	}
	ledger, err = s.parse(ctx, wait)
	if err == nil && ledger.log.lines != 0 && !s.current(ledger) {
		return jobLedger{}, s.refuseVersion(ledger.rows)
	}
	return ledger, err
}

// parse reads the file as it stands; see [Store.readFile]. A file at another store
// version has its rows returned as lines, undecoded.
func (s *Store) parse(ctx context.Context, wait bool) (jobLedger, error) {
	return s.parseWithSchema(ctx, wait, &schema.Job)
}

func (s *Store) parseWithSchema(ctx context.Context, wait bool, record *json.ObjectSchema) (jobLedger, error) {
	if s.err != nil {
		return jobLedger{}, s.err
	}
	if err := s.refuseDocument(); err != nil {
		return jobLedger{}, err
	}
	read, err := s.readLines(ctx, wait)
	if err != nil {
		return jobLedger{}, err
	}
	ledger := jobLedger{
		rows: Rows{stored: map[string]jobRecord{}},
		log:  jobsLog{rows: make(map[string][]byte, len(read.Lines)), lines: len(read.Lines), partial: read.Partial},
	}
	texts, err := s.takeHeader(read.Lines, &ledger.rows, &ledger.log, record)
	if err != nil {
		return jobLedger{}, err
	}
	if !s.current(ledger) {
		ledger.migrationLines = make([]codeclines.Entry, len(texts))
		for i, row := range texts {
			ledger.migrationLines[i] = row.Entry
		}
		return ledger, nil
	}
	if ledger.rows.Header != s.listType() && ledger.log.header != nil {
		return jobLedger{}, s.refuseRecord(s.listType(), ledger.rows.Header, 1)
	}
	if err := s.decodeRows(texts, &ledger.rows, &ledger.log); err != nil {
		return jobLedger{}, err
	}
	if err := s.refuseUnmetFeatures(ledger.rows); err != nil {
		return jobLedger{}, err
	}
	return ledger, nil
}

// readLines reads the file's lines. With wait it re-reads a millisecond apart for up to
// [tailWait] while the file ends in an unfinished line. It counts tries rather than read
// a clock, since a store clock [WithClock] holds still would never reach the deadline.
func (s *Store) readLines(ctx context.Context, wait bool) (codeclines.File, error) {
	for try := time.Duration(0); ; try += time.Millisecond {
		read, err := codeclines.Read(s.path)
		if err != nil {
			return codeclines.File{}, fmt.Errorf("job: %w", err)
		}
		if !read.Partial || !wait {
			return read, nil
		}
		if try >= tailWait {
			return codeclines.File{}, fmt.Errorf("job: %s ends in a line no writer finished, so the next write to the plan drops it", s.path)
		}
		select {
		case <-ctx.Done():
			return codeclines.File{}, fmt.Errorf("job: waiting out an append in flight to %s: %w", s.path, ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

type inspectedRow struct {
	codeclines.Entry
	fields json.InspectedObject
}

// takeHeader retains each row's field inspection until the header admits its version.
func (s *Store) takeHeader(lines []codeclines.Entry, f *Rows, log *jobsLog, record *json.ObjectSchema) ([]inspectedRow, error) {
	var texts []inspectedRow
	for _, line := range lines {
		fields, err := record.Inspect(line.Text)
		if err != nil {
			return nil, s.wrap(&codeclines.EntryError{Path: s.path, Line: line.N, Err: err})
		}
		_, id := fields.RootFields["id"]
		_, spec := fields.RootFields["spec"]
		if id || spec {
			texts = append(texts, inspectedRow{line, fields})
			continue
		}
		header := Rows{}
		if err := json.Unmarshal(line.Text, &header); err != nil {
			return nil, s.wrap(&codeclines.EntryError{Path: s.path, Line: line.N, Err: err})
		}
		header.stored, log.header = f.stored, line.Text
		*f = header
	}
	return texts, nil
}

// decodeRows decodes the row lines into f and log, a later line of a row replacing the
// earlier in place.
func (s *Store) decodeRows(texts []inspectedRow, f *Rows, log *jobsLog) error {
	at := map[string]int{}
	for _, line := range texts {
		var r jobRecord
		if err := r.decode(line.fields); err != nil {
			return s.wrap(&codeclines.EntryError{Path: s.path, Line: line.N, Err: err})
		}
		row, err := r.job(s.creds)
		if refused, ok := errors.AsType[*object.RefusedError](err); ok {
			return s.refuseRecord(refused.Want, refused.Got, line.N)
		}
		if err != nil {
			return s.wrap(&codeclines.EntryError{Path: s.path, Line: line.N, Err: err})
		}
		log.rows[row.ID] = line.Text
		f.stored[row.ID] = r
		if i, ok := at[row.ID]; ok {
			f.Jobs[i] = row
			continue
		}
		at[row.ID] = len(f.Jobs)
		f.Jobs = append(f.Jobs, row)
	}
	return nil
}

// refuseUnmetFeatures refuses a file requiring a feature this build lacks or retired.
func (s *Store) refuseUnmetFeatures(f Rows) error {
	if err := refuseRetired("", nil, f.Metadata.Requires(recordGroup)); err != nil {
		return s.wrap(err)
	}
	known := make([]object.Feature, len(features()))
	for i, k := range features() {
		known[i] = object.Feature(k)
	}
	lacks := f.Metadata.Unmet(recordGroup, known)
	if lacks == nil {
		return nil
	}
	names := make([]string, len(lacks))
	for i, l := range lacks {
		names[i] = string(l)
	}
	return s.wrap(&NewerWriterError{Path: s.path, Lacks: names})
}

// encodeJobs renders the ledger as its lines: the header first, then one per row. Every
// row keeps what its stored record carries.
func (s *Store) encodeJobs(f Rows) ([][]byte, error) {
	f.Header = s.listType()
	header, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	lines := make([][]byte, 0, len(f.Jobs)+1)
	lines = append(lines, header)
	for _, row := range f.Jobs {
		var stored *jobRecord
		if r, ok := f.stored[row.ID]; ok {
			stored = &r
		}
		line, err := json.Marshal(recordJob(row, stored))
		if err != nil {
			return nil, fmt.Errorf("job: %s: %w", row.ID, err)
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// MarshalRecord is row as the line jobs.jsonl stores, with unknown kept, for a
// migration that writes a row an older layout held.
func MarshalRecord(row Job, unknown map[string]json.RawMessage) ([]byte, error) {
	r := recordJob(row, nil)
	r.Unknown = unknown
	return json.Marshal(r)
}

// MarshalHeader is the header line of a file whose rows require features, for a
// migration.
func MarshalHeader(features []object.Feature) ([]byte, error) {
	return json.Marshal(Rows{Header: jobListType(), Metadata: object.Meta{}.WithRequires(recordGroup, features)})
}

// Delete removes one row and returns it, or reports that none exists. It is for a row
// that should never have been written: an ended job's row is the record of what
// happened, and Clear would take every other row with it.
//
// It refuses a terminal row unless force, since deleting a job that ran destroys the
// only account of it. A row owning a checkout is put to the [StageDelete] hook first,
// which may keep the row by refusing. The dropped row is archived first, as Clear does.
func (s *Store) Delete(ctx context.Context, id string, force bool) (deleted Job, err error) {
	id = strings.TrimSpace(id)
	result := WriteResult{ID: id, action: "delete", Actor: s.Actor()}
	defer s.reportWrite(ctx, &result, &err)
	if err := authorizeDelete(result.Actor, id); err != nil {
		return Job{}, err
	}
	var dropped Job
	err = s.replaceRows(ctx, &result, func(f *Rows) error {
		i := slices.IndexFunc(f.Jobs, func(row Job) bool { return row.ID == id })
		if i < 0 {
			return fmt.Errorf("job: there is no job %q", id)
		}
		dropped = f.Jobs[i]
		if err := Unwritable(dropped); err != nil {
			return s.wrap(err)
		}
		if dropped.State.Terminal() && !force {
			return fmt.Errorf("job: %s is %s, and that row is the record of what happened:"+
				" delete it anyway with force, or leave it where a later reader can find it",
				id, dropped.State)
		}
		if s.hook != nil {
			others := slices.DeleteFunc(slices.Clone(f.Jobs), func(row Job) bool { return row.ID == id })
			e := WriteEvent{Stage: StageDelete, ID: id, Actor: result.Actor, Prev: dropped, Row: &dropped, Exists: true, Rows: others, Now: s.Now().Unix()}
			if err := s.hook(ctx, &e); err != nil {
				return err
			}
		}
		archived := f.WithoutRows()
		archived.Jobs = []Job{dropped}
		if err := s.archive(ctx, archived); err != nil {
			return err
		}
		f.Jobs = slices.Delete(f.Jobs, i, i+1)
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	return dropped, nil
}

// Releases carries the row's recorded releases forward and adds the paths this write
// gave up, the ones prev owned and next does not. A path owned again drops out of the
// list. A path released twice keeps its position and takes the newer digest. revoked
// marks the paths as taken from the holder rather than given up by it.
func (s *Store) Releases(ctx context.Context, prev, next Job, now int64, revoked bool) []Release {
	refork := prev.State.Terminal() && next.State.Live()
	out := slices.DeleteFunc(slices.Clone(prev.Releases), func(r Release) bool {
		switch {
		// A narrowed release outlives its entry; a re-fork ends it.
		case r.Narrowed && refork:
			return true
		case r.Narrowed && slices.Contains(prev.Paths.Write, r.Path):
			return false
		}
		return slices.Contains(next.Paths.Write, r.Path)
	})
	for _, p := range prev.Paths.Write {
		if slices.Contains(next.Paths.Write, p) || slices.Contains(prev.Paths.Soft, p) {
			continue
		}
		rel := Release{Path: p, Digest: s.Digest(ctx, p), ReleasedAt: now, Revoked: revoked}
		if at := slices.IndexFunc(out, func(r Release) bool { return r.Path == p }); at >= 0 {
			out[at] = rel
			continue
		}
		out = append(out, rel)
	}
	return out
}

// Digest identifies the content at a released path, resolved inside the store's root.
// It is computed here because a digest the releaser supplied would describe the tree it
// believed it left.
//
// Anything that is not a readable file inside the root answers with [DigestAbsent],
// [DigestDir] or [DigestUnreadable]; a path escaping the root is absent. It runs under
// the store's mutex, so every branch is bounded. A released declaration
// (`run.go#executeStages`) digests what [WithDeclarationDigest] answers for the file.
func (s *Store) Digest(ctx context.Context, declared string) string {
	p, decl := SplitClaim(declared)
	if decl != "" {
		return s.declarationDigest(ctx, p, decl)
	}
	return s.fileDigest(ctx, p)
}

// fileDigest is Digest for a path SplitClaim already cut.
func (s *Store) fileDigest(ctx context.Context, declared string) string {
	body, marker := s.readReleased(ctx, declared)
	if marker != "" {
		return marker
	}
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// readReleased reads the released file at declared, or names the marker Digest answers.
func (s *Store) readReleased(ctx context.Context, declared string) ([]byte, string) {
	if s.root == "" {
		s.notice(Notice{Path: declared, Text: "the store names no root (WithRoot), so its release records " + DigestAbsent})
		return nil, DigestAbsent
	}
	if ctx.Err() != nil {
		return nil, DigestUnreadable
	}
	// Symlinks are resolved on both sides before the containment check, so a link out of
	// the root is never hashed and a root behind a symlinked parent is not an escape.
	full, ok := s.resolve(declared)
	if !ok {
		return nil, DigestAbsent
	}
	return readRegular(full)
}

// resolve is declared inside the root with symlinks resolved, false when nothing
// resolves or it escapes the root.
func (s *Store) resolve(declared string) (string, bool) {
	root, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		return "", false
	}
	full, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(declared)))
	if err != nil {
		// Nothing resolves at the path: a deleted file, a broken link, or a declared glob.
		return "", false
	}
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

// declarationDigest is Digest for one declaration of the file at p, after every check
// Digest makes of a whole file.
func (s *Store) declarationDigest(ctx context.Context, p, decl string) string {
	body, marker := s.readReleased(ctx, p)
	if marker != "" {
		return marker
	}
	if s.declared == nil {
		s.notice(Notice{Path: p, Text: "the store digests no declaration (WithDeclarationDigest), so the release of " + decl + " records " + DigestUnreadable})
		return DigestUnreadable
	}
	return s.declared(ctx, p, decl, body)
}

// attemptsLog is attempts.jsonl beside the rows: an attempt lives and dies with its row.
func (s *Store) attemptsLog() (codeclines.Store[attemptRecord], error) {
	if s.err != nil {
		return codeclines.Store[attemptRecord]{}, s.err
	}
	return codeclines.NewStore(codeclines.Config[attemptRecord]{
		Path:   filepath.Join(filepath.Dir(s.path), attemptsFileName),
		Perm:   0o600,
		Key:    attemptRecord.key,
		Live:   func(r attemptRecord) bool { return !r.Status.Dropped },
		OnDrop: s.dropped,
	})
}

// Attempts is every try the store holds, in the order their last lines were written. An
// absent file holds none.
func (s *Store) Attempts(ctx context.Context) ([]Attempt, error) {
	log, err := s.attemptsLog()
	if err != nil {
		return nil, err
	}
	recs, err := log.Load()
	if err != nil {
		return nil, s.wrap(err)
	}
	all, err := decodeAttempts(recs)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", attemptsFileName, err)
	}
	return all, nil
}

// ChangeLiveAttempt shows job id's try in progress under the attempts lock and appends
// it when change reports it changed. A try the store closed as [AttemptEndJob] shows as
// unended, so an end its holder observed replaces the store's.
func (s *Store) ChangeLiveAttempt(ctx context.Context, id string, change func(*Attempt) bool) (Attempt, error) {
	log, err := s.attemptsLog()
	if err != nil {
		return Attempt{}, err
	}
	var live Attempt
	err = s.writeLog(ctx, func(Rows) error {
		var failed error
		err := log.Update(ctx, func(recs []attemptRecord) []attemptRecord {
			var all []Attempt
			if all, failed = decodeAttempts(recs); failed != nil {
				return nil
			}
			live = NewAttempts(all).Live(id)
			closed := live
			if live.Status.End == AttemptEndJob && !live.Superseded() {
				live.Status.Ended, live.Status.End = 0, ""
			}
			if !change(&live) {
				live = closed
				return nil
			}
			return []attemptRecord{recordAttempt(live)}
		})
		if err == nil {
			err = failed
		}
		if err != nil {
			return fmt.Errorf("job: %s: %w", attemptsFileName, s.wrap(err))
		}
		return nil
	})
	if err != nil {
		return Attempt{}, err
	}
	return live, nil
}

func decodeAttempts(recs []attemptRecord) ([]Attempt, error) {
	all := make([]Attempt, 0, len(recs))
	for _, r := range recs {
		a, err := r.attempt()
		if err != nil {
			return nil, err
		}
		all = append(all, a)
	}
	return all, nil
}

// appendAttempts appends attempts as their records.
func (s *Store) appendAttempts(ctx context.Context, attempts ...Attempt) error {
	if len(attempts) == 0 {
		return nil
	}
	log, err := s.attemptsLog()
	if err != nil {
		return err
	}
	return s.wrap(log.Update(ctx, func([]attemptRecord) []attemptRecord {
		out := make([]attemptRecord, len(attempts))
		for i, a := range attempts {
			out[i] = recordAttempt(a)
		}
		return out
	}))
}

// MarshalAttempt is a as the line attempts.jsonl stores, dropped marking a try whose row
// is gone, for a migration.
func MarshalAttempt(a Attempt, dropped bool) ([]byte, error) {
	r := recordAttempt(a)
	r.Status.Dropped = dropped
	return json.Marshal(r)
}

// AttemptsPath is the attempts file beside the store's rows.
func (s *Store) AttemptsPath() (string, error) {
	log, err := s.attemptsLog()
	return log.Path(), err
}

// dropAttempts ends every try of the jobs gone names, so an id declared again starts on
// its first try.
func (s *Store) dropAttempts(ctx context.Context, gone map[string]bool) error {
	if len(gone) == 0 {
		return nil
	}
	log, err := s.attemptsLog()
	if err != nil {
		return err
	}
	return s.wrap(log.Update(ctx, func(recs []attemptRecord) []attemptRecord {
		var out []attemptRecord
		for _, r := range recs {
			if gone[r.Spec.Job] {
				r.Status.Dropped = true
				out = append(out, r)
			}
		}
		return out
	}))
}

// archiveAttempts writes the tries of rows to path beside the rows' archive.
func (s *Store) archiveAttempts(ctx context.Context, path string, rows []Job) error {
	all, err := s.Attempts(ctx)
	if err != nil {
		return err
	}
	named := map[string]bool{}
	for _, r := range rows {
		named[r.ID] = true
	}
	var lines [][]byte
	for _, a := range all {
		if !named[a.Job] {
			continue
		}
		line, err := json.Marshal(recordAttempt(a))
		if err != nil {
			return err
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return nil
	}
	return codeclines.Rewrite(path, lines, 0o600)
}

func (s *Store) grantsLog() (codeclines.Store[grantRecord], error) {
	path, err := s.Path()
	if err != nil {
		return codeclines.Store[grantRecord]{}, err
	}
	return codeclines.NewStore(codeclines.Config[grantRecord]{
		Path:   filepath.Join(filepath.Dir(path), grantsFileName),
		Perm:   0o600,
		Key:    func(r grantRecord) string { return Grant{Job: r.Job, Rule: r.Rule}.Key() },
		OnDrop: s.dropped,
	})
}

// grantRecord is a [Grant] as grants.jsonl stores it. It refuses a member this build
// does not declare: compaction would drop it, and a dropped member can widen what the
// grant lowers.
type grantRecord struct {
	Job     string       `json:"job"`
	Rule    string       `json:"rule"`
	By      originRecord `json:"by"`
	At      int64        `json:"at"`
	Until   int64        `json:"until,omitzero"`
	Attempt int          `json:"attempt,omitzero"`
	Revoked bool         `json:"revoked,omitzero"`
}

func (r *grantRecord) UnmarshalJSON(data []byte) error {
	type plain grantRecord
	return unmarshalWithSchema(data, (*plain)(r), &schema.Grant)
}

func recordGrant(g Grant) grantRecord {
	return grantRecord{Job: g.Job, Rule: g.Rule, By: recordOrigin(g.By), At: g.At, Until: g.Until, Attempt: g.Attempt, Revoked: g.Revoked}
}

func (r grantRecord) grant(creds wireEnum[CredentialKind]) (Grant, error) {
	var bad wireReads
	g := Grant{Job: r.Job, Rule: r.Rule, By: r.By.origin(&bad, creds), At: r.At, Until: r.Until, Attempt: r.Attempt, Revoked: r.Revoked}
	if err := bad.refusal(); err != nil {
		return Grant{}, fmt.Errorf("read grant of %s for %s: %w", r.Rule, r.Job, err)
	}
	return g, nil
}

// Grant records a person's approval lowering rule to advice for job id's calls until the
// unix second until, or for the job's live attempt when until is zero. A later grant for
// the same job and rule replaces it. The store refuses a lease holder, an unknown job
// and one that already ended.
func (s *Store) Grant(ctx context.Context, id, rule string, until int64) (Grant, error) {
	return s.appendGrant(ctx, id, rule, func(row Job, g *Grant) error {
		if row.State.Terminal() {
			return fmt.Errorf("job: %s already ended %s, so there is nothing left to grant", id, row.State)
		}
		tries, err := s.Attempts(ctx)
		if err != nil {
			return err
		}
		g.Until, g.Attempt = until, NewAttempts(tries).LiveN(id)
		return nil
	})
}

// Revoke ends job id's grant of rule, recording who ended it. Revoking an absent grant
// still writes the line.
func (s *Store) Revoke(ctx context.Context, id, rule string) (Grant, error) {
	return s.appendGrant(ctx, id, rule, func(_ Job, g *Grant) error {
		g.Revoked = true
		return nil
	})
}

// GrantRefusedError is a grant or revocation made under a lease: a grant is a person's
// keystroke.
type GrantRefusedError struct {
	Lease string
}

func (e *GrantRefusedError) Error() string {
	return fmt.Sprintf("job: a grant is a person's keystroke, and this process acts under lease %q: a person grants it at their own terminal", e.Lease)
}

func (s *Store) appendGrant(ctx context.Context, id, rule string, fill func(Job, *Grant) error) (Grant, error) {
	if err := s.needWriter("Grant"); err != nil {
		return Grant{}, err
	}
	if actor := s.Actor(); actor.Bound() {
		return Grant{}, s.wrap(&GrantRefusedError{Lease: actor.Lease})
	}
	log, err := s.grantsLog()
	if err != nil {
		return Grant{}, err
	}
	var g Grant
	err = s.writeLog(ctx, func(rows Rows) error {
		i := slices.IndexFunc(rows.Jobs, func(r Job) bool { return r.ID == id })
		if i < 0 {
			return s.wrap(fmt.Errorf("%w: %q", ErrUnknownJob, id))
		}
		row := rows.Jobs[i]
		if ended, ok := s.dryEnded[id]; ok {
			row = ended
		}
		g = Grant{Job: id, Rule: rule, By: s.callerOrigin(ctx), At: s.Now().Unix()}
		if err := fill(row, &g); err != nil {
			return err
		}
		return s.wrap(log.Update(ctx, func([]grantRecord) []grantRecord { return []grantRecord{recordGrant(g)} }))
	})
	if err != nil {
		return Grant{}, err
	}
	return g, nil
}

// Grants is every job and rule's last line, revocations included, in the order they were
// last written.
func (s *Store) Grants(ctx context.Context) ([]Grant, error) {
	log, err := s.grantsLog()
	if err != nil {
		return nil, err
	}
	records, err := log.Load()
	if err != nil {
		return nil, s.wrap(err)
	}
	grants := make([]Grant, 0, len(records))
	for _, r := range records {
		g, err := r.grant(s.creds)
		if err != nil {
			return nil, s.wrap(err)
		}
		grants = append(grants, g)
	}
	return grants, nil
}
