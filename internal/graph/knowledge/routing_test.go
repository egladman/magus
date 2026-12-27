package knowledge

import (
	"fmt"
	"slices"
	"testing"

	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func routingKind(r types.KnowledgeRouting, kind string) (types.KnowledgeRoutingKind, bool) {
	for _, k := range r.Kinds {
		if k.Kind == kind {
			return k, true
		}
	}
	return types.KnowledgeRoutingKind{}, false
}

// TestBinarySuppliedKindsMembership pins WHICH kinds withhold their size. Nothing pinned
// it before, and the set shipped two kinds short: the embedded built-in spells were missed
// as a catalog, so spell, op and tool counted as workspace facts.
//
// charm is the control: it has no registry mint site, so a predicate loose enough to
// sweep it in is too loose.
func TestBinarySuppliedKindsMembership(t *testing.T) {
	for _, kind := range []string{
		types.KindDiagnostic, types.KindModule, types.KindMethod,
		types.KindSpell, types.KindOp, types.KindTool,
	} {
		assert.True(t, binarySuppliedKinds[kind],
			"%q counts nodes the binary supplies, so a committed index must not carry its size", kind)
	}
	for _, kind := range []string{
		types.KindCharm, types.KindProject, types.KindTarget,
		types.KindDoc, types.KindFile, types.KindFunction,
	} {
		assert.False(t, binarySuppliedKinds[kind],
			"%q is a workspace fact; withholding its size costs a real signal", kind)
	}
}

func TestRoutingCountsAndKinds(t *testing.T) {
	g := sampleGraph()
	r := g.Routing()

	// EdgeCount equals the graph's only because sampleInputs sets no Runtime events; it counts
	// non-runtime edges, which TestRoutingIgnoresRuntimeShard pins. The rows are checked below.
	want := types.KnowledgeRouting{
		APIVersion: types.KnowledgeAPIVersion,
		NodeCount:  len(g.Nodes()),
		EdgeCount:  len(g.Edges()),
		Kinds:      r.Kinds,
		Projects:   r.Projects,
	}
	assert.Equal(t, want, r)

	tgt, ok := routingKind(r, types.KindTarget)
	require.True(t, ok, "target kind row present")
	assert.Equal(t, 3, tgt.Count) // pkg/a:build, pkg/a:gen, pkg/b:build
	assert.Contains(t, tgt.Anchors, "build", "the most-connected target is an anchor")
	assert.LessOrEqual(t, len(tgt.Anchors), maxAnchors)

	// Kinds appear in the fixed routingKindOrder (project before target before spell).
	order := map[string]int{}
	for i, k := range routingKindOrder {
		order[k] = i
	}
	got := make([]int, len(r.Kinds))
	for i, k := range r.Kinds {
		got[i] = order[k.Kind]
	}
	assert.True(t, slices.IsSorted(got), "kinds render in routingKindOrder")
}

func TestRoutingProjects(t *testing.T) {
	r := sampleGraph().Routing()

	byPath := map[string]types.KnowledgeRoutingProject{}
	for _, p := range r.Projects {
		byPath[p.Path] = p
	}
	a, ok := byPath["pkg/a"]
	require.True(t, ok, "pkg/a routing row present")
	assert.Equal(t, 2, a.TargetCount) // build, gen
	assert.Contains(t, a.KeyTargets, "build")

	b, ok := byPath["pkg/b"]
	require.True(t, ok)
	assert.Equal(t, 1, b.TargetCount)

	// Projects are sorted by path (deterministic output).
	paths := make([]string, len(r.Projects))
	for i, p := range r.Projects {
		paths[i] = p.Path
	}
	assert.True(t, slices.IsSorted(paths), "projects sorted by path")
}

// TestRoutingWithholdsAnchorsForMethodKind: a method's only edge is the module-provides-it
// link, a catalog edge, so every method sits at degree zero. Ranking them would report
// whichever id sorts first, and a new host module whose methods sort earlier would then
// rewrite every committed index. TestRoutingIgnoresRuntimeShard pins that diagnostic, for
// one, keeps real anchors from its documents edges.
func TestRoutingWithholdsAnchorsForMethodKind(t *testing.T) {
	build := func(methodIDs ...string) *Graph {
		g := NewGraph()
		for _, id := range methodIDs {
			g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindMethod, Label: id})
		}
		return g
	}

	before := build(methodID("archive", "compress"), methodID("fs", "list"), methodID("json", "stringify"))
	beforeRouting := before.Routing()
	row, ok := routingKind(beforeRouting, types.KindMethod)
	require.True(t, ok, "method kind row present")
	assert.True(t, row.FromBinary)
	assert.Empty(t, row.Anchors, "method reports no anchors")
	assert.Equal(t, 3, row.Count)

	// A new host module ("aardvark") sorts before every id above; under the old
	// id-tiebreak behavior its method would have become the reported anchor.
	after := build(methodID("archive", "compress"), methodID("fs", "list"), methodID("json", "stringify"),
		methodID("aardvark", "sniff"))
	afterRouting := after.Routing()
	rowAfter, ok := routingKind(afterRouting, types.KindMethod)
	require.True(t, ok)
	// A new host module cannot churn withheld method anchors.
	assert.Equal(t, types.KnowledgeRoutingKind{Kind: types.KindMethod, Count: 4, FromBinary: true, Anchors: row.Anchors}, rowAfter)
}

