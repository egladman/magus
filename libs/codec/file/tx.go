package file

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egladman/magus/libs/codec"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
)

// MissingOption says what [Store.Update], [Store.Delete] and their [Tx] forms do about a key
// with no record.
type MissingOption func(*missingOptions)

type missingOptions struct{ allow bool }

// AllowMissing accepts a key with no record: an Update's function gets the zero T to fill
// in, and a Delete changes nothing. Without it both fail with [ErrMissing].
func AllowMissing() MissingOption { return func(o *missingOptions) { o.allow = true } }

func missingAllowed(opts []MissingOption) bool {
	var o missingOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o.allow
}

// Put saves records together, each replacing the one with its key. A record equal to the
// stored one writes nothing. Fields the stored record has and T does not declare are kept.
//
// It refuses to replace a stored record that does not decode as T. [Store.Delete] removes one.
func (s *Store[T]) Put(ctx context.Context, records ...T) error {
	return s.RunTransaction(ctx, func(_ context.Context, tx *Tx[T]) error { return tx.Put(records...) })
}

// Update changes the record named key with fn and saves it. When fn fails, nothing is saved
// and its error comes back as it is. No other change lands between what fn is given and what
// is saved.
func (s *Store[T]) Update(ctx context.Context, key string, fn func(*T) error, opts ...MissingOption) error {
	return s.RunTransaction(ctx, func(_ context.Context, tx *Tx[T]) error { return tx.Update(key, fn, opts...) })
}

// Delete removes the record named key.
func (s *Store[T]) Delete(ctx context.Context, key string, opts ...MissingOption) error {
	return s.RunTransaction(ctx, func(_ context.Context, tx *Tx[T]) error { return tx.Delete(key, opts...) })
}

// RunTransaction runs fn holding the file lock, then saves all its changes as one line. When
// fn fails or panics it saves none.
//
// ctx bounds the wait for the lock, 10 seconds without a deadline. Pass on the context fn is
// given: with it, another write to this file fails with [ErrNested].
func (s *Store[T]) RunTransaction(ctx context.Context, fn func(ctx context.Context, tx *Tx[T]) error) error {
	inner, err := s.enter(ctx)
	if err != nil {
		return err
	}
	stage := func(b *batch) error { return s.stage(inner, b, fn) }
	ctx, cancel := boundWait(ctx)
	defer cancel()
	w, first := s.writers.join()
	if first {
		return s.lead(ctx, stage)
	}
	b, err := s.writers.wait(ctx, w, s.lockPath)
	if err != nil {
		return err
	}
	if b == nil {
		return s.lead(ctx, stage)
	}
	if err := w.follow(b, stage); err != nil {
		return err
	}
	<-b.done
	return b.err
}

// openFiles keys the paths a context is in a transaction on.
type openFiles struct{}

// enter is ctx for use in a transaction on this file, and fails when ctx is already in one.
func (s *Store[T]) enter(ctx context.Context) (context.Context, error) {
	open, _ := ctx.Value(openFiles{}).([]string)
	if slices.Contains(open, s.path) {
		return ctx, fmt.Errorf("%s: %w", s.path, ErrNested)
	}
	return context.WithValue(ctx, openFiles{}, append(slices.Clone(open), s.path)), nil
}

// queue is the goroutines waiting to write. The one leading holds the file lock and saves
// the changes of all the others with one flush.
type queue struct {
	mu      sync.Mutex
	leading bool
	waiting []*writer
}

// writer is a goroutine in the queue. Its turn is a batch to add to, or nil to lead.
type writer struct {
	turn   chan *batch
	staged chan struct{}
}

// join leads when nobody does, and waits in the queue otherwise.
func (q *queue) join() (w *writer, first bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	w = &writer{turn: make(chan *batch, 1), staged: make(chan struct{}, 1)}
	if !q.leading {
		q.leading = true
		return w, true
	}
	q.waiting = append(q.waiting, w)
	return w, false
}

// wait returns w's turn, or an error when ctx ends before it comes.
func (q *queue) wait(ctx context.Context, w *writer, lockPath string) (*batch, error) {
	start := time.Now()
	select {
	case b := <-w.turn:
		return b, nil
	case <-ctx.Done():
	}
	q.mu.Lock()
	i := slices.Index(q.waiting, w)
	if i >= 0 {
		q.waiting = slices.Delete(q.waiting, i, i+1)
	}
	q.mu.Unlock()
	if i < 0 {
		return <-w.turn, nil
	}
	return nil, errors.Join(&codec.LockHeldError{Path: lockPath, Wait: time.Since(start)}, ctx.Err())
}

