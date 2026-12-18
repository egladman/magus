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

func across(c types.SpliceChange, paths ...string) types.SpliceChange {
	c.Path = ""
	c.Paths = paths
	return c
}

func (s *ReplaceAcrossSuite) TestEveryHoldingFileIsReplaced() {
	root := writeFiles(s.T(), map[string]string{"a.go": "x\n", "b.go": "x\n"})

	x := Expand(s.T().Context(), root, []types.SpliceChange{across(replace("", "x", "y"), "a.go", "b.go")}, Tree{})

	s.Equal(Expansion{Sites: []Site{site("a.go", 1, 1, "x", "y"), site("b.go", 1, 1, "x", "y")}}, x)
}

func (s *ReplaceAcrossSuite) TestAFileWithNoMatchIsSkipped() {
	root := writeFiles(s.T(), map[string]string{"a.go": "x\n", "c.go": "z\n"})

	x := Expand(s.T().Context(), root, []types.SpliceChange{across(replace("", "x", "y"), "a.go", "c.go")}, Tree{})

	s.Equal(Expansion{Sites: []Site{site("a.go", 1, 1, "x", "y")}}, x)
}

func (s *ReplaceAcrossSuite) TestNothingMatchedAnywhereRefusesNamingThePaths() {
	root := writeFiles(s.T(), map[string]string{"a.go": "alpha\n", "b.go": "beta\n"})

	x := Expand(s.T().Context(), root, []types.SpliceChange{across(replace("", "gamma", "delta"), "a.go", "b.go")}, Tree{})

	s.Require().Len(x.Refused, 1)
	s.Empty(x.Sites)
	s.Contains(x.Refused[0].Reason, "a.go: not found; the file holds neither old nor new")
	s.Contains(x.Refused[0].Reason, "b.go: not found; the file holds neither old nor new")
	s.Contains(x.Refused[0].Reason, "the nearest text is line 1")
}

func (s *ReplaceAcrossSuite) TestARerunReadsAsApplied() {
	root := writeFiles(s.T(), map[string]string{"a.go": "y\n", "b.go": "y\n", "c.go": "z\n"})

	x := Expand(s.T().Context(), root, []types.SpliceChange{across(replace("", "x", "y"), "a.go", "b.go", "c.go")}, Tree{})

	s.Equal(Expansion{Already: []types.SpliceChange{replace("a.go", "x", "y"), replace("b.go", "x", "y")}}, x)
}

func (s *ReplaceAcrossSuite) TestOnceRefusesAFileHoldingOldTwice() {
	root := writeFiles(s.T(), map[string]string{"a.go": "x\nx\n", "b.go": "x\n"})

	x := Expand(s.T().Context(), root, []types.SpliceChange{across(replace("", "x", "y"), "a.go", "b.go")}, Tree{})

	s.Require().Len(x.Refused, 1)
	s.Equal("a.go", x.Refused[0].Path)
	s.Contains(x.Refused[0].Reason, "old occurs 2 times")
}

func (s *ReplaceAcrossSuite) TestAPathNamedTwiceRefused() {
	root := writeFiles(s.T(), map[string]string{"a.go": "x\n"})

	x := Expand(s.T().Context(), root, []types.SpliceChange{across(replace("", "x", "y"), "a.go", "./a.go")}, Tree{})

	s.Equal(Expansion{Refused: []types.Refusal{{Path: "a.go", Reason: "path named twice; name each file once"}}}, x)
}

func (s *ReplaceAcrossSuite) TestAnAcrossRegexWhoseOutputRematchesRefused() {
	root := writeFiles(s.T(), map[string]string{"a.go": "x\n", "b.go": "x\n"})

	x := Expand(s.T().Context(), root, []types.SpliceChange{across(replaceRegex("", "x", "xx"), "a.go", "b.go")}, Tree{})

	s.Require().Len(x.Refused, 2)
	s.Equal("a.go", x.Refused[0].Path)
	s.Equal("b.go", x.Refused[1].Path)
	s.Contains(x.Refused[0].Reason, "the pattern matches its own output")
}
