package recordlog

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

// Store is an open file of records, each with a key. T is the Go type of one record, such as
// a struct with JSON tags. A store holds only that type. Many goroutines and processes may
// use one file at once.
//
// The first line describes the file, and each later one is JSON behind a checksum:
//
//	{"codec":"jsonl","format":"codec.file/v1alpha1","holds":"env"}
//	{"sum":"1c291ca3","key":"staging","put":{"name":"staging","version":"v2"}}
//	{"sum":"5f0e6b1d","key":"old","delete":true}
//	{"sum":"9a7b3c02","tx":[{"key":"a","put":{"name":"a"}},{"key":"b","delete":true}]}
type Store[T any] struct {
	file *storeFile
	key  func(T) string
}

// Open opens the store called name in dir. key returns a record's key, and many goroutines may
// call it at once. The caller owns Close.
//
// The file need not exist, since the first save creates it. A damaged file opens too, so its
// other records can be read. Each later call reports [ErrDamaged].
func Open[T any](dir *Dir, name string, key func(T) string) (*Store[T], error) {
	if dir == nil || key == nil {
		return nil, fmt.Errorf("open store %q: needs a directory and a key function", name)
	}
	f, err := dir.openStoreFile(name)
	if err != nil {
		return nil, fmt.Errorf("open store in %s: %w", dir.root, err)
	}
	return &Store[T]{file: f, key: key}, nil
}

// openStoreFile finds the file of the store called name, and reads it if it exists.
func (d *Dir) openStoreFile(name string) (*storeFile, error) {
	parsed, err := parseName(name)
	if err != nil {
		return nil, err
	}
	prefix, err := d.prefix(parsed)
	if err != nil {
		return nil, err
	}
	if err := d.checkRoot(); err != nil {
		return nil, err
	}
	path, err := d.resolve(parsed)
	if err != nil {
		return nil, err
	}
	parent, err := existingDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	f := newStoreFile(path, prefix, d.logger)
	f.parent = parent
	f.dir = d
	if err := f.refresh(context.Background()); err != nil && !isLineError(err) {
		return nil, errors.Join(fmt.Errorf("read %s: %w", path, err), f.close())
	}
	return f, nil
}

// Close waits for a save in progress and releases the file. Later calls and writers still
// waiting their turn fail with [fs.ErrClosed]. Closing twice is harmless.
//
// While a transaction's function runs, in any goroutine, Close fails at once with
// [ErrInTransaction] and closes nothing. Call it again once the function has returned.
func (s *Store[T]) Close() error { return s.file.close() }

// Load returns every record, the last written last. When some lines cannot be read, it returns
// the others and an error holding a [LineError] for each.
//
// When the store's file does not exist, the error matches [fs.ErrNotExist]. ctx bounds the
// wait for the file lock, which only a file that looks damaged needs.
func (s *Store[T]) Load(ctx context.Context) ([]T, error) {
	readErr := s.file.refresh(ctx)
	if readErr != nil && !isLineError(readErr) {
		return nil, fmt.Errorf("load %s: %w", s.file.path, readErr)
	}
	saved, err := s.file.records()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("load %s: %w", s.file.path, err), readErr)
	}
	out, err := s.decodeRecords(saved)
	return out, errors.Join(readErr, err)
}

// Get returns the record with this key, or [ErrNotFound]. In a damaged file it returns what it
// found and an error, because a newer version of the record may be lost.
func (s *Store[T]) Get(ctx context.Context, key string) (T, error) {
	var zero T
	readErr := s.file.refresh(ctx)
	if readErr != nil && !isLineError(readErr) {
		return zero, fmt.Errorf("get %q from %s: %w", key, s.file.path, readErr)
	}
	r, found, err := s.file.record(key)
	if err != nil {
		return zero, errors.Join(fmt.Errorf("get %q from %s: %w", key, s.file.path, err), readErr)
	}
	if !found {
		return zero, errors.Join(s.file.notFoundError(key), readErr)
	}
	v, err := s.decode(r)
	return v, errors.Join(err, readErr)
}

