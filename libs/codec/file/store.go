package file

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/egladman/magus/libs/codec"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
)

var (
	// ErrMissing is a key the store holds no record for.
	ErrMissing = errors.New("no record with this key")
	// ErrForeign is a file whose first line does not say it is this store's.
	ErrForeign = errors.New("not this store's file")
	// ErrDamaged is a finished line whose bytes are not the ones a writer saved. It may have
	// changed any key, so writes refuse until [Store.Repair]. An open store can miss damage to an
	// old line when the file has grown since. Its next compaction finds it.
	ErrDamaged = errors.New("line is damaged")
	// ErrKeyChanged is an Update whose function gave the record another key.
	ErrKeyChanged = errors.New("update changed the record's key")
	// ErrNested is a write to a file from inside a transaction on it, or a Close of its store
	// while one runs.
	ErrNested = errors.New("already in a transaction on this file")
	// ErrClosed is a call on a closed [Store].
	ErrClosed = errors.New("store is closed")
	// ErrTxDone is a call on a [Tx] whose function has returned.
	ErrTxDone = errors.New("transaction is over")
)

// Store is an open file of records by key. Goroutines may share one, and any number of
// processes may hold one file open.
//
// The first line describes the file, and each later one is JSON behind a checksum:
//
//	{"codec":"jsonl","format":"codec.file/v1alpha1","holds":"env"}
//	{"sum":"1c291ca3","key":"staging","put":{"name":"staging","version":"v2"}}
//	{"sum":"5f0e6b1d","key":"old","delete":true}
//	{"sum":"9a7b3c02","tx":[{"key":"a","put":{"name":"a"}},{"key":"b","delete":true}]}
type Store[T any] struct {
	path     string
	lockPath string
	key      func(T) string
	opts     options
	// save writes data at an offset of the file and flushes it.
	save  func(f *os.File, data []byte, at int64) error
	flush func(*os.File) error
	// compactFloor is the constant of that name, or less in a test.
	compactFloor int64

	writers queue
	// writing is held by the goroutine leading writers, so Close waits for its save.
	writing sync.Mutex

	mu sync.RWMutex
	// running counts the transaction functions running now, and closing lets no more start.
	running int
	closing bool
	closed  bool
	view    view
}

type options struct {
	holds  string
	perm   fs.FileMode
	noSync bool
	log    *slog.Logger
}

// Option changes how the stores under a [Prefix] are kept.
type Option func(*options)

// WithHolds names what the records are, such as "env". Every [Prefix] needs one. The name goes
// in the file's first line, and opening a file that names something else fails with
// [ErrForeign].
func WithHolds(name string) Option { return func(o *options) { o.holds = name } }

// WithPerm sets the mode of a file the store creates, 0600 without it. A directory it
// creates is searchable by whoever may read the file.
func WithPerm(perm fs.FileMode) Option { return func(o *options) { o.perm = perm } }

// WithoutSync skips the disk flush of each save: a save survives this process dying but not
// a power cut.
func WithoutSync() Option { return func(o *options) { o.noSync = true } }

// WithLog sets the logger told of an unfinished save that a later one drops. Without it the
// store uses [slog.Default].
func WithLog(l *slog.Logger) Option { return func(o *options) { o.log = l } }

const lockSuffix = ".lock"

// Open opens the store called name in dir, kept as the prefix it falls under declares. A
// missing file is an empty store, and the first save creates it. The caller owns Close.
//
// A damaged file opens, so its other records can be read. Each later call reports
// [ErrDamaged].
//
// Many goroutines may call key, which names a record.
func Open[T any](dir *Dir, name string, key func(T) string) (*Store[T], error) {
	if dir == nil || key == nil {
		return nil, fmt.Errorf("open store %q: needs a directory and a key function", name)
	}
	path, o, err := dir.place(name)
	if err != nil {
		return nil, fmt.Errorf("open store in %s: %w", dir.root, err)
	}
	flush := (*os.File).Sync
	if o.noSync {
		flush = noFlush
	}
	s := &Store[T]{path: path, lockPath: path + lockSuffix, key: key, opts: o, save: saver(flush), flush: flush,
		compactFloor: compactFloor, view: view{path: path, holds: o.holds}}
	if err := s.refresh(false); err != nil && !errors.Is(err, ErrDamaged) {
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), s.Close())
	}
	return s, nil
}

