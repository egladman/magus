package knowledge

import (
	"iter"
	"math"

	"github.com/egladman/magus/types"
)

// nodeID identifies a node within one adjacency snapshot. Zero is reserved for a miss.
type nodeID int32

// adjacency keeps one copy of edge metadata across both directions.
type adjacency struct {
	ids     map[string]nodeID
	names   []string
	edges   []types.KnowledgeEdge
	out, in adjacencyList
}

type arc struct {
	node nodeID
	edge int32
}

type adjacencyList struct {
	offset []int32
	arcs   []arc
}

// Adjacency returns an immutable snapshot. Resolve names again after switching snapshots.
func (g *Graph) Adjacency() *adjacency {
	g.ensureAdj()
	return g.adj
}

func (a *adjacency) intern(name string) {
	if a.ids[name] != 0 {
		return
	}
	if len(a.names) >= math.MaxInt32 {
		panic("knowledge: too many nodes for a graph snapshot")
	}
	id := nodeID(len(a.names))
	a.ids[name] = id
	a.names = append(a.names, name)
}

func buildAdjacency(nodes map[string]types.KnowledgeNode, edges []types.KnowledgeEdge) *adjacency {
	if len(edges) > math.MaxInt32 {
		panic("knowledge: too many edges for a graph snapshot")
	}
	a := &adjacency{ids: make(map[string]nodeID, len(nodes)), names: make([]string, 1, len(nodes)+1), edges: edges}
	for name := range nodes {
		a.intern(name)
	}
	// Some shards refer to endpoints supplied by a different shard.
	for i := range edges {
		a.intern(edges[i].Source)
		a.intern(edges[i].Target)
	}
	a.out = adjacencyList{offset: make([]int32, len(a.names)+1), arcs: make([]arc, len(edges))}
	a.in = adjacencyList{offset: make([]int32, len(a.names)+1), arcs: make([]arc, len(edges))}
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

func (l adjacencyList) prefix() {
	for i := 1; i < len(l.offset); i++ {
		l.offset[i] += l.offset[i-1]
	}
}

func (l adjacencyList) put(from, to nodeID, index int32) {
	l.offset[from]--
	l.arcs[l.offset[from]] = arc{node: to, edge: index}
}

func (l adjacencyList) at(id nodeID) []arc {
	if id <= 0 || int(id) >= len(l.offset)-1 {
		return nil
	}
	return l.arcs[l.offset[id]:l.offset[id+1]]
}

// ID resolves a label once for subsequent walks.
func (a *adjacency) ID(name string) (nodeID, bool) {
	id, ok := a.ids[name]
	return id, ok
}

// Name returns the original graph ID for display or serialization.
func (a *adjacency) Name(id nodeID) (string, bool) {
	if id <= 0 || int(id) >= len(a.names) {
		return "", false
	}
	return a.names[id], true
}

func neighbors(arcs []arc) iter.Seq[nodeID] {
	return func(yield func(nodeID) bool) {
		for _, link := range arcs {
			if !yield(link.node) {
				return
			}
		}
	}
}

// Successors yields one destination per outgoing edge.
func (a *adjacency) Successors(id nodeID) iter.Seq[nodeID] { return neighbors(a.out.at(id)) }

// Predecessors yields one source per incoming edge.
func (a *adjacency) Predecessors(id nodeID) iter.Seq[nodeID] { return neighbors(a.in.at(id)) }

func (a *adjacency) records(links []arc) iter.Seq2[nodeID, types.KnowledgeEdge] {
	return func(yield func(nodeID, types.KnowledgeEdge) bool) {
		for _, link := range links {
			if !yield(link.node, a.edges[link.edge]) {
				return
			}
		}
	}
}

func (g *Graph) outgoing(name string) iter.Seq2[nodeID, types.KnowledgeEdge] {
	a := g.Adjacency()
	return a.records(a.out.at(a.ids[name]))
}

func (g *Graph) incoming(name string) iter.Seq2[nodeID, types.KnowledgeEdge] {
	a := g.Adjacency()
	return a.records(a.in.at(a.ids[name]))
}

func hasDefinition(edges iter.Seq2[nodeID, types.KnowledgeEdge]) bool {
	for _, e := range edges {
		if e.Relation == types.RelationDefines {
			return true
		}
	}
	return false
}
