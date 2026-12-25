package knowledge

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestMain(m *testing.M) {
	testkit.Main(m, "MAGUS_CONFORMANCE_GRAPH", "MAGUS_CONFORMANCE_HISTORY")
}

func TestQualified(t *testing.T) {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "spell:go", Kind: types.KindSpell, Label: "go"})
	g.AddNode(types.KnowledgeNode{ID: "op:go:go-build", Kind: types.KindOp, Label: "go-build"})
	g.AddEdge(types.KnowledgeEdge{Source: "spell:go", Target: "op:go:go-build", Relation: types.RelationContains})

	q := Qualified(g, "web")
	out := q.Output()

	ids := make([]string, len(out.Nodes))
	for i, n := range out.Nodes {
		ids[i] = n.ID
	}
	assert.ElementsMatch(t, []string{"web//spell:go", "web//op:go:go-build"}, ids)
	require.Len(t, out.Links, 1)
	assert.Equal(t, types.KnowledgeEdge{
		Source: "web//spell:go", Target: "web//op:go:go-build", Relation: types.RelationContains,
	}, out.Links[0])

	// The original graph is untouched: its IDs stay unqualified.
	for _, n := range g.Nodes() {
		assert.NotContains(t, n.ID, QualifierSep, "Qualified must not mutate the input graph")
	}
}

// Edge attrs get the control-char strip node attrs get, never alias the caller's map, and
// fold across copies of one edge the way node attrs do: the kept edge's values win and it
// takes the keys only the other carries.
func TestDirEdgeAttrsAreSanitizedAndFilledOnMerge(t *testing.T) {
	g := NewGraph()
	in := map[string]string{types.AttrTransport: "ht\x1btp"}
	declared := types.KnowledgeEdge{Source: "dir:a", Target: "dir:b", Relation: types.RelationImports,
		Confidence: types.ConfidenceInferred, Score: 0.5, Attrs: in}
	g.AddEdge(declared)
	in[types.AttrTransport] = "mutated"
	require.Len(t, g.Edges(), 1)
	assert.Equal(t, map[string]string{types.AttrTransport: "http"}, g.Edges()[0].Attrs)

	g.AddEdge(types.KnowledgeEdge{Source: "dir:a", Target: "dir:b", Relation: types.RelationImports,
		Confidence: types.ConfidenceExtracted, Score: 1, Attrs: map[string]string{types.AttrLanguage: "go", types.AttrTransport: "grpc"}})
	assert.Equal(t, types.KnowledgeEdge{Source: "dir:a", Target: "dir:b", Relation: types.RelationImports,
		Confidence: types.ConfidenceExtracted, Score: 1,
		Attrs: map[string]string{types.AttrLanguage: "go", types.AttrTransport: "grpc"}}, g.Edges()[0])

	g.ensureAdj()
	g.AddEdge(declared)
	assert.Equal(t, map[string]string{types.AttrLanguage: "go", types.AttrTransport: "grpc"}, g.Edges()[0].Attrs,
		"a weaker copy fills nothing the kept edge already holds")
	g.AddEdge(types.KnowledgeEdge{Source: "dir:a", Target: "dir:b", Relation: types.RelationImports,
		Confidence: types.ConfidenceInferred, Score: 0.1, Attrs: map[string]string{types.AttrBuildTags: "js,wasm"}})
	want := map[string]string{types.AttrLanguage: "go", types.AttrTransport: "grpc", types.AttrBuildTags: "js,wasm"}
	assert.Equal(t, want, g.Edges()[0].Attrs)
	g.ensureAdj()
	assert.Equal(t, want, g.adj.edges[g.adj.out.at(g.adj.ids["dir:a"])[0].edge].Attrs)

	g.AddEdge(types.KnowledgeEdge{Source: "dir:a", Target: "dir:c", Relation: types.RelationImports,
		Confidence: types.ConfidenceExtracted, Score: 1, Attrs: map[string]string{}})
	assert.Nil(t, g.Edges()[1].Attrs, "an empty map normalizes to absent")
}

