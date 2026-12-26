package disk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/vcs"
)

type SurveySuite struct {
	suite.Suite
	r           Reclaimer
	path        string
	list        string
	refs        string
	holders     string
	unique      string
	madeBy      map[string]string
	usedBy      map[string][]string
	cwds        string
	mutations   [][]string
	removeFails bool
}

func TestSurvey(t *testing.T) { suite.Run(t, new(SurveySuite)) }

// Only reads touch the fixture. The Git callback records mutations and
// updates the in-memory listing, never invoking a subprocess.
func (s *SurveySuite) SetupTest() {
	root := s.T().TempDir()
	s.path = filepath.Join(root, ".claude/worktrees/topic")
	s.Require().NoError(os.MkdirAll(filepath.Join(root, ".git/admin"), 0o700))
	s.Require().NoError(os.MkdirAll(s.path, 0o700))
	s.Require().NoError(os.WriteFile(filepath.Join(s.path, ".git"), []byte("gitdir: ../../../.git/admin\n"), 0o600))
	s.list = fmt.Sprintf(`worktree %s
HEAD abc
branch refs/heads/main

worktree %s
HEAD def
branch refs/heads/agent-topic

`, root, s.path)
	s.refs = "refs/heads/agent-topic def \nrefs/heads/agent-only 123 \n"
	s.holders = "refs/heads/agent-topic\nrefs/remotes/origin/main\n"
	s.unique = "123\n"
	s.cwds = "p1\nfcwd\nn/\n"
	s.madeBy, s.usedBy = nil, nil
	s.mutations = nil
	s.removeFails = false
	s.r = Reclaimer{
		Root: root, Base: "main", Git: s.git,
		MadeBy:    func(context.Context) (map[string]string, error) { return s.madeBy, nil },
		UsedBy:    func(context.Context) (map[string][]string, error) { return s.usedBy, nil },
		Processes: func(context.Context) (string, error) { return s.cwds, nil },
		Stat:      func(_ context.Context, name string) (os.FileInfo, error) { return os.Lstat(name) },
		ReadFile: func(_ context.Context, name string) (string, error) {
			b, err := os.ReadFile(name)
			return string(b), err
		},
		Guard: func(_ context.Context, dir, line string) error {
			s.Equal(root, dir)
			s.Equal(fmt.Sprintf("git -C %s worktree remove %s", root, s.path), line)
			return nil
		},
		Usage: func(_ context.Context, path string) (int64, error) {
			if path == s.path {
				return 2048, nil
			}
			return 512, nil
		},
	}
}

func (s *SurveySuite) git(_ context.Context, args []string, _ string) (string, int, error) {
	switch args[0] {
	case "worktree":
		switch args[1] {
		case "list":
			return strings.ReplaceAll(s.list, "\n", "\x00"), 0, nil
		case "remove":
			if s.removeFails {
				return "", 1, nil
			}
			s.list, _, _ = strings.Cut(s.list, "worktree "+s.path)
		}
	case "update-ref":
	case "rev-parse":
		return "abc\n", 0, nil
	case "rev-list":
		if args[1] == "--count" {
			return "0\n", 0, nil
		}
		return s.unique, 0, nil
	case "for-each-ref":
		if args[len(args)-2] == "--contains" {
			return s.holders, 0, nil
		}
		return s.refs, 0, nil
	case "--no-optional-locks":
		if args[len(args)-1] == "--ignored" {
			return "!! .magus/\n!! foo/node_modules/\n!! irrelevant\n", 0, nil
		}
		return "", 0, nil
	default:
		s.FailNow("unexpected git command", "%v", args)
	}
	s.mutations = append(s.mutations, args)
	return "", 0, nil
}

func (s *SurveySuite) plan() []Item {
	items, err := s.r.Plan(s.T().Context(), Options{Measure: true})
	s.Require().NoError(err)
	s.Require().Len(items, 3)
	s.Equal("worktree", items[0].Kind)
	s.Equal("branch", items[1].Kind)
	s.Equal("keep", items[2].Class)
	s.Empty(s.mutations)
	return items
}

func (s *SurveySuite) apply(items []Item) []Item {
	got, err := s.r.Apply(s.T().Context(), Options{}, items)
	s.Require().NoError(err)
	return got
}

func (s *SurveySuite) TestABareMainRepositoryGetsNoPlanRow() {
	bare := filepath.Join(s.r.Root, "repo.git")
	s.list = fmt.Sprintf("worktree %s\nbare\n\nworktree %s\nHEAD def\nbranch refs/heads/agent-topic\n\n", bare, s.path)
	s.r.Root = s.path
	s.refs = ""
	items, err := s.r.Plan(s.T().Context(), Options{})
	s.Require().NoError(err)
	s.Require().Len(items, 1)
	s.Equal(s.path, items[0].Path)
}

