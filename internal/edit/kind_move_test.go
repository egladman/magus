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

func (s *MoveSuite) TestReplacementsUseOriginalPositionsInEitherOrder() {
	move := types.SpliceChange{Kind: types.ChangeMove, Path: "./a", To: "nested/b"}
	first := replace("a", "one", "longer")
	last := replace("./nested/b", "two", "end")
	var digest string
	for _, changes := range [][]types.SpliceChange{{move, first, last}, {last, first, move}} {
		root := writeFiles(s.T(), map[string]string{"a": "one two"})
		s.Require().NoError(os.Chmod(filepath.Join(root, "a"), 0o750))
		x := Expand(s.T().Context(), root, changes, Tree{})
		s.Require().Empty(x.Refused)
		p := Resolve(root, Request{Moves: x.Moves, Sites: x.Sites})
		s.Require().Empty(p.Refused())
		s.Equal([]types.Move{{From: "a", To: "nested/b"}}, p.Moves())
		s.Require().Len(p.Spans(), 2)
		s.Equal("a", p.Spans()[1].Path)
		s.Equal(5, p.Spans()[1].Start.Column)
		if digest != "" {
			s.Equal(digest, p.Digest())
		}
		digest = p.Digest()
		s.Require().NoError(p.Apply())
		s.NoFileExists(filepath.Join(root, "a"))
		s.Equal("longer end", readFile(s.T(), root, "nested/b"))
		info, err := os.Stat(filepath.Join(root, "nested/b"))
		s.Require().NoError(err)
		s.Equal(os.FileMode(0o750), info.Mode().Perm())
	}
}

func (s *MoveSuite) TestMoveDoesNotHideAmbiguityOrChains() {
	move := types.SpliceChange{Kind: types.ChangeMove, Path: "a", To: "b"}
	root := writeFiles(s.T(), map[string]string{"a": "one two two"})
	for _, changes := range [][]types.SpliceChange{
		{move, replace("b", "two", "end")},
		{replace("b", "two", "end"), move},
		{replace("b", "one", "two"), move, replace("a", "two two", "one")},
		{move, {Kind: types.ChangeCreate, Path: "a", New: "one two two"}},
		{move, {Kind: types.ChangeRemove, Path: "./b"}},
		{move, move},
	} {
		x := Expand(s.T().Context(), root, changes, Tree{})
		s.NotEmpty(x.Refused, "%+v", changes)
	}
}

func (s *MoveSuite) TestMoveGradesAndSpendsOnlyTheFinalWrites() {
	root := writeFiles(s.T(), map[string]string{"a": "one two"})
	req := Request{
		Moves: []types.Move{{From: "a", To: "b"}},
		Sites: []Site{site("./b", 1, 5, "two", "end"), site("a", 1, 1, "one", "longer")},
	}
	var writes []string
	record := func(rel string, before, after []byte) (string, string) {
		writes = append(writes, rel)
		if rel == "a" {
			s.Equal("one two", string(before))
			s.Nil(after)
		} else {
			s.Nil(before)
			s.Equal("longer end", string(after))
		}
		return "", ""
	}
	p := Resolve(root, req, WithGrade(record), WithSpend(record))
	s.Require().Empty(p.Refused())
	s.Equal([]string{"a", "b"}, writes)
	s.Require().Len(p.Files(), 2)
	s.Equal(digest([]byte("one two")), p.Files()[0].DigestBefore)
	s.Equal(digest([]byte("longer end")), p.Files()[1].DigestAfter)
	s.Require().NoError(p.Apply())
	s.Equal([]string{"a", "b", "a", "b"}, writes)
	s.Equal("longer end", readFile(s.T(), root, "b"))
}

func (s *MoveSuite) TestMoveRejectsOverlapAcrossEndpoints() {
	root := writeFiles(s.T(), map[string]string{"a": "one"})
	p := Resolve(root, Request{
		Moves: []types.Move{{From: "a", To: "new"}},
		Sites: []Site{site("a", 1, 1, "one", "x"), site("./new", 1, 2, "ne", "y")},
	}, WithGrade(func(string, []byte, []byte) (string, string) {
		s.Fail("graded a move with overlapping sites")
		return "", ""
	}))
	s.Require().Len(p.Refused(), 1)
	s.Contains(p.Refused()[0].Reason, "overlaps")
	s.ErrorIs(p.Apply(), ErrRefused)
}

func (s *MoveSuite) TestStaleSourceRollsBackEditedDestination() {
	root := writeFiles(s.T(), map[string]string{"z": "original"})
	p := Resolve(root, Request{
		Moves: []types.Move{{From: "z", To: "a"}},
		Sites: []Site{site("a", 1, 1, "original", "new")},
	})
	s.Require().Empty(p.Refused())
	s.Require().NoError(os.WriteFile(filepath.Join(root, "z"), []byte("other"), 0o600))
	s.Error(p.Apply())
	s.Equal("other", readFile(s.T(), root, "z"))
	s.NoFileExists(filepath.Join(root, "a"))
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
	p := Resolve(root, Request{
		Moves: []types.Move{{From: "a", To: "b"}},
		Sites: []Site{site("a", 1, 1, "original", "new")},
	})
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