func TestRoutingIncludesMarkerKind(t *testing.T) {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "marker:a/a.go:3", Kind: types.KindMarker, Label: "magus:calls"})
	g.AddNode(types.KnowledgeNode{ID: "file:a/a.go", Kind: types.KindFile, Label: "a/a.go"})
	g.AddEdge(types.KnowledgeEdge{
		Source: "file:a/a.go", Target: "marker:a/a.go:3",
		Relation: types.RelationContains, Confidence: types.ConfidenceDeclared, Score: 1,
	})

	row, ok := routingKind(g.Routing(), types.KindMarker)
	require.True(t, ok, "marker kind row present in Routing")
	assert.Equal(t, 1, row.Count)
}

// TestRoutingIncludesOwnerKind pins that owner nodes, merged into the default graph by
// store.go (it excludes only symbol/coverage shards), actually surface in the routing
// table, not just get loaded and then dropped by an incomplete kind allowlist.
func TestRoutingIncludesOwnerKind(t *testing.T) {
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: "owner:@alice", Kind: types.KindOwner, Label: "@alice"})
	g.AddNode(types.KnowledgeNode{ID: "project:pkg/a", Kind: types.KindProject, Label: "pkg/a"})
	g.AddEdge(types.KnowledgeEdge{
		Source: "owner:@alice", Target: "project:pkg/a",
		Relation: types.RelationOwns, Confidence: types.ConfidenceExtracted, Score: 1,
	})

	r := g.Routing()
	row, ok := routingKind(r, types.KindOwner)
	require.True(t, ok, "owner kind row present in Routing")
	assert.Equal(t, 1, row.Count)
	assert.Contains(t, row.Anchors, "@alice")
}

// TestRoutingIgnoresRuntimeShard pins the summary against local run history. All three
// runtime inputs are populated, so the partial nodes are covered along with the edges.
func TestRoutingIgnoresRuntimeShard(t *testing.T) {
	// Which codes these are does not matter, only that two targets document the first and
	// one documents the second: degree decides the order, so the assertion below holds
	// whatever the constants say.
	const documented, tripped = types.MagusfileOnlyMember, types.ToolTooNew
	sourceGraph := func() *Graph {
		g := NewGraph()
		for _, code := range []types.DiagnosticCode{documented, tripped} {
			g.AddNode(types.KnowledgeNode{ID: diagnosticID(string(code)), Kind: types.KindDiagnostic, Label: string(code)})
		}
		for _, name := range []string{"build", "lint"} {
			id := targetID("pkg/a", name)
			g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindTarget, Label: name})
			g.AddEdge(extractedEdge(id, diagnosticID(string(documented)), types.RelationDocuments, "magusfile.buzz"))
		}
		g.AddEdge(extractedEdge(targetID("pkg/a", "build"), diagnosticID(string(tripped)), types.RelationDocuments, "magusfile.buzz"))
		return g
	}

	want := sourceGraph().Routing()
	diag, ok := routingKind(want, types.KindDiagnostic)
	require.True(t, ok, "diagnostic kind row present")
	require.Equal(t, []string{string(documented), string(tripped)}, diag.Anchors,
		"sources alone rank the twice-documented code first")

	// Three hits on the less-documented code, enough to invert the ranking if runtime
	// edges counted. pkg/b:test is undefined by any shard, so a dangling edge rides along.
	local := assembleRuntime(
		[]types.DiagnosticEvent{
			{Unit: "pkg/a:build", Code: tripped},
			{Unit: "pkg/a:lint", Code: tripped},
			{Unit: "pkg/b:test", Code: tripped},
		},
		[]types.KnowledgeTiming{{Project: "pkg/a", Target: "build", P75Ms: 4200, Samples: 9, HitRate: 0.75, HitRateSamples: 12}},
		[]types.KnowledgeOutputRef{{Project: "pkg/a", Target: "build", Ref: "out1a2b3c", OK: true}},
		map[string]bool{targetID("pkg/a", "build"): true})
	require.NotEmpty(t, local.Edges, "fixture must produce runtime edges")
	require.NotEmpty(t, local.Nodes, "and partial target nodes")

	g := sourceGraph()
	g.Merge(local.Nodes, local.Edges)
	assert.Equal(t, want, g.Routing(), "routing is identical with and without the runtime shard")
}

