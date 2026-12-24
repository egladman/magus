package knowledge

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"sync"

	"github.com/egladman/magus/types"
)

// Graph is the in-memory knowledge graph: the union of every shard's nodes and
// edges, keyed for dedup and emitted in deterministic order. It is assembled at
// load time (shards are authoritative on disk; there is no continuously merged
// file). Not safe for concurrent mutation: build it on one goroutine, then read.
//
// Reads ARE safe for concurrent use, including from many goroutines that have
// never seen each other: the server's warm graph hands the same *Graph to
// concurrent HTTP/MCP requests once assembly finishes. The lazy indices below are
// the one place a "read" still writes, so they coalesce concurrent first-builds
// under a mutex rather than racing (see ensureAdj, ensureSearchIndex).
type Graph struct {
	nodes map[string]types.KnowledgeNode // by node ID
	edges map[edgeKey]types.KnowledgeEdge

	// Adjacency indices for traversal, built lazily on first query and assumed
	// stable thereafter (queries run after load/merge completes). adjMu guards
	// the build so concurrent first-queries coalesce instead of racing on out/in.
	adjMu sync.Mutex
	adj   *adjacency

	// The search index Resolve scans (see search.go): per node, the lowercased
	// id/label/doc text and the project that owns it, plus a kind partition. It is built
	// lazily on the first query and holds node-derived data only, so AddNode drops it
	// and an edge never does. idxMu guards the holder pointer; the holder's own mutex
	// guards the build, the way adjMu guards out/in. The holder is shared (share, adopt)
	// so every graph handed the same cached content builds the index once, not once per
	// request: the index is immutable after the build.
	idxMu  sync.Mutex
	search *searchHolder

	// Workspace root the node IDs are relative to, so a query can canonicalise an
	// absolute path a human pasted. Stamped by Build; empty on a hand-built graph,
	// which narrows normalization to the shapes that need no workspace on disk.
	root string

	// shared marks nodes, edges, out and in as held by the read cache too, so the first
	// write copies them (see own) instead of changing a graph other readers hold.
	shared bool
	// base identifies the graph's content when it is exactly the stored shards Ensure
	// merged (see shardsIdentity), the key a cached symbol merge is found by. Any write
	// clears it.
	base string
}

// edgeKey collapses parallel edges: at most one edge per (source, target,
// relation). A second edge with the same key upgrades score/provenance if the
// newcomer is stronger, so extraction order never changes the result.
type edgeKey struct {
	source, target string
	relation       types.RelationID
}

// NewGraph returns an empty graph ready for AddNode/AddEdge/Merge.
func NewGraph() *Graph {
	return &Graph{
		nodes: map[string]types.KnowledgeNode{},
		edges: map[edgeKey]types.KnowledgeEdge{},
	}
}

// SetRoot records the workspace root the graph's node IDs are relative to. Every
// resolution path normalizes a pasted path against it (see normalizePaths), so a graph
// without one answers absolute and backslash spellings as if they were literal text.
func (g *Graph) SetRoot(root string) { g.root = root }

// AddNode inserts a node, or upgrades an existing one with the same ID by filling
// empty fields from the newcomer. Idempotent: the same node from two shards (e.g.
// an op node the registry declares and a project references) merges cleanly. Only
// EMPTY fields are filled: when both shards carry a non-empty Doc/Source/Label,
// the first writer wins and insertion order decides.
func (g *Graph) AddNode(n types.KnowledgeNode) {
	n = sanitizeNode(n)
	g.own()
	g.search = nil // node text, kind and source feed the search index; rebuilt on the next query
	existing, ok := g.nodes[n.ID]
	if !ok {
		g.nodes[n.ID] = n
		g.adj = nil
		return
	}
	// A mark follows the value it describes, so n's marks come over only with what n fills.
	cut := slices.Clone(existing.Cut)
	fill := func(dst *string, src, name string) {
		if *dst != "" || src == "" {
			return
		}
		*dst = src
		if slices.Contains(n.Cut, name) {
			cut = append(cut, name)
		}
	}
	fill(&existing.Doc, n.Doc, types.CutDoc)
	fill(&existing.Source, n.Source, types.CutSource)
	fill(&existing.Label, n.Label, types.CutLabel)
	// Filled into n's copy, never existing's map: a clone or an adopted cached graph shares
	// that map with another graph.
	if len(n.Attrs) > 0 {
		for k := range n.Attrs {
			if _, held := existing.Attrs[k]; !held && slices.Contains(n.Cut, types.CutAttr(k)) {
				cut = append(cut, types.CutAttr(k))
			}
		}
		maps.Copy(n.Attrs, existing.Attrs)
		existing.Attrs = n.Attrs
	}
	existing.Cut = sortedCut(cut)
	existing.Diagnostics = withCutCode(slices.Concat(existing.Diagnostics, n.Diagnostics), existing.Cut)
	g.nodes[n.ID] = existing
}

