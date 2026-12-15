package edit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type MoveSuite struct{ suite.Suite }

func TestEditMove(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(MoveSuite))
}

func (s *MoveSuite) TestMoveKeepsBytesAndMode() {
	const body = "\x00test\xff"
	root := writeFiles(s.T(), map[string]string{"a": body})
	s.Require().NoError(os.Chmod(filepath.Join(root, "a"), 0o750))
	move := types.SpliceChange{Kind: types.ChangeMove, Path: "./a", To: "nested/b"}
	x := Expand(s.T().Context(), root, []types.SpliceChange{move}, Tree{})
	s.Require().Empty(x.Refused)
	p := Resolve(root, Request{Moves: x.Moves})
	s.Require().Equal([]types.Move{{From: "a", To: "nested/b"}}, p.Moves())
	s.Require().NoError(p.Apply())
	s.NoFileExists(filepath.Join(root, "a"))
	dest := filepath.Join(root, "nested/b")
	got, err := os.ReadFile(dest)
	s.Require().NoError(err)
	s.Equal(body, string(got))
	info, err := os.Stat(dest)
	s.Require().NoError(err)
	s.Equal(os.FileMode(0o750), info.Mode().Perm())
}

func (s *MoveSuite) TestRefusesConflictingEndpoints() {
	root := writeFiles(s.T(), map[string]string{"a": "one", "b": "two"})
	move := types.Move{From: "a", To: "new"}
	for _, req := range []Request{
		{Moves: []types.Move{{From: "../outside", To: "new"}}},
		{Moves: []types.Move{{From: "a", To: "../outside"}}},
		{Moves: []types.Move{{From: "a", To: "./a"}}},
		{Moves: []types.Move{{From: "missing", To: "new"}}},
		{Moves: []types.Move{{From: "a", To: "b"}}},
		{Moves: []types.Move{move, {From: "b", To: "./new"}}},
		{Moves: []types.Move{move}, Removes: []string{"a"}},
		{Moves: []types.Move{move}, Creates: []Creation{{Path: "new"}}},
	} {
		p := Resolve(root, req)
		s.Empty(p.Moves())
		s.ErrorIs(p.Apply(), ErrRefused, "%+v", req)
	}
}

func (s *MoveSuite) TestLateDestinationRestoresSource() {
	root := writeFiles(s.T(), map[string]string{"a": "original"})
	p := Resolve(root, Request{Moves: []types.Move{{From: "a", To: "b"}}})
	s.Require().Empty(p.Refused())
	s.Require().NoError(os.WriteFile(filepath.Join(root, "b"), []byte("other"), 0o600))
	s.Error(p.Apply())
	for name, want := range map[string]string{"a": "original", "b": "other"} {
		got, err := os.ReadFile(filepath.Join(root, name))
		s.Require().NoError(err)
		s.Equal(want, string(got))
	}
}

func (s *MoveSuite) TestBothEndpointsMustPassPolicy() {
	root := writeFiles(s.T(), map[string]string{"a": "original"})
	for _, denied := range []string{"a", "b"} {
		grade := func(rel string, _, _ []byte) (string, string) {
			if rel == denied {
				return "ownership", "outside lease"
			}
			return "", ""
		}
		p := Resolve(root, Request{Moves: []types.Move{{From: "a", To: "b"}}}, WithGrade(grade))
		s.ErrorIs(p.Apply(), ErrRefused)
		s.FileExists(filepath.Join(root, "a"))
		s.NoFileExists(filepath.Join(root, "b"))
	}
}
