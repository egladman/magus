package edit

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type CreateModeSuite struct{ suite.Suite }

func TestEditCreateMode(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(CreateModeSuite))
}

func (s *CreateModeSuite) TestIsNotBuiltYet() {
	executable := create("run.sh", "#!/bin/sh\n")
	executable.Mode = types.FileExecutable

	x := Expand(s.T().Context(), writeFiles(s.T(), nil), []types.SpliceChange{executable}, Tree{})

	s.Equal(Expansion{Refused: []types.Refusal{
		{Path: "run.sh", Reason: "create mode is not built yet; leave mode unset to create a regular file"},
	}}, x)
}

func (s *CreateModeSuite) mode(root, rel string) fs.FileMode {
	info, err := os.Stat(filepath.Join(root, rel))
	s.Require().NoError(err)
	return info.Mode().Perm()
}

func (s *CreateModeSuite) TestResolveStagesAnExecutableCreation0755() {
	root := writeFiles(s.T(), nil)

	p := Resolve(root, Request{Creates: []Creation{{Path: "run.sh", Content: "#!/bin/sh\n", Mode: types.FileExecutable}}})
	s.Require().Empty(p.Refused())
	s.Require().NoError(p.Apply())

	s.Equal(fs.FileMode(0o755), s.mode(root, "run.sh"))
	s.Equal(types.FileExecutable, p.Files()[0].Mode)
}

func (s *CreateModeSuite) TestResolveStagesARegularCreation0644() {
	root := writeFiles(s.T(), nil)

	p := Resolve(root, Request{Creates: []Creation{{Path: "a.go", Content: "package a\n"}}})
	s.Require().NoError(p.Apply())

	s.Equal(fs.FileMode(0o644), s.mode(root, "a.go"))
	s.Empty(p.Files()[0].Mode)
}