func (s *SurveySuite) TestMeasuredPlanAndApply() {
	items := s.plan()
	s.Len(items[0].Caches, 2)
	s.Equal("dry run: nothing removed; --apply removes 1 worktree (2 MiB) and 1 agent branch", Headline(items, false, ""))
	got := s.apply(items)
	s.Equal([][]string{{"worktree", "remove", s.path}, {"update-ref", "--no-deref", "-d", "refs/heads/agent-topic", "def"}}, s.mutations)
	s.Equal("removed 1 of 1 removable worktree (2 MiB) and deleted 1 of 1 agent branch", Headline(got, true, ""))
	s.Contains(Render(got)[1], "[removed]")
}

func (s *SurveySuite) TestGuardRefusalProtectsBranch() {
	s.r.Guard = func(context.Context, string, string) error { return errors.New("denied") }
	got := s.apply(s.plan())
	s.Equal("refused by the guard: denied", got[0].Result)
	s.Equal("skipped: its worktree was not removed", got[1].Result)
	s.Empty(s.mutations)
}

func (s *SurveySuite) TestHoldersAppearingDuringGuard() {
	s.r.Guard = func(context.Context, string, string) error {
		s.usedBy = map[string][]string{s.path: {"owner"}}
		s.cwds += fmt.Sprintf("p42\nn%s/sub\n", s.path)
		return nil
	}
	got := s.apply(s.plan())
	s.Contains(got[0].Result, "owner is working in it; working directory of pid 42")
	s.Empty(s.mutations)
}

func (s *SurveySuite) TestIdentityCheckedAfterGuard() {
	s.r.Guard = func(context.Context, string, string) error {
		s.list = strings.Replace(s.list, "HEAD def", "HEAD bbb", 1)
		return nil
	}
	got := s.apply(s.plan())
	s.Contains(got[0].Result, "identity changed")
	s.Empty(s.mutations)
}

func (s *SurveySuite) TestMatchingConfirmationRequired() {
	items := s.plan()
	items[0].Identity = "fabricated"
	items[2].Class = "removable"
	s.unique = ""
	got := s.apply(items)
	s.Contains(got[0].Result, "skipped")
	s.Contains(got[2].Result, "main worktree")
	s.Empty(s.mutations)
}

func (s *SurveySuite) TestEmptyLockProtects() {
	items := s.plan()
	s.Require().NoError(os.WriteFile(filepath.Join(s.r.Root, ".git/admin/locked"), nil, 0o600))
	got := s.apply(items)
	s.Contains(got[0].Result, "locked")
	s.Empty(s.mutations)
}

