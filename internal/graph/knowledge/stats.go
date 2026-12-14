package knowledge

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/termkit/layout"
	"github.com/egladman/magus/types"
)

const (
	maxGods         = 15
	maxUndocumented = 25
	maxOrphans      = 40 // cap the orphan SAMPLE; IsolatedCount reports the true total
)

// documentableKinds are the kinds whose doc coverage graph stats reports: entities magus
// generates docs for (diagnostic pages, spell pages, module pages), plus source files,
// which became documentable when a page's link to a source path started carrying a
// `documents` edge. The file percentage is low by construction and that is the reading:
// it is the share of the tree any page has ever pointed at, not a target to drive up.
var documentableKinds = []string{types.KindDiagnostic, types.KindSpell, types.KindModule, types.KindFile}

// Stats computes the knowledge-graph analytics behind `magus graph stats`: god
// nodes (highest degree, where risk concentrates), orphans (isolated docs,
// unused spells), and doc coverage per documentable kind. kind, when non-empty,
// scopes every section to that node kind. Deterministic and LLM-free.
func (g *Graph) Stats(kind string) types.KnowledgeStats {
	g.ensureAdj()
	orphans, isolated := g.orphanNodes(kind)
	components, largest := g.connectivity()
	return types.KnowledgeStats{
		Definition:           types.KnowledgeStatsDefinition,
		NodeCount:            len(g.nodes),
		EdgeCount:            len(g.edges),
		Gods:                 g.godNodes(kind),
		Orphans:              orphans,
		Coverage:             g.docCoverage(kind),
		IsolatedCount:        isolated,
		ComponentCount:       components,
		LargestComponentSize: largest,
	}
}

// connectivity measures how fragmented the graph is: the number of weakly-connected components (edge
// direction ignored) and the size of the largest. A well-linked graph is one big component; many
// components means the builder minted nodes it never connected. Union-find over the undirected edge set,
// so it is O(V + E a(V)) and deterministic. Every node starts in its own set, so an isolated node counts
// as its own component.
func (g *Graph) connectivity() (components, largest int) {
	parent := make(map[string]string, len(g.nodes))
	for id := range g.nodes {
		parent[id] = id
	}
	var find = func(x string) string {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[ra] = rb
		}
	}
	for _, e := range g.edges {
		// An edge can name a node outside g.nodes only in a malformed graph; guard so find never seeds a
		// stray root. Both endpoints exist for every builder-produced edge.
		if _, ok := parent[e.Source]; !ok {
			continue
		}
		if _, ok := parent[e.Target]; !ok {
			continue
		}
		union(e.Source, e.Target)
	}
	sizes := make(map[string]int, len(g.nodes))
	for id := range g.nodes {
		root := find(id)
		sizes[root]++
		if sizes[root] > largest {
			largest = sizes[root]
		}
	}
	components = len(sizes)
	return components, largest
}