func (s *Store[T]) decode(r record) (T, error) {
	var v, zero T
	if err := json.Unmarshal(r.raw, &v); err != nil {
		return zero, s.file.undecodableError(r, err)
	}
	if got := s.key(v); got != r.key {
		return zero, s.file.undecodableError(r, fmt.Errorf("saved under key %q but its key is %q", r.key, got))
	}
	return v, nil
}

// decodeShare is the fewest records worth a goroutine of their own.
const decodeShare = 256

// decodeRecords decodes records on every processor and keeps their order.
func (s *Store[T]) decodeRecords(records []record) ([]T, error) {
	share := max(decodeShare, (len(records)+runtime.GOMAXPROCS(0)-1)/runtime.GOMAXPROCS(0))
	if len(records) <= share {
		return s.decodeSome(records)
	}
	parts := make([][]T, (len(records)+share-1)/share)
	errs := make([]error, len(parts))
	var all sync.WaitGroup
	for i := range parts {
		some := records[i*share : min((i+1)*share, len(records))]
		all.Go(func() { parts[i], errs[i] = s.decodeSome(some) })
	}
	all.Wait()
	return slices.Concat(parts...), errors.Join(errs...)
}

func (s *Store[T]) decodeSome(records []record) ([]T, error) {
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

// storeFile is the open file behind a [Store]: its descriptor, its lock, the goroutines
// waiting to write it, and what has been read of it.
type storeFile struct {
	path     string
	lockPath string
	parent   directory
	dir      *Dir
	prefix   Prefix
	logger   *slog.Logger
	// write is writeThenSync, and sync flushes a file to the disk. A test replaces them to fail.
	write func(file *os.File, data []byte, at int64) error
	sync  func(*os.File) error
	// compactFloor is the constant of that name, or less in a test.
	compactFloor int64

	writers writeQueue
	// writing is held by the goroutine leading writers, so close waits for its save.
	writing sync.Mutex

	mu sync.RWMutex
	// running counts the transaction functions running now, and closing lets no more start.
	running  int
	closing  bool
	closed   bool
	snapshot snapshot
}

const lockSuffix = ".lock"

// compactFloor is the bytes below which a file is not compacted. Reading that much takes well
// under a millisecond, and a compaction costs two disk flushes.
const compactFloor = 256 << 10

func newStoreFile(path string, prefix Prefix, logger *slog.Logger) *storeFile {
	f := &storeFile{path: path, lockPath: path + lockSuffix, prefix: prefix, logger: logger,
		sync: (*os.File).Sync, compactFloor: compactFloor, writers: writeQueue{lockPath: path + lockSuffix},
		snapshot: snapshot{path: path, holds: prefix.Holds}}
	if prefix.NoSync {
		f.sync = func(*os.File) error { return nil }
	}
	f.write = f.writeThenSync
	return f
}

func (f *storeFile) close() error {
	f.mu.Lock()
	if f.running > 0 {
		f.mu.Unlock()
		return fmt.Errorf("close %s: %w", f.path, ErrInTransaction)
	}
	f.closing = true
	f.mu.Unlock()
	f.writing.Lock()
	defer f.writing.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return f.snapshot.reset()
}

// checkRead says why the snapshot has no records to give. The caller holds mu.
func (f *storeFile) checkRead() error {
	switch {
	case f.closed:
		return fs.ErrClosed
	case f.snapshot.state == fileUnread:
		return errNotRead
	case f.snapshot.state == fileMissing:
		return fs.ErrNotExist
	}
	return nil
}

// records returns every record read, and fails with [fs.ErrNotExist] when there is no file.
func (f *storeFile) records() ([]record, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if err := f.checkRead(); err != nil {
		return nil, err
	}
	return f.snapshot.table.merged(&table{}), nil
}

// record finds the record named key. A missing file holds none.
func (f *storeFile) record(key string) (r record, found bool, err error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if err := f.checkRead(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return record{}, false, err
	}
	r, found = f.snapshot.table.find(key)
	return r, found, nil
}

// notFoundError also matches [fs.ErrNotExist] when the file is missing.
func (f *storeFile) notFoundError(key string) error {
	f.mu.RLock()
	defer f.mu.RUnlock()
	err := ErrNotFound
	if f.snapshot.state == fileMissing {
		err = fmt.Errorf("%w: %w", ErrNotFound, fs.ErrNotExist)
	}
	return fmt.Errorf("%s: %q: %w", f.path, key, err)
}

// undecodableError names the line r is on, once it is saved.
func (f *storeFile) undecodableError(r record, err error) error {
	err = fmt.Errorf("%w: %w", ErrUndecodable, err)
	if !r.saved {
		return fmt.Errorf("%s: %q, not saved yet: %w", f.path, r.key, err)
	}
	return &LineError{Path: f.path, Line: r.line, Offset: r.offset, Text: slices.Clone(r.raw), Err: err}
}

// refresh reads what has changed in the file. When lines do not read, it reads the others and
// returns an error that names each one. The caller does not hold the file lock.
func (f *storeFile) refresh(ctx context.Context) error {
	f.mu.RLock()
	current, err := f.snapshot.isCurrent()
	tail, lineErrs := f.snapshot.tail, f.snapshot.lineErrors()
	f.mu.RUnlock()
	if err != nil {
		return err
	}
	if current && tail != tailNeedsNewline {
		return lineErrs
	}
	tail, err = f.readNew()
	if isLineError(err) {
		// A writer may be part way through. Look again with the lock held.
		locked := f.withLock(ctx, f.refreshLocked)
		if errors.Is(locked, errNotLocked) {
			return errors.Join(err, locked)
		}
		return locked
	}
	if err == nil && tail == tailNeedsNewline {
		return f.finishAbandonedSave(ctx)
	}
	return err
}

// refreshLocked is refresh for a caller that holds the file lock.
func (f *storeFile) refreshLocked() error {
	_, err := f.readNew()
	if isLineError(err) {
		err = f.readAll()
	}
	return errors.Join(err, f.addMissingNewline())
}

// finishAbandonedSave completes a save whose writer died before its last newline.
func (f *storeFile) finishAbandonedSave(ctx context.Context) error {
	ran, err := f.tryLock(ctx, f.refreshLocked)
	if ran || err == nil {
		return err
	}
	if _, held := errors.AsType[*codec.LockHeldError](err); held {
		return nil // the writer is still at work, so nothing is saved yet
	}
	return fmt.Errorf("could not take the lock to check the last save: %w", err)
}

// addMissingNewline ends a flush whose last newline never reached the disk. That save may have
// been reported, so it is kept. The caller holds the file lock.
func (f *storeFile) addMissingNewline() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.snapshot.tail != tailNeedsNewline {
		return nil
	}
	err := f.snapshot.notWritable
	if err == nil {
		err = f.syncThenEnd(f.snapshot.file, f.snapshot.info.Size())
	}
	if err != nil {
		return fmt.Errorf("finish the last save: %w", err)
	}
	return f.snapshot.readNew()
}

