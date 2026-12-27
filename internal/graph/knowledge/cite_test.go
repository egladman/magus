package knowledge

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

const (
	citedNearest     = "symbol:gomod example.com/m `example.com/m/internal/hint`/Nearest()."
	citedDistance    = "symbol:gomod example.com/m `example.com/m/internal/hint`/Distance()."
	citedDistanceExt = "symbol:gomod example.com/m `example.com/m/internal/hint_test`/Distance()."
	citedMethod      = "symbol:gomod example.com/m `example.com/m/internal/hint`/Index#Nearest()."
)

// citingGraph holds one section with four claims: a symbol that exists, one that
// does not, one two packages define, and one no index covers.
func citingGraph() (*Graph, string) {
	section := docSectionID("docs/adr.md", "decision")
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: section, Kind: types.KindDocSection, Label: "Decision", Source: "docs/adr.md#decision", Attrs: map[string]string{
		attrClaim + "0": encodeClaim(symbolClaim{Path: "internal/hint", Symbol: "Nearest", Line: 7}),
		attrClaim + "1": encodeClaim(symbolClaim{Path: "internal/hint", Symbol: "Nearestt", Line: 8}),
		attrClaim + "2": encodeClaim(symbolClaim{Path: "internal/hint", Symbol: "Distance", Line: 9}),
		attrClaim + "3": encodeClaim(symbolClaim{Path: "internal/edit", Symbol: "Change", Line: 10}),
	}})
	define := func(file, symbol, label string) {
		g.AddNode(types.KnowledgeNode{ID: fileID(file), Kind: types.KindFile, Label: file, Source: file})
		g.AddNode(types.KnowledgeNode{ID: symbol, Kind: types.KindSymbol, Label: label, Source: file + ":3"})
		g.AddEdge(extractedEdge(fileID(file), symbol, types.RelationDefines, file))
	}
	define("internal/hint/nearest.go", citedNearest, "Nearest")
	define("internal/hint/nearest.go", citedDistance, "Distance")
	define("internal/hint/nearest.go", citedMethod, "Nearest")
	define("internal/hint/nearest_test.go", citedDistanceExt, "Distance")
	return g, section
}

func sectionClaim(t *testing.T, g *Graph, id string, n string) symbolClaim {
	t.Helper()
	node, ok := g.node(id)
	require.True(t, ok)
	var c symbolClaim
	require.NoError(t, codecUnmarshal(node.Attrs[attrClaim+n], &c))
	return c
}

func TestCiteSymbolClaimsLinksAPresentSymbolBothWays(t *testing.T) {
	g, section := citingGraph()
	require.True(t, g.HasUnjudgedClaims(section), "a claim carries no verdict before a symbol index is merged")

	g.citeSymbolClaims()

	assert.False(t, g.HasUnjudgedClaims(section))
	assert.Equal(t, types.CitePresent, sectionClaim(t, g, section, "0").Verdict)

	card, ok := g.Explain(section)
	require.True(t, ok)
	var documents []string
	for _, e := range card.Out {
		if e.Relation == types.RelationDocuments {
			documents = append(documents, e.Other)
		}
	}
	assert.Equal(t, []string{citedNearest}, documents, "the section lists the one symbol its claims pick, never the method of the same name")

	card, ok = g.Explain(citedNearest)
	require.True(t, ok)
	var documentedBy []string
	for _, e := range card.In {
		if e.Relation == types.RelationDocuments {
			documentedBy = append(documentedBy, e.Other)
		}
	}
	assert.Equal(t, []string{section}, documentedBy, "the symbol lists the section that names it")
}

func TestCiteSymbolClaimsRefusesWhatItCannotPick(t *testing.T) {
	g, section := citingGraph()
	g.citeSymbolClaims()

	assert.Equal(t, symbolClaim{
		Path: "internal/hint", Symbol: "Nearestt", Line: 8,
		Verdict: types.CiteAbsent, Reason: "internal/hint defines no symbol named Nearestt",
	}, sectionClaim(t, g, section, "1"))
	assert.Equal(t, symbolClaim{
		Path: "internal/hint", Symbol: "Distance", Line: 9,
		Verdict: types.CiteUnknown, Reason: "Distance names 2 symbols under internal/hint",
	}, sectionClaim(t, g, section, "2"), "two symbols match, so the name picks neither")
	assert.Equal(t, symbolClaim{
		Path: "internal/edit", Symbol: "Change", Line: 10,
		Verdict: types.CiteUnknown, Reason: "no loaded symbol index covers internal/edit",
	}, sectionClaim(t, g, section, "3"))

	for _, e := range g.Edges() {
		if e.Relation == types.RelationDocuments {
			assert.Equal(t, citedNearest, e.Target, "only a present claim becomes an edge")
		}
	}
}

