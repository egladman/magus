//go:build !wasm

package std

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
)

type SpliceDiffSuite struct {
	suite.Suite
	root string
}

func TestSpliceDiff(t *testing.T) { suite.Run(t, new(SpliceDiffSuite)) }

func (s *SpliceDiffSuite) SetupTest() {
	s.root = filesystem.ResolveRulePath(s.T().TempDir())
}

func (s *SpliceDiffSuite) inRoot() context.Context {
	return WithCurrentWorkingDirectory(context.Background(), s.root)
}

func (s *SpliceDiffSuite) TestNamedPathsAreNotBuiltYet() {
	p, err := SplicePlan(s.inRoot(), []types.SpliceChange{{Kind: types.ChangeCreate, Path: "b.go", New: "package b\n"}})
	s.Require().NoError(err)
	s.Require().Empty(p.Refused)

	got, err := SpliceDiff(s.inRoot(), p, types.DiffOptions{Paths: []string{"b.go"}})

	s.Require().NoError(err)
	s.Require().NotNil(got.Error)
	s.Equal(refusedDiagnostic("b.go: DiffOptions.paths is not built yet; leave paths unset to diff every file"), *got.Error)
}