func (s *SurveySuite) TestIncompleteProcessScanAndExpiredBudget() {
	s.cwds = ""
	_, err := s.r.Plan(s.T().Context(), Options{})
	s.ErrorContains(err, "lsof")
	ctx, cancel := context.WithDeadline(s.T().Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = s.r.Chunk(ctx)
	s.ErrorIs(err, context.DeadlineExceeded)
	s.Empty(s.mutations)
}

func (s *SurveySuite) TestBranchGetsANewHolderBeforeDeletion() {
	items := s.plan()
	s.r.Git = func(ctx context.Context, args []string, dir string) (string, int, error) {
		text, code, err := s.git(ctx, args, dir)
		if args[0] == "worktree" && args[1] == "remove" {
			s.list += "\nworktree /another\nHEAD def\nbranch refs/heads/agent-topic\n\n"
		}
		return text, code, err
	}
	got := s.apply(items)
	s.Equal("removed", got[0].Result)
	s.Contains(got[1].Result, "held")
	s.Equal([][]string{{"worktree", "remove", s.path}}, s.mutations)
}

func (s *SurveySuite) TestIncludedRootMustStillBeAuthorized() {
	other := filepath.Join(s.r.Root, "other")
	s.Require().NoError(os.MkdirAll(filepath.Join(other, ".git"), 0o700))
	s.list = strings.Replace(s.list, s.path, other, 1)
	items, err := s.r.Plan(s.T().Context(), Options{Include: []string{s.r.Root}, Measure: true})
	s.Require().NoError(err)
	s.Require().Equal("removable", items[0].Class)
	got := s.apply(items)
	s.Contains(got[0].Result, "outside the managed worktree directories")
	s.Empty(s.mutations)
}

func (s *SurveySuite) TestACheckoutAJobMadeAtASiblingPathIsRemovable() {
	sibling := filepath.Join(s.T().TempDir(), "magus-wt-topic")
	s.Require().NoError(os.MkdirAll(filepath.Join(sibling, ".git"), 0o700))
	s.list = strings.Replace(s.list, s.path, sibling, 1)
	s.path = sibling
	items, err := s.r.Plan(s.T().Context(), Options{})
	s.Require().NoError(err)
	i := slices.IndexFunc(items, func(it Item) bool { return it.Path == sibling })
	s.Require().GreaterOrEqual(i, 0)
	s.Equal([]string{"foreign"}, items[i].Keys)

	s.madeBy = map[string]string{sibling: "disk/ended"}
	got := s.apply(s.plan())
	s.Equal("removed", got[0].Result)
	s.Require().NotEmpty(s.mutations)
	s.Equal([]string{"worktree", "remove", sibling}, s.mutations[0])
}

// madeSibling moves the fixture's worktree to a sibling path a job row made, locked with reason.
func (s *SurveySuite) madeSibling(reason string) string {
	sibling := filepath.Join(s.T().TempDir(), "magus-wt-topic")
	s.Require().NoError(os.MkdirAll(filepath.Join(sibling, ".git"), 0o700))
	s.Require().NoError(os.WriteFile(filepath.Join(sibling, ".git", "locked"), []byte(reason+"\n"), 0o600))
	s.list = strings.Replace(s.list, s.path, sibling, 1)
	s.path = sibling
	s.madeBy = map[string]string{sibling: "disk/ended"}
	return sibling
}

func (s *SurveySuite) TestMagusOwnLockOnAMadeCheckoutIsLiftedForTheRemoval() {
	sibling := s.madeSibling(vcs.CheckoutLockReason)
	got := s.apply(s.plan())
	s.Equal("removed", got[0].Result)
	s.Require().GreaterOrEqual(len(s.mutations), 2)
	s.Equal([][]string{{"worktree", "unlock", sibling}, {"worktree", "remove", sibling}}, s.mutations[:2])
}

func (s *SurveySuite) TestAFailedRemovalRelocksWithMagusOwnReason() {
	sibling := s.madeSibling(vcs.CheckoutLockReason)
	s.removeFails = true
	got := s.apply(s.plan())
	s.Contains(got[0].Result, "failed")
	s.Equal([][]string{{"worktree", "unlock", sibling}, {"worktree", "lock", "--reason", vcs.CheckoutLockReason, sibling}}, s.mutations)
}

func (s *SurveySuite) TestAnotherLockOnAMadeCheckoutKeepsIt() {
	sibling := s.madeSibling("in use")
	items, err := s.r.Plan(s.T().Context(), Options{})
	s.Require().NoError(err)
	i := slices.IndexFunc(items, func(it Item) bool { return it.Path == sibling && it.Kind == "worktree" })
	s.Require().GreaterOrEqual(i, 0)
	s.Equal([]string{"locked: in use"}, items[i].Reasons)
}

func (s *SurveySuite) TestMagusOwnLockOnACheckoutNoRowMadeKeepsIt() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.r.Root, ".git/admin/locked"), []byte(vcs.CheckoutLockReason), 0o600))
	items, err := s.r.Plan(s.T().Context(), Options{})
	s.Require().NoError(err)
	i := slices.IndexFunc(items, func(it Item) bool { return it.Path == s.path && it.Kind == "worktree" })
	s.Require().GreaterOrEqual(i, 0)
	s.Equal([]string{"locked"}, items[i].Keys)
}

func (s *SurveySuite) TestABranchOnlyItselfHoldsIsKept() {
	s.holders = "refs/heads/agent-topic\n"
	got := s.apply(s.plan())
	s.Equal("removed", got[0].Result)
	s.Contains(got[1].Result, "would leave it to the reflog")
	s.Equal([][]string{{"worktree", "remove", s.path}}, s.mutations)
}

func (s *SurveySuite) TestAWorktreeWhoseHeadNoRefHoldsIsKept() {
	s.holders = ""
	got := s.apply(s.plan())
	s.Contains(got[0].Result, "no ref holds its head def")
	s.Equal("skipped: its worktree was not removed", got[1].Result)
	s.Empty(s.mutations)
}

func (s *SurveySuite) TestRecheckFailureIsVisible() {
	s.r.Guard = func(context.Context, string, string) error {
		s.cwds = ""
		return nil
	}
	got := s.apply(s.plan())
	s.Contains(got[0].Result, "lsof")
	s.Empty(s.mutations)
}
