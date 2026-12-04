package edit

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type PruneSuite struct{ suite.Suite }

func TestEditPrune(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(PruneSuite))
}

func (s *PruneSuite) TestADirectoryThePlanEmptiesIsNotPrunedYet() {
	root := writeFiles(s.T(), map[string]string{"dir/a.go": "x\n"})

	p := Resolve(root, Request{Removes: []string{"dir/a.go"}})
	s.Require().NoError(p.Apply())

	s.Empty(p.Pruned())
	s.DirExists(filepath.Join(root, "dir"))
	s.NoFileExists(filepath.Join(root, "dir", "a.go"))
}