// readNew reads what has been added to the file, and returns what its last bytes are.
func (f *storeFile) readNew() (tailState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return tailEmpty, fs.ErrClosed
	}
	err := f.snapshot.readNew()
	return f.snapshot.tail, err
}

func (f *storeFile) readAll() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return fs.ErrClosed
	}
	return f.snapshot.readAll()
}

// errNotLocked means the file lock was not taken, so nothing ran under it.
var errNotLocked = errors.New("could not take the file lock")

// tryLock runs fn under the file lock, and fails with [codec.LockHeldError] when it is held.
// fn may fail with that error too, about another store, so ran says whose the error is.
func (f *storeFile) tryLock(ctx context.Context, fn func() error) (ran bool, err error) {
	if err := f.makeParentDirs(); err != nil {
		return false, fmt.Errorf("lock %s: %w", f.lockPath, err)
	}
	err = codec.WithLock(ctx, f.lockPath, 0, func() error {
		// The lock helper creates missing directories. Check again in case the
		// directory changed between the first check and acquiring the lock.
		if err := f.checkParent(); err != nil {
			return err
		}
		ran = true
		return fn()
	})
	return ran, err
}

// lockRetryMax is short because a holder keeps the lock for one flush, a few milliseconds.
const lockRetryMax = time.Millisecond

