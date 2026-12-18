package cache

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/types"
)

// upstreamWaits lists the steps blocked on an upstream right now. The scheduler's log
// lines say the same thing once and then fall silent; this is what a watchdog can read
// when the run stops moving.
type upstreamWaits struct {
	mu   sync.Mutex
	open map[waitPair]time.Time
}

type waitPair struct{ waiter, upstream types.TargetRef }

// begin records that waiter is blocked on upstream and returns the call that ends the
// wait. A nil receiver records nothing.
func (w *upstreamWaits) begin(waiter, upstream types.TargetRef) func() {
	if w == nil {
		return func() {}
	}
	pair := waitPair{waiter: waiter, upstream: upstream}
	w.mu.Lock()
	if w.open == nil {
		w.open = make(map[waitPair]time.Time)
	}
	w.open[pair] = time.Now()
	w.mu.Unlock()
	return func() {
		w.mu.Lock()
		delete(w.open, pair)
		w.mu.Unlock()
	}
}

func (w *upstreamWaits) list(now time.Time) []string {
	w.mu.Lock()
	pairs := make([]waitPair, 0, len(w.open))
	since := make(map[waitPair]time.Time, len(w.open))
	for p, t := range w.open {
		pairs = append(pairs, p)
		since[p] = t
	}
	w.mu.Unlock()

	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, fmt.Sprintf("%s is waiting for %s (%s so far)",
			displayNodeLabel(p.waiter), displayNodeLabel(p.upstream), now.Sub(since[p]).Round(time.Second)))
	}
	slices.SortFunc(out, strings.Compare)
	return out
}

// WaitingSteps names every step of this process blocked on an upstream of its batch,
// as "step is waiting for upstream (elapsed so far)", sorted. It sees only upstream
// waits, not a step blocked on a claimed target run or a limiter seat. A nil Cache
// reports nothing.
func (c *Cache) WaitingSteps() []string {
	if c == nil {
		return nil
	}
	return c.upstreamWaits.list(time.Now())
}
