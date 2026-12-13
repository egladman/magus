package knowledge

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/types"
)

// Bound the working set separately from the display window. A larger request
// can expand the candidate set up to the workspace ranker's own limit.
const relatedCandidates = 256

// RelatedSymbols selects the same scope for CLI and typed graph reads.
// Package imports and compiled source files live in the symbol layer.
// Only a symbol ID can route to individual shards.
func RelatedSymbols(focus string) types.SymbolScope {
	kind, name, qualified := strings.Cut(focus, ":")
	if qualified {
		switch kind {
		case types.KindSymbol:
			return types.SymbolsMentioning(focus)
		case types.KindDir:
			return types.AllSymbols
		case types.KindFile:
			focus = name
		default:
			return types.NoSymbols
		}
	}
	switch strings.ToLower(path.Ext(focus)) {
	case ".md", ".buzz":
		return types.NoSymbols
	}
	return types.AllSymbols
}

// Related uses the same weighted walk as reader-seeded retrieval. Resolve
// exactly so following a stale ID never jumps to a similarly named node.
func (g *Graph) Related(focus string, limit int) (types.KnowledgeRelated, error) {
	w := ShippedWeights().PPR
	if limit < 0 || limit >= w.MaxNodes {
		return types.KnowledgeRelated{}, fmt.Errorf("related limit must be between 0 and %d", w.MaxNodes-1)
	}
	id, err := g.relatedID(focus)
	if err != nil {
		return types.KnowledgeRelated{}, err
	}
	// Keep retrieval weights immutable. A dependency is a build graph's
	// import, and a symbol definition links its declaring file to its uses.
	w.Edges = maps.Clone(w.Edges)
	w.Edges[string(types.RelationDependsOn)] = w.Edges[string(types.RelationImports)]
	w.Edges[string(types.RelationDefines)] = w.Edges[string(types.RelationReferences)]
	w.MaxNodes = min(w.MaxNodes, max(relatedCandidates, limit+1))
	hops, cut := g.relatedCandidates(id, w.Edges, w.MaxNodes)
	rank, err := g.personalizedPageRank(map[string]float64{id: 1}, w, func(node string) bool {
		_, keep := hops[node]
		return !keep
	})
	if err != nil {
		return types.KnowledgeRelated{}, err
	}
	out := types.KnowledgeRelated{Focus: id, Walked: rank.Walked, Truncated: cut || rank.Truncated, Matches: []types.RelatedNode{}}
	for _, s := range rank.Scores {
		if s.ID != id {
			out.Matches = append(out.Matches, types.RelatedNode{ID: s.ID, Score: s.Score, Hops: hops[s.ID]})
		}
	}
	if limit == 0 {
		limit = relatedWindow(out.Matches)
	}
	if limit < len(out.Matches) || out.Truncated && limit < ShippedWeights().PPR.MaxNodes-1 {
		out.NextLimit = min(max(10, limit*2), ShippedWeights().PPR.MaxNodes-1)
		out.Next = hint.RelatedQuery(id, out.NextLimit)
	}
	out.Matches = out.Matches[:min(limit, len(out.Matches))]
	return out, nil
}

func (g *Graph) relatedID(focus string) (string, error) {
	if focus != "" {
		p := path.Clean(focus)
		for _, id := range []string{focus, types.KindDoc + ":" + p, dirID(p), fileID(p)} {
			if _, ok := g.node(id); ok {
				return id, nil
			}
		}
	}
	return "", fmt.Errorf("no exact graph node or workspace path %q", focus)
}

// relatedWindow is the inverse Simpson concentration of the normalized
// scores. N equal scores retain N results. One dominant score approaches one.
func relatedWindow(rows []types.RelatedNode) int {
	var sum, squares float64
	for _, row := range rows {
		sum += row.Score
		squares += row.Score * row.Score
	}
	if squares == 0 {
		return 0
	}
	return min(10, int(math.Round(sum*sum/squares)))
}

// relatedCandidates admits direct neighbors before second hops. When a
// frontier overflows, prefer stronger and repeated connections, then ID.
// Never let map iteration decide which candidates get scored.
func (g *Graph) relatedCandidates(id string, weights map[string]float64, budget int) (map[string]int, bool) {
	g.ensureAdj()
	hops := map[string]int{id: 0}
	frontier := []string{id}
	for depth := 1; depth <= 2; depth++ {
		strength := map[string]float64{}
		add := func(edge types.KnowledgeEdge, next string) {
			if _, seen := hops[next]; seen {
				return
			}
			if w := weights[string(edge.Relation)]; w > 0 {
				strength[next] += w
			}
		}
		for _, cur := range frontier {
			for _, e := range g.out[cur] {
				add(e, e.Target)
			}
			for _, e := range g.in[cur] {
				add(e, e.Source)
			}
		}
		frontier = slices.Collect(maps.Keys(strength))
		slices.SortFunc(frontier, func(a, b string) int {
			return cmp.Or(cmp.Compare(strength[b], strength[a]), cmp.Compare(a, b))
		})
		for _, next := range frontier {
			if len(hops) == budget {
				return hops, true
			}
			hops[next] = depth
		}
	}
	return hops, false
}
