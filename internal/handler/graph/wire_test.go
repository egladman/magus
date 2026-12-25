package graph

import (
	"testing"

	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"

	graphv1 "github.com/egladman/magus/proto/gen/go/magus/graph/v1alpha1"
	"github.com/egladman/magus/types"
)

// wireSuite pins that a node's and an edge's codes and cuts reach the wire. A browser then
// tells a cut value from a whole one.
type wireSuite struct{ suite.Suite }

func TestWireSuite(t *testing.T) { suite.Run(t, new(wireSuite)) }

func (s *wireSuite) TestANodeCarriesItsCodesAndCuts() {
	got := nodesToProto([]types.KnowledgeNode{{ID: "doc:a", Kind: "doc", Label: "a",
		Attrs:       map[string]string{"refs": "x"},
		Diagnostics: []types.DiagnosticCode{types.DanglingDocReference, types.AttrValueCut},
		Cut:         []string{types.CutAttr("refs"), types.CutLabel}}})
	s.Require().Len(got, 1)
	want := &graphv1.Node{Id: "doc:a", Kind: "doc", Label: "a", Attrs: map[string]string{"refs": "x"},
		Diagnostics: []string{"MGS7002", "MGS7008"}, Cut: []string{"attrs.refs", "label"}}
	s.True(proto.Equal(want, got[0]), "got %v", got[0])
}

func (s *wireSuite) TestAnEdgeCarriesItsCodesAndCuts() {
	got := edgesToProto([]types.KnowledgeEdge{{Source: "doc:a", Target: "doc:b", Relation: types.RelationImports,
		Attrs:       map[string]string{"refs": "x"},
		Diagnostics: []types.DiagnosticCode{types.AttrValueCut},
		Cut:         []string{types.CutAttr("refs")}}})
	s.Require().Len(got, 1)
	want := &graphv1.Edge{Source: "doc:a", Target: "doc:b", Relation: string(types.RelationImports),
		Attrs: map[string]string{"refs": "x"}, Diagnostics: []string{"MGS7008"}, Cut: []string{"attrs.refs"}}
	s.True(proto.Equal(want, got[0]), "got %v", got[0])
}

func (s *wireSuite) TestAWholeNodeCarriesNoCodes() {
	got := nodesToProto([]types.KnowledgeNode{{ID: "doc:a", Kind: "doc"}})
	s.Require().Len(got, 1)
	s.True(proto.Equal(&graphv1.Node{Id: "doc:a", Kind: "doc"}, got[0]), "got %v", got[0])
}
