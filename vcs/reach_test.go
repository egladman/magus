package vcs

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

type reachSuite struct {
	suite.Suite
	repo *testkit.Repo
	main string
}

func TestReached(t *testing.T) { suite.Run(t, new(reachSuite)) }

func (s *reachSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"lock": lockLines})
	s.main = s.repo.Git("symbolic-ref", "--short", "HEAD")
	s.repo.Git("switch", "-q", "-c", "side")
	s.repo.Commit("edit top", map[string]string{"lock": "one\n2\n3\n4\n5\n6\n7\n8\n9\n"})
	s.repo.Git("switch", "-q", s.main)
}

func (s *reachSuite) reached(r reachReader, tip string, opts ...ReachOption) (Reach, error) {
	return Reached(s.T().Context(), r, s.repo.Root(), s.main, tip, opts...)
}

func (s *reachSuite) reach(tip string, opts ...ReachOption) Reach {
	got, err := s.reached(gitVCS{}, tip, opts...)
	s.Require().NoError(err)
	return got
}

// stack builds parent off main and child off parent, each adding one file.
func (s *reachSuite) stack() {
	s.repo.Git("switch", "-q", "-c", "parent", s.main)
	s.repo.Commit("parent", map[string]string{"a.txt": "a\n"})
	s.repo.Git("switch", "-q", "-c", "child")
	s.repo.Commit("child", map[string]string{"b.txt": "b\n"})
	s.repo.Git("switch", "-q", s.main)
}

func (s *reachSuite) TestWorkTheBaseLacksIsMissing() {
	s.Equal(Reach{Differ: []string{"lock"}, Missing: 1}, s.reach("side"))
}

func (s *reachSuite) TestAnAncestorIsHeld() {
	s.repo.Git("merge", "-q", "--ff-only", "side")

	s.Equal(Reach{Held: true, By: ReachSame}, s.reach("side"))
}

func (s *reachSuite) TestASquashReadsTheSame() {
	s.repo.Commit("squash", map[string]string{"lock": "one\n2\n3\n4\n5\n6\n7\n8\n9\n"})

	s.Equal(Reach{Held: true, By: ReachSame}, s.reach("side"))
}

func (s *reachSuite) TestASquashTheBaseEditedElsewhereMergesToNothing() {
	s.repo.Commit("squash", map[string]string{"lock": "one\n2\n3\n4\n5\n6\n7\n8\n9\n"})
	s.repo.Commit("edit bottom", map[string]string{"lock": "one\n2\n3\n4\n5\n6\n7\n8\nnine\n"})

	s.Equal(Reach{Held: true, By: ReachMerge, Differ: []string{"lock"}}, s.reach("side"))
}

func (s *reachSuite) TestASquashTheBaseEditedOverIsHeldByItsCommit() {
	s.repo.Commit("squash", map[string]string{"lock": "one\n2\n3\n4\n5\n6\n7\n8\n9\n"})
	s.repo.Commit("edit top again", map[string]string{"lock": "ONE\n2\n3\n4\n5\n6\n7\n8\n9\n"})

	s.Equal(Reach{Held: true, By: ReachCommit, Differ: []string{"lock"}}, s.reach("side"))
}

func (s *reachSuite) TestPartOfTheWorkIsMissing() {
	s.repo.Git("switch", "-q", "side")
	s.repo.Commit("add other", map[string]string{"other.txt": "other\n"})
	s.repo.Git("switch", "-q", s.main)
	s.repo.Commit("squash", map[string]string{"lock": "one\n2\n3\n4\n5\n6\n7\n8\n9\n"})

	s.Equal(Reach{Differ: []string{"other.txt"}, Missing: 2}, s.reach("side"))
}

func (s *reachSuite) TestSinceLeavesOutWorkTheTipInherited() {
	s.stack()
	s.repo.Commit("squash child", map[string]string{"b.txt": "b\n"})

	s.Equal(Reach{Differ: []string{"a.txt"}, Missing: 2}, s.reach("child"))
	s.Equal(Reach{Held: true, By: ReachSame}, s.reach("child", Since("parent")))
}

func (s *reachSuite) TestSinceCountsOnlyTheTipsOwnCommits() {
	s.stack()

	s.Equal(Reach{Differ: []string{"b.txt"}, Missing: 1}, s.reach("child", Since("parent")))
}

