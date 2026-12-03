package knowledge

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// symsFixture: S1 is defined in pkg/a and referenced in pkg/b; S2 only in pkg/a. So
// S1's routing spans both shards, S2's spans one, the reverse-lookup discrimination.
func symsFixture(t *testing.T) (string, Inputs) {
	cacheDir, in := buildFixture(t)
	in.Symbols = map[string][]types.KnowledgeSymbol{
		"pkg/a": {
			{Key: "S1", Label: "S1", Source: "pkg/a/a.go:1", Defs: []string{"pkg/a/a.go"}},
			{Key: "S2", Label: "S2", Source: "pkg/a/a.go:9", Defs: []string{"pkg/a/a.go"}},
		},
		"pkg/b": {
			{Key: "S1", Label: "S1", Refs: []types.KnowledgeSymbolRef{{Path: "pkg/b/b.go", Count: 1, Lines: []int{3}}}},
		},
	}
	return cacheDir, in
}

func TestBuildXref(t *testing.T) {
	in := Inputs{Symbols: map[string][]types.KnowledgeSymbol{
		"pkg/a": {{Key: "S1", Defs: []string{"pkg/a/a.go"}}, {Key: "S2", Defs: []string{"pkg/a/a.go"}}},
		"pkg/b": {{Key: "S1", Refs: []types.KnowledgeSymbolRef{{Path: "pkg/b/b.go", Count: 1, Lines: []int{3}}}}},
	}}
	xref := buildXref(AssembleShards(in))

	assert.Equal(t, []string{"pkg/a@symbols", "pkg/b@symbols"}, xref[symbolRefKey("symbol:S1")], "S1 spans both shards")
	assert.Equal(t, []string{"pkg/a@symbols"}, xref[symbolRefKey("symbol:S2")], "S2 is only in pkg/a")
}

func TestMergeSymbolShardsByIDTargetsRoutedShards(t *testing.T) {
	cacheDir, in := symsFixture(t)
	build(t, cacheDir, BuildOptions{}, in)
	store := NewStore(cacheDir, false, 0, nil, nil)

	// Targeting S1 loads both shards, so its cross-project reference is visible.
	g1 := NewGraph()
	require.NoError(t, store.MergeSymbolShardsByID(context.Background(), g1, []string{"symbol:S1"}))
	out, ok := g1.Refs("symbol:S1")
	require.True(t, ok)
	assert.Equal(t, 1, out.FileCount, "the pkg/b reference is loaded")

	// Targeting S2 loads only pkg/a, so pkg/b's shard (and its S1 reference) is NOT pulled in.
	g2 := NewGraph()
	require.NoError(t, store.MergeSymbolShardsByID(context.Background(), g2, []string{"symbol:S2"}))
	_, ok = g2.node("symbol:S2")
	assert.True(t, ok, "S2 is loaded")
	assert.False(t, hasEdgeIn(g2, "file:pkg/b/b.go", "symbol:S1"), "pkg/b's shard was not loaded")
}

// A symbol's by-reference graph skips the shard of a symbol that never mentions it, and the
// all-symbols graph answers refs for it as that graph does.
func TestRefsOnEverySymbolEqualsRefsOnARefScope(t *testing.T) {
	cacheDir, in := symsFixture(t)
	in.Graph.Projects = append(in.Graph.Projects, types.TargetGraphProject{Path: "pkg/c", Engine: "buzz", Nodes: []types.TargetGraphNode{{Name: "build"}}})
	in.Symbols["pkg/c"] = []types.KnowledgeSymbol{{Key: "S3", Label: "S3", Source: "pkg/c/c.go:1", Defs: []string{"pkg/c/c.go"}}}
	build(t, cacheDir, BuildOptions{}, in)
	store := NewStore(cacheDir, false, 0, nil, nil)

	byRef := NewGraph()
	require.NoError(t, store.MergeSymbolShardsByID(context.Background(), byRef, []string{"symbol:S1"}))
	_, loaded := byRef.node("symbol:S3")
	require.False(t, loaded, "the by-reference graph skips pkg/c")
	want, ok := byRef.Refs("symbol:S1")
	require.True(t, ok)
	require.Equal(t, 1, want.FileCount)

	all := NewGraph()
	require.NoError(t, store.MergeSymbolShards(context.Background(), all))
	_, loaded = all.node("symbol:S3")
	require.True(t, loaded, "the all-symbols graph holds pkg/c")
	got, ok := all.Refs("symbol:S1")
	require.True(t, ok)
	assert.Equal(t, want, got)
}

func TestMergeSymbolShardsByIDFallsBackWithoutRouting(t *testing.T) {
	cacheDir, in := symsFixture(t)
	build(t, cacheDir, BuildOptions{}, in)
	store := NewStore(cacheDir, false, 0, nil, nil)
	require.NoError(t, os.Remove(store.routingPath()))

	// No routing file -> load all symbol shards, so an unknown ID still finds everything.
	g := NewGraph()
	require.NoError(t, store.MergeSymbolShardsByID(context.Background(), g, []string{"symbol:whatever"}))
	_, ok := g.node("symbol:S1")
	assert.True(t, ok, "fallback loaded all symbol shards")
}