// cutMarkSuite pins that Cut names each value a cap cut, and that an attribute cut puts
// AttrValueCut on its node. Through a merge, a mark follows the value it describes.
type cutMarkSuite struct {
	suite.Suite
	long string
}

func TestCutMarkSuite(t *testing.T) { suite.Run(t, new(cutMarkSuite)) }

func (s *cutMarkSuite) SetupTest() { s.long = strings.Repeat("v", maxAttrLen+1) }

func (s *cutMarkSuite) node(g *Graph, id string) types.KnowledgeNode {
	n, ok := g.node(id)
	s.Require().True(ok)
	return n
}

func (s *cutMarkSuite) edge(confidence string, attrs map[string]string) types.KnowledgeEdge {
	return types.KnowledgeEdge{Source: "doc:a", Target: "doc:b", Relation: types.RelationImports,
		Confidence: confidence, Attrs: attrs}
}

// cut is v past its cap, cut back to it: what the graph keeps of v.
func cut(v string, limit int) string { return v[:limit] }

func (s *cutMarkSuite) TestACutAttrIsNamedAndCoded() {
	mid := strings.Repeat("v", maxLabelLen+1)
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Attrs: map[string]string{"b": s.long, "a": s.long, "mid": mid}})
	short := cut(s.long, maxAttrLen)
	s.Equal(types.KnowledgeNode{ID: "doc:a", Attrs: map[string]string{"a": short, "b": short, "mid": mid},
		Cut:         []string{types.CutAttr("a"), types.CutAttr("b")},
		Diagnostics: []types.DiagnosticCode{types.AttrValueCut}}, s.node(g, "doc:a"))
}

func (s *cutMarkSuite) TestACutFieldIsNamedWithoutACode() {
	label, doc, src := strings.Repeat("l", maxLabelLen+1), strings.Repeat("d", maxDocLen+1), strings.Repeat("s", maxSrcLen+1)
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Label: label, Doc: doc, Source: src})
	s.Equal(types.KnowledgeNode{ID: "doc:a", Label: cut(label, maxLabelLen), Doc: cut(doc, maxDocLen),
		Source: cut(src, maxSrcLen), Cut: []string{types.CutDoc, types.CutLabel, types.CutSource}}, s.node(g, "doc:a"))
}

// An attribute named "doc" and the Doc field are cut apart.
func (s *cutMarkSuite) TestAnAttrNamedLikeAFieldKeepsItsOwnName() {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Doc: "short", Attrs: map[string]string{AttrDoc: s.long}})
	s.Equal(types.KnowledgeNode{ID: "doc:a", Doc: "short", Attrs: map[string]string{AttrDoc: cut(s.long, maxAttrLen)},
		Cut: []string{types.CutAttr(AttrDoc)}, Diagnostics: []types.DiagnosticCode{types.AttrValueCut}}, s.node(g, "doc:a"))
}

// The second pass sees a value within the cap, so only the carried mark still names it.
func (s *cutMarkSuite) TestTheMarkSurvivesASecondPass() {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Label: strings.Repeat("l", maxLabelLen+1), Attrs: map[string]string{"a": s.long}})
	first := s.node(g, "doc:a")
	again := NewGraph()
	again.AddNode(first)
	s.Equal(types.KnowledgeNode{ID: "doc:a", Label: first.Label, Attrs: first.Attrs,
		Cut:         []string{types.CutAttr("a"), types.CutLabel},
		Diagnostics: []types.DiagnosticCode{types.AttrValueCut}}, s.node(again, "doc:a"))
}

func (s *cutMarkSuite) TestAMarkNamingAGoneValueIsDropped() {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Attrs: map[string]string{"a": "short"},
		Cut: []string{types.CutAttr("a"), types.CutAttr("gone"), types.CutDoc}, Diagnostics: []types.DiagnosticCode{types.AttrValueCut}})
	s.Equal(types.KnowledgeNode{ID: "doc:a", Attrs: map[string]string{"a": "short"},
		Cut: []string{types.CutAttr("a")}, Diagnostics: []types.DiagnosticCode{types.AttrValueCut}}, s.node(g, "doc:a"))

	g.AddNode(types.KnowledgeNode{ID: "doc:b", Cut: []string{types.CutAttr("gone")},
		Diagnostics: []types.DiagnosticCode{types.AttrValueCut}})
	s.Equal(types.KnowledgeNode{ID: "doc:b"}, s.node(g, "doc:b"), "the code goes with its last mark")
}