func (s *reachSuite) TestSinceTheBaseHoldsMeasuresFromTheSplit() {
	s.Equal(s.reach("side"), s.reach("side", Since(s.main)))
}

func (s *reachSuite) TestSinceTheTipMeasuresFromTheSplit() {
	s.Equal(s.reach("side"), s.reach("side", Since("side")))
}

func (s *reachSuite) TestSinceOffTheTipMeasuresFromTheSplit() {
	s.stack()

	s.Equal(s.reach("side"), s.reach("side", Since("child")))
}

func (s *reachSuite) TestSinceWithNothingChangedMeasuresFromTheSplit() {
	s.stack()
	s.repo.Git("branch", "empty", "parent")

	s.Equal(Reach{Differ: []string{"a.txt"}, Missing: 1}, s.reach("empty", Since("parent")))
}

// mergeless declines MergeTrees, as hg, jj and sapling do.
type mergeless struct{ gitVCS }

func (mergeless) MergeTrees(context.Context, string, types.TreeMerge) (types.TreeMergeResult, error) {
	return types.TreeMergeResult{}, &types.VCSUnsupportedError{VCS: "mergeless", Capability: types.CapTreeMerger}
}

// brokenMerge has a merge that fails rather than declines.
type brokenMerge struct{ gitVCS }

func (brokenMerge) MergeTrees(context.Context, string, types.TreeMerge) (types.TreeMergeResult, error) {
	return types.TreeMergeResult{}, errors.New("merge-tree failed")
}

func (s *reachSuite) TestABackendThatCannotMergeSaysSoBesideItsAnswer() {
	got, err := s.reached(mergeless{}, "side")

	s.ErrorIs(err, types.ErrVCSUnsupported)
	s.Equal(Reach{Differ: []string{"lock"}, Missing: 1}, got)
}

func (s *reachSuite) TestABackendThatCannotMergeFindsASquashByItsCommit() {
	s.repo.Commit("squash", map[string]string{"lock": "one\n2\n3\n4\n5\n6\n7\n8\n9\n"})
	s.repo.Commit("edit bottom", map[string]string{"lock": "one\n2\n3\n4\n5\n6\n7\n8\nnine\n"})

	got, err := s.reached(mergeless{}, "side")

	s.Require().NoError(err)
	s.Equal(Reach{Held: true, By: ReachCommit, Differ: []string{"lock"}}, got)
}

func (s *reachSuite) TestAMergeThatFailsIsAnError() {
	_, err := s.reached(brokenMerge{}, "side")

	s.ErrorContains(err, "merge-tree failed")
	s.NotErrorIs(err, types.ErrVCSUnsupported)
}

func (s *reachSuite) TestATreeDiffThatFailsIsAnError() {
	_, err := s.reached(brokenTrees{}, "side")

	s.ErrorContains(err, "diff-tree failed")
}

func (s *reachSuite) TestAnUnknownRevisionIsAnError() {
	_, err := s.reached(gitVCS{}, "no-such-revision")

	s.Error(err)
}

// Every backend answers from its own reads. One that cannot merge trees says
// so beside the answer the other rules gave.
func TestParityReached(t *testing.T) {
	eachBackend(t, func(t *testing.T, b parityBackend) {
		dir, _, base, head := forkedRange(t, b)

		got, err := Reached(t.Context(), b.drv, dir, base, head)
		if b.name == "git" {
			require.NoErrorf(t, err, "%s Reached", b.name)
		} else {
			require.ErrorIsf(t, err, types.ErrVCSUnsupported, "%s Reached", b.name)
		}
		assert.Equalf(t, Reach{Differ: []string{"head-only.txt", "root.txt"}, Missing: 2}, got, "%s", b.name)

		checkoutRev(t, b, dir, base)
		writeRepositoryFile(t, dir, "root.txt", "r\nedited\n")
		writeRepositoryFile(t, dir, "head-only.txt", "head\n")
		addPath(t, b, dir, "head-only.txt")
		commitAll(t, b, dir, "squash head")
		squashed, err := b.drv.FindCommit(t.Context(), dir, "")
		require.NoErrorf(t, err, "%s FindCommit(squashed)", b.name)

		got, err = Reached(t.Context(), b.drv, dir, squashed.ID, head)
		require.NoErrorf(t, err, "%s Reached", b.name)
		assert.Equalf(t, Reach{Held: true, By: ReachSame}, got, "%s", b.name)
	})
}
