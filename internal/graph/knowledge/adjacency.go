package knowledge

import (
	"iter"
	"math"

	"github.com/egladman/magus/types"
)

// ID identifies a node within one adjacency snapshot. Zero is reserved for a miss.
type ID int32

// Adjacency keeps one copy of edge metadata across both directions.
type Adjacency struct {
	ids     map[string]ID
	names   []string
	edges   []types.KnowledgeEdge
	out, in adjacencyList
}

type arc struct {
	node ID
	edge int32
}

type adjacencyList struct {
	offset []int32
	arcs   []arc
}

// Adjacency returns an immutable snapshot. Resolve names again after switching snapshots.
func (g *Graph) Adjacency() *Adjacency {
	g.ensureAdj()
	return g.adj
}

func (a *Adjacency) intern(name string) ID {
	if id := a.ids[name]; id != 0 {
		return id
	}
	if len(a.names) >= math.MaxInt32 {
		panic("knowledge: too many nodes for a graph snapshot")
	}
	id := ID(len(a.names))
	a.ids[name] = id
	a.names = append(a.names, name)
	return id
}

func buildAdjacency(nodes map[string]types.KnowledgeNode, edges []types.KnowledgeEdge) *Adjacency {
	if len(edges) > math.MaxInt32 {
		panic("knowledge: too many edges for a graph snapshot")
	}
	a := &Adjacency{ids: make(map[string]ID, len(nodes)), names: make([]string, 1, len(nodes)+1), edges: edges}
	for name := range nodes {
		a.intern(name)
	}
	// Some shards refer to endpoints supplied by a different shard.
	for i := range edges {
		a.intern(edges[i].Source)
		a.intern(edges[i].Target)
	}
	a.out = newAdjacencyList(len(a.names), len(edges))
	a.in = newAdjacencyList(len(a.names), len(edges))
	for i := range edges {
		a.out.offset[a.ids[edges[i].Source]]++
		a.in.offset[a.ids[edges[i].Target]]++
	}
	a.out.prefix()
	a.in.prefix()
	// Filling backwards turns the end offsets into starts and preserves edge order.
	for i := len(edges) - 1; i >= 0; i-- {
		u, v := a.ids[edges[i].Source], a.ids[edges[i].Target]
		a.out.put(u, v, int32(i))
		a.in.put(v, u, int32(i))
	}
	return a
}

func newAdjacencyList(nodes, edges int) adjacencyList {
	return adjacencyList{offset: make([]int32, nodes+1), arcs: make([]arc, edges)}
}

func (l adjacencyList) prefix() {
	for i := 1; i < len(l.offset); i++ {
		l.offset[i] += l.offset[i-1]
	}
}

func (l adjacencyList) put(from, to ID, index int32) {
	l.offset[from]--
	l.arcs[l.offset[from]] = arc{node: to, edge: index}
}

func (l adjacencyList) at(id ID) []arc {
	if id <= 0 || int(id) >= len(l.offset)-1 {
		return nil
	}
	return l.arcs[l.offset[id]:l.offset[id+1]]
}

// ID resolves a label once for subsequent walks.
func (a *Adjacency) ID(name string) (ID, bool) {
	id, ok := a.ids[name]
	return id, ok
}

// Name returns the original graph ID for display or serialization.
func (a *Adjacency) Name(id ID) (string, bool) {
	if id <= 0 || int(id) >= len(a.names) {
		return "", false
	}
	return a.names[id], true
}

func neighbors(arcs []arc) iter.Seq[ID] {
	return func(yield func(ID) bool) {
		for _, link := range arcs {
			if !yield(link.node) {
				return
			}
		}
	}
}

// Successors yields one destination per outgoing edge.
func (a *Adjacency) Successors(id ID) iter.Seq[ID] { return neighbors(a.out.at(id)) }

// Predecessors yields one source per incoming edge.
func (a *Adjacency) Predecessors(id ID) iter.Seq[ID] { return neighbors(a.in.at(id)) }

func (a *Adjacency) records(links []arc) iter.Seq2[ID, types.KnowledgeEdge] {
	return func(yield func(ID, types.KnowledgeEdge) bool) {
		for _, link := range links {
			if !yield(link.node, a.edges[link.edge]) {
				return
			}
		}
	}
}

func (g *Graph) outgoing(name string) iter.Seq2[ID, types.KnowledgeEdge] {
	a := g.Adjacency()
	return a.records(a.out.at(a.ids[name]))
}

func (g *Graph) incoming(name string) iter.Seq2[ID, types.KnowledgeEdge] {
	a := g.Adjacency()
	return a.records(a.in.at(a.ids[name]))
}

func hasDefinition(edges iter.Seq2[ID, types.KnowledgeEdge]) bool {
	for _, e := range edges {
		if e.Relation == types.RelationDefines {
			return true
		}
	}
	return false
}
