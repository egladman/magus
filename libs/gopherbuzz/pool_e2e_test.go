//go:build e2e

package buzz

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

type pooledSessionSuite struct {
	suite.Suite
	ctx    context.Context
	pool   *Pool
	opened atomic.Int32
	calls  int
}

func TestPooledSessionSuite(t *testing.T) {
	suite.Run(t, new(pooledSessionSuite))
}

func (s *pooledSessionSuite) SetupTest() {
	s.ctx = context.Background()
	s.opened.Store(0)
	s.calls = 0
	s.pool = newPool(func(ctx context.Context) (*WorkerSession, error) {
		s.opened.Add(1)
		sess := NewSession(ctx, WithCollection())
		if err := sess.Exec(ctx, longSessionProgram); err != nil {
			return nil, err
		}
		churn := func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
			s.calls++
			return sess.CallValue(ctx, sess.GetGlobal("churn"), []vm.Value{vm.IntValue(int64(s.calls))})
		}
		return &WorkerSession{Session: sess, Targets: map[string]vm.Callable{"churn": churn}}, nil
	}, nil, 1)
	s.T().Cleanup(func() { _ = s.pool.Close() })
}

func (s *pooledSessionSuite) run(times int) {
	for range times {
		s.Require().NoError(<-s.pool.Submit(s.ctx, "churn", nil))
	}
}

// A pool keeps one worker's session across every target it runs, so the session
// has to free each run's values.
func (s *pooledSessionSuite) TestAPooledSessionFreesEachRunsValues() {
	s.run(200)
	objectsBefore, heapBefore := stillHeld()

	s.run(longSessionCalls)

	objectsAfter, heapAfter := stillHeld()
	s.EqualValues(1, s.opened.Load(), "the pool opened a second session")
	// The two samples can sit anywhere between two collections.
	s.Less(objectsAfter-objectsBefore, vm.CollectFloor+500, "live objects grew with the number of runs")
	if !vm.PoisonsFreedSlots {
		s.Less(heapAfter-heapBefore, int64(1<<20), "Go's heap grew with the number of runs")
	}
}