// sanitizeNode is n with every field and attribute scrubbed and capped, and each cut
// named in Cut.
func sanitizeNode(n types.KnowledgeNode) types.KnowledgeNode {
	var cut cutNames
	cut.field(&n.Label, maxLabelLen, types.CutLabel)
	cut.field(&n.Doc, maxDocLen, types.CutDoc)
	cut.field(&n.Source, maxSrcLen, types.CutSource)
	n.Attrs = cut.attrs(n.Attrs)
	cut.carry(n.Cut, map[string]string{types.CutLabel: n.Label, types.CutDoc: n.Doc, types.CutSource: n.Source}, n.Attrs)
	n.Cut = sortedCut(cut)
	n.Diagnostics = withCutCode(n.Diagnostics, n.Cut)
	return n
}

// sanitizeEdge is sanitizeNode for an edge.
func sanitizeEdge(e types.KnowledgeEdge) types.KnowledgeEdge {
	var cut cutNames
	cut.field(&e.Provenance, maxSrcLen, types.CutProvenance)
	e.Attrs = cut.attrs(e.Attrs)
	cut.carry(e.Cut, map[string]string{types.CutProvenance: e.Provenance}, e.Attrs)
	e.Cut = sortedCut(cut)
	e.Diagnostics = withCutCode(e.Diagnostics, e.Cut)
	return e
}

// cutNames collects the Cut names of one node or edge while its values are scrubbed.
type cutNames []string

func (c *cutNames) field(v *string, limit int, name string) {
	s, cut := scrub(*v, limit, false)
	*v = s
	if cut {
		*c = append(*c, name)
	}
}

// attrs copies attrs with every value passed through sanitizeAttr, nil when empty. The copy
// is fresh because the read paths (Output, Select, Neighborhood) return maps that alias the
// live graph, and a query must not write shared state.
func (c *cutNames) attrs(attrs map[string]string) map[string]string {
	if len(attrs) == 0 {
		return nil
	}
	clean := make(map[string]string, len(attrs))
	for k, v := range attrs {
		s, cut := sanitizeAttr(k, v)
		clean[k] = s
		if cut {
			*c = append(*c, types.CutAttr(k))
		}
	}
	return clean
}

// carry keeps each name in prev whose value is still held. A value cut on an earlier pass
// fits its cap now, so only its carried mark still says it was cut.
func (c *cutNames) carry(prev []string, fields, attrs map[string]string) {
	for _, name := range prev {
		held := fields[name] != ""
		if key, isAttr := types.CutAttrKey(name); isAttr {
			_, held = attrs[key]
		}
		if held {
			*c = append(*c, name)
		}
	}
}

// sortedCut is names sorted and deduplicated in a slice of its own, nil when empty.
func sortedCut(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	out := slices.Clone(names)
	slices.Sort(out)
	return slices.Compact(out)
}

