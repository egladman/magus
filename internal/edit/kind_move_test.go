package edit

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type MoveSuite struct{ suite.Suite }

func TestEditMove(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(MoveSuite))
}

func (s *MoveSuite) TestIsNotBuiltYet() {
	move := types.SpliceChange{Kind: types.ChangeMove, Path: "a.go", To: "b.go"}

	x := Expand(s.T().Context(), writeFiles(s.T(), map[string]string{"a.go": "x\n"}), []types.SpliceChange{move}, Tree{})

	s.Equal(Expansion{Refused: []types.Refusal{
		{Path: "a.go", Reason: `move is not built yet; create the file at its new path with splice\create, then remove this one with splice\remove`},
	}}, x)
}

func (s *MoveSuite) TestResolveDoesNotResolveAMoveYet() {
	root := writeFiles(s.T(), map[string]string{"a.go": "x\n"})

	p := Resolve(root, Request{Moves: []types.Move{{From: "a.go", To: "b.go"}}})

	s.Equal([]types.Refusal{{Path: "a.go", Reason: "a move is not resolved yet; " +
		`create the file at its new path with splice\create, then remove this one with splice\remove`}}, p.Refused())
	s.Empty(p.Moves())
}