// Close waits for a save in progress and releases the file. Later calls and writers still
// waiting their turn fail with [ErrClosed]. Closing twice is harmless.
//
// While a transaction's function runs, in any goroutine, Close fails at once with [ErrNested]
// and closes nothing. Call it again once the function has returned.
func (s *Store[T]) Close() error {
	s.mu.Lock()
	if s.running > 0 {
		s.mu.Unlock()
		return fmt.Errorf("close %s: %w", s.path, ErrNested)
	}
	s.closing = true
	s.mu.Unlock()
	s.writing.Lock()
	defer s.writing.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return s.view.reset()
}

// Load returns every record whose save has finished, the last written last. When a line is damaged or a record does
// not decode as T, it returns the others with an error naming each line.
func (s *Store[T]) Load() ([]T, error) {
	damage := s.refresh(false)
	if damage != nil && !errors.Is(damage, ErrDamaged) {
		return nil, fmt.Errorf("load %s: %w", s.path, damage)
	}
	out, err := s.decodeAll(s.records())
	return out, errors.Join(damage, err)
}

func (s *Store[T]) records() []record {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.view.table.merged(&table{})
}

// Get returns the record named key as of the last finished save, and fails with [ErrMissing] without one. In a damaged
// file it returns what it found with [ErrDamaged], since a newer change may be lost.
func (s *Store[T]) Get(key string) (T, error) {
	var zero T
	damage := s.refresh(false)
	if damage != nil && !errors.Is(damage, ErrDamaged) {
		return zero, fmt.Errorf("get %q from %s: %w", key, s.path, damage)
	}
	s.mu.RLock()
	r, ok := s.view.table.find(key)
	s.mu.RUnlock()
	if !ok {
		return zero, errors.Join(s.missing(key), damage)
	}
	v, err := s.decode(r)
	return v, errors.Join(err, damage)
}

func (s *Store[T]) missing(key string) error {
	return fmt.Errorf("%s: %q: %w", s.path, key, ErrMissing)
}

func (s *Store[T]) decode(r record) (T, error) {
	var v, zero T
	if err := json.Unmarshal(r.raw, &v); err != nil {
		return zero, &lines.EntryError{Path: s.path, Line: r.line, Err: err}
	}
	if got := s.key(v); got != r.key {
		return zero, &lines.EntryError{Path: s.path, Line: r.line,
			Err: fmt.Errorf("saved under key %q but its key is %q", r.key, got)}
	}
	return v, nil
}

// decodeShare is the fewest records worth a goroutine of their own.
const decodeShare = 256

// decodeAll decodes records on every processor and keeps their order.
func (s *Store[T]) decodeAll(records []record) ([]T, error) {
	share := max(decodeShare, (len(records)+runtime.GOMAXPROCS(0)-1)/runtime.GOMAXPROCS(0))
	if len(records) <= share {
		return s.decodeEach(records)
	}
	parts := make([][]T, (len(records)+share-1)/share)
	errs := make([]error, len(parts))
	var all sync.WaitGroup
	for i := range parts {
		some := records[i*share : min((i+1)*share, len(records))]
		all.Go(func() { parts[i], errs[i] = s.decodeEach(some) })
	}
	all.Wait()
	return slices.Concat(parts...), errors.Join(errs...)
}

func (s *Store[T]) decodeEach(records []record) ([]T, error) {
	out := make([]T, 0, len(records))
	var errs []error
	for _, r := range records {
		v, err := s.decode(r)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, v)
	}
	return out, errors.Join(errs...)
}

