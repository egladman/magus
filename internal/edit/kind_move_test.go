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

func (s *MoveSuite) refusesMove(req Request) {
	root := writeFiles(s.T(), map[string]string{"a": "one", "b": "two"})
	p := Resolve(root, req)
	s.Empty(p.Moves())
	s.ErrorIs(p.Apply(), ErrRefused, "%+v", req)
}

func (s *MoveSuite) TestRefusesSourceOutsideTheWorkspace() {
	s.refusesMove(Request{Moves: []types.Move{{From: "../outside", To: "new"}}})
}

func (s *MoveSuite) TestRefusesDestinationOutsideTheWorkspace() {
	s.refusesMove(Request{Moves: []types.Move{{From: "a", To: "../outside"}}})
}

func (s *MoveSuite) TestRefusesMoveOntoItself() {
	s.refusesMove(Request{Moves: []types.Move{{From: "a", To: "./a"}}})
}

func (s *MoveSuite) TestRefusesMissingSource() {
	s.refusesMove(Request{Moves: []types.Move{{From: "missing", To: "new"}}})
}

func (s *MoveSuite) TestRefusesExistingDestination() {
	s.refusesMove(Request{Moves: []types.Move{{From: "a", To: "b"}}})
}

func (s *MoveSuite) TestRefusesTwoMovesToOneDestination() {
	s.refusesMove(Request{Moves: []types.Move{{From: "a", To: "new"}, {From: "b", To: "./new"}}})
}

func (s *MoveSuite) TestRefusesMoveOfARemovedSource() {
	s.refusesMove(Request{Moves: []types.Move{{From: "a", To: "new"}}, Removes: []string{"a"}})
}

func (s *MoveSuite) TestRefusesMoveOntoACreatedFile() {
	s.refusesMove(Request{Moves: []types.Move{{From: "a", To: "new"}}, Creates: []Creation{{Path: "new"}}})
}

func (s *MoveSuite) TestLateDestinationRestoresSource() {
	root := writeFiles(s.T(), map[string]string{"a": "original"})
	p := Resolve(root, Request{Moves: []types.Move{{From: "a", To: "b"}}})
	s.Require().Empty(p.Refused())
	s.Require().NoError(os.WriteFile(filepath.Join(root, "b"), []byte("other"), 0o600))
	s.Error(p.Apply())
	s.Equal("original", readFile(s.T(), root, "a"))
	s.Equal("other", readFile(s.T(), root, "b"))
}

func (s *MoveSuite) denyEndpoint(denied string) {
	root := writeFiles(s.T(), map[string]string{"a": "original"})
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

func (s *MoveSuite) TestSourceMustPassPolicy() { s.denyEndpoint("a") }

func (s *MoveSuite) TestDestinationMustPassPolicy() { s.denyEndpoint("b") }
