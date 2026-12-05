package budget

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type LeaseSuite struct{ suite.Suite }

func TestLease(t *testing.T) { suite.Run(t, new(LeaseSuite)) }

func (s *LeaseSuite) take(lim *Limiter, n int) (Lease, func(error)) {
	lease, done, err := lim.lease(s.T().Context(), n, ". build", false)
	s.Require().NoError(err)
	return lease, done
}

func shareSlots(shares []Lease) []int {
	out := make([]int, len(shares))
	for i, sh := range shares {
		out[i] = sh.Slots()
	}
	return out
}

func (s *LeaseSuite) TestSplitGivesTheRemainderToTheFirstShares() {
	lease, done := s.take(newTestLimiter(s.T(), 8), 5)
	defer done(nil)
	s.Equal([]int{3, 2}, shareSlots(lease.Split(2)))
}

func (s *LeaseSuite) TestSplitAboveTheGrantLeavesTheLastSharesEmpty() {
	lim := newTestLimiter(s.T(), 8)
	lease, done := s.take(lim, 3)
	defer done(nil)
	s.Equal([]int{1, 1, 1, 0, 0}, shareSlots(lease.Split(5)))
	s.Equal(3, lim.Snapshot().Running, "a split takes nothing from the pool")
}

func (s *LeaseSuite) TestSplitIntoOneIsTheWholeLease() {
	lease, done := s.take(newTestLimiter(s.T(), 8), 5)
	defer done(nil)
	s.Equal([]int{5}, shareSlots(lease.Split(1)))
}

func (s *LeaseSuite) TestSplitOfAShareSplitsItsSlots() {
	lease, done := s.take(newTestLimiter(s.T(), 8), 5)
	defer done(nil)
	first := lease.Split(2)[0]
	s.Equal([]int{2, 1}, shareSlots(first.Split(2)))
}

func (s *LeaseSuite) TestSplitBelowOneReturnsNoShares() {
	lease, done := s.take(newTestLimiter(s.T(), 8), 5)
	defer done(nil)
	s.Empty(lease.Split(0))
}

func (s *LeaseSuite) TestDoneReturnsEverySlotOnceAndRecordsTheError() {
	lim := newTestLimiter(s.T(), 4)
	_, done := s.take(lim, 3)
	s.Equal(3, lim.Snapshot().Running)
	failed := errors.New("compile failed")

	done(failed)
	done(nil)

	s.Equal(0, lim.Snapshot().Running)
	all, doneAll := s.take(lim, 4)
	defer doneAll(nil)
	s.Equal(4, all.Slots(), "a second Done must not free slots a peer took")
}

func (s *LeaseSuite) TestDoneRecordsTheOutcome() {
	lease, done := s.take(newTestLimiter(s.T(), 4), 1)
	finished, _ := lease.outcome.result()
	s.False(finished)
	failed := errors.New("compile failed")

	done(failed)

	finished, err := lease.outcome.result()
	s.True(finished)
	s.ErrorIs(err, failed)
}

func (s *LeaseSuite) TestLendRunsLeaselessAndRestoresTheWidth() {
	lim := newTestLimiter(s.T(), 4)
	lease, done := s.take(lim, 3)
	defer done(nil)
	failed := errors.New("member failed")

	err := lease.Lend(WithLease(s.T().Context(), lease), func(ctx context.Context) error {
		s.Equal(0, lim.Snapshot().Running)
		s.Equal(0, LeaseFromContext(ctx).Slots())
		s.Equal(0, SlotsHeld(ctx))
		return failed
	})

	s.ErrorIs(err, failed)
	s.Equal(3, lim.Snapshot().Running)
}

func (s *LeaseSuite) TestReseatRunsAtTheNewWidthAndRestoresTheOld() {
	lim := newTestLimiter(s.T(), 4)
	lease, done := s.take(lim, 1)
	defer done(nil)

	err := lease.Reseat(s.T().Context(), 3, func(ctx context.Context) error {
		s.Equal(3, lim.Snapshot().Running)
		s.Equal(3, LeaseFromContext(ctx).Slots())
		s.Equal(3, SlotsHeld(ctx))
		return nil
	})

	s.Require().NoError(err)
	s.Equal(1, lim.Snapshot().Running)
}

func (s *LeaseSuite) TestReseatRefusesACountBelowOne() {
	lease, done := s.take(newTestLimiter(s.T(), 4), 1)
	defer done(nil)
	ran := false

	err := lease.Reseat(s.T().Context(), 0, func(context.Context) error { ran = true; return nil })

	var count *SlotCountError
	s.Require().ErrorAs(err, &count)
	s.False(ran)
}

func (s *LeaseSuite) TestReseatAboveCapacityRestoresTheWidthWithoutRunning() {
	lim := newTestLimiter(s.T(), 4)
	lease, done := s.take(lim, 2)
	defer done(nil)
	ran := false

	err := lease.Reseat(s.T().Context(), 5, func(context.Context) error { ran = true; return nil })

	var capacity *CapacityError
	s.Require().ErrorAs(err, &capacity)
	s.False(ran)
	s.Equal(2, lim.Snapshot().Running)
}

func (s *LeaseSuite) TestReseatOfTheZeroLeaseIsRefused() {
	s.Require().Error(Lease{}.Reseat(s.T().Context(), 1, func(context.Context) error { return nil }))
}

func (s *LeaseSuite) TestLendUnderAFullLimiterLetsTheBodyTakeEverySlot() {
	lim := newTestLimiter(s.T(), 2)
	lease, done := s.take(lim, 2)
	defer done(nil)
	ctx, cancel := context.WithTimeout(s.T().Context(), 5*time.Second)
	defer cancel()

	err := lease.Lend(ctx, func(ctx context.Context) error {
		_, inner, err := lim.lease(ctx, 2, ". build > member", false)
		if err != nil {
			return err
		}
		inner(nil)
		return nil
	})

	s.Require().NoError(err)
	s.Equal(2, lim.Snapshot().Running)
}

func (s *LeaseSuite) TestReseatHoldsNothingWhileItWaits() {
	lim := newTestLimiter(s.T(), 2)
	lease, done := s.take(lim, 1)
	defer done(nil)
	_, peerDone := s.take(lim, 1)
	ctx, cancel := context.WithTimeout(s.T().Context(), 5*time.Second)
	defer cancel()
	go func() {
		time.Sleep(20 * time.Millisecond)
		peerDone(nil)
	}()

	// Two slots exist: the reseat seats only if it handed its own slot back first.
	err := lease.Reseat(ctx, 2, func(context.Context) error {
		s.Equal(2, lim.Snapshot().Running)
		return nil
	})

	s.Require().NoError(err)
	s.Equal(1, lim.Snapshot().Running)
}

func (s *LeaseSuite) TestLeaseFromContextReadsWhatWithLeaseCarries() {
	lease, done := s.take(newTestLimiter(s.T(), 4), 3)
	defer done(nil)

	ctx := WithLease(s.T().Context(), lease)

	s.Equal(3, LeaseFromContext(ctx).Slots())
	s.Equal(3, SlotsHeld(ctx))
	s.Equal(0, LeaseFromContext(s.T().Context()).Slots())
}
