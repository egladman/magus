package disk

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type ReclaimSuite struct{ suite.Suite }

func TestReclaim(t *testing.T) { suite.Run(t, new(ReclaimSuite)) }

func (s *ReclaimSuite) TestChunkLimitAndBranchHolders() {
	items := []Item{
		{Kind: "worktree", Class: "removable", Path: "new", Touched: 300},
		{Kind: "worktree", Class: "removable", Path: "old", Touched: 100},
		{Kind: "worktree", Class: "keep", Path: "dirty", Touched: 1},
		{Kind: "branch", Class: "removable", Path: "old"},
		{Kind: "branch", Class: "removable", Path: "new"},
		{Kind: "branch", Class: "removable"},
	}
	s.Equal([]Item{items[1], items[3], items[5]}, pickChunk(items, 1))
	s.Equal(items[5:], pickChunk(items, 0))
	s.Equal("5.2 GiB", Size(5452596))
	s.Equal("878 MiB", Size(900000))
	s.Equal("3d", age(72*time.Hour))
}

func (s *ReclaimSuite) TestTighteningAggregatesBothPasses() {
	caches := []types.SpellCache{{Spell: "s", Env: "CACHE", Dir: "/cache", TrimMB: 1}}
	var fences []int
	const fence = 6 * time.Hour
	got := TrimDeclared(s.T().Context(), caches, fence, func(_ context.Context, dir string, budget, keep, timeout int) (types.TrimReport, error) {
		s.Equal("/cache", dir)
		s.Equal(1<<20, budget)
		s.Zero(timeout)
		fences = append(fences, keep)
		if len(fences) == 1 {
			return types.TrimReport{RemovedFiles: 1, RemovedBytes: 1 << 20, AfterBytes: 1<<20 + 2048, Stopped: "files modified within 6h hold them"}, nil
		}
		return types.TrimReport{RemovedFiles: 1, RemovedBytes: 1 << 20, AfterBytes: 2048}, nil
	})
	s.Equal([]int{21600000, 3600000}, fences)
	s.Equal([]CacheTrim{{Name: "the s spell's CACHE", TrimMB: 1, RemovedFiles: 2, RemovedBytes: 2 << 20, AfterBytes: 2048, Tightened: true}}, got)
	s.Equal("trimmed 2 MiB of the s spell's CACHE; 2 KiB left, within its 1 MiB budget once the fence tightened from 6h to 1h", got[0].Line(fence))
}

func (s *ReclaimSuite) TestTimeoutAndFailureNeverTighten() {
	caches := []types.SpellCache{{Dir: "late", TrimMB: 1}, {Dir: "failed", TrimMB: 1}, {Dir: "fits", TrimMB: 1}}
	ctx, cancel := context.WithTimeout(s.T().Context(), time.Minute)
	defer cancel()
	const fence = 6 * time.Hour
	got := TrimDeclared(ctx, caches, fence, func(_ context.Context, dir string, _, keep, timeout int) (types.TrimReport, error) {
		s.Positive(timeout)
		s.Equal(21600000, keep)
		switch dir {
		case "late":
			return types.TrimReport{AfterBytes: 2 << 20, Stopped: "stopped at its timeout"}, nil
		case "failed":
			return types.TrimReport{}, errors.New("denied")
		default:
			return types.TrimReport{AfterBytes: 1}, nil
		}
	})
	s.Contains(got[0].Line(fence), "stopped at its timeout")
	s.Contains(got[1].Line(fence), "denied")
	s.Empty(got[2].Line(fence))
}
