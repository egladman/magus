package recordlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"sync/atomic"

	"github.com/egladman/magus/libs/codec/json"
)

// Put saves records together, each replacing the one with its key. A record equal to the
// stored one writes nothing. Fields the stored record has and T does not declare are kept.
//
// It refuses to replace a stored record that does not decode as T. [Store.Delete] removes one.
func (s *Store[T]) Put(ctx context.Context, records ...T) error {
	return s.RunTransaction(ctx, func(_ context.Context, tx *Tx[T]) error { return tx.Put(records...) })
}

// Update changes the record with this key and saves it, or fails with [ErrNotFound]. When fn
// fails, nothing is saved and its error comes back as it is. No other writer can change the
// record between what fn is given and what is saved.
//
// To change a record or create it, call Get and Put in [Store.RunTransaction].
func (s *Store[T]) Update(ctx context.Context, key string, fn func(*T) error) error {
	return s.RunTransaction(ctx, func(_ context.Context, tx *Tx[T]) error { return tx.Update(key, fn) })
}

// Delete removes the record with this key, or fails with [ErrNotFound].
func (s *Store[T]) Delete(ctx context.Context, key string) error {
	return s.RunTransaction(ctx, func(_ context.Context, tx *Tx[T]) error { return tx.Delete(key) })
}

// RunTransaction runs fn holding the file lock, then saves all its changes as one line. When
// fn fails or panics it saves none.
//
// ctx bounds the wait for the lock, 10 seconds without a deadline. Pass on the context fn is
// given: with it, another write to this file fails with [ErrInTransaction].
func (s *Store[T]) RunTransaction(ctx context.Context, fn func(ctx context.Context, tx *Tx[T]) error) error {
	txCtx, err := s.file.markInTransaction(ctx)
	if err != nil {
		return err
	}
	return s.file.save(ctx, func(b *batch) error { return s.addToBatch(txCtx, b, fn) })
}

// txFilesKey is the context key of the files a call is in a transaction on.
type txFilesKey struct{}

// markInTransaction is ctx for use in a transaction on this file. It fails when ctx is already
// in one.
func (f *storeFile) markInTransaction(ctx context.Context) (context.Context, error) {
	paths, _ := ctx.Value(txFilesKey{}).([]string)
	if slices.Contains(paths, f.path) {
		return nil, fmt.Errorf("%s: %w", f.path, ErrInTransaction)
	}
	return context.WithValue(ctx, txFilesKey{}, append(slices.Clone(paths), f.path)), nil
}

// startFunction counts a transaction's function as running, unless the store is closing.
func (f *storeFile) startFunction() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closing {
		return fmt.Errorf("write %s: %w", f.path, fs.ErrClosed)
	}
	f.running++
	return nil
}

func (f *storeFile) endFunction() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running--
}

// addToBatch runs one transaction and adds its line to b.
func (s *Store[T]) addToBatch(ctx context.Context, b *batch, fn func(context.Context, *Tx[T]) error) error {
	if err := s.file.startFunction(); err != nil {
		return err
	}
	defer s.file.endFunction()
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
		if r.kind == recordEmptied {
			continue
		}
		differs, err := tx.changesStored(r)
		if err != nil {
			return err
		}
		if differs {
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

// Load is [Store.Load] with this transaction's changes made. A missing file gives no records
// and no error, since the transaction is what creates it.
func (tx *Tx[T]) Load() ([]T, error) {
	if tx.done.Load() {
		return nil, ErrTxDone
	}
	saved, err := tx.store.file.records()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("load %s: %w", tx.store.file.path, err)
	}
	base := table{records: saved}
	base = table{records: base.merged(tx.earlier)}
	return tx.store.decodeRecords(base.merged(&tx.changes))
}

// Get is [Store.Get] with this transaction's changes made.
func (tx *Tx[T]) Get(key string) (T, error) {
	var zero T
	if tx.done.Load() {
		return zero, ErrTxDone
	}
	r, found, err := tx.current(key)
	if err != nil {
		return zero, err
	}
	if !found {
		return zero, tx.store.file.notFoundError(key)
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
func (tx *Tx[T]) Update(key string, fn func(*T) error) error {
	v, err := tx.Get(key)
	if err != nil {
		return err
	}
	if err := fn(&v); err != nil {
		return err
	}
	if got := tx.store.key(v); got != key {
		return tx.fail(fmt.Errorf("update %s from %q to %q: %w", tx.store.file.path, key, got, ErrKeyChanged))
	}
	return tx.put(key, v)
}

// Delete is [Store.Delete] in this transaction.
func (tx *Tx[T]) Delete(key string) error {
	if tx.done.Load() {
		return ErrTxDone
	}
	_, found, err := tx.current(key)
	if err != nil {
		return err
	}
	if !found {
		return tx.store.file.notFoundError(key)
	}
	tx.changes.set(record{kind: recordDeleted, key: key})
	return nil
}

func (tx *Tx[T]) put(key string, v T) error {
	raw, err := tx.encode(key, v)
	if err != nil {
		return tx.fail(fmt.Errorf("put %q in %s: %w", key, tx.store.file.path, err))
	}
	tx.changes.set(record{kind: recordPut, key: key, raw: raw})
	return nil
}

// encode is the JSON of v, with the stored record's fields that T does not declare.
func (tx *Tx[T]) encode(key string, v T) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	stored, found, err := tx.current(key)
	if err != nil {
		return nil, err
	}
	if !found || bytes.Equal(raw, stored.raw) {
		return raw, nil
	}
	if _, err := tx.store.decode(stored); err != nil {
		return nil, fmt.Errorf("the stored record does not decode, and Delete removes it: %w", err)
	}
	return keepUnknown(v, raw, stored.raw)
}

func (tx *Tx[T]) fail(err error) error {
	tx.err = errors.Join(tx.err, err)
	return err
}

// current finds key's record with this transaction's changes made.
func (tx *Tx[T]) current(key string) (r record, found bool, err error) {
	if r, ok := tx.changes.find(key); ok {
		return r, r.kind == recordPut, nil
	}
	return tx.stored(key)
}

// stored is current without this transaction's changes.
func (tx *Tx[T]) stored(key string) (r record, found bool, err error) {
	if r, ok := tx.earlier.find(key); ok {
		return r, r.kind == recordPut, nil
	}
	r, found, err = tx.store.file.record(key)
	if err != nil {
		return record{}, false, fmt.Errorf("read %q in %s: %w", key, tx.store.file.path, err)
	}
	return r, found, nil
}

// changesStored reports whether saving r would change what is stored.
func (tx *Tx[T]) changesStored(r record) (bool, error) {
	stored, found, err := tx.stored(r.key)
	if err != nil {
		return false, err
	}
	if r.kind == recordDeleted {
		return found, nil
	}
	return !found || !bytes.Equal(stored.raw, r.raw), nil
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