// refresh updates the view, and fails with [ErrDamaged] on a damaged file. held
// says the caller has the file lock. Without it a writer may be at work, so bytes in
// doubt are read again under it.
func (s *Store[T]) refresh(held bool) error {
	info, err := os.Stat(s.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !held {
		s.mu.RLock()
		same, damage := !s.closed && !s.view.pending && s.view.same(info), s.view.damage()
		s.mu.RUnlock()
		if same {
			return damage
		}
	}
	err = s.update(info)
	if held {
		if errors.Is(err, ErrDamaged) {
			err = s.reread()
		}
		return errors.Join(err, s.finish())
	}
	if !errors.Is(err, ErrDamaged) && (err != nil || !s.unended()) {
		return err
	}
	return s.judge(err)
}

// judge refreshes under the lock, because the end of the file is damaged or lacks its
// newline.
func (s *Store[T]) judge(damage error) error {
	ran := false
	again := func() error {
		ran = true
		return s.refresh(true)
	}
	if damage == nil {
		// Without the lock, the save is taken as one still being flushed: not made yet.
		if err := s.tryLock(context.Background(), again); ran {
			return err
		}
		return nil
	}
	err := s.withLock(context.Background(), again)
	if !ran {
		return errors.Join(damage, fmt.Errorf("could not take the lock to check that again: %w", err))
	}
	return err
}

func (s *Store[T]) unended() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.view.pending
}

// finish ends a flush whose writer died, or lost power, before its last newline was on disk.
// That save may have been reported, so it is kept. The caller holds the file lock.
func (s *Store[T]) finish() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.view.pending || s.view.readOnly != nil {
		return nil
	}
	if err := endFlush(s.view.f, s.view.size(), s.flush); err != nil {
		return fmt.Errorf("finish the last save: %w", err)
	}
	info, err := s.view.f.Stat()
	if err != nil {
		return err
	}
	return s.view.update(info)
}

// update reads what info, the file as it is now, says the view lacks.
func (s *Store[T]) update(info fs.FileInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	return s.view.update(info)
}

// reread reads the whole file again.
func (s *Store[T]) reread() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	return s.view.read()
}

// lockRetryMax is short because a holder keeps the lock for one flush, a few milliseconds.
const lockRetryMax = time.Millisecond

// tryLock runs fn under the file lock, and fails with [codec.LockHeldError] when it is held.
func (s *Store[T]) tryLock(ctx context.Context, fn func() error) error {
	if err := s.prepare(); err != nil {
		return fmt.Errorf("lock %s: %w", s.lockPath, err)
	}
	return codec.WithLock(ctx, s.lockPath, 0, fn)
}

// withLock is tryLock waiting on ctx alone, or [codec.LockWait] when ctx has no deadline. It
// polls faster than [codec.WithLock], so a waiting process starts sooner.
func (s *Store[T]) withLock(ctx context.Context, fn func() error) error {
	start := time.Now()
	ctx, cancel := boundWait(ctx)
	defer cancel()
	for delay := 50 * time.Microsecond; ; delay = min(2*delay, lockRetryMax) {
		ran := false
		err := s.tryLock(ctx, func() error {
			ran = true
			return fn()
		})
		if _, busy := errors.AsType[*codec.LockHeldError](err); ran || !busy {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(&codec.LockHeldError{Path: s.lockPath, Wait: time.Since(start)}, ctx.Err())
		case <-time.After(delay):
		}
	}
}

// boundWait gives ctx the deadline of a lock wait when it has none.
func boundWait(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, codec.LockWait)
}

// prepare creates the file's directory, searchable by whoever may read the file, before
// [codec.WithLock] would create it with a mode of its own.
func (s *Store[T]) prepare() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.view.f != nil {
		return nil
	}
	return makeDirs(filepath.Dir(s.path), s.opts.perm|(s.opts.perm&0o444)>>2)
}

// compactFloor is the bytes below which a file is not compacted. Reading that much takes well
// under a millisecond, and a compaction costs two disk flushes.
const compactFloor = 256 << 10

// commit saves what b staged. The caller holds the file lock and has refreshed under it.
func (s *Store[T]) commit(ctx context.Context, b *batch) error {
	s.mu.RLock()
	empty := s.view.end == 0
	err := s.view.readOnly
	s.mu.RUnlock()
	if err == nil && (empty || b.compact) {
		err = s.rewrite(s.records())
		if !empty && errors.Is(err, errNotReplaced) {
			s.opts.log.WarnContext(ctx, "store not compacted",
				slog.String("path", s.path), slog.Any("error", err))
			err = nil
		}
	}
	if err == nil {
		err = s.extend(ctx, b)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", s.path, err)
	}
	return nil
}

