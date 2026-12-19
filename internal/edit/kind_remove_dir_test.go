package edit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type RemoveDirSuite struct{ suite.Suite }

func TestEditRemoveDir(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RemoveDirSuite))
}

// plan expands changes against root and resolves what they ask for,
// carrying the expansion's refusals into the result.
func (s *RemoveDirSuite) plan(root string, changes ...types.SpliceChange) (*Plan, []types.Refusal) {
	x := Expand(s.T().Context(), root, changes, Tree{})
	p := Resolve(root, Request{Sites: x.Sites, Creates: x.Creates, Removes: x.Removes, RemovesDirs: x.RemovesDirs, Moves: x.Moves})
	return p, append(x.Refused, p.Refused()...)
}

func move(from, to string) types.SpliceChange {
	return types.SpliceChange{Kind: types.ChangeMove, Path: from, To: to}
}

func (s *RemoveDirSuite) TestRemovingADirectoryThePlanEmptiesRemovesIt() {
	root := writeFiles(s.T(), map[string]string{"dir/a.go": "x\n"})

	p, refused := s.plan(root, move("dir/a.go", "new/a.go"), remove("dir"))
	s.Require().Empty(refused)
	s.Equal([]string{"dir"}, p.RemovesDirs())
	s.Require().NoError(p.Apply())

	s.NoDirExists(filepath.Join(root, "dir"))
	s.Equal("x\n", readFile(s.T(), root, "new/a.go"))
}

func (s *RemoveDirSuite) TestAnEmptyDirectoryAloneIsRemoved() {
	root := s.T().TempDir()
	s.Require().NoError(os.Mkdir(filepath.Join(root, "empty"), 0o755))

	p, refused := s.plan(root, remove("empty"))
	s.Require().Empty(refused)
	s.Equal([]string{"empty"}, p.RemovesDirs())
	s.NotEmpty(p.Digest())
	s.Require().NoError(p.Apply())

	s.NoDirExists(filepath.Join(root, "empty"))
}

func (s *RemoveDirSuite) TestANonEmptyDirectoryIsRefusedWithItsCode() {
	root := writeFiles(s.T(), map[string]string{"dir/a.go": "x\n", "dir/b.go": "y\n"})

	p, refused := s.plan(root, remove("dir/a.go"), remove("dir"))

	s.Require().Len(refused, 1)
	s.Equal("dir", refused[0].Path)
	s.Equal(string(types.EditDirNotEmpty), refused[0].Code)
	s.Contains(refused[0].Reason, "dir/b.go")
	s.NotContains(refused[0].Reason, "dir/a.go")
	s.ErrorIs(p.Apply(), ErrRefused)
	s.FileExists(filepath.Join(root, "dir", "a.go"))
}

func (s *RemoveDirSuite) TestARefusalNamesFiveEntriesAndCountsTheRest() {
	files := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		files["dir/"+name] = "x\n"
	}
	root := writeFiles(s.T(), files)

	_, refused := s.plan(root, remove("dir"))

	s.Require().Len(refused, 1)
	s.Contains(refused[0].Reason, "dir/a, dir/b, dir/c, dir/d, dir/e and 2 more")
	s.NotContains(refused[0].Reason, "dir/f")
}

func (s *RemoveDirSuite) TestAnUntrackedOrIgnoredEntryCounts() {
	root := writeFiles(s.T(), map[string]string{"dir/a.go": "x\n", "dir/.DS_Store": ""})

	_, refused := s.plan(root, remove("dir/a.go"), remove("dir"))

	s.Require().Len(refused, 1)
	s.Contains(refused[0].Reason, "dir/.DS_Store")
}

