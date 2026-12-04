package edit

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type PatchSuite struct{ suite.Suite }

func TestEditPatch(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(PatchSuite))
}

func (s *PatchSuite) TestIsNotBuiltYet() {
	patch := types.SpliceChange{Kind: types.ChangePatch, Diff: "--- a/a.go\n+++ b/a.go\n"}

	x := Expand(s.T().Context(), writeFiles(s.T(), map[string]string{"a.go": "x\n"}), []types.SpliceChange{patch}, Tree{})

	s.Equal(Expansion{Refused: []types.Refusal{
		{Reason: `patch is not built yet; plan each edit with splice\replace, splice\create or splice\remove`},
	}}, x)
}
