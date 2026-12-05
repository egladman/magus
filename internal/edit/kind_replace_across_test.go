package edit

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type ReplaceAcrossSuite struct{ suite.Suite }

func TestEditReplaceAcross(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ReplaceAcrossSuite))
}

func (s *ReplaceAcrossSuite) TestIsNotBuiltYet() {
	across := replace("", "x", "y")
	across.Paths = []string{"a.go", "b.go"}

	x := Expand(s.T().Context(), writeFiles(s.T(), map[string]string{"a.go": "x\n"}), []types.SpliceChange{across}, Tree{})

	s.Equal(Expansion{Refused: []types.Refusal{
		{Path: "a.go", Reason: `replaceAcross is not built yet; plan one splice\replace per path`},
	}}, x)
}