// withCutCode is codes sorted and deduplicated, holding [types.AttrValueCut] exactly when
// cut names an attribute, so the code follows its mark through every merge.
func withCutCode(codes []types.DiagnosticCode, cut []string) []types.DiagnosticCode {
	out := slices.DeleteFunc(slices.Clone(codes), func(c types.DiagnosticCode) bool { return c == types.AttrValueCut })
	if slices.ContainsFunc(cut, func(name string) bool { _, isAttr := types.CutAttrKey(name); return isAttr }) {
		out = append(out, types.AttrValueCut)
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// fillEdge is kept with every attr key only other carries, and other's marks for those
// keys. kept's map is copied first: a clone shares it.
func fillEdge(kept, other types.KnowledgeEdge) types.KnowledgeEdge {
	attrs := maps.Clone(kept.Attrs)
	cut := slices.Clone(kept.Cut)
	for k, v := range other.Attrs {
		if _, has := attrs[k]; has {
			continue
		}
		if attrs == nil {
			attrs = make(map[string]string, len(other.Attrs))
		}
		attrs[k] = v
		if slices.Contains(other.Cut, types.CutAttr(k)) {
			cut = append(cut, types.CutAttr(k))
		}
	}
	kept.Attrs, kept.Cut = attrs, sortedCut(cut)
	kept.Diagnostics = withCutCode(slices.Concat(kept.Diagnostics, other.Diagnostics), kept.Cut)
	return kept
}

// AddEdge inserts a directed edge, deduplicating by (source, target, relation).
// On collision the higher-confidence edge (extracted over inferred, then higher
// score) is kept, so the merged graph is independent of shard load order.
//
// Attrs are not part of the key. The kept edge takes any attr key only the other
// carries, the way AddNode fills a node, so a fact rides whichever copy wins.
func (g *Graph) AddEdge(e types.KnowledgeEdge) {
	e = sanitizeEdge(e)
	g.own()
	k := edgeKey{e.Source, e.Target, e.Relation}
	if prev, ok := g.edges[k]; ok {
		if edgeStronger(prev, e) {
			if len(e.Attrs) == 0 {
				return
			}
			e = fillEdge(prev, e)
		} else {
			e = fillEdge(e, prev)
		}
	}
	g.edges[k] = e
	// The search index is not dropped here: it holds node-derived data only, and the
	// edge-reading parts of a query (relation filter, cited rank) go through out/in.
	g.adj = nil
}

// own readies g for a write: it forgets g's base, and copies the maps a cached graph shares.
// The adjacency stays shared until a new edge drops it, since nothing writes into it.
func (g *Graph) own() {
	g.base = ""
	if !g.shared {
		return
	}
	g.nodes = maps.Clone(g.nodes)
	g.edges = maps.Clone(g.edges)
	g.shared = false
}

// share builds g's adjacency and returns a graph holding g's content that the read cache
// can keep: from here on both g and the copy treat the maps as shared.
func (g *Graph) share() *Graph {
	g.ensureAdj()
	g.shared = true
	return &Graph{nodes: g.nodes, edges: g.edges, adj: g.adj, search: g.searchHolder(), root: g.root, shared: true}
}

// MarkShared makes the first write to g, or to a Clone of it, copy
// the maps instead of changing what other readers hold. It writes g,
// so call it once, before g reaches concurrent readers.
func (g *Graph) MarkShared() { g.shared = true }

// Clone returns a graph with g's content, root and base, and never
// writes g. The kept base lets the read cache answer a symbol merge
// into the clone. A clone of a shared graph holds g's maps until its
// first write; a clone of an unshared one copies them now. Nothing is
// sorted or sanitized again.
//
// optimization: alias or copy the maps instead of UnionInto.
//
//	measured: BenchmarkCopyForASymbolMerge -92.87% (benchstat, n=10).
//	trade-off: a clone shares maps until its first write.
//	assumes: nothing writes a shared graph's maps in place.
func (g *Graph) Clone() *Graph {
	g.adjMu.Lock()
	adj := g.adj
	g.adjMu.Unlock()
	c := &Graph{
		nodes: g.nodes, edges: g.edges, adj: adj, search: g.searchHolder(),
		root: g.root, base: g.base, shared: g.shared,
	}
	if !g.shared {
		c.nodes, c.edges = maps.Clone(g.nodes), maps.Clone(g.edges)
	}
	return c
}

// adopt makes g hold cached's content, its adjacency included, as a shared graph. g keeps
// its own root.
func (g *Graph) adopt(cached *Graph) {
	g.adjMu.Lock()
	g.nodes, g.edges, g.adj = cached.nodes, cached.edges, cached.adj
	g.adjMu.Unlock()
	holder := cached.searchHolder()
	g.idxMu.Lock()
	g.search = holder
	g.idxMu.Unlock()
	g.shared, g.base = true, ""
}

func (g *Graph) node(id string) (types.KnowledgeNode, bool) {
	n, ok := g.nodes[id]
	return n, ok
}

// Concurrent first reads share one immutable index.
func (g *Graph) ensureAdj() {
	g.adjMu.Lock()
	defer g.adjMu.Unlock()
	if g.adj == nil {
		g.adj = buildAdjacency(g.nodes, g.Edges())
	}
}

// edgeStronger reports whether a should be kept over b (a is at least as strong).
func edgeStronger(a, b types.KnowledgeEdge) bool {
	if a.Confidence != b.Confidence {
		return a.Confidence == types.ConfidenceExtracted
	}
	return a.Score >= b.Score
}

// Merge folds a shard's nodes and edges into the graph.
func (g *Graph) Merge(nodes []types.KnowledgeNode, edges []types.KnowledgeEdge) {
	for _, n := range nodes {
		g.AddNode(n)
	}
	for _, e := range edges {
		g.AddEdge(e)
	}
}

// UndeclaredEdges returns every edge whose relation and endpoint kinds are not a shape
// types.KnowledgeRelationDefinitions permits, sorted like Edges.
//
// It REPORTS rather than dropping, and that is the whole design. Shards load lazily
// (store.go Merge, five call sites), so there is no moment when the graph is known to
// be complete and an edge can be judged final: an edge legitimately arrives before the
// node that gives its endpoint a kind. Rejecting inside AddEdge would therefore discard
// correct edges by arrival order, silently, which is worse than the undeclared edge it
// set out to catch.
//
// An edge whose endpoints are not both in the graph is SKIPPED, not reported. A missing
// node means the kind is unknown, and "unknown" is not "wrong"; that is a
// dangling-reference question, which is not this one.
//
// The enforcement point is a test over this workspace's own assembled graph. A producer
// that starts emitting a shape nobody declared fails there, which is where a closed
// vocabulary is actually worth having: at the moment someone widens it without saying so.
func (g *Graph) UndeclaredEdges() []types.KnowledgeEdge {
	var out []types.KnowledgeEdge
	for _, e := range g.Edges() {
		source, ok := g.node(e.Source)
		if !ok {
			continue
		}
		target, ok := g.node(e.Target)
		if !ok {
			continue
		}
		if !types.KnowledgeRelationAllows(e.Relation, source.Kind, target.Kind) {
			out = append(out, e)
		}
	}
	return out
}

// Nodes returns every node sorted by ID (stable, deterministic).
func (g *Graph) Nodes() []types.KnowledgeNode {
	out := make([]types.KnowledgeNode, 0, len(g.nodes))
	for _, n := range g.nodes {
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b types.KnowledgeNode) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// Edges returns every edge sorted by (source, target, relation).
func (g *Graph) Edges() []types.KnowledgeEdge {
	out := make([]types.KnowledgeEdge, 0, len(g.edges))
	for _, e := range g.edges {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b types.KnowledgeEdge) int {
		if c := cmp.Compare(a.Source, b.Source); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Target, b.Target); c != 0 {
			return c
		}
		return cmp.Compare(a.Relation, b.Relation)
	})
	return out
}

// Output renders the merged graph as the node-link export. Nodes and edges are
// sorted so identical inputs produce byte-identical JSON (required for cache
// fingerprinting, golden tests, and meaningful diffs).
func (g *Graph) Output() types.KnowledgeGraphOutput {
	nodes := g.Nodes()
	edges := g.Edges()
	return types.KnowledgeGraphOutput{
		Definition:          types.KnowledgeGraphDefinition,
		APIVersion:          types.KnowledgeAPIVersion,
		Directed:            true,
		Multigraph:          false,
		NodeCount:           len(nodes),
		EdgeCount:           len(edges),
		Nodes:               nodes,
		Links:               edges,
		Relations:           types.KnowledgeRelationDefinitions(),
		RelationFingerprint: types.KnowledgeRelationFingerprint(),
	}
}

// Fingerprint is a content hash of the graph's shape: the sorted node IDs and
// edge keys. It identifies the graph state so a stateless pagination cursor can
// detect that the graph changed underneath it (a warm-graph invalidation between
// pages) and fail loudly rather than return an incoherent slice. Deterministic
// (fed from the sorted Nodes/Edges), SHA256 to match the rest of the store.
func (g *Graph) Fingerprint() string {
	h := sha256.New()
	for _, n := range g.Nodes() {
		_, _ = h.Write([]byte(n.ID))
		_, _ = h.Write([]byte{0})
	}
	_, _ = h.Write([]byte{'\n'})
	for _, e := range g.Edges() {
		_, _ = h.Write([]byte(e.Source))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(e.Target))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(e.Relation))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8]) // 64-bit prefix: ample to spot a change
}

