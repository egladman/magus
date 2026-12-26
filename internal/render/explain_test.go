package render

import (
	"strings"
	"testing"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// TestExplainText: the readable card folds edge direction into a natural-language
// verb (out=active, in=passive), groups by that verb with a count when a list has
// more than one, and lists FULL node IDs (the token to pass to the next explain).
func TestExplainText(t *testing.T) {
	out := types.KnowledgeExplainOutput{
		Node:        types.KnowledgeNode{ID: "target:.:test", Kind: "target", Doc: "Run the tests.", Source: ".", Attrs: map[string]string{"engine": "buzz"}},
		BlastRadius: 2,
		Out: []types.KnowledgeEdgeRef{
			{Relation: types.RelationUses, Other: "op:go:go-test", OtherKind: "op"},
			{Relation: types.RelationDependsOn, Other: "target:.:format", OtherKind: "target"},
		},
		In: []types.KnowledgeEdgeRef{
			{Relation: types.RelationContains, Other: "project:.", OtherKind: "project"},
			{Relation: types.RelationDependsOn, Other: "target:.:ci", OtherKind: "target"},
		},
	}
	got := ExplainText(out)

	assert.Contains(t, got, "target:.:test   target", "header carries id and kind")
	assert.Contains(t, got, "Run the tests.")
	assert.Contains(t, got, "engine: buzz")
	assert.Contains(t, got, "2 nodes reach this")
	// Out edges render active; in edges render passive: direction is in the verb.
	assert.Contains(t, got, "uses         op:go:go-test")
	assert.Contains(t, got, "depends on   target:.:format", "out depends_on is active")
	assert.Contains(t, got, "part of      project:.", "in contains is passive")
	assert.Contains(t, got, "required by  target:.:ci", "in depends_on is passive")
	// The old arrow notation is gone.
	assert.NotContains(t, got, "<--")
	assert.NotContains(t, got, "-->")
	assert.NotContains(t, got, "out edges")
}

func TestExplainTextIndentsAMultiLineAttr(t *testing.T) {
	out := types.KnowledgeExplainOutput{
		Node: types.KnowledgeNode{ID: "symbol:x", Kind: "symbol", Attrs: map[string]string{"doc": "Open reads it.\n\n- first\n- second"}},
	}
	assert.Equal(t, "symbol:x   symbol\ndoc: Open reads it.\n  \n  - first\n  - second\n", ExplainText(out))
}

// A card names every code its node carries and every value a cap cut. A reader then never
// takes a cut value for the whole one.
func TestExplainTextNamesDiagnosticsAndCuts(t *testing.T) {
	out := types.KnowledgeExplainOutput{
		Node: types.KnowledgeNode{ID: "import:x", Kind: "import",
			Diagnostics: []types.DiagnosticCode{types.UnresolvableBuzzImport, types.AttrValueCut},
			Cut:         []string{types.CutAttr("refs"), types.CutLabel}},
	}
	assert.Equal(t, "import:x   import\ndiagnostics: MGS7001, MGS7008\ncut: attrs.refs, label\n", ExplainText(out))
}

// An edge's code prints below the groups, leaving its ID in the group list untouched.
func TestExplainTextNamesAnEdgesDiagnostics(t *testing.T) {
	out := types.KnowledgeExplainOutput{
		Node: types.KnowledgeNode{ID: "file:a.go", Kind: "file"},
		Out: []types.KnowledgeEdgeRef{
			{Relation: types.RelationImports, Other: "file:b.go", OtherKind: "file",
				Diagnostics: []types.DiagnosticCode{types.AttrValueCut}},
		},
	}
	got := ExplainText(out)
	assert.Contains(t, got, "imports  file:b.go\n")
	assert.Contains(t, got, "\nedge diagnostics:\n  imports file:b.go: MGS7008\n")
}

// TestExplainTextPrintsPackageDocs: a package card prints its docs URL, one per version
// when projects pin it at several, and none when the card carries none.
func TestExplainTextPrintsPackageDocs(t *testing.T) {
	pkg := func(attrs map[string]string, docs string) string {
		return ExplainText(types.KnowledgeExplainOutput{
			Node:    types.KnowledgeNode{ID: "package:gomod golang.org/x/mod", Kind: types.KindPackage, Label: "golang.org/x/mod", Attrs: attrs},
			DocsURL: docs,
		})
	}

	got := pkg(map[string]string{"manager": "gomod", "version": "v0.37.0"}, "https://pkg.go.dev/golang.org/x/mod@v0.37.0")
	assert.Contains(t, got, "docs: https://pkg.go.dev/golang.org/x/mod@v0.37.0\n")

	got = pkg(map[string]string{"manager": "gomod", "version": "v0.37.0", "version_conflict": "v0.37.0,v0.38.0"},
		"https://pkg.go.dev/golang.org/x/mod@v0.37.0")
	assert.Contains(t, got, "docs: https://pkg.go.dev/golang.org/x/mod@v0.37.0\ndocs: https://pkg.go.dev/golang.org/x/mod@v0.38.0\n")

	got = pkg(map[string]string{"manager": "gomod", "version": "v0.37.0", "replaced": "true"}, "")
	assert.NotContains(t, got, "docs:", "a replaced package carries no URL, so none prints")
}

// TestExplainTextCountsAndFullIDs: a multi-edge group states its count before the
// list and keeps full IDs, so an agent never miscounts and always has the next-call
// token verbatim.
// TestExplainPrintsADirsPublicAPI: a dir card lists each public symbol on one row with its
// signature folded to one line, and prints the gap in place of an empty list.
func TestExplainPrintsADirsPublicAPI(t *testing.T) {
	dir := types.KnowledgeNode{ID: "dir:internal/a", Kind: types.KindDir}
	got := ExplainText(types.KnowledgeExplainOutput{Node: dir, PublicAPI: []types.PublicSymbol{
		{ID: "symbol:f", Label: "Open", Dir: "internal/a", Signature: "func Open(\n\tpath string,\n) error", UsedBy: 3},
		{ID: "symbol:t", Label: "T", Dir: "internal/a", UsedBy: 1},
	}})
	assert.Equal(t, "dir:internal/a   dir\n\npublic API (2)\n"+
		"  Open  func Open( path string, ) error  used by 3\n"+
		"  T     used by 1\n", got)

	gap := ExplainText(types.KnowledgeExplainOutput{Node: dir, PublicAPIGap: "the graph holds no go symbols for internal/a"})
	assert.Contains(t, gap, "public API unknown: the graph holds no go symbols for internal/a\n")
	assert.NotContains(t, ExplainText(types.KnowledgeExplainOutput{Node: dir}), "public API",
		"a dir with symbols loaded and nothing used outside prints no block")
}

// TestExplainPrintsADirsPlacement: a dir card names its audience and owner, and says so
// when no spell declared what narrows its reach.
func TestExplainPrintsADirsPlacement(t *testing.T) {
	dir := types.KnowledgeNode{ID: "dir:types/checkout", Kind: types.KindDir}
	owned := ExplainText(types.KnowledgeExplainOutput{Node: dir, Placement: &types.DirPlacement{
		Audience: []string{"cmd/app", "internal/checkout"}, Owner: "internal/checkout",
	}})
	assert.Equal(t, "dir:types/checkout   dir\n\nplacement\n"+
		"  audience  2: cmd/app, internal/checkout\n"+
		"  owner     internal/checkout\n"+
		"  reach     not declared: no spell names the path segments that narrow it\n", owned)

	shared := ExplainText(types.KnowledgeExplainOutput{Node: dir, Placement: &types.DirPlacement{
		Audience: []string{"a", "b"}, Reach: ".", ReachDeclared: true,
	}})
	assert.Contains(t, shared, "  owner     none: shared\n  reach     .\n")

	alone := ExplainText(types.KnowledgeExplainOutput{Node: dir, Placement: &types.DirPlacement{Audience: []string{}}})
	assert.Contains(t, alone, "  audience  none\n  reach     not declared")
}

func TestExplainTextCountsAndFullIDs(t *testing.T) {
	var in []types.KnowledgeEdgeRef
	for _, id := range []string{"op:go:go-build", "op:go:go-test", "op:go:go-vet", "spell:go"} {
		in = append(in, types.KnowledgeEdgeRef{Relation: types.RelationUses, Other: id, OtherKind: "op"})
	}
	got := ExplainText(types.KnowledgeExplainOutput{
		Node: types.KnowledgeNode{ID: "tool:go", Kind: "tool"},
		In:   in,
	})
	assert.Contains(t, got, "used by (4)", "count precedes a multi-item list")
	assert.Contains(t, got, "op:go:go-build", "full IDs, not prettified labels")
	assert.Contains(t, got, "spell:go")
}

// TestPathText renders the chain as natural-language steps with the direction in
// the verb, and reports the step count.
func TestPathText(t *testing.T) {
	got := PathText(types.KnowledgePathOutput{
		From: "target:.:test", To: "tool:go", Found: true,
		Steps: []types.KnowledgePathStep{
			{Relation: types.RelationUses, To: "op:go:go-test", Forward: true},
			{Relation: types.RelationUses, To: "tool:go", Forward: true},
		},
	})
	assert.Contains(t, got, "target:.:test -> tool:go  (2 steps)")
	assert.Contains(t, got, "uses  op:go:go-test")
	assert.NotContains(t, got, "-->")

	none := PathText(types.KnowledgePathOutput{From: "a", To: "b", Found: false})
	assert.Contains(t, none, "no path connects these nodes")
	assert.Contains(t, none, "(no path)")
}

// TestPhraseFallback: an unknown relation still conveys direction rather than
// dropping it.
func TestPhraseFallback(t *testing.T) {
	assert.Equal(t, "uses", phrase(types.RelationUses, true))
	assert.Equal(t, "used by", phrase(types.RelationUses, false))
	assert.True(t, strings.Contains(phrase("mystery", true), "mystery"))
	assert.True(t, strings.Contains(phrase("mystery", false), "mystery"))
}
