package queue

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
)

// PlanFile is the plan a verdict stream was decided against, written beside the stream
// before its first verdict.
const PlanFile = "plan.json"

// bundleSuffix names a regenerated candidate beside its stream: <change>.bundle, a
// bundle of that one commit on the merge beneath it, when validation's regeneration
// committed anything.
const bundleSuffix = ".bundle"

// VerdictStream is one validation run's verdicts as JSON Lines. Each decided change
// appends one synced mergequeue.verdict/v1alpha1 record, and an end record carrying the
// count follows the last. Apply reads no stream without one. A file stream keeps its
// plan, bundles and fault waits beside it. Safe for concurrent use.
type VerdictStream struct {
	dir string // "" when the stream is a plain writer
	w   io.Writer
	f   *os.File

	mu       sync.Mutex
	verdicts []types.Verdict
	ended    bool
	written  []byte // exact prefix this writer has committed to the file
}

// CreateVerdictStream starts a stream, replacing only a complete stream in the
// current format. An unfinished stream may still have a writer. The caller owns Close.
func CreateVerdictStream(path string) (*VerdictStream, error) {
	var f *os.File
	err := codeclines.Locked(context.Background(), path, func() error {
		previous, err := readStream(path)
		switch {
		case err == nil:
			if err := previous.checkEnd(path, ""); err != nil {
				return err
			}
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		f, err = os.Create(path)
		return err
	})
	if err != nil {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
		return nil, err
	}
	return &VerdictStream{dir: filepath.Dir(path), w: f, f: f}, nil
}

// NewVerdictStream writes a stream to w, keeping no plan, bundle or fault wait.
func NewVerdictStream(w io.Writer) *VerdictStream { return &VerdictStream{w: w} }

// Close closes the stream's file; a stream on a plain writer has nothing to close.
func (s *VerdictStream) Close() error {
	if s.f == nil {
		return nil
	}
	return s.f.Close()
}

// WritePlan records p beside the stream as the plan its verdicts are decided against.
// Several streams may share a directory, and so a plan. A directory already holding a
// different one is an error: its verdicts would be checked against the wrong plan.
func (s *VerdictStream) WritePlan(p types.Plan) error {
	if s.dir == "" {
		return nil
	}
	var want bytes.Buffer
	if err := WritePlan(&want, p); err != nil {
		return err
	}
	path := filepath.Join(s.dir, PlanFile)
	return codeclines.Locked(context.Background(), path, func() error {
		switch got, err := os.ReadFile(path); {
		case err == nil && bytes.Equal(got, want.Bytes()):
			return nil
		case err == nil:
			return fmt.Errorf("%s holds a different plan", path)
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		return publish(s.dir, PlanFile, want.Bytes())
	})
}

// publish writes content to dir/name by rename, so a reader never sees it partial.
func publish(dir, name string, content []byte) error {
	return file.WriteFileAtomic(filepath.Join(dir, name), content, 0o600)
}

// Record checks v and appends it, with the file at bundle published beside the stream
// first as <change>.bundle; "" publishes none. A stream on a plain writer refuses a
// bundle, which it has nowhere to keep.
func (s *VerdictStream) Record(v types.Verdict, bundle string) error {
	if v.Schema != "" && v.Schema != types.SchemaVerdict {
		return fmt.Errorf("verdict is %q, want %q", v.Schema, types.SchemaVerdict)
	}
	if err := v.Check(); err != nil {
		return fmt.Errorf("%s: %w", types.SchemaVerdict, err)
	}
	v.Schema = types.SchemaVerdict
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return fmt.Errorf("the verdict on %s came after the verdict stream has ended", v.Change.Label())
	}
	if bundle != "" && s.dir == "" {
		return fmt.Errorf("the verdict on %s carries a regenerated candidate, and a stream with no --verdicts file has nowhere to keep it", v.Change.Label())
	}
	if err := s.commit(line, bundle, v.Change.ID); err != nil {
		return err
	}
	s.verdicts = append(s.verdicts, v)
	return nil
}

// streamEnd is the end record's line.
type streamEnd struct {
	Schema string            `json:"schema"`
	End    *types.VerdictEnd `json:"end"`
}

// End appends the end record: every verdict recorded so far, decided against base.
// Nothing may be recorded after it.
func (s *VerdictStream) End(base string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return errors.New("the verdict stream has ended")
	}
	line, err := json.Marshal(streamEnd{Schema: types.SchemaVerdict, End: &types.VerdictEnd{BaseCommit: base, Count: len(s.verdicts)}})
	if err != nil {
		return err
	}
	if err := s.commit(line, "", ""); err != nil {
		return err
	}
	s.ended = true
	return nil
}