func TestCiteAnswersThreeVerdicts(t *testing.T) {
	g, _ := citingGraph()

	verdict := func(name string, v types.KnowledgeCiteVerdict) types.KnowledgeCiteOutput {
		return types.KnowledgeCiteOutput{Definition: types.KnowledgeCiteDefinition, APIVersion: types.KnowledgeAPIVersion, Name: name, Verdict: v}
	}

	present := verdict("internal/hint/nearest.go", types.CitePresent)
	present.Node = fileID("internal/hint/nearest.go")
	assert.Equal(t, present, g.Cite("internal/hint/nearest.go"))

	method := verdict("internal/hint.Index.Nearest", types.CitePresent)
	method.Node = citedMethod
	assert.Equal(t, method, g.Cite("internal/hint.Index.Nearest"))

	absent := verdict("internal/hint.Nearestt", types.CiteAbsent)
	absent.Reason = "internal/hint defines no symbol named Nearestt"
	assert.Equal(t, absent, g.Cite("internal/hint.Nearestt"))

	ambiguous := verdict("internal/hint.Distance", types.CiteUnknown)
	ambiguous.Candidates = []string{citedDistanceExt, citedDistance}
	ambiguous.Reason = "Distance names 2 symbols under internal/hint"
	assert.Equal(t, ambiguous, g.Cite("internal/hint.Distance"))

	unheld := verdict(".github/workflows/ci.yaml", types.CiteUnknown)
	unheld.Reason = "no node sits at .github/workflows/ci.yaml, and the graph does not hold the tracked tree"
	assert.Equal(t, unheld, g.Cite(".github/workflows/ci.yaml"), "a path with no node is never absent")
}

func TestDocsClaimAPathAndASymbolACodeSpanNames(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.WriteTree(map[string]string{
		"hack/lint/ceiling.buzz":   "fun main() > void {\n}\n",
		"internal/hint/nearest.go": "package hint\n",
		"docs/principle.md": "# Principle\n\nThe checks live in `hack/lint`.\n\n## Enforced by\n\n" +
			"`hack/lint/ceiling.buzz` holds it with `internal/hint.Nearest` and `hack/lint/ceiling.buzz.main`.\n" +
			"`hack/lint/gone.buzz` is gone, and `Nearest` alone names nothing.\n",
	})
	root := ws.Root()
	docShard, cites := assembleDocs(root, nil, nil, "")
	projects := []types.TargetGraphProject{{Path: "."}}
	g := mergeAll([]Shard{docShard, assembleLinks(root, projects, newDocIndex(docShard.Nodes), cites)})
	out := g.Output()

	page := docSectionID("docs/principle.md", "principle")
	section := docSectionID("docs/principle.md", "enforced-by")
	assert.True(t, hasEdge(out, page, dirID("hack/lint"), types.RelationDocuments), "a span above the next heading cites from its own section")
	assert.True(t, hasEdge(out, section, fileID("hack/lint/ceiling.buzz"), types.RelationDocuments))
	assert.True(t, hasEdge(out, section, dirID("internal/hint"), types.RelationDocuments), "a symbol claim still names its directory")
	_, ok := nodeByID(out, fileID("hack/lint/gone.buzz"))
	assert.False(t, ok, "a path the tree does not hold mints no node")

	card, ok := g.Explain(fileID("hack/lint/ceiling.buzz"))
	require.True(t, ok)
	var documentedBy []string
	for _, e := range card.In {
		if e.Relation == types.RelationDocuments {
			documentedBy = append(documentedBy, e.Other)
		}
	}
	assert.Equal(t, []string{section}, documentedBy, "the file lists the section that names it")

	assert.Equal(t, symbolClaim{Path: "internal/hint", Symbol: "Nearest", Line: 7}, sectionClaim(t, g, section, "0"))
	assert.Equal(t, symbolClaim{Path: "hack/lint/ceiling.buzz", Symbol: "main", Line: 7}, sectionClaim(t, g, section, "1"),
		"after a file, a lowercase name is a symbol")
	node, _ := g.node(section)
	assert.NotContains(t, node.Attrs, attrClaim+"2", "a bare name claims nothing")
}