// takeAll empties the queue. A goroutine that joins later waits for the next flush.
func (q *queue) takeAll() []*writer {
	q.mu.Lock()
	defer q.mu.Unlock()
	all := q.waiting
	q.waiting = nil
	return all
}

// pass makes the next in the queue lead.
func (q *queue) pass() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		q.leading = false
		return
	}
	next := q.waiting[0]
	q.waiting = slices.Delete(q.waiting, 0, 1)
	next.turn <- nil
}

// follow adds this goroutine's transaction to b, and tells the leader even if it panics.
func (w *writer) follow(b *batch, stage func(*batch) error) error {
	defer func() { w.staged <- struct{}{} }()
	return stage(b)
}

// lead waits until the caller leads, adding nothing to a batch it is offered.
func (q *queue) lead(ctx context.Context, lockPath string) error {
	for {
		w, first := q.join()
		if first {
			return nil
		}
		b, err := q.wait(ctx, w, lockPath)
		if err != nil || b == nil {
			return err
		}
		w.staged <- struct{}{}
	}
}

// whileLeading runs fn under the file lock, then makes the next in the queue lead.
func (s *Store[T]) whileLeading(ctx context.Context, fn func() error) error {
	defer s.writers.pass()
	s.writing.Lock()
	defer s.writing.Unlock()
	return s.withLock(ctx, fn)
}

// lead saves this goroutine's transaction and those waiting behind it. When its own fails,
// the next in the queue leads.
func (s *Store[T]) lead(ctx context.Context, stage func(*batch) error) error {
	return s.whileLeading(ctx, func() error {
		b, err := s.begin()
		if err != nil {
			return err
		}
		if err := stage(b); err != nil {
			return err
		}
		defer close(b.done)
		for _, w := range s.writers.takeAll() {
			w.turn <- b
			<-w.staged
		}
		if b.changes == 0 {
			b.err = nil
		} else {
			b.err = s.commit(ctx, b)
		}
		return b.err
	})
}

// errNotSaved is a batch's error until its save ends, so a leader that dies tells the others.
var errNotSaved = errors.New("the save did not finish")

// batch is the changes one flush saves, a body for each transaction. err is how that went,
// once done is closed.
type batch struct {
	bodies  [][]byte
	changes int
	table   table
	// compact says the file is due a compaction, and that all of it has just been read.
	compact bool
	done    chan struct{}
	err     error
}

// begin starts a batch on the file as it is. The caller holds the file lock.
func (s *Store[T]) begin() (*batch, error) {
	err := s.refresh(true)
	s.mu.RLock()
	due := s.view.end > s.compactFloor && lines.CompactDue(s.view.changes, len(s.view.table.at))
	s.mu.RUnlock()
	if err == nil && due {
		// A refresh trusts the lines it read before. A compaction must not, or it would hide
		// damage done to one since.
		err = s.reread()
	}
	if errors.Is(err, ErrDamaged) {
		err = fmt.Errorf("refused until Store.Repair sets the damaged lines aside: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("write %s: %w", s.path, err)
	}
	return &batch{compact: due, done: make(chan struct{}), err: errNotSaved}, nil
}

// startFunction counts a transaction's function as running, unless the store is closing.
func (s *Store[T]) startFunction() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return fmt.Errorf("write %s: %w", s.path, ErrClosed)
	}
	s.running++
	return nil
}

func (s *Store[T]) endFunction() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
}

// stage runs one transaction and adds its line to b.
func (s *Store[T]) stage(ctx context.Context, b *batch, fn func(context.Context, *Tx[T]) error) error {
	if err := s.startFunction(); err != nil {
		return err
	}
	defer s.endFunction()
	tx := &Tx[T]{store: s, earlier: &b.table}
	defer tx.done.Store(true)
	if err := fn(ctx, tx); err != nil {
		return err
	}
	if tx.err != nil {
		return tx.err
	}
	var changes []record
	for _, r := range tx.changes.records {
		if !r.dead && !bytes.Equal(tx.stored(r.key).raw, r.raw) {
			changes = append(changes, r)
		}
	}
	if len(changes) == 0 {
		return nil
	}
	body, err := appendBody(nil, changes)
	if err != nil {
		return err
	}
	b.bodies = append(b.bodies, body)
	b.changes += len(changes)
	for _, r := range changes {
		b.table.set(r)
	}
	return nil
}