// withLock is tryLock waiting on ctx alone, or [codec.LockWait] when ctx has no deadline. It
// polls faster than [codec.WithLock], so a waiting process starts sooner. It fails with
// errNotLocked when fn did not run.
func (f *storeFile) withLock(ctx context.Context, fn func() error) error {
	start := time.Now()
	ctx, cancel := withLockDeadline(ctx)
	defer cancel()
	for delay := 50 * time.Microsecond; ; delay = min(2*delay, lockRetryMax) {
		ran, err := f.tryLock(ctx, fn)
		if ran {
			return err
		}
		if _, held := errors.AsType[*codec.LockHeldError](err); !held {
			return fmt.Errorf("%w: %w", errNotLocked, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", errNotLocked, lockHeldError(ctx, f.lockPath, start))
		case <-time.After(delay):
		}
	}
}

// lockHeldError is a wait for the lock that began at start and ended with ctx.
func lockHeldError(ctx context.Context, lockPath string, start time.Time) error {
	return errors.Join(&codec.LockHeldError{Path: lockPath, Wait: time.Since(start)}, ctx.Err())
}

// withLockDeadline gives ctx the deadline of a lock wait when it has none.
func withLockDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, codec.LockWait)
}

// makeParentDirs creates the file's directory, searchable by whoever may read the file, before
// [codec.WithLock] would create it with a mode of its own.
func (f *storeFile) makeParentDirs() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.parent.check(); err != nil {
		return err
	}
	dir := filepath.Dir(f.path)
	if f.parent.path == dir {
		return nil
	}
	if err := f.dir.checkRoot(); err != nil {
		return err
	}
	perm := f.prefix.Perm
	if err := makeDirs(dir, f.parent.path, perm|(perm&0o444)>>2); err != nil {
		return err
	}
	if err := f.dir.checkRoot(); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	f.parent = directory{path: dir, info: info}
	return nil
}

func (f *storeFile) checkParent() error {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.parent.check()
}

// commit saves the changes in b. The caller holds the file lock and has refreshed under it.
func (f *storeFile) commit(ctx context.Context, b *batch) error {
	if b.changes == 0 {
		return nil
	}
	err := f.prepareAppend(ctx, b.compact)
	if err == nil {
		err = f.appendBatch(ctx, b)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", f.path, err)
	}
	return nil
}

// prepareAppend creates a file that has no header, and compacts one that is due it.
func (f *storeFile) prepareAppend(ctx context.Context, compact bool) error {
	f.mu.RLock()
	state, notWritable := f.snapshot.state, f.snapshot.notWritable
	f.mu.RUnlock()
	if notWritable != nil {
		return notWritable
	}
	switch state {
	case fileUnread:
		return errNotRead
	case fileMissing, fileEmpty:
		return f.create()
	case fileStarted:
	}
	if compact {
		return f.compact(ctx)
	}
	return nil
}

// readWholeFile reads the file for a caller that may replace it and holds the file lock.
// Lines that do not read are in the result's lineErrors.
func (f *storeFile) readWholeFile() (*wholeFile, error) {
	whole := &wholeFile{snapshot{path: f.path, holds: f.prefix.Holds}}
	if err := whole.readAll(); err != nil && !isLineError(err) {
		return nil, err
	}
	return whole, nil
}

// create writes the header of a file that is missing or empty.
func (f *storeFile) create() (err error) {
	whole, err := f.readWholeFile()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, whole.reset()) }()
	if whole.state == fileStarted {
		return errors.New("another program created the file during the save")
	}
	return f.replace(whole, nil)
}

// compact rewrites the file with one line for each record. A failure that leaves the file as
// it was is only logged, since the save that wanted the compaction can still go through.
func (f *storeFile) compact(ctx context.Context) (err error) {
	whole, err := f.readWholeFile()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, whole.reset()) }()
	if err := whole.lineErrors(); err != nil {
		return err
	}
	err = f.replace(whole, whole.table.merged(&table{}))
	if errors.Is(err, errNotReplaced) {
		f.logger.WarnContext(ctx, "store not compacted", slog.String("path", f.path), slog.Any("error", err))
		return nil
	}
	if err == nil && whole.tail != tailEmpty {
		f.logDropped(ctx, whole.end)
	}
	return err
}

// logDropped reports a save cut off at end. It belonged to another writer, so no caller here
// can be told.
func (f *storeFile) logDropped(ctx context.Context, end int64) {
	f.logger.WarnContext(ctx, "dropped a save no writer finished",
		slog.String("path", f.path), slog.Int64("offset", end))
}

