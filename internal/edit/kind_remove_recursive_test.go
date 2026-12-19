package edit

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type RemoveRecursiveSuite struct{ suite.Suite }

func TestEditRemoveRecursive(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RemoveRecursiveSuite))
}

func (s *RemoveRecursiveSuite) TestIsNotBuiltYet() {
	recursive := remove("dir")
	recursive.Recursive = true

	x := Expand(s.T().Context(), writeFiles(s.T(), map[string]string{"dir/a.go": "x\n"}), []types.SpliceChange{recursive}, Tree{})

	s.Equal(Expansion{Refused: []types.Refusal{
		{Path: "dir", Reason: `recursive removal is not built; plan one splice\remove per entry, then one for the directory`},
	}}, x)
}

func (s *RemoveRecursiveSuite) TestKeptFilesAreThePlansReport() {
	root := writeFiles(s.T(), map[string]string{"dir/a.go": "x\n"})
	kept := []types.Refusal{{Path: "dir/a.go", Reason: "untracked and not written by this job"}}

	p := Resolve(root, Request{Kept: kept})

	s.Empty(p.Refused())
	s.Equal(kept, p.Kept())
	s.Empty(p.Files())
}
