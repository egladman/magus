package disk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func testWatch(t *testing.T) Watch {
	t.Helper()
	return Watch{
		Store:  filepath.Join(t.TempDir(), "space.jsonl"),
		CWD:    "/w",
		Config: `{"disk":{"sample_every":"10m","min_free_mb":51200,"critical_free_mb":10240,"growth_mb_per_hour":20480}}`,
		Usage: func(_ context.Context, cwd string) (types.DiskUsage, error) {
			return types.DiskUsage{Path: cwd, TotalBytes: 100 << 30, FreeBytes: 40 << 30}, nil
		},
		Trim: func(context.Context, time.Duration) ([]string, bool, error) {
			return nil, false, nil
		},
		Chunk: func(context.Context) (int, string, error) {
			return 0, "", nil
		},
		EndCheckouts: func(context.Context) (int, error) {
			return 0, nil
		},
	}
}

func TestTick(t *testing.T) {
	w := testWatch(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	start := time.Now()
	w.Trim = func(ctx context.Context, fence time.Duration) ([]string, bool, error) {
		assert.Equal(t, 24*time.Hour, fence)
		deadline, ok := ctx.Deadline()
		assert.True(t, ok)
		assert.WithinDuration(t, start.Add(48*time.Second), deadline, time.Second)
		return []string{"trimmed 1 cache"}, true, nil
	}
	w.Chunk = func(ctx context.Context) (int, string, error) {
		// Another checkout can sample while this chunk runs, but even
		// a forced tick cannot start a second chunk.
		other := w
		other.Chunk = nil
		ran, line, err := other.Tick(ctx, true)
		require.NoError(t, err)
		assert.False(t, ran)
		assert.Empty(t, line)
		return 2, "1 worktree", nil
	}
	var attention string
	w.Attention = func(_ context.Context, line string) error {
		attention = line
		return nil
	}
	ran, line, err := w.Tick(ctx, false)
	require.NoError(t, err)
	assert.True(t, ran)
	assert.Equal(t, "magus: disk 40.0 GiB free of 100.0 GiB on /w.\nDid: trimmed 1 cache; removed 2 worktrees.\n"+
		"Kept: 1 worktree.\nWaiting on you: `git worktree list` names them.", line)
	assert.Equal(t, line, attention)
	samples, err := Read(w.Store)
	require.NoError(t, err)
	for i := range samples {
		assert.Positive(t, samples[i].At)
		samples[i].At = 0
	}
	reading := types.DiskSample{Path: "/w", TotalBytes: 100 << 30, FreeBytes: 40 << 30, Action: "sample"}
	assert.Equal(t, []types.DiskSample{
		reading,
		{Path: "/w", Action: "started", Detail: "40.0 GiB free is below disk.min_free_mb"},
		reading,
		{Path: "/w", TotalBytes: 100 << 30, FreeBytes: 40 << 30, Action: "reclaimed", Detail: line},
	}, samples)
}

func TestTakePending(t *testing.T) {
	w := testWatch(t)
	require.NoError(t, writeSamples(t.Context(), w.Store, types.DiskSample{At: 1, Action: "reclaimed", Detail: "done"}))
	type notice struct {
		line string
		err  error
	}
	got := make(chan notice, 2)
	for range 2 {
		go func() {
			line, err := TakePending(t.Context(), w.Store, 2)
			got <- notice{line, err}
		}()
	}
	assert.ElementsMatch(t, []notice{{line: "done"}, {}}, []notice{<-got, <-got})
	rows, err := Read(w.Store)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, types.DiskSample{At: 2, Action: "said"}, rows[1])
}

func TestTickInterval(t *testing.T) {
	w := testWatch(t)
	ok, err := Due(w.Store, 0)
	require.NoError(t, err)
	assert.True(t, ok)
	ran, line, err := w.Tick(t.Context(), false)
	require.NoError(t, err)
	assert.True(t, ran)
	assert.Empty(t, line)
	info, err := os.Stat(w.Store)
	require.NoError(t, err)
	now := float64(info.ModTime().UnixMilli())
	ok, err = Due(w.Store, now+59999)
	require.NoError(t, err)
	assert.False(t, ok)
	ok, err = Due(w.Store, now+60000)
	require.NoError(t, err)
	assert.True(t, ok)
	w.Usage = nil
	ran, line, err = w.Tick(t.Context(), false)
	require.NoError(t, err)
	assert.False(t, ran)
	assert.Empty(t, line)
	line, err = TakePending(t.Context(), w.Store, now)
	require.NoError(t, err)
	assert.Empty(t, line)
}

func TestTickCritical(t *testing.T) {
	w := testWatch(t)
	w.Config = strings.Replace(w.Config, "10240", "60000", 1)
	w.Config = strings.Replace(w.Config, "51200", "0", 1)
	ran, line, err := w.Tick(t.Context(), false)
	require.NoError(t, err)
	assert.False(t, ran)
	assert.Contains(t, line, "nothing is reclaiming it")
	pending, err := TakePending(t.Context(), w.Store, 0)
	require.NoError(t, err)
	assert.Equal(t, line, pending)
}

func TestTickFailure(t *testing.T) {
	w := testWatch(t)
	failure := errors.New("trim failed")
	w.Trim = func(context.Context, time.Duration) ([]string, bool, error) {
		return nil, false, failure
	}
	_, _, err := w.Tick(t.Context(), true)
	require.ErrorIs(t, err, failure)
	line, err := TakePending(t.Context(), w.Store, float64(time.Now().UnixMilli()))
	require.NoError(t, err)
	assert.Equal(t, "magus: a disk reclaim stopped: trim failed", line)
}