func (s *cutMarkSuite) TestANodeCarriesEveryDiagnostic() {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Diagnostics: []types.DiagnosticCode{types.DanglingDocReference}})
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Attrs: map[string]string{"a": s.long},
		Diagnostics: []types.DiagnosticCode{types.UnresolvableBuzzImport, types.DanglingDocReference}})
	s.Equal([]types.DiagnosticCode{types.UnresolvableBuzzImport, types.DanglingDocReference, types.AttrValueCut},
		s.node(g, "doc:a").Diagnostics)
}

func (s *cutMarkSuite) TestAnEdgeNamesItsCut() {
	prov := strings.Repeat("p", maxSrcLen+1)
	g := NewGraph()
	g.AddEdge(types.KnowledgeEdge{Source: "doc:a", Target: "doc:b", Relation: types.RelationImports,
		Provenance: prov, Attrs: map[string]string{"a": s.long}})
	s.Require().Len(g.Edges(), 1)
	s.Equal(types.KnowledgeEdge{Source: "doc:a", Target: "doc:b", Relation: types.RelationImports,
		Provenance: cut(prov, maxSrcLen), Attrs: map[string]string{"a": cut(s.long, maxAttrLen)},
		Cut:         []string{types.CutAttr("a"), types.CutProvenance},
		Diagnostics: []types.DiagnosticCode{types.AttrValueCut}}, g.Edges()[0])
}

func (s *cutMarkSuite) TestANodeMergeKeepsOnlyTheKeptValuesMarks() {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Label: "first", Attrs: map[string]string{"a": "first"}})
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Label: strings.Repeat("l", maxLabelLen+1),
		Attrs: map[string]string{"a": s.long, "b": s.long}})
	short := cut(s.long, maxAttrLen)
	s.Equal(types.KnowledgeNode{ID: "doc:a", Label: "first", Attrs: map[string]string{"a": "first", "b": short},
		Cut: []string{types.CutAttr("b")}, Diagnostics: []types.DiagnosticCode{types.AttrValueCut}}, s.node(g, "doc:a"))

	doc := strings.Repeat("d", maxDocLen+1)
	g.AddNode(types.KnowledgeNode{ID: "doc:a", Doc: doc, Attrs: map[string]string{"c": s.long}})
	s.Equal(types.KnowledgeNode{ID: "doc:a", Label: "first", Doc: cut(doc, maxDocLen),
		Attrs:       map[string]string{"a": "first", "b": short, "c": short},
		Cut:         []string{types.CutAttr("b"), types.CutAttr("c"), types.CutDoc},
		Diagnostics: []types.DiagnosticCode{types.AttrValueCut}}, s.node(g, "doc:a"))
}

func (s *cutMarkSuite) TestAStrongerEdgeDropsTheWeakerCopysMark() {
	g := NewGraph()
	g.AddEdge(s.edge(types.ConfidenceInferred, map[string]string{"a": s.long}))
	g.AddEdge(s.edge(types.ConfidenceExtracted, map[string]string{"a": "kept"}))
	s.Require().Len(g.Edges(), 1)
	s.Equal(s.edge(types.ConfidenceExtracted, map[string]string{"a": "kept"}), g.Edges()[0])
}

func (s *cutMarkSuite) TestAKeptEdgeTakesTheMarkOfAKeyItFills() {
	g := NewGraph()
	g.AddEdge(s.edge(types.ConfidenceExtracted, map[string]string{"a": "kept"}))
	g.AddEdge(s.edge(types.ConfidenceInferred, map[string]string{"b": s.long}))
	s.Require().Len(g.Edges(), 1)
	want := s.edge(types.ConfidenceExtracted, map[string]string{"a": "kept", "b": cut(s.long, maxAttrLen)})
	want.Cut, want.Diagnostics = []string{types.CutAttr("b")}, []types.DiagnosticCode{types.AttrValueCut}
	s.Equal(want, g.Edges()[0])
}

