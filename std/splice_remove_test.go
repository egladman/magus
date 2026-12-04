//go:build !wasm

package std

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"
)

type SpliceRemoveSuite struct{ suite.Suite }

func TestSpliceRemove(t *testing.T) { suite.Run(t, new(SpliceRemoveSuite)) }

func (s *SpliceRemoveSuite) TestRemovableRefusesEveryFileYet() {
	s.Equal(`a.go: removal safety is not built yet; plan one splice\remove per file`,
		removable(context.Background(), s.T().TempDir(), "a.go"))
}

func (s *SpliceRemoveSuite) TestTrackedFilesAreNotListedYet() {
	files, err := trackedFiles(context.Background(), s.T().TempDir())("old")

	s.Empty(files)
	s.EqualError(err, `old: listing tracked files is not built yet, so plan one splice\remove per file`)
}