// commit checks the open file and its contents under the same lock that
// protects creation. A replacement or an in-place edit invalidates the writer
// before it can publish either half of a verdict.
func (s *VerdictStream) commit(line []byte, bundle, id string) error {
	if s.f == nil {
		return s.append(line)
	}
	path := s.f.Name()
	return codeclines.Locked(context.Background(), path, func() error {
		open, err := s.f.Stat()
		if err != nil {
			return err
		}
		current, err := os.Stat(path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !os.SameFile(open, current) || !bytes.Equal(data, s.written) {
			return fmt.Errorf("%s changed while writing verdicts", path)
		}
		if bundle != "" {
			content, err := os.ReadFile(bundle)
			if err != nil {
				return err
			}
			if err := publish(s.dir, id+bundleSuffix, content); err != nil {
				return err
			}
		}
		return s.append(line)
	})
}

// append writes one whole line in one write, synced when the stream is a file, so a
// follower reads either all of it or none. Callers hold s.mu.
func (s *VerdictStream) append(line []byte) error {
	if _, err := s.w.Write(append(line, '\n')); err != nil {
		return err
	}
	if s.f != nil {
		s.written = append(s.written, line...)
		s.written = append(s.written, '\n')
		return s.f.Sync()
	}
	return nil
}

// Verdicts returns what was recorded, in order.
func (s *VerdictStream) Verdicts() []types.Verdict {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.verdicts)
}

// Failed reports how many recorded candidates failed.
func (s *VerdictStream) Failed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, v := range s.verdicts {
		if v.Result == types.ResultFailed {
			n++
		}
	}
	return n
}

// ReadPlanFile reads and checks the [types.Plan] document in file.
func ReadPlanFile(file string) (types.Plan, error) {
	f, err := os.Open(file)
	if err != nil {
		return types.Plan{}, err
	}
	defer f.Close()
	p, err := ReadPlan(f)
	if err != nil {
		return types.Plan{}, fmt.Errorf("%s: %w", file, err)
	}
	return p, nil
}

// stream is one verdict stream as read: its verdicts, and its end record once written.
type stream struct {
	verdicts []types.Verdict
	end      *types.VerdictEnd
}

// readStream reads the stream in file. A last line with no newline is still being
// written and is left unread. A record after the end record is an error, and so is one
// that does not decode or check.
func readStream(file string) (stream, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return stream{}, err
	}
	var s stream
	complete := bytes.LastIndexByte(raw, '\n') + 1
	sc := bufio.NewScanner(bytes.NewReader(raw[:complete]))
	sc.Buffer(nil, 16<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if s.end != nil {
			return s, fmt.Errorf("%s:%d: a record after the end record", file, n)
		}
		var end streamEnd
		if err := json.Unmarshal(line, &end); err != nil {
			return s, fmt.Errorf("%s:%d: %w", file, n, err)
		}
		if end.End != nil {
			if err := json.UnmarshalStrict(line, &end); err != nil {
				return s, fmt.Errorf("%s:%d: %w", file, n, err)
			}
			if end.Schema != types.SchemaVerdict {
				return s, fmt.Errorf("%s:%d: end record is %q, want %q", file, n, end.Schema, types.SchemaVerdict)
			}
			s.end = end.End
			continue
		}
		v, err := readVerdict(bytes.NewReader(line))
		if err != nil {
			return s, fmt.Errorf("%s:%d: %w", file, n, err)
		}
		if err := json.UnmarshalStrict(line, &v); err != nil {
			return s, fmt.Errorf("%s:%d: %w", file, n, err)
		}
		s.verdicts = append(s.verdicts, v)
	}
	if s.end != nil && len(bytes.TrimSpace(raw[complete:])) != 0 {
		return s, fmt.Errorf("%s: a partial record after the end record", file)
	}
	return s, sc.Err()
}

func (s stream) checkEnd(file, base string) error {
	switch {
	case s.end == nil:
		return fmt.Errorf("%s has no end record: the validation writing it did not finish", file)
	case s.end.Count != len(s.verdicts):
		return fmt.Errorf("%s ends saying %d verdicts and holds %d", file, s.end.Count, len(s.verdicts))
	case base != "" && s.end.BaseCommit != base:
		return fmt.Errorf("%s was decided against %s, and the plan's base is %s", file, short(s.end.BaseCommit), short(base))
	}
	return nil
}