func TestUnionIntoDistinctWorkspaces(t *testing.T) {
	a := NewGraph()
	a.AddNode(types.KnowledgeNode{ID: "spell:go", Kind: types.KindSpell})
	b := NewGraph()
	b.AddNode(types.KnowledgeNode{ID: "spell:go", Kind: types.KindSpell}) // same ID in another repo

	merged := NewGraph()
	UnionInto(merged, Qualified(a, "api"))
	UnionInto(merged, Qualified(b, "web"))

	out := merged.Output()
	// Qualification keeps the same-named spell from two repos as distinct nodes.
	assert.Equal(t, 2, out.NodeCount)
	_, okA := nodeByID(out, "api//spell:go")
	_, okB := nodeByID(out, "web//spell:go")
	assert.True(t, okA && okB, "both workspaces' nodes present and distinct")
}

// buildConcurrencyFixture returns a Graph with several hundred edges and none of
// its lazy indices (out/in and the search index) populated yet, the state right after a
// server rebuild, before any query has touched the graph.
func buildConcurrencyFixture() *Graph {
	g := NewGraph()
	const projects = 10
	const filesPerProject = 20
	for i := 0; i < projects; i++ {
		proj := fmt.Sprintf("proj%d", i)
		g.AddNode(types.KnowledgeNode{ID: fmt.Sprintf("%s:%s", types.KindProject, proj), Kind: types.KindProject, Label: proj})

		var prev string
		for j := 0; j < filesPerProject; j++ {
			src := fmt.Sprintf("%s/file%d.go", proj, j)
			id := fmt.Sprintf("%s:%s", types.KindFile, src)
			g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindFile, Label: src, Source: src})
			g.AddEdge(types.KnowledgeEdge{
				Source: fmt.Sprintf("%s:%s", types.KindProject, proj), Target: id, Relation: types.RelationContains,
				Confidence: types.ConfidenceExtracted,
			})
			if prev != "" {
				g.AddEdge(types.KnowledgeEdge{
					Source: prev, Target: id, Relation: types.RelationReferences,
					Confidence: types.ConfidenceExtracted,
				})
			}
			prev = id
		}

		// One symbol per project, defined by its first file, so Refs has something to
		// resolve and ensureAdj has out/in entries to serve for it.
		sym := fmt.Sprintf("symbol:%s.Func", proj)
		src0 := fmt.Sprintf("%s/file0.go", proj)
		g.AddNode(types.KnowledgeNode{ID: sym, Kind: types.KindSymbol, Label: "Func", Source: src0 + ":1"})
		g.AddEdge(types.KnowledgeEdge{
			Source: fmt.Sprintf("%s:%s", types.KindFile, src0), Target: sym, Relation: types.RelationDefines,
			Confidence: types.ConfidenceExtracted,
		})
	}
	return g
}

// TestConcurrentQueriesDoNotRaceOnLazyIndices reproduces the server's warm-graph
// scenario: one *Graph, published with no lazy indices built yet, handed to many
// concurrent readers at once (concurrent HTTP/MCP requests hitting the SAME graph
// right after a rebuild). ensureAdj (out/in) and the project-path index (now part of
// ensureSearchIndex) used to build those indices behind a bare nil check, so two goroutines
// racing the first query after a rebuild could write g.out/g.in and the index at the same time, a
// concurrent map write, which is an unrecoverable Go runtime fatal (crashes the
// whole server process), not a recoverable panic. Run with -race: before the fix
// this trips the race detector; after, it is clean.
func TestConcurrentQueriesDoNotRaceOnLazyIndices(t *testing.T) {
	g := buildConcurrencyFixture()

	const goroutines = 32
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		i := i
		go func() {
			defer wg.Done()
			proj := fmt.Sprintf("proj%d", i%10)
			sym := fmt.Sprintf("symbol:%s.Func", proj)

			// Neighborhood and Explain both call ensureAdj (out/in).
			_ = g.Neighborhood([]string{fmt.Sprintf("%s:%s", types.KindProject, proj)}, 50, nil)
			_, _ = g.Explain(fmt.Sprintf("%s:%s", types.KindProject, proj))

			// Refs resolves a symbol then calls ensureAdj.
			_, _ = g.Refs(sym)

			// A project: filter drives the search index and its lazily built project
			// owners, which every concurrent Resolve shares.
			_, _ = g.Query("project:"+proj, 50)

			// A relation-only query drives touchesRelation, which also calls
			// ensureAdj.
			_, _ = g.Query("relation:contains", 50)

			// Path drives shortestPath, another ensureAdj caller.
			_, _ = g.Path(fmt.Sprintf("%s:%s", types.KindProject, proj), sym)
		}()
	}
	wg.Wait()
}