// --- cross-workspace union ---

// QualifierSep joins a workspace to a node ID in a global graph ("web//spell:go");
// kept a substring so fuzzy resolution still matches the bare ID.
const QualifierSep = "//"

// Qualified returns a copy of g with every node ID and edge endpoint prefixed by
// "<workspace>//", so a global graph can union many workspaces without ID
// collisions. The input graph is not modified.
func Qualified(g *Graph, workspace string) *Graph {
	q := workspace + QualifierSep
	out := NewGraph()
	out.root = g.root
	for _, n := range g.Nodes() {
		n.ID = q + n.ID
		out.AddNode(n)
	}
	for _, e := range g.Edges() {
		e.Source = q + e.Source
		e.Target = q + e.Target
		out.AddEdge(e)
	}
	return out
}

// UnionInto merges src's nodes and edges into dst.
func UnionInto(dst, src *Graph) {
	dst.Merge(src.Nodes(), src.Edges())
}

// StripUnreproducible removes everything from an exported graph that is not a function of
// the source tree, leaving an artifact that regenerates byte-identically anywhere.
//
// Two kinds qualify, for the same reason and not the obvious one. Locally OBSERVED data
// (run timings, output refs, coverage, loaded agent contact) varies by machine. Git HISTORY (author nodes,
// co_changes edges, per-file churn, the dir_commits roll-up, prose staleness) varies by COMMIT, and that is
// the sharper problem for a checked-in export: committing anything changes the churn, so
// the artifact invalidates itself and the drift gate fires on the commit that just fixed
// it. The @dirs shard calls its inputs deterministic, which is true per HEAD and is not the
// property a committed file needs.
//
// Graph.Output shares node attribute maps with the live graph, so this copies rather than
// deleting in place. Interactive queries and the live graph keep all of it.
func StripUnreproducible(g *types.KnowledgeGraphOutput) {
	drop := func(key string) bool {
		return IsRuntimeAttr(key) || IsHistoryAttr(key) || IsSessionAttr(key)
	}

	nodes := g.Nodes[:0]
	for _, n := range g.Nodes {
		// An author node exists only because git history does, so it goes whole rather than
		// surviving as a bare id with every attr stripped off it.
		if n.Kind == types.KindAuthor {
			continue
		}
		kept := make(map[string]string, len(n.Attrs))
		for key, value := range n.Attrs {
			if !drop(key) {
				kept[key] = value
			}
		}
		if len(kept) == 0 {
			kept = nil
		}
		n.Attrs = kept
		nodes = append(nodes, n)
	}
	g.Nodes = nodes
	g.NodeCount = len(nodes)

	links := g.Links[:0]
	for _, link := range g.Links {
		if link.Provenance == ProvenanceRuntime || link.Relation == types.RelationAuthored || link.Relation == types.RelationCoChanges {
			continue
		}
		links = append(links, link)
	}
	g.Links = links
	g.EdgeCount = len(links)
}