// TestMergeSymbolShardsByIDFallsBackWhenStale: a routing file whose ShardsKey no
// longer matches the manifest (shards changed since it was written) must NOT be
// trusted: it falls back to load-all rather than under-loading.
func TestMergeSymbolShardsByIDFallsBackWhenStale(t *testing.T) {
	cacheDir, in := symsFixture(t)
	build(t, cacheDir, BuildOptions{}, in)
	store := NewStore(cacheDir, false, 0, nil, nil)

	// Corrupt the binding key to simulate a stale index (shards moved since it was written).
	r := store.readXref()
	require.NotNil(t, r)
	r.ShardsKey = "stale00000000000"
	b, err := json.MarshalIndent(r, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(store.routingPath(), b, 0o644))

	g := NewGraph()
	require.NoError(t, store.MergeSymbolShardsByID(context.Background(), g, []string{"symbol:S1"}))
	_, ok := g.node("symbol:S1")
	assert.True(t, ok, "a stale routing index degrades to load-all, never an under-load")
}

// TestMergeSymbolShardsByIDFallsBackOnRoutingMiss: a symbol: ref that is not an exact
// indexed ID (a fuzzy symbol:Name) yields no routed shards, so it loads all rather
// than nothing; otherwise the later fuzzy resolve would have no symbols to match.
func TestMergeSymbolShardsByIDFallsBackOnRoutingMiss(t *testing.T) {
	cacheDir, in := symsFixture(t)
	build(t, cacheDir, BuildOptions{}, in)
	store := NewStore(cacheDir, false, 0, nil, nil)

	g := NewGraph()
	require.NoError(t, store.MergeSymbolShardsByID(context.Background(), g, []string{"symbol:not-an-exact-id"}))
	_, ok := g.node("symbol:S1")
	assert.True(t, ok, "a routing miss loads all symbol shards for the fuzzy resolve")
}

// A bare name routes to the shards of the symbols carrying it, and only those.
func TestSymbolShardsForLabelRoutesABareName(t *testing.T) {
	cacheDir, in := buildFixture(t)
	in.Graph.Projects = append(in.Graph.Projects, types.TargetGraphProject{Path: "."})
	in.Symbols = map[string][]types.KnowledgeSymbol{
		".": {
			{Key: "x A().", Label: "Shared", Source: "a/a.go:1", Defs: []string{"a/a.go"}},
			{Key: "x B().", Label: "Shared", Source: "b/b.go:1", Defs: []string{"b/b.go"}},
			{Key: "x C().", Label: "Alone", Source: "c/c.go:1", Defs: []string{"c/c.go"}},
		},
	}
	build(t, cacheDir, BuildOptions{}, in)
	store := NewStore(cacheDir, false, 0, nil, nil)

	assert.Equal(t, []string{".@symbols:a", ".@symbols:b"}, store.SymbolShardsForLabel("Shared"))
	assert.Equal(t, []string{".@symbols:c"}, store.SymbolShardsForLabel("Alone"))
	assert.Nil(t, store.SymbolShardsForLabel("Missing"), "an unknown name has nothing narrower than every shard")

	g := NewGraph()
	require.NoError(t, store.MergeSymbolShardsNamed(context.Background(), g, store.SymbolShardsForLabel("Shared")))
	assert.Equal(t, []string{"symbol:x A().", "symbol:x B()."}, g.SymbolsNamed("Shared"))
	_, loaded := g.node("symbol:x C().")
	assert.False(t, loaded, "the unrelated directory's shard stays on disk")
}

// The routing file is a pure function of the symbol shards, so a sync whose symbol shards
// came out unchanged leaves it alone, and one whose shards moved, or that finds it missing,
// rewrites it.
func TestRoutingFileIsRewrittenOnlyWhenSymbolShardsMove(t *testing.T) {
	cacheDir, in := symsFixture(t)
	build(t, cacheDir, BuildOptions{}, in)
	store := NewStore(cacheDir, false, 0, nil, nil)
	path := store.routingPath()
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(path, old, old))
	untouched := func() bool {
		t.Helper()
		info, err := os.Stat(path)
		require.NoError(t, err)
		return info.ModTime().Equal(old)
	}

	build(t, cacheDir, BuildOptions{Refresh: true}, in)
	assert.True(t, untouched(), "every shard rewritten, none different: the routing file stays")

	in.Symbols["pkg/a"] = append(in.Symbols["pkg/a"], types.KnowledgeSymbol{Key: "S3", Label: "S3", Source: "pkg/a/a.go:20", Defs: []string{"pkg/a/a.go"}})
	build(t, cacheDir, BuildOptions{}, in)
	assert.False(t, untouched(), "a new symbol rewrites it")
	assert.Equal(t, []string{"pkg/a@symbols"}, store.SymbolShardsForLabel("S3"))

	require.NoError(t, os.Remove(path))
	build(t, cacheDir, BuildOptions{}, in)
	assert.FileExists(t, path, "a missing routing file is written again")
}

// hasEdgeIn reports whether g has an edge from source to target (any relation).
func hasEdgeIn(g *Graph, source, target string) bool {
	for _, e := range g.Edges() {
		if e.Source == source && e.Target == target {
			return true
		}
	}
	return false
}