// extend appends b's lines, in place of any save no writer finished.
func (s *Store[T]) extend(ctx context.Context, b *batch) error {
	s.mu.RLock()
	f, end, unfinished := s.view.f, s.view.end, s.view.size() > s.view.end
	s.mu.RUnlock()
	if unfinished {
		s.opts.log.WarnContext(ctx, "dropped a save no writer finished",
			slog.String("path", s.path), slog.Int64("offset", end))
		if err := f.Truncate(end); err != nil {
			return err
		}
	}
	data := encodeFlush(b.bodies, end)
	if err := s.save(f, data, end); err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		return errors.Join(err, f.Truncate(end), f.Sync(), s.view.reset())
	}
	return s.adopt(f, data, end)
}

func noFlush(*os.File) error { return nil }

// saver gives a save its last newline after the flush. A reader takes a flush without one
// as not made yet, so it never returns a save that is then taken back.
func saver(flush func(*os.File) error) func(f *os.File, data []byte, at int64) error {
	return func(f *os.File, data []byte, at int64) error {
		last := len(data) - 1
		if _, err := f.WriteAt(data[:last], at); err != nil {
			return err
		}
		return endFlush(f, at+int64(last), flush)
	}
}

func endFlush(f *os.File, at int64, flush func(*os.File) error) error {
	if err := flush(f); err != nil {
		return err
	}
	_, err := f.WriteAt([]byte{'\n'}, at)
	return err
}

// adopt adds saved bytes to the view without reading them back. It fails when path stopped
// naming f, since the save then went to a file nobody will open again.
func (s *Store[T]) adopt(f *os.File, data []byte, at int64) error {
	info, err := os.Stat(s.path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.view.f != f || !os.SameFile(info, s.view.info) {
		return errors.New("the file was replaced during the save")
	}
	if s.view.end == at {
		s.view.info = info
		return s.view.ingest(data)
	}
	return nil
}

// errNotReplaced marks a rewrite that failed before it changed the file.
var errNotReplaced = errors.New("file not replaced")

// perm is the mode of the file, or the one to create it with.
func (s *Store[T]) perm() fs.FileMode {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.view.info != nil {
		return s.view.info.Mode().Perm()
	}
	return s.opts.perm
}

// rewrite replaces the file with one line per record, and creates a missing one. The records
// are the ones it holds, so a reader sees the same in both files.
func (s *Store[T]) rewrite(records []record) error {
	s.mu.RLock()
	data := slices.Clone(s.view.header)
	s.mu.RUnlock()
	var err error
	if data == nil {
		data, err = json.Marshal(header{Codec: codecName, Format: formatName, Holds: s.opts.holds})
		if err != nil {
			return err
		}
	}
	var body []byte
	for i := range records {
		if body, err = appendBody(body[:0], records[i:i+1]); err != nil {
			return err
		}
		data = appendLine(append(data, '\n'), nil, body)
	}
	if err := replaceWith(s.path, data, s.perm()); err != nil {
		return err
	}
	return s.reread()
}

// replaceWith makes data the whole of path. A crash leaves what was there or all of data.
func replaceWith(path string, data []byte, perm fs.FileMode) error {
	// lines.Rewrite flushes its data but not its rename, so it fills a file beside this one.
	// The next call replaces what a crash leaves there.
	next := path + ".next"
	if err := lines.Rewrite(next, [][]byte{data}, perm); err != nil {
		return errors.Join(errNotReplaced, err)
	}
	return replaceFile(next, path)
}

// makeDirs creates dir and its missing parents.
func makeDirs(dir string, perm fs.FileMode) error {
	_, err := os.Stat(dir)
	if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
		return err
	}
	if err := makeDirs(filepath.Dir(dir), perm); err != nil {
		return err
	}
	return makeDir(dir, perm)
}