// godNodes returns the highest-degree nodes (concentration), top maxGods, sorted
// by degree then ID for determinism.
func (g *Graph) godNodes(kind string) []types.KnowledgeGodNode {
	var gods []types.KnowledgeGodNode
	for id, n := range g.nodes {
		if kind != "" && n.Kind != kind {
			continue
		}
		in, out := len(g.adj.in.at(g.adj.ids[id])), len(g.adj.out.at(g.adj.ids[id]))
		if in+out == 0 {
			continue
		}
		gods = append(gods, types.KnowledgeGodNode{ID: id, Kind: n.Kind, Label: n.Label, Degree: in + out, In: in, Out: out})
	}
	slices.SortFunc(gods, func(a, b types.KnowledgeGodNode) int {
		if a.Degree != b.Degree {
			return cmp.Compare(b.Degree, a.Degree)
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if len(gods) > maxGods {
		gods = gods[:maxGods]
	}
	return gods
}

// orphanNodes returns neglected nodes and the TRUE count of fully isolated ones. An isolated node (any
// kind, in+out == 0) is the core data-quality signal: the builder minted it but linked nothing to it, so
// it is undiscoverable in the graph. The returned slice is a SAMPLE capped at maxOrphans (a graph can hold
// hundreds of isolated diagnostic codes; listing them all would drown the report), sorted by ID; isolated
// is the full total so the caller can say "showing N of M". The spell case is a SEMANTIC orphan (it has
// edges: it contains ops, but nothing uses them), so it is reported regardless of the cap's isolated
// sampling and does not count toward isolated.
func (g *Graph) orphanNodes(kind string) (sample []types.KnowledgeOrphan, isolated int) {
	var isolatedOrphans, spellOrphans []types.KnowledgeOrphan
	for id, n := range g.nodes {
		if kind != "" && n.Kind != kind {
			continue
		}
		if len(g.adj.in.at(g.adj.ids[id]))+len(g.adj.out.at(g.adj.ids[id])) == 0 {
			// Spells are edge-light by design: a structural spell (provides no ops) and an unused builtin
			// are EXPECTED to be unlinked, not data-quality gaps; the spell case below governs the one
			// spell orphan that matters (a declared op-provider nothing runs, which has edges). So a
			// 0-degree spell is skipped rather than counted as isolated.
			if n.Kind == types.KindSpell {
				continue
			}
			isolated++
			reason := "isolated: nothing links to it and it links nothing"
			if n.Kind == types.KindDoc {
				reason = "no doc links to it and it documents nothing"
			}
			isolatedOrphans = append(isolatedOrphans, types.KnowledgeOrphan{ID: id, Kind: n.Kind, Label: n.Label, Reason: reason})
			continue
		}
		// A declared, op-providing spell that nothing runs is genuinely dead even though it has edges.
		if n.Kind == types.KindSpell && n.Attrs[attrDeclared] == "true" && g.spellProvidesOps(id) && !g.spellUsed(id) {
			spellOrphans = append(spellOrphans, types.KnowledgeOrphan{ID: id, Kind: n.Kind, Label: n.Label, Reason: "declared but no target uses it"})
		}
	}
	// The isolated list is a SAMPLE capped at maxOrphans (a graph can hold hundreds of isolated nodes;
	// isolated reports the true total). Spell orphans are FEW (bounded by the declared spells) and are the
	// semantic orphan that matters, so they are always reported: appended after the cap, never truncated.
	slices.SortFunc(isolatedOrphans, func(a, b types.KnowledgeOrphan) int { return cmp.Compare(a.ID, b.ID) })
	if len(isolatedOrphans) > maxOrphans {
		isolatedOrphans = isolatedOrphans[:maxOrphans]
	}
	slices.SortFunc(spellOrphans, func(a, b types.KnowledgeOrphan) int { return cmp.Compare(a.ID, b.ID) })
	sample = append(isolatedOrphans, spellOrphans...)
	return sample, isolated
}

// spellProvidesOps reports whether the spell contributes any op node. A spell with none
// (a structural dispatch spell like the magusfile spell, which turns magusfile functions
// into targets) provides nothing a target could invoke, so it is never an orphan.
func (g *Graph) spellProvidesOps(spellID string) bool {
	for _, e := range g.outgoing(spellID) {
		if e.Relation == types.RelationContains {
			return true
		}
	}
	return false
}

// spellUsed reports whether a target dispatches a spell directly, or one of its
// operations (spell -contains-> op <-uses- target). The direct edge is the
// authoritative resolved-dispatch relation; the op edge preserves the exact action.
func (g *Graph) spellUsed(spellID string) bool {
	if g.hasInRel(spellID, types.RelationUses) {
		return true
	}
	for _, e := range g.outgoing(spellID) {
		if e.Relation == types.RelationContains && g.hasInRel(e.Target, types.RelationUses) {
			return true
		}
	}
	return false
}

// docCoverage reports, per documentable kind, how many nodes have a doc pointing
// at them (an incoming documents edge), listing the undocumented ones.
func (g *Graph) docCoverage(kind string) []types.KnowledgeDocCoverage {
	kinds := documentableKinds
	if kind != "" {
		if !slices.Contains(documentableKinds, kind) {
			return nil
		}
		kinds = []string{kind}
	}
	byKind := map[string][]types.KnowledgeNode{}
	for _, n := range g.nodes {
		if slices.Contains(kinds, n.Kind) {
			byKind[n.Kind] = append(byKind[n.Kind], n)
		}
	}
	var out []types.KnowledgeDocCoverage
	for _, k := range kinds {
		nodes := byKind[k]
		if len(nodes) == 0 {
			continue
		}
		documented := 0
		var undoc []string
		for _, n := range nodes {
			if g.hasInRel(n.ID, types.RelationDocuments) {
				documented++
			} else {
				undoc = append(undoc, n.Label)
			}
		}
		slices.Sort(undoc)
		if len(undoc) > maxUndocumented {
			undoc = undoc[:maxUndocumented]
		}
		out = append(out, types.KnowledgeDocCoverage{
			Kind: k, Total: len(nodes), Documented: documented,
			Percent: documented * 100 / len(nodes), Undocumented: undoc,
		})
	}
	return out
}

func (g *Graph) hasInRel(id string, rel types.RelationID) bool {
	for _, e := range g.incoming(id) {
		if e.Relation == rel {
			return true
		}
	}
	return false
}

// StatsText prints the knowledge graph's shape as plain text.
func StatsText(w io.Writer, out types.KnowledgeStats) error {
	fmt.Fprintf(w, "definition: %s\n\n", out.Definition)
	fmt.Fprintf(w, "graph: %d nodes, %d edges\n", out.NodeCount, out.EdgeCount)
	// The connectivity lens: fragmentation is a data-quality signal. One component with few isolated nodes
	// is a well-linked graph; many components / a high isolated count means the builder left relationships
	// undefined (the discoverability gap to chase).
	fmt.Fprintf(w, "connectivity: %d component(s), largest holds %d, %d isolated node(s)\n\n",
		out.ComponentCount, out.LargestComponentSize, out.IsolatedCount)
	fmt.Fprintln(w, "god nodes (most connected):")
	fmt.Fprintf(w, "  %6s  %4s  %4s  %-11s  %s\n", "DEGREE", "IN", "OUT", "KIND", "LABEL")
	for _, g := range out.Gods {
		fmt.Fprintf(w, "  %6d  %4d  %4d  %-11s  %s\n", g.Degree, g.In, g.Out, g.Kind, g.Label)
	}
	if len(out.Orphans) > 0 {
		// Orphans is a capped sample; name the true isolated total so a large graph does not read as if
		// only len(Orphans) nodes are unlinked.
		if out.IsolatedCount > len(out.Orphans) {
			fmt.Fprintf(w, "\norphans (showing %d of %d isolated):\n", len(out.Orphans), out.IsolatedCount)
		} else {
			fmt.Fprintf(w, "\norphans (%d):\n", len(out.Orphans))
		}
		for _, o := range out.Orphans {
			fmt.Fprintf(w, "  %-11s  %-26s  %s\n", o.Kind, layout.ClipBytes(o.Label, 26), o.Reason)
		}
	}
	if len(out.Coverage) > 0 {
		fmt.Fprintln(w, "\ndoc coverage:")
		for _, c := range out.Coverage {
			fmt.Fprintf(w, "  %-11s  %d/%d (%d%%)", c.Kind, c.Documented, c.Total, c.Percent)
			if len(c.Undocumented) > 0 {
				fmt.Fprintf(w, "  missing: %s", strings.Join(c.Undocumented, ", "))
			}
			fmt.Fprintln(w)
		}
	}
	return nil
}