// faultWaitsFile is the JSON Lines store of [faultWait], beside the stream.
const faultWaitsFile = "fault-waits.jsonl"

// maxFaultWaits is how many runs in a row may wait on a machine fault for one
// change before the next kicks it back. Three rides out a disk the next run
// reclaims or a lock that frees in minutes. More would let a gate that really
// dies hold its place for long.
const maxFaultWaits = 3

// faultWait is the runs in a row that waited on a machine fault for one change
// at one head. The last line per change is its count.
type faultWait struct {
	Change string
	Head   string
	Count  int
}

type faultWaitLine struct {
	Change string `json:"change"`
	Head   string `json:"head"`
	Count  int    `json:"count"`
}

func (w faultWait) MarshalJSON() ([]byte, error) { return json.Marshal(faultWaitLine(w)) }

func (w *faultWait) UnmarshalJSON(b []byte) error {
	var l faultWaitLine
	if err := json.UnmarshalStrict(b, &l); err != nil {
		return err
	}
	*w = faultWait(l)
	return nil
}

// faultWaitChanges is how many changes' counts a compaction of [faultWaitsFile] keeps.
const faultWaitChanges = 256

func (s *VerdictStream) faultWaits() file.Log[faultWait] {
	return file.Log[faultWait]{Path: filepath.Join(s.dir, faultWaitsFile), Perm: 0o644, Keep: faultWaitChanges, Select: lastPerChange}
}

// lastPerChange is the last line of each of the keep changes written most recently, in
// file order.
func lastPerChange(all []faultWait, keep int) []faultWait {
	seen := map[string]bool{}
	var kept []faultWait
	for _, w := range slices.Backward(all) {
		if len(kept) == keep {
			break
		}
		if !seen[w.Change] {
			seen[w.Change] = true
			kept = append(kept, w)
		}
	}
	slices.Reverse(kept)
	return kept
}

// FaultWaits is how many runs in a row waited on a machine fault for c at its
// current head. A new head starts the count again. A stream on a plain writer keeps
// no count, so it is always zero there.
func (s *VerdictStream) FaultWaits(c types.Change) (int, error) {
	if s.dir == "" {
		return 0, nil
	}
	all, err := s.faultWaits().Load()
	if err != nil {
		return 0, err
	}
	return consecutiveWaits(all, c), nil
}

func consecutiveWaits(all []faultWait, c types.Change) int {
	for _, w := range slices.Backward(all) {
		if w.Change == c.ID {
			if w.Head != c.Head {
				return 0
			}
			return w.Count
		}
	}
	return 0
}

// NoteFaultWait counts one more consecutive wait on a machine fault for c, or
// with waited false ends the streak.
func (s *VerdictStream) NoteFaultWait(ctx context.Context, c types.Change, waited bool) error {
	if s.dir == "" {
		return nil
	}
	log := s.faultWaits()
	err := codeclines.Locked(ctx, log.Path, func() error {
		raw, err := codeclines.Read(log.Path)
		if err != nil {
			return err
		}
		if raw.Partial {
			return &codeclines.UnfinishedError{Path: log.Path, Line: raw.PartialLine}
		}
		all := make([]faultWait, len(raw.Lines))
		for i, line := range raw.Lines {
			if err := all[i].UnmarshalJSON(line.Text); err != nil {
				return file.StoreDiagnostic(&codeclines.EntryError{Path: log.Path, Line: line.N, Err: err})
			}
		}
		prior := consecutiveWaits(all, c)
		if !waited && prior == 0 {
			return nil
		}
		next := faultWait{Change: c.ID, Head: c.Head}
		if waited {
			next.Count = prior + 1
		}
		line, err := next.MarshalJSON()
		if err != nil {
			return err
		}
		return codeclines.Append(log.Path, [][]byte{line}, log.Perm)
	})
	if err != nil {
		return err
	}
	// Compact reads and checks the log again under the same lock.
	_, err = log.Compact(ctx)
	return err
}

// VerdictDir carries verdicts from validation to apply through a directory. It holds
// [PlanFile] and every *.jsonl stream in it or one level down. A stream is handed out
// once ended. In a complete directory, an unended, miscounted or wrong-base stream is
// refused and its changes wait. Never copy one after its first Poll.
type VerdictDir struct {
	Path string
	// Follow keeps polling until the directory is complete: every stream in it has
	// ended. Without it the directory is read once and taken as complete.
	Follow bool
	// Interval is how long [VerdictDir.Plan] waits between reads while following.
	Interval time.Duration

	seen map[string]bool // streams handed out or refused
	base string          // the plan's base commit, once Plan read it
}