// checkAppend says why a save may not follow the last finished one. Another goroutine's read
// can have changed the snapshot since the batch began. The caller holds mu.
func (f *storeFile) checkAppend() error {
	if err := f.checkRead(); err != nil {
		return err
	}
	if f.snapshot.state != fileStarted {
		return errors.New("the file was emptied during the save")
	}
	if f.snapshot.tail == tailNeedsNewline {
		return errors.New("the last save still needs its newline")
	}
	return f.snapshot.lineErrors()
}

// appendBatch adds the lines of b to the file, in place of any save no writer finished.
func (f *storeFile) appendBatch(ctx context.Context, b *batch) error {
	f.mu.RLock()
	err := f.checkAppend()
	file, end, tail := f.snapshot.file, f.snapshot.end, f.snapshot.tail
	f.mu.RUnlock()
	if err != nil {
		return err
	}
	if tail == tailUnfinished {
		if err := file.Truncate(end); err != nil {
			return err
		}
		f.logDropped(ctx, end)
	}
	data := encodeFlush(b.bodies, end)
	if err := f.write(file, data, end); err != nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		return errors.Join(err, file.Truncate(end), file.Sync(), f.snapshot.reset())
	}
	return f.recordAppend(file, data, end)
}

// writeThenSync gives a save its last newline after the flush. A reader takes a flush without
// one as not made yet, so it never returns a save that is then taken back.
func (f *storeFile) writeThenSync(file *os.File, data []byte, at int64) error {
	last := len(data) - 1
	if _, err := file.WriteAt(data[:last], at); err != nil {
		return err
	}
	return f.syncThenEnd(file, at+int64(last))
}

// syncThenEnd flushes the file, then writes the newline that finishes a save.
func (f *storeFile) syncThenEnd(file *os.File, at int64) error {
	if err := f.sync(file); err != nil {
		return err
	}
	_, err := file.WriteAt([]byte{'\n'}, at)
	return err
}

// recordAppend adds saved bytes to the snapshot without reading them back. It fails when the
// path stopped naming file, since the save then went to a file nobody will open again.
func (f *storeFile) recordAppend(file *os.File, data []byte, at int64) error {
	info, err := os.Stat(f.path)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.snapshot.file != file || !os.SameFile(info, f.snapshot.info) {
		return errors.New("the file was replaced during the save")
	}
	if f.snapshot.end != at {
		return nil // a reader has already read the save
	}
	f.snapshot.info = info
	return f.snapshot.ingest(data)
}

// replace writes the file anew with one line for each of records.
//
// Anything whole lacks is lost, so it must be read under the lock still held. The shared
// snapshot is not enough: any goroutine's failed read empties it.
func (f *storeFile) replace(whole *wholeFile, records []record) error {
	if err := whole.checkReplace(); err != nil {
		return fmt.Errorf("refused to replace the file: %w", err)
	}
	perm := f.prefix.Perm
	if whole.state != fileMissing {
		perm = whole.info.Mode().Perm()
	}
	data, err := json.Marshal(newHeader(f.prefix.Holds))
	if err != nil {
		return err
	}
	var body []byte
	for i := range records {
		if body, err = appendBody(body[:0], records[i:i+1]); err != nil {
			return err
		}
		data = appendLine(append(data, '\n'), nil, body)
	}
	if err := replaceContents(f.path, data, perm); err != nil {
		return err
	}
	return f.readAll()
}

// replaceContents makes data the whole of path. A crash leaves what was there or all of data.
func replaceContents(path string, data []byte, perm fs.FileMode) error {
	// lines.Rewrite flushes its data but not its rename, so it fills a file beside this one.
	// The next call replaces what a crash leaves there.
	next := path + ".next"
	if err := lines.Rewrite(next, [][]byte{data}, perm); err != nil {
		return errors.Join(errNotReplaced, err)
	}
	return replaceFile(next, path)
}

// makeDirs creates only the part of the path missing at open.
func makeDirs(dir, existing string, perm fs.FileMode) error {
	if dir == existing {
		return nil
	}
	if err := makeDirs(filepath.Dir(dir), existing, perm); err != nil {
		return err
	}
	return makeDir(dir, perm)
}