// Tx is one transaction. Its reads include its own changes. Only the goroutine running the
// function it was given to may use it, and it fails with [ErrTxDone] once that returns.
type Tx[T any] struct {
	store   *Store[T]
	earlier *table
	changes table
	done    atomic.Bool
	// err fails the transaction even when the function drops it, so a save is never part of
	// what was asked.
	err error
}

// Load is [Store.Load] with this transaction's changes made.
func (tx *Tx[T]) Load() ([]T, error) {
	if tx.done.Load() {
		return nil, ErrTxDone
	}
	tx.store.mu.RLock()
	base := table{records: tx.store.view.table.merged(tx.earlier)}
	tx.store.mu.RUnlock()
	return tx.store.decodeAll(base.merged(&tx.changes))
}

// Get is [Store.Get] with this transaction's changes made.
func (tx *Tx[T]) Get(key string) (T, error) {
	var zero T
	if tx.done.Load() {
		return zero, ErrTxDone
	}
	r := tx.current(key)
	if r.raw == nil {
		return zero, tx.store.missing(key)
	}
	return tx.store.decode(r)
}

// Put is [Store.Put] in this transaction.
func (tx *Tx[T]) Put(records ...T) error {
	if tx.done.Load() {
		return ErrTxDone
	}
	for _, v := range records {
		if err := tx.put(tx.store.key(v), v); err != nil {
			return err
		}
	}
	return nil
}

// Update is [Store.Update] in this transaction.
func (tx *Tx[T]) Update(key string, fn func(*T) error, opts ...MissingOption) error {
	v, err := tx.Get(key)
	if err != nil && (!errors.Is(err, ErrMissing) || !missingAllowed(opts)) {
		return err
	}
	if err := fn(&v); err != nil {
		return err
	}
	if got := tx.store.key(v); got != key {
		return tx.fail(fmt.Errorf("update %s from %q to %q: %w", tx.store.path, key, got, ErrKeyChanged))
	}
	return tx.put(key, v)
}

// Delete is [Store.Delete] in this transaction.
func (tx *Tx[T]) Delete(key string, opts ...MissingOption) error {
	if tx.done.Load() {
		return ErrTxDone
	}
	if tx.current(key).raw != nil {
		tx.changes.set(record{key: key})
		return nil
	}
	if missingAllowed(opts) {
		return nil
	}
	return tx.store.missing(key)
}

func (tx *Tx[T]) put(key string, v T) error {
	raw, err := json.Marshal(v)
	if stored := tx.current(key); err == nil && stored.raw != nil && !bytes.Equal(raw, stored.raw) {
		if _, err := tx.store.decode(stored); err != nil {
			return tx.fail(fmt.Errorf("put %q in %s: the stored record does not decode, and Delete removes it: %w",
				key, tx.store.path, err))
		}
		raw, err = keepUnknown(v, raw, stored.raw)
	}
	if err != nil {
		return tx.fail(fmt.Errorf("put %q in %s: %w", key, tx.store.path, err))
	}
	tx.changes.set(record{key: key, raw: raw})
	return nil
}

func (tx *Tx[T]) fail(err error) error {
	tx.err = errors.Join(tx.err, err)
	return err
}

// current is key's record with this transaction's changes made. It has no raw bytes when
// there is none.
func (tx *Tx[T]) current(key string) record {
	if r, ok := tx.changes.find(key); ok {
		return r
	}
	return tx.stored(key)
}

// stored is current without this transaction's changes.
func (tx *Tx[T]) stored(key string) record {
	if r, ok := tx.earlier.find(key); ok {
		return r
	}
	tx.store.mu.RLock()
	defer tx.store.mu.RUnlock()
	r, _ := tx.store.view.table.find(key)
	return r
}

var marshaler = reflect.TypeFor[interface{ MarshalJSON() ([]byte, error) }]()

// keepUnknown adds to raw, the encoding of v, the fields of stored that T does not declare.
// A newer program wrote those. A type with its own MarshalJSON decides for itself.
func keepUnknown[T any](v T, raw, stored []byte) ([]byte, error) {
	t := reflect.TypeFor[T]()
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || reflect.PointerTo(t).Implements(marshaler) {
		return raw, nil
	}
	unknown, err := json.UnmarshalWithUnknown(stored, new(T))
	if err != nil {
		return nil, fmt.Errorf("read the stored record's other fields: %w", err)
	}
	if len(unknown) == 0 {
		return raw, nil
	}
	return json.MarshalWithUnknown(v, unknown)
}
