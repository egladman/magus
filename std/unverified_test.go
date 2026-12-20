//go:build !wasm

package std

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/egladman/magus/internal/jobs/evidence/coverage"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/suite"
)

// unverifiedWorkspace is the workspace a magusfile target's context holds, over a root and a
// store directory.
type unverifiedWorkspace struct {
	types.WorkspaceRepository
	root, storeDir string
	vcs            types.VCSOptions
}

func (w unverifiedWorkspace) Root() string                 { return w.root }
func (w unverifiedWorkspace) StoreDir() (string, error)    { return w.storeDir, nil }
func (w unverifiedWorkspace) VCSOptions() types.VCSOptions { return w.vcs }

type unverifiedMemberSuite struct{ suite.Suite }

func TestUnverifiedMember(t *testing.T) { suite.Run(t, new(unverifiedMemberSuite)) }

func (s *unverifiedMemberSuite) TestAnEmptyRevisionRaises() {
	_, err := MagusWorkspaceUnverified(s.T().Context(), types.MagusWorkspace{Dir: "/w"}, "")
	s.Require().ErrorContains(err, "magus\\workspace(`/w`).unverified: revision is empty, pass the commit to read, such as req.push.revision")
}

func (s *unverifiedMemberSuite) TestOutsideAWorkspaceRaisesMGS1022() {
	_, err := MagusWorkspaceUnverified(s.T().Context(), types.MagusWorkspace{Dir: "/w"}, "abc")
	s.Require().ErrorIs(err, types.MagusfileOnlyMember)
}

func (s *unverifiedMemberSuite) TestThePinnedReaderAnswers() {
	var asked [2]string
	read := func(_ context.Context, dir, revision string) (types.UnverifiedReport, error) {
		asked = [2]string{dir, revision}
		return types.UnverifiedReport{Revision: revision, Changed: []string{"a.go"}}, nil
	}
	ctx := coverage.WithReader(s.T().Context(), read)

	got, err := MagusWorkspaceUnverified(ctx, types.MagusWorkspace{Dir: "/other"}, "abc")
	s.Require().NoError(err)
	s.Equal(types.UnverifiedReport{Revision: "abc", Changed: []string{"a.go"}}, got)
	s.Equal([2]string{"/other", "abc"}, asked)
}

func (s *unverifiedMemberSuite) TestADirOutsideTheWorkspaceRaises() {
	root, other := s.T().TempDir(), s.T().TempDir()
	ctx := types.WithWorkspace(s.T().Context(), unverifiedWorkspace{root: root, storeDir: s.T().TempDir()})

	_, err := MagusWorkspaceUnverified(ctx, types.MagusWorkspace{Root: root, Dir: other}, "abc")
	s.Require().ErrorContains(err, "is outside this workspace")
}

func (s *unverifiedMemberSuite) TestAWorkspaceWithoutASharedStoreRaises() {
	ctx := types.WithWorkspace(s.T().Context(), checkoutWorkspace{})
	_, err := MagusWorkspaceUnverified(ctx, types.MagusWorkspace{Dir: "."}, "abc")
	s.Require().ErrorContains(err, "no shared store")
}

// repositoryWorkspace is a workspace over a fresh repository whose base ref is its head, so a read
// of the head has no changed file to weigh.
func (s *unverifiedMemberSuite) repositoryWorkspace() (*testkit.Repo, context.Context) {
	testkit.Isolate(s.T())
	repo := testkit.NewRepository(s.T(), map[string]string{".gitignore": ".magus/\n", "a.go": "package a\n"})
	ws := unverifiedWorkspace{root: repo.Root(), storeDir: filepath.Join(repo.Root(), ".magus"), vcs: types.VCSOptions{BaseRef: repo.Head()}}
	return repo, types.WithWorkspace(s.T().Context(), ws)
}

func (s *unverifiedMemberSuite) TestARelativeDirIsReadFromTheWorkingDirectory() {
	repo, ctx := s.repositoryWorkspace()
	s.T().Chdir(repo.Root())

	got, err := MagusWorkspaceUnverified(ctx, types.MagusWorkspace{Dir: "."}, repo.Head())
	s.Require().NoError(err)
	s.Equal(types.UnverifiedReport{Revision: repo.Head(), Base: repo.Head()}, got)
}

func (s *unverifiedMemberSuite) TestAWorktreeNestedUnderTheWorkspaceIsNotReadAsIt() {
	repo, ctx := s.repositoryWorkspace()
	nested := filepath.Join(repo.Root(), "nested")
	repo.Git("worktree", "add", "-q", "-b", "nested", nested)

	got, err := MagusWorkspaceUnverified(ctx, types.MagusWorkspace{Dir: nested}, repo.Head())
	s.Require().NoError(err)
	s.Contains(got.Unknown, "which does not hold the workspace")
	s.Empty(got.Changed)
}