// TestRoutingIgnoresGitHistoryEdges: `authored` and `co_changes` edges vary by commit, so
// adding them must leave the committed routing table unchanged.
func TestRoutingIgnoresGitHistoryEdges(t *testing.T) {
	g := NewGraph()
	for _, p := range []string{"a.buzz", "b.buzz", "c.buzz"} {
		g.AddNode(types.KnowledgeNode{ID: fileID(p), Kind: types.KindFile, Label: p})
	}
	g.AddEdge(extractedEdge(fileID("a.buzz"), fileID("b.buzz"), types.RelationImports, ""))
	want := g.Routing()

	g.AddEdge(extractedEdge(fileID("b.buzz"), fileID("c.buzz"), types.RelationCoChanges, ""))
	g.AddEdge(extractedEdge(fileID("a.buzz"), fileID("c.buzz"), types.RelationCoChanges, ""))
	assert.Equal(t, want, g.Routing(), "co_changes edges do not count toward counts or degree")
}

// The committed index is drift-gated. Anchors tied on degree therefore order by ID,
// which is the same in every checkout, never by label or map order.
func TestRoutingBreaksDegreeTiesByID(t *testing.T) {
	g := NewGraph()
	hack := functionID("hack/policy/pull_requests.buzz", "judgeText")
	queue := functionID("libs/spell/github/queue/spell.buzz", "apiBase")
	g.AddNode(types.KnowledgeNode{ID: queue, Kind: types.KindFunction, Label: "apiBase"})
	g.AddNode(types.KnowledgeNode{ID: hack, Kind: types.KindFunction, Label: "judgeText"})
	g.AddEdge(extractedEdge(hack, queue, types.RelationCalls, ""))

	for range 20 {
		row, ok := routingKind(g.Routing(), types.KindFunction)
		require.True(t, ok)
		require.Equal(t, []string{"judgeText", "apiBase"}, row.Anchors)
	}
}

// TestRoutingIgnoresCatalogShape pins anchors against the binary rendering the index. The
// two catalogs differ the way a binary built from another branch differs: typescript
// carries three extra install ops that run pnpm. Counting catalog edges, that lifted
// typescript over docker and pnpm over docker, so the committed index followed whichever
// binary regenerated it. The workspace, which uses docker twice and typescript once,
// is identical in both. The same binary gives json three more methods than fs; the two
// modules tie at one reference page each, so that method count was all that ranked them.
func TestRoutingIgnoresCatalogShape(t *testing.T) {
	build := func(extra ...string) *Graph {
		modules := []types.ModuleEntry{
			{Name: "fs", Methods: []types.ModuleMethodEntry{{Name: "read"}, {Name: "write"}}},
			{Name: "json", Methods: []types.ModuleMethodEntry{{Name: "parse"}}},
		}
		for _, name := range extra {
			modules[1].Methods = append(modules[1].Methods, types.ModuleMethodEntry{Name: name})
		}
		spells := []types.Spell{
			{Name: "docker", Targets: []string{"docker-build", "docker-push"}, OpCommands: map[string][]string{
				"docker-build": {"docker", "build"}, "docker-push": {"docker", "push"},
			}},
			{Name: "typescript", Targets: append([]string{"tsc"}, extra...), OpCommands: map[string][]string{"tsc": {"pnpm", "tsc"}}},
		}
		for _, op := range extra {
			spells[1].OpCommands[op] = []string{"pnpm", "install"}
		}
		reg := assembleRegistry(Inputs{Spells: spells, Modules: modules})
		g := NewGraph()
		g.Merge(reg.Nodes, reg.Edges)
		for _, m := range modules {
			page := fmt.Sprintf("docs/reference/buzz/%s.md", m.Name)
			g.AddNode(types.KnowledgeNode{ID: docID(page), Kind: types.KindDoc, Label: page})
			g.AddEdge(extractedEdge(docID(page), moduleID(m.Name), types.RelationDocuments, page))
		}
		for name, spell := range map[string]string{"image": "docker", "publish": "docker", "lint": "typescript"} {
			id := targetID("pkg/a", name)
			g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindTarget, Label: name})
			g.AddEdge(extractedEdge(id, spellID(spell), types.RelationUses, "pkg/a"))
		}
		return g
	}
	anchors := func(r types.KnowledgeRouting) map[string][]string {
		out := map[string][]string{}
		for _, k := range r.Kinds {
			out[k.Kind] = k.Anchors
		}
		return out
	}

	want := anchors(build().Routing())
	assert.Equal(t, []string{"docker", "typescript"}, want[types.KindSpell], "spells rank by workspace use")
	assert.Empty(t, want[types.KindTool], "no workspace edge reaches a tool, so none is an anchor")
	assert.Empty(t, want[types.KindModule], "tied modules have no most connected one")
	assert.Equal(t, want, anchors(build("pnpm-install", "pnpm-ci", "pnpm-fetch").Routing()),
		"extra catalog ops must not move any anchor")
}

func TestProjectOfTargetID(t *testing.T) {
	for _, tc := range []struct{ id, want string }{
		{"target:pkg/a:build", "pkg/a"},
		{"target:.:build", "."},
		{"target:cmd/magus/starter:ci", "cmd/magus/starter"},
	} {
		got, ok := projectOfTargetID(tc.id)
		require.Truef(t, ok, "%s should parse", tc.id)
		assert.Equal(t, tc.want, got)
	}
	_, ok := projectOfTargetID("spell:go")
	assert.False(t, ok, "non-target id does not parse as a project")
}
