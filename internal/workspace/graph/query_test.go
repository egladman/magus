package graph

import (
	"iter"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/graph/dependency"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// directed yields one neighbor per edge. Parallel edges may repeat a node.
// IDs belong to one graph. Unknown IDs yield no neighbors.
type directed[ID comparable] interface {
	Successors(ID) iter.Seq[ID]
	Predecessors(ID) iter.Seq[ID]
}

func checkDirection[ID comparable](t *testing.T, g directed[ID], from, to, missing ID) {
	t.Helper()
	require.Equal(t, []ID{to}, slices.Collect(g.Successors(from)))
	require.Equal(t, []ID{from}, slices.Collect(g.Predecessors(to)))
	require.Empty(t, slices.Collect(g.Successors(to)))
	require.Empty(t, slices.Collect(g.Predecessors(from)))
	require.Empty(t, slices.Collect(g.Successors(missing)))
	require.Empty(t, slices.Collect(g.Predecessors(missing)))
}

func TestDirected(t *testing.T) {
	b := dependency.New()
	require.NoError(t, b.AddEdge(b.AddNode("a"), b.AddNode("b")))
	d, err := b.Build()
	require.NoError(t, err)
	a, ok := d.ID("a")
	require.True(t, ok)
	z, ok := d.ID("b")
	require.True(t, ok)
	checkDirection(t, d, a, z, dependency.NoID)

	k := knowledge.NewGraph()
	k.AddNode(types.KnowledgeNode{ID: "a"})
	k.AddNode(types.KnowledgeNode{ID: "b"})
	k.AddEdge(types.KnowledgeEdge{Source: "a", Target: "b", Relation: types.RelationContains})
	view := k.Adjacency()
	from, ok := view.ID("a")
	require.True(t, ok)
	to, ok := view.ID("b")
	require.True(t, ok)
	checkDirection(t, view, from, to, 0)
	k.AddEdge(types.KnowledgeEdge{Source: "a", Target: "b", Relation: types.RelationReferences})
	before := slices.Collect(view.Successors(from))
	require.Len(t, before, 1)
	require.Equal(t, to, before[0])
	view = k.Adjacency()
	from, _ = view.ID("a")
	to, _ = view.ID("b")
	after := slices.Collect(view.Successors(from))
	require.Len(t, after, 2)
	require.Equal(t, to, after[0])
	require.Equal(t, to, after[1])
	for id := range view.Successors(from) {
		name, found := view.Name(id)
		require.True(t, found)
		require.Equal(t, "b", name)
		break
	}
}