// Plan returns the plan beside the streams, waiting for it while following. It returns
// false, and no error, when the directory is complete without one or, without Follow,
// holds none yet.
func (d *VerdictDir) Plan(ctx context.Context) (types.Plan, bool, error) {
	p, ok, err := awaitPlan(ctx, filepath.Join(d.Path, PlanFile), d.Interval, func(context.Context) (bool, error) { return d.complete() })
	if ok {
		d.base = p.BaseCommit
	}
	return p, ok, err
}

// awaitPlan reads file until it exists or sync reports that nothing more will arrive.
// sync runs before each read, so a read after the last sync sees everything.
func awaitPlan(ctx context.Context, file string, interval time.Duration, sync func(context.Context) (bool, error)) (types.Plan, bool, error) {
	for {
		complete, err := sync(ctx)
		if err != nil {
			return types.Plan{}, false, err
		}
		p, err := ReadPlanFile(file)
		switch {
		case err == nil:
			return p, true, nil
		case !errors.Is(err, fs.ErrNotExist):
			return types.Plan{}, false, err
		case complete:
			return types.Plan{}, false, nil
		}
		select {
		case <-ctx.Done():
			return types.Plan{}, false, ctx.Err()
		case <-time.After(max(interval, 10*time.Millisecond)):
		}
	}
}

// streams lists the stream files under d.Path, sorted.
func (d *VerdictDir) streams() ([]string, error) {
	var out []string
	for _, pattern := range []string{"*.jsonl", filepath.Join("*", "*.jsonl")} {
		matches, err := filepath.Glob(filepath.Join(d.Path, pattern))
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			name := filepath.Base(m)
			if name == faultWaitsFile || strings.HasPrefix(name, ".") || strings.HasPrefix(filepath.Base(filepath.Dir(m)), ".") {
				continue
			}
			if info, err := os.Lstat(m); err == nil && info.Mode().IsRegular() {
				out = append(out, m)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// complete reports whether no more verdicts will arrive: without Follow at once, else
// once every stream in it has ended.
func (d *VerdictDir) complete() (bool, error) {
	if !d.Follow {
		return true, nil
	}
	files, err := d.streams()
	if err != nil || len(files) == 0 {
		return false, err
	}
	for _, f := range files {
		s, err := readStream(f)
		if err == nil && s.end == nil {
			return false, nil
		}
	}
	return true, nil
}

var _ types.VerdictSource = (*VerdictDir)(nil)

// Poll returns the verdicts of every stream that ended since the last call. Once the
// directory is complete, it refuses what is still unfinished or inconsistent.
func (d *VerdictDir) Poll(context.Context) (types.VerdictBatch, error) {
	done, err := d.complete()
	if err != nil {
		return types.VerdictBatch{}, err
	}
	if d.seen == nil {
		d.seen = map[string]bool{}
	}
	files, err := d.streams()
	if err != nil {
		return types.VerdictBatch{}, err
	}
	batch := types.VerdictBatch{Done: done}
	for _, f := range files {
		if d.seen[f] {
			continue
		}
		s, err := readStream(f)
		if err == nil {
			if s.end == nil && !done {
				continue
			}
			err = s.checkEnd(f, d.base)
		}
		d.seen[f] = true
		if err != nil {
			for _, v := range s.verdicts {
				batch.Rejected = append(batch.Rejected, types.RejectedVerdict{Change: v.Change.ID, Reason: err.Error()})
			}
			continue
		}
		batch.Verdicts = append(batch.Verdicts, s.verdicts...)
		for _, v := range s.verdicts {
			bundle, err := bundleBeside(f, v.Change.ID)
			switch {
			case err != nil:
				return types.VerdictBatch{}, err
			case bundle != "":
				if batch.Bundles == nil {
					batch.Bundles = map[string]string{}
				}
				batch.Bundles[v.Change.ID] = bundle
			}
		}
	}
	return batch, nil
}

// bundleBeside returns the absolute path of id's bundle beside stream, or "" when it
// has none. A bundle that is not a regular file is none: extracting an artifact makes
// only those.
func bundleBeside(stream, id string) (string, error) {
	if err := types.CheckID(id); err != nil {
		return "", err
	}
	file, err := filepath.Abs(filepath.Join(filepath.Dir(stream), id+bundleSuffix))
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", err
	case !info.Mode().IsRegular():
		return "", nil
	}
	return file, nil
}