// cloneSuite clones the graph a store read returns, as a symbol read
// clones the warm graph before merging into it.
type cloneSuite struct {
	suite.Suite
	cacheDir string
	stamps   Stamps
	in       Inputs
}

func TestCloneSuite(t *testing.T) {
	suite.Run(t, new(cloneSuite))
}

func (s *cloneSuite) SetupTest() {
	s.cacheDir, s.in = symbolQueryFixture(s.T())
	enableReadCache(s.T(), 64<<20)
	s.stamps = stampsAll("v1")
	ensure(s.T(), s.cacheDir, s.stamps, AllClasses, s.in)
}

// published is the default graph as the warm graph publishes it.
func (s *cloneSuite) published() *Graph {
	g, _ := ensure(s.T(), s.cacheDir, s.stamps, DefaultClasses, s.in)
	g.MarkShared()
	return g
}

func (s *cloneSuite) merged(base *Graph) *Graph {
	g := base.Clone()
	s.Require().NoError(NewStore(s.cacheDir, false, 0, nil, nil).MergeSymbolShards(context.Background(), g))
	return g
}

func (s *cloneSuite) TestACloneMergesWhatAFreshReadMerges() {
	want := uncached(func() string { return outputJSON(s.T(), symbolRead(s.T(), s.cacheDir, s.stamps, s.in)) })
	s.Equal(want, outputJSON(s.T(), s.merged(s.published())))
}

func (s *cloneSuite) TestASecondCloneAdoptsTheMergeTheFirstCached() {
	base := s.published()
	s.Require().NotEmpty(base.base, "the store read names its shards")
	first := s.merged(base)
	second := s.merged(base)
	s.True(second.shared, "the second merge adopts the first one's cached graph")
	s.Equal(outputJSON(s.T(), first), outputJSON(s.T(), second))
}

func (s *cloneSuite) TestAMergeLeavesTheSourceUnchanged() {
	base := s.published()
	before := outputJSON(s.T(), base)
	s.merged(base)
	s.Equal(before, outputJSON(s.T(), base))
	s.False(base.HasSymbols())
}

func (s *cloneSuite) TestACloneOfAnUnsharedGraphNeverSharesItsMaps() {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "dir:a", Kind: types.KindDir})
	c := g.Clone()
	c.AddNode(types.KnowledgeNode{ID: "dir:b", Kind: types.KindDir})
	g.AddNode(types.KnowledgeNode{ID: "dir:c", Kind: types.KindDir})
	s.False(g.shared, "Clone never writes its source")
	s.Equal([]string{"dir:a", "dir:c"}, sortedNodeIDs(g))
	s.Equal([]string{"dir:a", "dir:b"}, sortedNodeIDs(c))
}

