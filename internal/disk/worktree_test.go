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
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

type WorktreeSuite struct{ suite.Suite }

func TestWorktree(t *testing.T) { suite.Run(t, new(WorktreeSuite)) }

func (s *WorktreeSuite) TestPorcelain() {
	text := "worktree /repo\nHEAD 1\nbranch refs/heads/main\n\nworktree /repo/topic\nHEAD 2\ndetached"
	want := []worktree{{Path: "/repo", Branch: "main", Tip: "1"}, {Path: "/repo/topic", Branch: "(detached)", Tip: "2"}}
	s.Equal(want, parseWorktrees(text))
	s.Equal(want, parseWorktrees(strings.ReplaceAll(text, "\n", "\x00")+"\x00\x00"))
	s.Equal("topic", displayPath("/repo/topic", "/repo"))
	s.Equal("/repository", displayPath("/repository", "/repo"))

	root := s.T().TempDir()
	r := Reclaimer{Stat: func(_ context.Context, path string) (os.FileInfo, error) { return os.Lstat(path) }}
	o, err := r.observe(s.T().Context(), worktree{Path: root}, "main")
	s.Require().NoError(err)
	s.Contains((policy{}).classify(o).Keys, "gone")
	o, err = r.observe(s.T().Context(), worktree{Path: root, Tip: strings.Repeat("0", 40)}, "main")
	s.Require().NoError(err)
	s.Contains((policy{}).classify(o).Keys, "unborn")
}

func (s *WorktreeSuite) TestOwnership() {
	roots := ownedRoots("/c", []string{"/extra/", ""})
	s.True(owns("/c/magus/tmp/job", roots))
	s.True(owns("/c/magus/checkouts/job", roots))
	s.True(owns("/extra/a", roots))
	s.True(owns("/r/.claude/worktrees/a", roots))
	s.False(owns("/c/magus/tmpx/job", roots))
	s.False(owns("/extra/../elsewhere", roots))
	s.False(owns("/other", roots))
	s.Empty(guardLine("/root space", "/elsewhere"))
	s.Empty(guardLine("/root", "/else where"))
}

func (s *WorktreeSuite) TestACheckoutAJobMadeIsOwnedWhereverItSits() {
	row := func(id, root string, made bool, removed int64) types.Job {
		return types.Job{Job: job.Job{ID: id, State: job.StatePass, Worktree: &job.Worktree{Root: root, Made: made, Removed: removed}}}
	}
	made := madeCheckouts(types.JobList{Jobs: []types.Job{
		row("made", "/repos/magus-wt-made", true, 0),
		row("adopted", "/repos/magus-wt-adopted", false, 0),
		row("removed", "/repos/magus-wt-removed", true, 1766650000),
		row("relative", "magus-wt-relative", true, 0),
		{Job: job.Job{ID: "no-checkout", State: job.StatePass}},
	}})
	s.Equal(map[string]bool{"/repos/magus-wt-made": true}, made)

	now := time.Now()
	p := policy{main: "/repos/magus", own: "/repos/magus", made: made, now: now, keepRecent: time.Hour}
	at := func(path string) observed {
		return observed{worktree: worktree{Path: path, Branch: "agent-x", Tip: "abc"}, touched: now.Add(-2 * time.Hour)}
	}
	s.Equal("removable", p.classify(at("/repos/magus-wt-made")).Class)
	s.Equal([]string{"foreign"}, p.classify(at("/repos/magus-wt-adopted")).Keys)
	s.Equal([]string{"foreign"}, p.classify(at("/repos/magus-wt-removed")).Keys)

	held := at("/repos/magus-wt-made")
	held.dirty, held.unique = 2, 1
	s.Equal([]string{"dirty", "unique"}, p.classify(held).Keys)

	ours, theirs := vcs.CheckoutLockReason, "in use"
	locked := at("/repos/magus-wt-made")
	locked.locked = &ours
	s.Equal("removable", p.classify(locked).Class)
	locked.locked = &theirs
	s.Equal([]string{"locked"}, p.classify(locked).Keys)
	adopted := at("/repos/magus-wt-adopted")
	adopted.locked = &ours
	s.Equal([]string{"foreign", "locked"}, p.classify(adopted).Keys)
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
	var list types.JobList
	for _, j := range f.Jobs {
		list.Jobs = append(list.Jobs, types.Job{Job: job.Job{ID: j.ID, State: j.State, CheckoutRoot: j.CheckoutRoot}})
	}
	var trees []worktree
	for _, w := range f.Worktrees {
		trees = append(trees, worktree{Path: w.Path, Branch: w.Branch})
	}
	pids, err := processesByTree(strings.Join(f.Lsof, "\n"), trees)
	s.Require().NoError(err)
	p := policy{main: f.Main, own: f.Own, now: time.UnixMilli(f.Now), keepRecent: recent,
		leases: liveLeases(list), pids: pids, roots: []string{"/work"}}
	got := make(map[string]Item)
	var items []Item
	for i, w := range f.Worktrees {
		o := observed{worktree: trees[i], dirty: w.Dirty, unique: w.Unique, touched: p.now.Add(-time.Duration(w.IdleMinutes) * time.Minute)}
		if w.Locked != "" || w.LockedWithoutReason {
			o.locked = &w.Locked
		}
		item := p.classify(o)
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
	s.Equal([]string{"live job reclaim-disk-space (running)"}, got[dir+"leased"].Reasons)
	s.Equal([]string{"the caller's own checkout", "touched 5m ago, within --keep-recent"}, got[dir+"own"].Reasons)
	s.Equal([]string{"working directory of pid 4242"}, got[dir+"busy"].Reasons)
	s.Len(pickChunk(items, len(items)), 3)
	s.Equal("9 worktrees (2 uncommitted, 2 unpushed, 2 locked)", KeptLine(items))
}
