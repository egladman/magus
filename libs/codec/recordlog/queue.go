package recordlog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/egladman/magus/libs/codec/json/lines"
)

// writeQueue is the goroutines waiting to write one file. The one leading holds the file lock
// and saves the changes of all the others with one flush.
type writeQueue struct {
	lockPath string

	mu      sync.Mutex
	leading bool
	waiting []*waiter
}

// waiter is a goroutine in the queue. It is told once, either to lead or to join a batch.
type waiter struct {
	lead chan struct{}
	join chan *batch
	// added is signalled once the waiter is done changing the batch it joined.
	added chan struct{}
}

// do waits for a turn. Then it calls lead, or it calls add with the batch of another goroutine
// and waits for that batch to be saved.
func (q *writeQueue) do(ctx context.Context, lead func() error, add func(*batch) error) error {
	start := time.Now()
	w := q.enter()
	select {
	case <-w.lead:
		return q.runLead(lead)
	case b := <-w.join:
		return w.addChanges(b, add)
	case <-ctx.Done():
	}
	if q.leave(w) {
		return lockHeldError(ctx, q.lockPath, start)
	}
	// Already chosen, and the others are waiting on this goroutine.
	select {
	case <-w.lead:
		return q.runLead(lead)
	case b := <-w.join:
		return w.addChanges(b, add)
	}
}

// enter adds a waiter to the queue, chosen to lead at once when nobody does.
func (q *writeQueue) enter() *waiter {
	q.mu.Lock()
	defer q.mu.Unlock()
	w := &waiter{lead: make(chan struct{}, 1), join: make(chan *batch, 1), added: make(chan struct{}, 1)}
	if q.leading {
		q.waiting = append(q.waiting, w)
		return w
	}
	q.leading = true
	w.lead <- struct{}{}
	return w
}

// leave takes w out of the queue, and reports false when w has already been chosen.
func (q *writeQueue) leave(w *waiter) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := slices.Index(q.waiting, w)
	if i < 0 {
		return false
	}
	q.waiting = slices.Delete(q.waiting, i, i+1)
	return true
}

// runLead calls lead, then makes the next in the queue lead.
func (q *writeQueue) runLead(lead func() error) error {
	defer q.chooseNext()
	return lead()
}

func (q *writeQueue) chooseNext() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		q.leading = false
		return
	}
	q.waiting[0].lead <- struct{}{}
	q.waiting = slices.Delete(q.waiting, 0, 1)
}

// addWaiting lets every goroutine in the queue add to b, one at a time. A goroutine that
// enters later waits for the next flush.
func (q *writeQueue) addWaiting(b *batch) {
	q.mu.Lock()
	waiting := q.waiting
	q.waiting = nil
	q.mu.Unlock()
	for _, w := range waiting {
		w.join <- b
		<-w.added
	}
}

// addChanges calls add with b, and waits for b to be saved.
func (w *waiter) addChanges(b *batch, add func(*batch) error) error {
	if err := w.signalAdded(b, add); err != nil {
		return err
	}
	<-b.done
	return b.err
}

// signalAdded calls add, and tells the leader when it returns or panics.
func (w *waiter) signalAdded(b *batch, add func(*batch) error) error {
	defer func() { w.added <- struct{}{} }()
	return add(b)
}

// batch is the changes one flush saves, a body for each transaction.
type batch struct {
	bodies  [][]byte
	changes int
	table   table
	// compact says the file is due a compaction, and that all of it has just been read.
	compact bool
	// err is how the save went, once done is closed. Until then it is ErrUnfinished, which is
	// what the others get from a leader that dies.
	err  error
	done chan struct{}
}

// save calls add with a batch and saves the batch, sharing the flush with other writers.
func (f *storeFile) save(ctx context.Context, add func(*batch) error) error {
	ctx, cancel := withLockDeadline(ctx)
	defer cancel()
	return f.writers.do(ctx, func() error {
		return f.withWriteLock(ctx, func() error { return f.saveBatch(ctx, add) })
	}, add)
}

// errJoined means a goroutine that must lead was offered a batch to join.
var errJoined = errors.New("joined another writer's batch")

// saveAlone waits to lead and calls fn under the file lock, joining no batch.
func (f *storeFile) saveAlone(ctx context.Context, fn func() error) error {
	ctx, cancel := withLockDeadline(ctx)
	defer cancel()
	for {
		err := f.writers.do(ctx, func() error { return f.withWriteLock(ctx, fn) },
			func(*batch) error { return errJoined })
		if !errors.Is(err, errJoined) {
			return err
		}
	}
}

// withWriteLock runs fn under the file lock, and makes close wait for it.
func (f *storeFile) withWriteLock(ctx context.Context, fn func() error) error {
	f.writing.Lock()
	defer f.writing.Unlock()
	return f.withLock(ctx, fn)
}

// saveBatch saves the changes add makes, with those of every goroutine in the queue. When add
// fails it saves nothing, and the next in the queue leads.
func (f *storeFile) saveBatch(ctx context.Context, add func(*batch) error) error {
	b, err := f.newBatch()
	if err != nil {
		return err
	}
	if err := add(b); err != nil {
		return err
	}
	defer close(b.done)
	f.writers.addWaiting(b)
	b.err = f.commit(ctx, b)
	return b.err
}

// newBatch starts a batch on the file as it is. The caller holds the file lock.
func (f *storeFile) newBatch() (*batch, error) {
	err := f.refreshLocked()
	due := f.compactDue()
	if err == nil && due {
		// A refresh trusts the lines it read before. A compaction must not, or it would hide
		// damage done to one since.
		err = f.readAll()
	}
	if errors.Is(err, ErrDamaged) && !errors.Is(err, ErrUnknownFormat) {
		err = fmt.Errorf("refused until Store.Repair removes the damaged lines: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("write %s: %w", f.path, err)
	}
	return &batch{compact: due, err: ErrUnfinished, done: make(chan struct{})}, nil
}

func (f *storeFile) compactDue() bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.snapshot.end > f.compactFloor && lines.CompactDue(f.snapshot.changes, len(f.snapshot.table.at))
}
