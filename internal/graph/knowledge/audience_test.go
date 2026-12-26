package knowledge

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type PlacementSuite struct {
	suite.Suite
	g *Graph
}

func TestPlacement(t *testing.T) { suite.Run(t, new(PlacementSuite)) }

// SetupTest builds the shape that misplaced types/checkout: every importer outside its
// subtree also imports internal/checkout. A generated bridge and a child package import it
// too, and neither counts.
func (s *PlacementSuite) SetupTest() {
	s.g = NewGraph()
	for _, d := range []string{
		"cmd/app", "internal/checkout", "internal/checkout/gen/bridge", "internal/disk", "types/checkout",
		"types/checkout/sub", "libs/shared", "a", "b", "p", "p/q", "x",
	} {
		s.g.AddNode(types.KnowledgeNode{ID: "dir:" + d, Kind: types.KindDir, Label: d, Source: d, Attrs: map[string]string{types.AttrLanguage: "go"}})
	}
	for _, e := range [][2]string{
		{"cmd/app", "internal/checkout"}, {"cmd/app", "types/checkout"},
		{"internal/disk", "internal/checkout"}, {"internal/disk", "types/checkout"},
		{"internal/checkout", "types/checkout"}, {"internal/checkout/gen/bridge", "types/checkout"},
		{"types/checkout/sub", "types/checkout"},
		{"a", "libs/shared"}, {"b", "libs/shared"},
		{"p", "x"}, {"p/q", "x"}, {"p", "p/q"},
	} {
		s.g.AddEdge(types.KnowledgeEdge{Source: "dir:" + e[0], Target: "dir:" + e[1], Relation: types.RelationImports, Confidence: types.ConfidenceExtracted, Score: 1})
	}
}

func (s *PlacementSuite) TestOwnerOfTheWholeAudience() {
	d, err := s.g.Dir("types/checkout", nil)
	s.Require().NoError(err)
	s.Equal(types.DirPlacement{Audience: []string{"cmd/app", "internal/checkout", "internal/disk"}, Owner: "internal/checkout"}, d.Placement)
}

func (s *PlacementSuite) TestSharedWhenNoMemberOwnsTheRest() {
	d, err := s.g.Dir("libs/shared", nil)
	s.Require().NoError(err)
	s.Equal(types.DirPlacement{Audience: []string{"a", "b"}}, d.Placement)
}

func (s *PlacementSuite) TestOutermostOwnerWinsWhenTwoQualify() {
	d, err := s.g.Dir("x", nil)
	s.Require().NoError(err)
	s.Equal(types.DirPlacement{Audience: []string{"p", "p/q"}, Owner: "p"}, d.Placement)
}

func (s *PlacementSuite) TestNoImporterIsAnEmptyAudience() {
	d, err := s.g.Dir("cmd/app", nil)
	s.Require().NoError(err)
	s.Equal(types.DirPlacement{Audience: []string{}}, d.Placement)
}

func (s *PlacementSuite) TestExplainCarriesThePlacementOfADirOnly() {
	out, ok := s.g.Explain("dir:types/checkout")
	s.Require().True(ok)
	s.Require().NotNil(out.Placement)
	s.Equal("internal/checkout", out.Placement.Owner)

	s.g.AddNode(types.KnowledgeNode{ID: "file:cmd/app/main.go", Kind: types.KindFile, Label: "cmd/app/main.go", Source: "cmd/app/main.go"})
	file, ok := s.g.Explain("file:cmd/app/main.go")
	s.Require().True(ok)
	s.Nil(file.Placement)
}

func (s *PlacementSuite) TestReachIsTheParentOfTheLastNarrowingSegment() {
	reach, declared := pathReach("libs/foo/internal/bar", []string{"internal"})
	s.True(declared)
	s.Equal("libs/foo", reach)

	reach, _ = pathReach("a/internal/b/internal/c", []string{"internal"})
	s.Equal("a/internal/b", reach, "the innermost segment narrows most")

	reach, _ = pathReach("internal/checkout/types", []string{"internal"})
	s.Equal(".", reach)
}

func (s *PlacementSuite) TestReachWithNoNarrowingSegmentIsTheRoot() {
	reach, declared := pathReach("types/checkout", []string{"internal"})
	s.True(declared)
	s.Equal(".", reach)
}

func (s *PlacementSuite) TestReachWithNoSegmentsIsUndeclared() {
	reach, declared := pathReach("internal/checkout", nil)
	s.False(declared)
	s.Empty(reach)
}