// A clone shares its source's edge attrs, so filling the kept edge must copy them first.
func (s *cloneSuite) TestAWeakerEdgeFillsACloneWithoutWritingItsSource() {
	edge := func(confidence string, attrs map[string]string) types.KnowledgeEdge {
		return types.KnowledgeEdge{Source: "dir:a", Target: "dir:b", Relation: types.RelationImports,
			Confidence: confidence, Attrs: attrs}
	}
	g := NewGraph()
	g.AddEdge(edge(types.ConfidenceExtracted, map[string]string{types.AttrLanguage: "go"}))
	c := g.Clone()
	c.AddEdge(edge(types.ConfidenceInferred, map[string]string{types.AttrTransport: "http"}))
	s.Equal(map[string]string{types.AttrLanguage: "go"}, g.Edges()[0].Attrs)
	s.Equal(map[string]string{types.AttrLanguage: "go", types.AttrTransport: "http"}, c.Edges()[0].Attrs)
}

// copySource is a published default graph of a mid-size workspace.
func copySource() *Graph {
	g := NewGraph()
	for i := range 20000 {
		id := fmt.Sprintf("file:pkg%d/f%d.go", i%400, i)
		g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindFile, Label: id, Doc: "a file"})
		g.AddEdge(extractedEdge(fmt.Sprintf("dir:pkg%d", i%400), id, types.RelationContains, "fs"))
		g.AddEdge(extractedEdge(id, fmt.Sprintf("file:pkg%d/f%d.go", (i+1)%400, i+1), types.RelationReferences, "scip"))
	}
	g.MarkShared()
	return g
}

func BenchmarkCopyForASymbolMergeByUnion(b *testing.B) {
	src := copySource()
	for b.Loop() {
		g := NewGraph()
		UnionInto(g, src)
		g.AddNode(types.KnowledgeNode{ID: "symbol:x A().", Kind: types.KindSymbol})
	}
}

func BenchmarkCopyForASymbolMergeByClone(b *testing.B) {
	src := copySource()
	for b.Loop() {
		g := src.Clone()
		g.AddNode(types.KnowledgeNode{ID: "symbol:x A().", Kind: types.KindSymbol})
	}
}

func sortedNodeIDs(g *Graph) []string {
	var ids []string
	for _, n := range g.Nodes() {
		ids = append(ids, n.ID)
	}
	return ids
}

// Which diagnostic this is does not matter; it is an edge endpoint.
var diagID = "diagnostic:" + string(types.ExecDenied)

// runtimeGraph carries both halves of what --static must drop: observed attrs beside a
// static one, and a runtime edge beside a static one.
func runtimeGraph() *Graph {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{
		ID: "target:pkg/a:build", Kind: types.KindTarget, Label: "build",
		Attrs: map[string]string{
			AttrEngine:        "buzz",
			AttrDurationP75Ms: "4200",
			AttrLastOutputRef: "out1a2b3c",
			AttrLastRunOK:     "true",
		},
	})
	g.AddNode(types.KnowledgeNode{ID: diagID, Kind: types.KindDiagnostic, Label: string(types.ExecDenied)})
	g.AddEdge(types.KnowledgeEdge{
		Source: "target:pkg/a:build", Target: diagID, Relation: types.RelationDocuments,
		Confidence: types.ConfidenceExtracted, Score: 1.0, Provenance: "magusfile.buzz",
	})
	g.AddEdge(types.KnowledgeEdge{
		Source: "target:pkg/a:build", Target: diagID, Relation: types.RelationEmits,
		Confidence: types.ConfidenceExtracted, Score: 1.0, Provenance: ProvenanceRuntime,
	})
	return g
}

// TestStripRuntimeAttrs pins what --static guarantees: the committed export carries no
// run history. Static attrs and edges survive, NodeCount holds, EdgeCount tracks.
func TestStripRuntimeAttrs(t *testing.T) {
	out := runtimeGraph().Output()
	require.Equal(t, 2, out.EdgeCount, "fixture starts with a static and a runtime edge")

	StripUnreproducible(&out)

	// Every observed attr is stripped and the static one is kept, only the static edge
	// survives with EdgeCount tracking it, and no node goes (NodeCount holds at 2).
	want := runtimeGraph().Output()
	for i := range want.Nodes {
		if want.Nodes[i].ID == "target:pkg/a:build" {
			want.Nodes[i].Attrs = map[string]string{AttrEngine: "buzz"}
		}
	}
	require.Equal(t, types.RelationDocuments, want.Links[0].Relation, "the links sort the static edge first")
	want.Links = want.Links[:1]
	want.EdgeCount = 1
	assert.Equal(t, want, out)
}

