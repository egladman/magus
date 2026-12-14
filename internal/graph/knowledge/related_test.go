package knowledge

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/types"
)

func TestRelatedCodePaths(t *testing.T) {
	for _, focus := range []string{"pkg/a", "dir:pkg/a", "pkg/a/a.go", "file:pkg/a/a.go"} {
		assert.Equal(t, types.AllSymbols, RelatedSymbols(focus))
	}
	for _, focus := range []string{"project:pkg/a", "doc:README.md", "README.md", "magusfile.buzz"} {
		assert.Equal(t, types.NoSymbols, RelatedSymbols(focus))
	}
	g := NewGraph()
	g.AddNode(types.KnowledgeNode{ID: fileID("pkg/a/a.go"), Kind: types.KindFile})
	g.AddNode(types.KnowledgeNode{ID: "symbol:Foo", Kind: types.KindSymbol})
	g.AddEdge(pprEdge(fileID("pkg/a/a.go"), "symbol:Foo", types.RelationDefines))
	got, err := g.Related("pkg/a/a.go", 0)
	require.NoError(t, err)
	require.Len(t, got.Matches, 1)
	assert.Equal(t, "symbol:Foo", got.Matches[0].ID)
}

func TestRelatedRanksByWeight(t *testing.T) {
	g := pprTestGraph([]string{"s", "a", "z", "b", "c"}, []types.KnowledgeEdge{
		pprEdge("s", "a", types.RelationContains),
		pprEdge("z", "s", types.RelationCalls),
		pprEdge("z", "b", types.RelationImports),
		pprEdge("b", "c", types.RelationImports),
	})
	first, err := g.Related("s", 1)
	require.NoError(t, err)
	require.Len(t, first.Matches, 1)
	assert.Equal(t, "z", first.Matches[0].ID)
	assert.Contains(t, first.Next, "--related 's' --limit 10")
	all, err := g.Related(first.Focus, first.NextLimit)
	require.NoError(t, err)
	assert.Equal(t, first.Matches[0], all.Matches[0])
	assert.Equal(t, 4, all.Walked)
	assert.Empty(t, all.Next)
	got := map[string]int{}
	for _, n := range all.Matches {
		got[n.ID] = n.Hops
	}
	assert.Equal(t, map[string]int{"z": 1, "a": 1, "b": 2}, got)
	_, err = g.Related("missing", 0)
	assert.Error(t, err)
	_, err = g.Related("s", -1)
	assert.Error(t, err)
}

func TestRelatedWindow(t *testing.T) {
	assert.Zero(t, relatedWindow(nil))
	assert.Equal(t, 1, relatedWindow([]types.RelatedNode{{Score: .98}, {Score: .01}, {Score: .01}}))
	assert.Equal(t, 3, relatedWindow([]types.RelatedNode{{Score: .1}, {Score: .1}, {Score: .1}}))
	g := relatedTree(300, 0)
	g.AddEdge(pprEdge("dir:root", "dir:p299", types.RelationCalls))
	out, err := g.Related("root", 0)
	require.NoError(t, err)
	require.Len(t, out.Matches, 10)
	assert.Equal(t, "dir:p299", out.Matches[0].ID)
	out.Matches = nil
	assert.Equal(t, types.KnowledgeRelated{
		Focus: "dir:root", Walked: relatedCandidates, Truncated: true,
		NextLimit: 20, Next: "magus describe graph --related 'dir:root' --limit 20 -o json",
	}, out)
	more, err := g.Related(out.Focus, 300)
	require.NoError(t, err)
	assert.Len(t, more.Matches, 300)
	assert.False(t, more.Truncated)
	assert.Empty(t, more.Next)
}

func relatedTree(width, leaves int) *Graph {
	g := NewGraph()
	add := func(id string) {
		g.AddNode(types.KnowledgeNode{ID: id, Kind: types.KindDir, Label: id})
	}
	const root = "dir:root"
	add(root)
	for i := range width {
		parent := fmt.Sprintf("dir:p%d", i)
		add(parent)
		g.AddEdge(pprEdge(root, parent, types.RelationImports))
		for j := range leaves {
			child := fmt.Sprintf("%s/c%d", parent, j)
			add(child)
			g.AddEdge(pprEdge(parent, child, types.RelationImports))
		}
	}
	g.ensureAdj()
	return g
}

// Warm graph only. Both views start at the same directory.
func BenchmarkRelated(b *testing.B) {
	g := relatedTree(50, 50)
	for _, depth := range []int{1, 2} {
		b.Run(fmt.Sprintf("neighborhood-depth%d", depth), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, _ = g.FocusNeighborhood("dir:root", types.KnowledgeNeighborhoodOptions{Depth: depth})
			}
		})
	}
	b.Run("ranked", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := g.Related("dir:root", 0); err != nil {
				b.Fatal(err)
			}
		}
	})
}
