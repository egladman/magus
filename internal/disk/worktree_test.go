package disk

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/vcs"
	"github.com/egladman/magus/vcs/checkout"
)

type WorktreeSuite struct{ suite.Suite }

func TestWorktree(t *testing.T) { suite.Run(t, new(WorktreeSuite)) }

func (s *WorktreeSuite) TestDisplayAndGuardLine() {
	s.Equal("topic", displayPath("/repo/topic", "/repo"))
	s.Equal("/repository", displayPath("/repository", "/repo"))
	s.Empty(guardLine("/root space", "/elsewhere"))
	s.Empty(guardLine("/root", "/else where"))
}

func (s *WorktreeSuite) TestThePlanKeepsItsKeyNames() {
	now := time.Now()
	rules := checkout.Rules{
		Main: "/repos/magus", Own: "/repos/magus", Now: now, KeepRecent: time.Hour,
		MadeBy: map[string]string{"/repos/magus-wt-made": "made"},
		UsedBy: map[string][]string{"/repos/magus-wt-made": {"fix"}},
	}
	at := func(path string) checkout.Observation {
		return checkout.Observation{Worktree: checkout.Worktree{Path: path, Branch: "agent-x", Head: "abc"}, Touched: now.Add(-2 * time.Hour)}
	}
	s.Equal([]string{"main", "own", "foreign"}, classify(rules, at("/repos/magus")).Keys)
	s.Equal([]string{"foreign"}, classify(rules, at("/repos/magus-wt-adopted")).Keys)

	held := at("/repos/magus-wt-made")
	held.Dirty, held.Unpublished = 2, 1
	s.Equal([]string{"dirty", "unique", "lease"}, classify(rules, held).Keys)

	ours := vcs.CheckoutLockReason
	adopted := at("/repos/magus-wt-adopted")
	adopted.Lock = &ours
	s.Equal([]string{"foreign", "locked"}, classify(rules, adopted).Keys)
}

func (s *WorktreeSuite) TestFixture() {
	var f struct {
		Main       string `json:"main"`
		Own        string `json:"own"`
		Now        int64  `json:"now"`
		KeepRecent string `json:"keep_recent"`
		Jobs       []struct {
			ID           string    `json:"id"`
			State        job.State `json:"state"`
			CheckoutRoot string    `json:"checkout_root"`
		} `json:"jobs"`
		Lsof      []string `json:"lsof"`
		Worktrees []struct {
			Path                string `json:"path"`
			Branch              string `json:"branch"`
			Dirty               int    `json:"dirty"`
			Unique              int    `json:"unique"`
			Locked              string `json:"locked"`
			LockedWithoutReason bool   `json:"locked_without_reason"`
			IdleMinutes         int    `json:"idle_minutes"`
			Want                string `json:"want"`
		} `json:"worktrees"`
	}
	data, err := os.ReadFile("../../hack/testdata/reclaim-disk-space.json")
	s.Require().NoError(err)
	s.Require().NoError(json.Unmarshal(data, &f))
	recent, err := time.ParseDuration(f.KeepRecent)
	s.Require().NoError(err)
	usedBy := make(map[string][]string)
	for _, j := range f.Jobs {
		if j.State.Live() {
			usedBy[j.CheckoutRoot] = append(usedBy[j.CheckoutRoot], j.ID)
		}
	}
	var trees []checkout.Worktree
	for _, w := range f.Worktrees {
		trees = append(trees, checkout.Worktree{Path: w.Path, Branch: w.Branch, Head: "abc"})
	}
	survey := checkout.Survey{
		Root:      f.Own,
		MadeBy:    func(context.Context) (map[string]string, error) { return nil, nil },
		UsedBy:    func(context.Context) (map[string][]string, error) { return usedBy, nil },
		Processes: func(context.Context) (string, error) { return strings.Join(f.Lsof, "\n"), nil },
	}
	rules, err := survey.Rules(s.T().Context(), trees, []string{"/work"}, recent)
	s.Require().NoError(err)
	s.Equal(f.Main, rules.Main)
	rules.Now = time.UnixMilli(f.Now)
	got := make(map[string]Item)
	var items []Item
	for i, w := range f.Worktrees {
		o := checkout.Observation{Worktree: trees[i], Dirty: w.Dirty, Unpublished: w.Unique, Touched: rules.Now.Add(-time.Duration(w.IdleMinutes) * time.Minute)}
		if w.Locked != "" || w.LockedWithoutReason {
			o.Lock = &w.Locked
		}
		item := classify(rules, o)
		s.Equal(w.Want, item.Class, w.Path)
		got[item.Name] = item
		items = append(items, item)
	}
	const dir = ".claude/worktrees/"
	s.Equal([]string{"main"}, got["."].Keys)
	s.Equal([]string{"gone"}, got[dir+"gone"].Keys)
	s.Equal([]string{"locked"}, got[dir+"locked"].Keys)
	s.Equal([]string{"locked", "dirty", "unique", "lease", "recent"}, got[dir+"many"].Keys)
	s.Equal([]string{"3 uncommitted files"}, got[dir+"dirty"].Reasons)
	s.Equal([]string{"2 commits on no remote and not in the base"}, got[dir+"unique"].Reasons)
	s.Equal([]string{"reclaim-disk-space is working in it"}, got[dir+"leased"].Reasons)
	s.Equal([]string{"the caller's own checkout", "touched 5m ago, within --keep-recent"}, got[dir+"own"].Reasons)
	s.Equal([]string{"working directory of pid 4242"}, got[dir+"busy"].Reasons)
	s.Len(pickChunk(items, len(items)), 3)
	s.Equal("9 worktrees (2 uncommitted, 2 unpushed, 2 locked)", KeptLine(items))
}