// TestStripRuntimeAttrsLeavesGraphIntact is why stripRuntimeAttrs copies instead of
// deleting in place: Output shares Attrs maps with the live graph, which in the server is
// warm and long-lived, so an in-place delete would blind every later explain.
func TestStripRuntimeAttrsLeavesGraphIntact(t *testing.T) {
	g := runtimeGraph()
	out := g.Output()
	StripUnreproducible(&out)

	live := g.Output() // re-read the live graph after the strip
	var build types.KnowledgeNode
	for _, n := range live.Nodes {
		if n.ID == "target:pkg/a:build" {
			build = n
		}
	}
	require.NotEmpty(t, build.ID)
	assert.Equal(t, "4200", build.Attrs[AttrDurationP75Ms], "the live graph keeps its observed attrs")
	assert.Equal(t, "out1a2b3c", build.Attrs[AttrLastOutputRef])
	assert.Equal(t, 2, live.EdgeCount, "the live graph keeps its runtime edge")
}

// TestStripUnreproducibleDropsGitHistory is the half that runtime stripping never covered.
//
// An observed attr varies by MACHINE; git history varies by COMMIT, which is the sharper
// problem for a checked-in export: committing anything moves the churn, so the artifact
// invalidates itself and the drift gate fires on the very commit that regenerated it. This
// repo's committed graph carried four git attrs on 204 file nodes, churn on 142 dirs, and
// 345 authored edges, all of it a function of history rather than of the tree.
func TestStripUnreproducibleDropsGitHistory(t *testing.T) {
	out := types.KnowledgeGraphOutput{
		Nodes: []types.KnowledgeNode{
			{ID: "file:a.buzz", Kind: types.KindFile, Attrs: map[string]string{
				"language": "buzz", "vcs_last_commit": "cafe", "vcs_last_modified": "2026-08-13",
				"vcs_last_author": "Ada", "vcs_commits": "7",
			}},
			{ID: "dir:pkg", Kind: types.KindDir, Attrs: map[string]string{"dir_files": "3", "dir_commits": "91", "dir_languages": "buzz"}},
			{ID: "doc:x.md", Kind: types.KindDoc, Attrs: map[string]string{"role": "readme", "staleness": "petrified", "outrun_days": "400"}},
			{ID: "author:Ada", Kind: types.KindAuthor},
		},
		Links: []types.KnowledgeEdge{
			{Source: "author:Ada", Target: "file:a.buzz", Relation: types.RelationAuthored},
			{Source: "file:a.buzz", Target: "file:b.buzz", Relation: types.RelationCoChanges},
			{Source: "doc:x.md", Target: "file:a.buzz", Relation: types.RelationDocuments},
		},
	}
	StripUnreproducible(&out)

	byID := map[string]types.KnowledgeNode{}
	for _, n := range out.Nodes {
		byID[n.ID] = n
	}
	assert.Equal(t, map[string]string{"language": "buzz"}, byID["file:a.buzz"].Attrs, "every vcs_* attr goes")
	assert.Equal(t, map[string]string{"dir_files": "3", "dir_languages": "buzz"}, byID["dir:pkg"].Attrs,
		"churn goes, but the file count and language set are functions of the tree and stay")
	assert.Equal(t, map[string]string{"role": "readme"}, byID["doc:x.md"].Attrs, "staleness is derived from two commit dates")

	// An author node exists only because history does, so it goes whole rather than
	// surviving as a bare id with everything stripped off it.
	_, ok := byID["author:Ada"]
	assert.False(t, ok)
	require.Len(t, out.Links, 1, "the authored and co_changes edges go with it")
	assert.Equal(t, types.RelationDocuments, out.Links[0].Relation)
	assert.Equal(t, len(out.Nodes), out.NodeCount)
	assert.Equal(t, len(out.Links), out.EdgeCount)
}