func TestExpiredTick(t *testing.T) {
	w := testWatch(t)
	ctx, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()
	_, _, err := w.Tick(ctx, true)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NoFileExists(t, w.Store)
}

// TickEndCheckoutsSuite runs on a disk with room to spare, where no reclaim starts.
type TickEndCheckoutsSuite struct {
	suite.Suite
	w         Watch
	ends      int
	removed   int
	err       error
	attention []string
}

func TestTickEndCheckouts(t *testing.T) { suite.Run(t, new(TickEndCheckoutsSuite)) }

func (s *TickEndCheckoutsSuite) SetupTest() {
	s.w = testWatch(s.T())
	s.w.Config = strings.Replace(s.w.Config, "51200", "0", 1)
	s.ends, s.removed, s.err, s.attention = 0, 0, nil, nil
	s.w.EndCheckouts = func(context.Context) (int, error) {
		s.ends++
		return s.removed, s.err
	}
	s.w.Chunk = func(context.Context) (int, string, error) {
		s.Fail("no reclaim starts with room to spare")
		return 0, "", nil
	}
	s.w.Attention = func(_ context.Context, line string) error {
		s.attention = append(s.attention, line)
		return nil
	}
}

func (s *TickEndCheckoutsSuite) TestEveryDueSampleEndsCheckoutsWithoutPressure() {
	s.removed = 2
	ran, line, err := s.w.Tick(s.T().Context(), false)
	s.Require().NoError(err)
	s.False(ran)
	s.Equal("magus: disk 40.0 GiB free of 100.0 GiB on /w.\nDid: removed 2 ended jobs' checkouts.", line)
	s.Equal([]string{line}, s.attention)
	pending, err := TakePending(s.T().Context(), s.w.Store, float64(time.Now().UnixMilli()))
	s.Require().NoError(err)
	s.Equal(line, pending)
	s.Equal(1, s.ends)
}

func (s *TickEndCheckoutsSuite) TestASampleNotDueEndsNothing() {
	_, _, err := s.w.Tick(s.T().Context(), false)
	s.Require().NoError(err)
	_, _, err = s.w.Tick(s.T().Context(), false)
	s.Require().NoError(err)
	s.Equal(1, s.ends)
}

func (s *TickEndCheckoutsSuite) TestAWatchWithoutEndCheckoutsRefusesBeforeSampling() {
	s.w.EndCheckouts = nil
	ran, line, err := s.w.Tick(s.T().Context(), true)
	s.Require().ErrorContains(err, "built with no EndCheckouts")
	s.False(ran)
	s.Empty(line)
	s.NoFileExists(s.w.Store)
}

func (s *TickEndCheckoutsSuite) TestNothingEndedSaysNothing() {
	ran, line, err := s.w.Tick(s.T().Context(), false)
	s.Require().NoError(err)
	s.False(ran)
	s.Empty(line)
	s.Empty(s.attention)
	pending, err := TakePending(s.T().Context(), s.w.Store, float64(time.Now().UnixMilli()))
	s.Require().NoError(err)
	s.Empty(pending)
}

func (s *TickEndCheckoutsSuite) TestAFailureIsTheNextNotice() {
	s.err = errors.New("store locked")
	_, _, err := s.w.Tick(s.T().Context(), false)
	s.Require().ErrorIs(err, s.err)
	pending, err := TakePending(s.T().Context(), s.w.Store, float64(time.Now().UnixMilli()))
	s.Require().NoError(err)
	s.Equal("magus: ending ended jobs' checkouts stopped: store locked", pending)
}

func (s *TickEndCheckoutsSuite) TestAFailureStillReclaimsUnderPressure() {
	s.w.Config = strings.Replace(s.w.Config, `"min_free_mb":0`, `"min_free_mb":51200`, 1)
	s.err = errors.New("store locked")
	chunks := 0
	s.w.Chunk = func(context.Context) (int, string, error) {
		chunks++
		return 1, "", nil
	}
	ran, line, err := s.w.Tick(s.T().Context(), false)
	s.Require().ErrorIs(err, s.err)
	s.True(ran)
	s.Equal(1, chunks)
	s.Contains(line, "Did: ending ended jobs' checkouts stopped: store locked; removed 1 worktree.")
}

func (s *TickEndCheckoutsSuite) TestItsOwnLimitIsAPartialPass() {
	s.w.EndCheckouts = func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 1, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(s.T().Context(), 300*time.Millisecond)
	defer cancel()
	_, line, err := s.w.Tick(ctx, false)
	s.Require().NoError(err)
	s.Contains(line, "Did: removed 1 ended job's checkout, then stopped at its ")
}

func (s *TickEndCheckoutsSuite) TestAReclaimReportsTheEndedCheckoutsFirst() {
	s.w.Config = strings.Replace(s.w.Config, `"min_free_mb":0`, `"min_free_mb":51200`, 1)
	s.removed = 1
	s.w.Chunk = func(context.Context) (int, string, error) { return 1, "", nil }
	ran, line, err := s.w.Tick(s.T().Context(), false)
	s.Require().NoError(err)
	s.True(ran)
	s.Contains(line, "Did: removed 1 ended job's checkout; removed 1 worktree.")
}
