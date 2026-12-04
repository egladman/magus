package budget

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Lease is the slots one step borrowed from a [Limiter], whether a machine claim is held
// beneath them, and the limiter they go back to. The zero Lease holds nothing. A copy
// takes no slots, and only the release handed out with it gives them back. A slot is
// fungible, so no error drops one.
type Lease struct {
	limiter      *Limiter
	slots        int
	machineClaim bool
	// hold is the step's slot-watch record, shared by every share Split cuts.
	hold *slotHold
	// outcome is where the release records the step's error, shared with the shares.
	outcome *leaseOutcome
}

// leaseOutcome is how a lease ended: the error its release was handed, nil for a body
// that finished.
type leaseOutcome struct {
	once sync.Once
	mu   sync.Mutex
	err  error
	done bool
}

func (o *leaseOutcome) record(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.err = err
	o.done = true
}

// result reports whether the release has run and the error it recorded.
func (o *leaseOutcome) result() (done bool, err error) {
	if o == nil {
		return false, nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.done, o.err
}

// lease takes n slots for the work named label. Its release hands every slot back and
// records its error as the outcome. The release is idempotent, so a deferred call beside
// an early one releases once.
func (l *Limiter) lease(ctx context.Context, n int, label string, machineClaim bool) (Lease, func(error), error) {
	if n < 1 {
		return Lease{}, nil, &SlotCountError{Slots: n}
	}
	hold, err := l.acquireWatched(ctx, n, label)
	if err != nil {
		return Lease{}, nil, err
	}
	s := Lease{limiter: l, slots: n, machineClaim: machineClaim, hold: hold, outcome: &leaseOutcome{}}
	done := func(err error) {
		s.outcome.once.Do(func() {
			s.outcome.record(err)
			// Retire the hold before the slots go back, so a peer waking on them never reads a
			// record that occupies nothing.
			hold.done()
			l.ReleaseN(n)
		})
	}
	return s, done, nil
}

// Slots reports how many limiter slots the lease holds, 0 for the zero Lease.
func (s Lease) Slots() int { return s.slots }

// Split divides the lease's slots into k shares that sum to them, the remainder going to
// the first shares. With k above the slots the last shares hold 0. It takes nothing from
// the pool and never blocks. A share has no release: the lease's covers it. A share may be
// split again. A k below 1 returns no shares.
func (s Lease) Split(k int) []Lease {
	if k < 1 {
		return nil
	}
	shares := make([]Lease, k)
	each, rest := s.slots/k, s.slots%k
	for i := range shares {
		shares[i] = s
		shares[i].slots = each
		if i < rest {
			shares[i].slots++
		}
	}
	return shares
}

// Lend hands every slot back, runs fn on ctx carrying no lease, and retakes the same
// width. It returns fn's error joined with the retake's. It holds nothing while fn runs
// or while it waits, so it cannot deadlock on its own holder (MGS3013). The retake ignores
// ctx's cancellation so the caller always returns holding its slots.
func (s Lease) Lend(ctx context.Context, fn func(context.Context) error) (err error) {
	if s.limiter == nil || s.slots < 1 {
		return fn(WithLease(ctx, Lease{}))
	}
	// A watch that still counted the lent slots would read a pool with room as full.
	defer s.hold.yield()()
	s.limiter.ReleaseN(s.slots)
	defer func() { err = errors.Join(err, s.retake(ctx, s.slots, "taking back lent slots")) }()
	return fn(WithLease(ctx, Lease{}))
}

// Reseat hands every slot back, takes n, runs fn on ctx carrying a lease of n, then
// retakes the lease's own width. It returns fn's error joined with the retake's. An n
// below 1, a lease from no limiter, or a failed take is an error, and fn does not run.
// Only the retake ignores cancellation.
func (s Lease) Reseat(ctx context.Context, n int, fn func(context.Context) error) (err error) {
	if n < 1 {
		return &SlotCountError{Slots: n}
	}
	if s.limiter == nil {
		return errors.New("budget: cannot reseat a lease taken from no limiter")
	}
	defer s.hold.yield()()
	s.limiter.ReleaseN(s.slots)
	defer func() {
		if s.slots > 0 {
			err = errors.Join(err, s.retake(ctx, s.slots, "retaking slots after a reseat"))
		}
	}()
	hold, err := s.limiter.acquireWatched(ctx, n, fmt.Sprintf("%s (reseated to %d)", s.hold.name(), n))
	if err != nil {
		return err
	}
	defer func() {
		hold.done()
		s.limiter.ReleaseN(n)
	}()
	inner := Lease{limiter: s.limiter, slots: n, machineClaim: s.machineClaim, hold: hold, outcome: s.outcome}
	return fn(WithLease(ctx, inner))
}

// retake takes back n slots the lease handed out. The watch sees it as a waiter, so a
// pool wedged with only retakers queued still reads as wedged. No refusal ends it; ending
// the other waiters frees the slots.
func (s Lease) retake(ctx context.Context, n int, why string) error {
	if w := s.limiter.watch; w != nil {
		waiter := w.beginWait(fmt.Sprintf("%s (%s)", s.hold.name(), why), n, func() {})
		defer func() { _ = w.endWait(waiter) }()
	}
	return s.limiter.AcquireN(context.WithoutCancel(ctx), n)
}

type leaseKey struct{}

// WithLease returns ctx carrying s, replacing any lease it carried. Its seat agrees with
// s, so [SlotsHeld], [MachineClaimHeld] and [MarkWaiting] read the lease.
func WithLease(ctx context.Context, s Lease) context.Context {
	ctx = seat{slots: s.slots, machineClaim: s.machineClaim, hold: s.hold}.on(ctx)
	return context.WithValue(ctx, leaseKey{}, s)
}

// LeaseFromContext returns the lease ctx carries, the zero Lease if it carries none.
func LeaseFromContext(ctx context.Context) Lease {
	s, _ := ctx.Value(leaseKey{}).(Lease)
	return s
}
