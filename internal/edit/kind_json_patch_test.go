package edit

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type JSONPatchSuite struct{ suite.Suite }

func TestEditJSONPatch(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(JSONPatchSuite))
}

func (s *JSONPatchSuite) TestIsNotBuiltYet() {
	jsonPatch := types.SpliceChange{Kind: types.ChangeJSONPatch, Path: "conf.json"}

	x := Expand(s.T().Context(), writeFiles(s.T(), map[string]string{"conf.json": "{}\n"}), []types.SpliceChange{jsonPatch}, Tree{})

	s.Equal(Expansion{Refused: []types.Refusal{
		{Path: "conf.json", Reason: `jsonPatch is not built yet; replace the text with splice\replace`},
	}}, x)
}