func (s *RemoveDirSuite) TestANestedDirectoryMustBeRemovedByName() {
	root := writeFiles(s.T(), map[string]string{"dir/sub/a.go": "x\n"})

	_, refused := s.plan(root, remove("dir/sub/a.go"), remove("dir"))
	s.Require().Len(refused, 1)
	s.Equal(string(types.EditDirNotEmpty), refused[0].Code)
	s.Contains(refused[0].Reason, "dir/sub")

	p, refused := s.plan(root, remove("dir/sub/a.go"), remove("dir"), remove("dir/sub"))
	s.Require().Empty(refused)
	s.Equal([]string{"dir/sub", "dir"}, p.RemovesDirs())
	s.Require().NoError(p.Apply())
	s.NoDirExists(filepath.Join(root, "dir"))
}

func (s *RemoveDirSuite) TestACreationUnderTheDirectoryKeepsItNonEmpty() {
	root := writeFiles(s.T(), map[string]string{"dir/a.go": "x\n"})

	_, refused := s.plan(root, remove("dir/a.go"), create("dir/b.go", "y\n"), remove("dir"))

	s.Require().Len(refused, 1)
	s.Contains(refused[0].Reason, "dir/b.go")
}

func (s *RemoveDirSuite) TestAnEntryAddedAfterThePlanRefusesApplyAndWritesNothing() {
	root := writeFiles(s.T(), map[string]string{"dir/a.go": "x\n"})
	p, refused := s.plan(root, move("dir/a.go", "new/a.go"), remove("dir"))
	s.Require().Empty(refused)

	s.Require().NoError(os.WriteFile(filepath.Join(root, "dir", "late.go"), []byte("y\n"), 0o644))
	err := p.Apply()

	s.ErrorIs(err, ErrRefused)
	s.ErrorIs(err, errDirNotEmpty)
	s.Equal("x\n", readFile(s.T(), root, "dir/a.go"))
	s.NoFileExists(filepath.Join(root, "new", "a.go"))
	s.FileExists(filepath.Join(root, "dir", "late.go"))
}

func (s *RemoveDirSuite) TestAnAbsentPathIsRefusedWithItsCode() {
	root := s.T().TempDir()

	_, refused := s.plan(root, remove("gone"))

	s.Require().Len(refused, 1)
	s.Equal("gone", refused[0].Path)
	s.Equal(string(types.EditPathMissing), refused[0].Code)
	s.Contains(refused[0].Reason, "allow_missing")
}

func (s *RemoveDirSuite) TestAllowMissingHoldsAnAbsentDirectoryAsAlready() {
	gone := remove("gone")
	gone.AllowMissing = true

	x := Expand(s.T().Context(), s.T().TempDir(), []types.SpliceChange{gone}, Tree{})

	s.Equal(Expansion{Already: []types.SpliceChange{gone}}, x)
}

func (s *RemoveDirSuite) TestASymlinkToADirectoryIsRefused() {
	root := writeFiles(s.T(), map[string]string{"real/a.go": "x\n"})
	s.Require().NoError(os.Symlink("real", filepath.Join(root, "link")))

	_, refused := s.plan(root, remove("link"))

	s.Require().Len(refused, 1)
	s.Equal("link", refused[0].Path)
	s.Contains(refused[0].Reason, "symlink")
	s.DirExists(filepath.Join(root, "real"))
}

func (s *RemoveDirSuite) TestTheWorkspaceRootIsRefused() {
	root := s.T().TempDir()

	_, refused := s.plan(root, remove("."))

	s.Require().Len(refused, 1)
	s.Contains(refused[0].Reason, "workspace root")
	s.DirExists(root)
}

func (s *RemoveDirSuite) TestTheCheckoutsGitDirectoryIsRefused() {
	root := writeFiles(s.T(), map[string]string{".git/HEAD": "ref: refs/heads/main\n"})

	_, refused := s.plan(root, remove(".git"))

	s.Require().Len(refused, 1)
	s.Equal(".git", refused[0].Path)
	s.Contains(refused[0].Reason, "version control")
	s.FileExists(filepath.Join(root, ".git", "HEAD"))
}
