package knowledge

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/egladman/magus/internal/deps"
	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/embed"
	"github.com/egladman/magus/types"
)

// Query is deterministic name resolution and retrieval over the knowledge graph:
// no LLM. It reuses magus's existing fuzzy-finding score (interactive.LeafScore,
// which powers `magus x`/`magus where`; leafScoreLower is the same arithmetic over text
// the search index already lowercased), generalized from project paths to node
// IDs and labels. The fielded grammar here is a pragmatic subset: field:value
// matchers (kind/project/relation/id), free-text terms (AND), and negation; the
// full boolean grammar (OR/parens/wildcards) and the search.js conformance
// fixture are a later increment.

// lazyLayerKinds are the node kinds the lazily-loaded @symbols shards can hold. The shards
// are named for symbols but carry more: assembleSymbols mints a file node per definition
// and reference path, and hangs it off the dir chain containsChain builds. So a Go source
// file is reachable ONLY through this layer, while a .buzz file of the same kind sits in
// the default graph.
//
// That is why the set is enumerated rather than assumed to be {symbol}. A query naming only
// kinds outside it cannot be answered by the layer, so skipping the load is honest; a query
// naming a kind INSIDE it that skips the load reports a node that exists as absent, which is
// the one failure the verdict machinery exists to prevent.
var lazyLayerKinds = []string{types.KindSymbol, types.KindFile, types.KindDir}

// SeedsLazyLayer reports whether an input targets the lazily-loaded @symbols shards, so a
// caller knows to merge them into the default graph: a symbol: ID, any kind the layer holds
// (incl. wildcard), a defines/references/calls relation, or any language filter. It must
// agree with scoreNode: a match that reaches those shards without seeding here returns
// empty. Over-eager is safe: it only loads shards a later filter may discard.
func SeedsLazyLayer(input string) bool {
	return seedsLayer(input, parseQuery(input))
}

// SeedsSymbols reports whether the query needs the code index.
func (s Selection) SeedsSymbols() bool {
	return seedsLayer(s.q.raw, s.q) || seedsLayer("", parsedQuery{fields: map[string][]string{"relation": s.edges}})
}

func seedsLayer(input string, q parsedQuery) bool {
	if strings.Contains(input, types.KindSymbol+":") { // an explicit symbol: node ID
		return true
	}
	// An explicit file: or dir: node ID, which for a SCIP-indexed source exists only in the
	// symbol shards. A prefix, not Contains: "profile:" would otherwise seed.
	if strings.HasPrefix(input, types.KindFile+":") || strings.HasPrefix(input, types.KindDir+":") {
		return true
	}
	// A path resolves to a dir or file node first, and a Go package's dir exists only in
	// the lazy shards; so does every dir a layer can be stamped on.
	if pathShaped(input) {
		return true
	}
	for _, f := range []string{"language", "layer"} {
		if len(q.fields[f]) > 0 || len(q.reFields[f]) > 0 {
			return true
		}
	}
	for _, k := range q.fields["kind"] {
		if slices.Contains(lazyLayerKinds, k) {
			return true
		}
		if hasWildcard(k) && slices.ContainsFunc(lazyLayerKinds, func(lk string) bool { return globMatch(k, lk) }) {
			return true
		}
	}
	// A kind or id regex that could reach the lazy layer seeds it too; over-seeding is safe
	// (a later filter discards), an unseeded symbol shard silently omits every code symbol.
	if slices.ContainsFunc(lazyLayerKinds, func(lk string) bool { return matchesAnyRe(lk, q.reFields["kind"]) }) || len(q.reFields["id"]) > 0 {
		return true
	}
	for _, id := range q.fields["id"] {
		if hasWildcard(id) && wildcardCouldMatchPrefix(id, types.KindSymbol+":") {
			return true
		}
	}
	return slices.ContainsFunc(q.fields["relation"], func(r string) bool {
		// calls spans both layers: buzz function->function lives in the default graph,
		// symbol->symbol only in the symbol shards. Seeding on it loads shards a buzz-only
		// query does not need, which is the safe direction: the alternative is a
		// relation:calls query that silently omits every code symbol.
		// A query field is whatever the caller typed, so it is compared as text rather
		// than assumed to name a declared relation.
		rel := types.RelationID(r)
		return rel == types.RelationDefines || rel == types.RelationReferences || rel == types.RelationCalls ||
			rel == types.RelationImplements
	})
}

// CouldMatchLazyLayer reports whether a query could ever match a node in the lazily-loaded
// layer, which is a weaker question than SeedsLazyLayer: it asks whether that layer is
// RELEVANT, not whether it was loaded.
//
// It is DERIVED from SeedsLazyLayer rather than deciding the same thing a second way, and
// that is the whole safety property: relevance is a strict superset of seeding by
// construction, so widening SeedsLazyLayer can never leave a query that now loads the layer
// outside the set of queries allowed to caveat it. Two parallel implementations is exactly
// how `kind=file <name>` came to skip the shards AND assert a verified absence about them.
//
// The two differ for exactly the queries where an unloaded-layer caveat would mislead.
// `kind:author` returning nothing has nothing to do with code symbols, so telling the
// reader that symbols were not searched points them at a layer that could not have held
// the answer. A query naming only kinds outside lazyLayerKinds has ruled the layer out
// itself; everything else leaves it open.
func CouldMatchLazyLayer(input string) bool {
	if SeedsLazyLayer(input) {
		return true
	}
	kinds := parseQuery(input).fields["kind"]
	if len(kinds) == 0 {
		return true // no kind filter, so the layer was in scope and simply was not loaded
	}
	// Every explicit kind is outside the lazy layer (and no wildcard reaches it;
	// SeedsLazyLayer already returned false, so none does), which excludes it outright.
	return false
}

// wildcardCouldMatchPrefix reports whether a glob could match a string starting with
// prefix, by comparing the pattern's literal head (before the first '*') against it. A
// leading '*' matches anything, so it seeds conservatively.
func wildcardCouldMatchPrefix(pattern, prefix string) bool {
	head, _, _ := strings.Cut(pattern, "*")
	return strings.HasPrefix(prefix, head) || strings.HasPrefix(head, prefix)
}

// DefaultBudget bounds the neighborhood a query collects, so a match on a
// high-degree node cannot pull in the whole graph.
const DefaultBudget = 50

// knownFields are the recognized field:value prefixes. relation constrains which edges a
// neighborhood traverses; every other field constrains which nodes match.
var knownFields = map[string]bool{
	"kind": true, "project": true, "id": true, "relation": true, "language": true, "role": true,
	"layer": true, "family": true, "stamp": true,
}

// builtinNodeKinds is every kind magus itself mints. A kind the loaded layers hold no node
// of is still a fair question, so these pass without a graph to vouch for them.
var builtinNodeKinds = []string{
	types.KindProject, types.KindTarget, types.KindSpell, types.KindOp, types.KindTool,
	types.KindCharm, types.KindModule, types.KindMethod, types.KindDiagnostic, types.KindDoc,
	types.KindDocSection, types.KindFile, types.KindDir, types.KindFunction, types.KindImport,
	types.KindRationale, types.KindOwner, types.KindSymbol, types.KindAuthor, types.KindNote,
	types.KindPackage, types.KindLink, types.KindMarker, types.KindDiagram,
}

// NamesOnlyBuiltinKinds reports whether every kind input filters on is one magus mints, so
// a caller loads a graph for CheckKinds only when this is false.
func NamesOnlyBuiltinKinds(input string) bool {
	_, unknown := unknownKind(parseQuery(input), builtinNodeKinds)
	return !unknown
}

// CheckKinds fails with KindNotInGraph when input filters on a kind that is neither built
// in nor carried by a node of g. Matched as text, such a kind answers "absent" about
// something that was never searched.
func (g *Graph) CheckKinds(input string) error {
	known := slices.Clone(builtinNodeKinds)
	for _, n := range g.nodes {
		if n.Kind != "" {
			known = append(known, n.Kind)
		}
	}
	slices.Sort(known)
	known = slices.Compact(known)
	bad, unknown := unknownKind(parseQuery(input), known)
	if !unknown {
		return nil
	}
	return types.DiagnosticErrorf(types.KindNotInGraph,
		"kind %q is not a node kind (kinds here: %s); for Go code run %s",
		bad, strings.Join(known, ", "), hint.Query.With("'kind=symbol <words>'"))
}

// unknownKind returns the first kind value or regex of q that matches nothing in known.
// Exclusions count: kind!=bogus filters nothing and reads as if it had.
func unknownKind(q parsedQuery, known []string) (string, bool) {
	for _, v := range slices.Concat(q.fields["kind"], q.negFields["kind"]) {
		if !slices.ContainsFunc(known, func(k string) bool { return matchesKind(k, []string{v}) }) {
			return v, true
		}
	}
	for _, re := range q.reFields["kind"] {
		if !slices.ContainsFunc(known, re.MatchString) {
			return re.String(), true
		}
	}
	return "", false
}

// CompileQuery resolves the typed selectors once, before choosing symbol shards.
func CompileQuery(in types.KnowledgeQuery, opts types.KnowledgeQueryOptions) (Selection, error) {
	var s Selection
	q := parseQuery("")
	q.terms = strings.Fields(in.Text)
	display := slices.Clone(q.terms)
	for _, field := range []struct {
		name   string
		values []string
	}{
		{"kind", in.Kinds}, {"project", in.Projects}, {"language", in.Languages}, {"family", in.Families},
	} {
		for _, value := range field.values {
			if strings.TrimSpace(value) == "" || hasWildcard(value) {
				return s, fmt.Errorf("query: expected a literal %s, got %q", field.name, value)
			}
			q.fields[field.name] = append(q.fields[field.name], value)
			display = append(display, fmt.Sprintf("%s=%q", field.name, value))
		}
	}
	if in.IDPattern != "" {
		re, err := regexp.Compile(in.IDPattern)
		if err != nil {
			return s, fmt.Errorf("query ID pattern: %w", err)
		}
		q.reFields["id"] = []*regexp.Regexp{re}
		display = append(display, "id=~"+in.IDPattern)
	}
	for _, rel := range in.Touches {
		if rel == "" {
			return s, fmt.Errorf("query: empty relation")
		}
		q.fields["relation"] = append(q.fields["relation"], string(rel))
		display = append(display, "touches="+string(rel))
	}
	q.touch = len(in.Touches) > 0
	q.raw = strings.Join(display, " ")
	if in.Expression != "" {
		if q.raw != "" {
			return s, fmt.Errorf("query: expression excludes structured fields")
		}
		q = parseQuery(in.Expression)
		s.edges = q.fields["relation"]
	}
	if q.raw == "" {
		return s, fmt.Errorf("query: needs search terms or filters")
	}
	for _, rel := range opts.Relations {
		if rel == "" || len(q.fields["relation"]) > 0 && in.Expression != "" {
			return s, fmt.Errorf("query: invalid or duplicate traversal relation")
		}
		s.edges = append(s.edges, string(rel))
	}
	s.q = q
	return s, nil
}

// Selection holds one validated query for layer selection and execution.
type Selection struct {
	q     parsedQuery
	edges []string
}

type parsedQuery struct {
	touch     bool
	terms     []string                    // positive free-text tokens (AND)
	negTerms  []string                    // negated free-text tokens (must not appear)
	fields    map[string][]string         // field -> allowed values (OR within, AND across)
	negFields map[string][]string         // field -> excluded values
	reFields  map[string][]*regexp.Regexp // field -> regexes its target must match (=~), OR within
	raw       string
}

// parseQuery splits a query string into free-text terms and field matchers.
// "kind=spell project=pkg/foo build kind!=op" -> terms[build], fields{kind:[spell],
// project:[pkg/foo]}, negFields{kind:[op]}. Double-quoted phrases stay one term.
func parseQuery(input string) parsedQuery {
	q := parsedQuery{fields: map[string][]string{}, negFields: map[string][]string{}, reFields: map[string][]*regexp.Regexp{}, raw: strings.TrimSpace(input)}
	for _, tok := range tokenize(input) {
		neg := false
		if strings.HasPrefix(tok, "-") && len(tok) > 1 { // compat: -kind:op / -term negation, pre-!= grammar
			neg, tok = true, tok[1:]
		}
		if field, op, val, ok := parseMatcher(tok); ok {
			switch {
			case op == matchRe && field == "relation":
				// relation is an edge-traversal filter, not a node string, so it has no regex
				// target; the bare relation name after =~ is what a user meant, so match it exactly.
				q.fields[field] = append(q.fields[field], val)
			case op == matchRe:
				if re, err := regexp.Compile(val); err == nil {
					q.reFields[field] = append(q.reFields[field], re)
				} else {
					q.fields[field] = append(q.fields[field], val) // a malformed regex degrades to a literal rather than an error
				}
			case op == matchNe || neg:
				q.negFields[field] = append(q.negFields[field], val)
			default:
				q.fields[field] = append(q.fields[field], val)
			}
			continue
		}
		if neg {
			q.negTerms = append(q.negTerms, tok)
		} else {
			q.terms = append(q.terms, tok)
		}
	}
	return q
}

type matchOp int

const (
	matchEq matchOp = iota // field=value or field:value (compat)
	matchNe                // field!=value
	matchRe                // field=~regex
)

// parseMatcher recognizes a field matcher: "<knownField><op><value>". The operators are
// checked most-specific first so "!=" and "=~" win over a bare "=". The colon is the pre-!=
// spelling of "=", kept as a compat alias.
func parseMatcher(tok string) (field string, op matchOp, value string, ok bool) {
	for _, m := range []struct {
		sep string
		op  matchOp
	}{{"!=", matchNe}, {"=~", matchRe}, {"=", matchEq}, {":", matchEq}} {
		if i := strings.Index(tok, m.sep); i > 0 {
			f := strings.ToLower(tok[:i])
			if knownFields[f] {
				return f, m.op, tok[i+len(m.sep):], true
			}
		}
	}
	return "", matchEq, "", false
}

// tokenize splits on whitespace, keeping "double quoted" spans as one token.
func tokenize(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case (r == ' ' || r == '\t') && !inQuote:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// Resolve returns the matches Retrieve ranks under the shipped weights, with no reader
// context, that hold every token of the query's free text, truncated to limit (0 = no
// limit). explain, path and refs take a node from it, so a fuzzy name resolves by the one
// scorer every query uses and never to a node that shares only some of its words: refs on
// a name nothing defines answers absent, not about a neighbor.
func (g *Graph) Resolve(input string, limit int) []types.KnowledgeMatch {
	matches, _, err := g.Retrieve(input, RetrieveOptions{Weights: ShippedWeights()})
	if err != nil {
		// Only weights the rankers refuse fail Retrieve, and the shipped file is validated.
		panic(fmt.Sprintf("knowledge: shipped weights refused: %v", err))
	}
	var full []types.KnowledgeMatch
	for _, m := range matches {
		if m.Why.Matched == m.Why.Of {
			full = append(full, m)
		}
	}
	if limit > 0 && len(full) > limit {
		full = full[:limit]
	}
	return full
}

// admits applies node-level field filters, negated terms and wildcard terms to the index
// entry at position i. A relation-only query (no node constraints) admits nodes that touch
// such an edge, so `magus query relation=uses` still resolves seeds.
func (g *Graph) admits(ix *searchIndex, i int, cq *compiledQuery) bool {
	e := &ix.entries[i]
	n := &e.node
	if len(cq.kindPos) > 0 && !matchesKind(n.Kind, cq.kindPos) {
		return false
	}
	if matchesKind(n.Kind, cq.kindNeg) {
		return false
	}
	if len(cq.kindRe) > 0 && !matchesAnyRe(n.Kind, cq.kindRe) {
		return false
	}
	if cq.needsOwner {
		o := ix.owners()[i]
		if len(cq.projPos) > 0 && (!o.ok || !matchesProject(o.path, cq.projPos)) {
			return false
		}
		if len(cq.projNeg) > 0 && o.ok && matchesProject(o.path, cq.projNeg) {
			return false
		}
		if len(cq.projRe) > 0 && (!o.ok || !matchesAnyRe(o.path, cq.projRe)) {
			return false
		}
	}
	if len(cq.idPos) > 0 && !anyIn(e.lcID, cq.idPos) {
		return false
	}
	if anyIn(e.lcID, cq.idNeg) {
		return false
	}
	if len(cq.idRe) > 0 && !matchesAnyRe(n.ID, cq.idRe) {
		return false
	}
	// language filters on the node's language attr (set on file and symbol nodes), so
	// `language:go` groups every source file and symbol of a language regardless of
	// whether magus's AST walk or a foreign SCIP index produced it. A node without the
	// attr never matches a positive language constraint.
	if cq.language.active() && !cq.language.allows(n.Attrs["language"]) {
		return false
	}
	// role filters on the doc-classification attr (readme/agent/changelog/...), so
	// `kind=doc role=agent` finds the agent-instruction files. A node without the attr
	// never matches a positive role constraint.
	if cq.role.active() && !cq.role.allows(n.Attrs[attrRole]) {
		return false
	}
	// layer and family compare one attr exactly, as role does: both are closed
	// vocabularies, not text to search.
	if cq.layer.active() && !cq.layer.allows(n.Attrs[types.AttrLayer]) {
		return false
	}
	if cq.family.active() && !cq.family.allows(n.Attrs[types.AttrMarkerFamily]) {
		return false
	}
	if cq.stamp && !matchesStamp(*n, cq.q) {
		return false
	}

	// Negated free text must not appear anywhere in the node's text (a wildcard term
	// excludes any node whose ID or label matches the glob).
	for _, t := range cq.negTerms {
		switch {
		case t.glob != nil:
			if t.glob.matchLower(e.lcID) || t.glob.matchLower(e.lcLabel) {
				return false
			}
		case t.span:
			// A phrase can straddle two fields, so it is tested against the joined text the
			// scan always used. Rare, so the join is not worth keeping in the index.
			if strings.Contains(fmt.Sprintf("%s %s %s", e.lcID, e.lcLabel, e.lcDoc), t.lc) {
				return false
			}
		default:
			// With no space in the term, a hit cannot cross the separators of the joined
			// text, so testing the three fields apart is the same answer.
			if strings.Contains(e.lcID, t.lc) || strings.Contains(e.lcLabel, t.lc) || strings.Contains(e.lcDoc, t.lc) {
				return false
			}
		}
	}
	// A wildcard term is a glob over the ID and label, not the doc: prose is not
	// glob-shaped. It filters; it does not score. A path term filters by containment, so
	// a path outside the workspace answers nothing rather than whatever shares its words.
	for _, t := range cq.terms {
		switch {
		case t.glob != nil:
			if !t.glob.matchLower(e.lcID) && !t.glob.matchLower(e.lcLabel) {
				return false
			}
		case t.path:
			if !strings.Contains(e.lcID, t.lc) && !strings.Contains(e.lcLabel, t.lc) && !strings.Contains(e.lcDoc, t.lc) {
				return false
			}
		}
	}
	return !cq.relOnly || g.touchesRelationIn(n.ID, cq.relSet)
}

// kindRank orders primary domain entities above source-level nodes where a score ties:
// Retrieve's equal scores and nearest's equal edit distances. It never outranks a stronger
// match; a lift that does belongs in the weight file's kind_prior.
func kindRank(kind string) int {
	switch kind {
	case types.KindProject, types.KindTarget, types.KindSpell, types.KindOp,
		types.KindTool, types.KindCharm, types.KindModule, types.KindMethod,
		types.KindDiagnostic, types.KindAuthor, types.KindOwner, types.KindPackage:
		return 100
	default:
		return 0
	}
}

// citedDocRank lifts a page or section that code cites above the rest of the prose. Half
// of kindRank's bonus on purpose: a cited page should come back beside the code hit, and
// should still lose to the target or spell the reader actually named.
const citedDocRank = 50

// citedRank is the cited half of kindRank, kept separate because it reads the GRAPH rather
// than the kind: the boost is earned by a source file pointing at this page in a comment,
// not by being prose.
//
// TODO: Retrieve does not read it. Its weight belongs in weights.json beside kind_prior,
// as a multiplicative prior, once weights_test.go stops pinning the shipped file's shape.
func (g *Graph) citedRank(id, kind string) int {
	if kind != types.KindDoc && kind != types.KindDocSection {
		return 0
	}
	g.ensureAdj()
	for _, e := range g.incoming(id) {
		if e.Relation != types.RelationReferences {
			continue
		}
		if n, ok := g.node(e.Source); ok && n.Kind == types.KindFile {
			return citedDocRank
		}
	}
	return 0
}

// Neighborhood collects the induced subgraph reachable from seeds within a node
// budget, treating edges as bidirectional so a query surfaces both what a node
// depends on and what depends on it. When relations is non-empty, only edges with
// those relations are traversed. Returns a fresh Graph for deterministic output.
func (g *Graph) Neighborhood(seeds []string, budget int, relations []string) *Graph {
	sub, _ := g.neighborhood(seeds, budget, relations)
	return sub
}

// neighborhood is Neighborhood that also returns every node the walk visited, sorted:
// the nodes whose content and adjacency decided the result.
func (g *Graph) neighborhood(seeds []string, budget int, relations []string) (*Graph, []string) {
	a := g.Adjacency()
	relSet := toSet(relations)
	visited := map[nodeID]bool{}
	queue := make([]nodeID, 0, min(len(seeds), max(0, budget)))
	for _, name := range seeds {
		if len(visited) >= budget {
			break
		}
		id := a.ids[name]
		if _, ok := g.node(name); ok && !visited[id] {
			visited[id] = true
			queue = append(queue, id)
		}
	}
	eligible := func(link arc) bool {
		return len(relSet) == 0 || relSet[string(a.edges[link.edge].Relation)]
	}
	for head := 0; head < len(queue) && len(visited) < budget; head++ {
		cur := queue[head]
		for _, links := range [...][]arc{a.out.at(cur), a.in.at(cur)} {
			for _, link := range links {
				if len(visited) >= budget {
					break
				}
				if !visited[link.node] && eligible(link) {
					visited[link.node] = true
					queue = append(queue, link.node)
				}
			}
		}
	}

	sub := NewGraph()
	names := make([]string, 0, len(queue))
	for _, id := range queue {
		name := a.names[id]
		names = append(names, name)
		if n, ok := g.node(name); ok {
			sub.AddNode(n)
		}
		for _, link := range a.out.at(id) {
			if visited[link.node] && eligible(link) {
				sub.AddEdge(a.edges[link.edge])
			}
		}
	}
	slices.Sort(names)
	return sub, names
}

// Query resolves the input to seeds and returns the ranked matches plus their
// neighborhood subgraph, bounded by budget. It is the unpaged view: every match, in
// one response: QueryPage with a zero offset and no limit, so the two cannot drift.
func (g *Graph) Query(input string, budget int) types.KnowledgeQueryOutput {
	return g.QueryPage(input, budget, 0, 0, nil)
}

// QueryPage is Query with a match window: it returns the total MatchCount but only
// the matches in [offset, offset+limit) (limit <= 0 means "to the end"), and builds
// the neighborhood from that page's seeds so a page is a self-contained result. It
// is the substrate for MCP pagination, where a large match set (symbol references)
// must be returned across several bounded responses. offset past the end yields an
// empty page with the true MatchCount, so a caller can stop.
//
// It ranks under the shipped weights and table, a loader as RetrieveOptions.Table takes
// (nil skips the embed list), with no reader context; QueryRanked takes one.
func (g *Graph) QueryPage(input string, budget, offset, limit int, table func() (*embed.Table, error)) types.KnowledgeQueryOutput {
	out, err := g.QueryRanked(input, budget, offset, limit, RetrieveOptions{Weights: ShippedWeights(), Table: table})
	if err != nil {
		// Only weights the rankers refuse fail Retrieve, and the shipped file is validated.
		panic(fmt.Sprintf("knowledge: shipped weights refused: %v", err))
	}
	return out
}

// Select resolves the input to seeds and returns the induced neighborhood as a
// node-link export (the emit side of `magus graph export --select`), sharing the
// seed+neighborhood logic with Query so graph and query stay one substrate. An
// input that resolves to nothing yields an empty graph.
func (g *Graph) Select(input string, budget int) types.KnowledgeGraphOutput {
	if budget <= 0 {
		budget = DefaultBudget
	}
	q := parseQuery(input)
	matches := g.Resolve(input, 0)
	seeds := make([]string, len(matches))
	for i, m := range matches {
		seeds[i] = m.ID
	}
	return g.Neighborhood(seeds, budget, q.fields["relation"]).Output()
}

// Explain resolves ref to a node and returns its context card, or ok=false when
// nothing resolves. Resolution says whether ref was the node's ID, its exact path, or a
// ranked guess. A package node that is not replaced carries the documentation URL of the
// version its version attr names. A dir node carries its public API, or, when that is empty
// for want of symbols, the gap that says so.
func (g *Graph) Explain(ref string) (types.KnowledgeExplainOutput, bool) {
	id, how, ok := g.resolve(ref)
	if !ok {
		return types.KnowledgeExplainOutput{}, false
	}
	g.ensureAdj()
	n, _ := g.node(id)
	out := types.KnowledgeExplainOutput{
		Definition:  types.KnowledgeExplainDefinition,
		APIVersion:  types.KnowledgeAPIVersion,
		Node:        n,
		BlastRadius: g.blastRadius(id),
		Resolution:  how,
	}
	if n.Kind == types.KindPackage && n.Attrs[attrPackageReplaced] == "" {
		out.DocsURL, _ = deps.DocsURL(n.Attrs[attrPackageManager], n.Label, n.Attrs[AttrPackageVersion])
	}
	if dir, ok := strings.CutPrefix(id, types.KindDir+":"); ok {
		if out.PublicAPI = g.PublicAPI([]string{dir}); len(out.PublicAPI) == 0 {
			out.PublicAPIGap = g.publicAPIGap(dir)
		}
	}
	for _, e := range g.outgoing(id) {
		out.Out = append(out.Out, g.edgeRef(e, types.EdgeOut, e.Target))
	}
	for _, e := range g.incoming(id) {
		out.In = append(out.In, g.edgeRef(e, types.EdgeIn, e.Source))
	}
	return out, true
}

// Path resolves both endpoints and returns the shortest connecting path (edges
// bidirectional). ok=false only when an endpoint fails to resolve; a resolved
// pair with no connection returns Found=false.
func (g *Graph) Path(a, b string) (types.KnowledgePathOutput, bool) {
	return g.PathWith(a, b, types.KnowledgePathOptions{})
}

// PathWith is Path walking only opts.Relations, every relation when empty. Found=false
// under a filter means no path of those relations, not no path at all.
func (g *Graph) PathWith(a, b string, opts types.KnowledgePathOptions) (types.KnowledgePathOutput, bool) {
	from, ok := g.resolveOne(a)
	if !ok {
		return types.KnowledgePathOutput{}, false
	}
	to, ok := g.resolveOne(b)
	if !ok {
		return types.KnowledgePathOutput{}, false
	}
	out := types.KnowledgePathOutput{
		Definition: types.KnowledgePathDefinition,
		APIVersion: types.KnowledgeAPIVersion,
		From:       from,
		To:         to,
	}
	steps, found := g.shortestPath(from, to, relationSet(opts.Relations))
	out.Found = found
	out.Steps = steps
	return out, true
}

// Refs resolves ref to a node and lists where it is defined and every file that
// references it, as occurrence-shaped sites (file + count + lines) rather than a
// node-link neighborhood. The reference counts and lines come from the SCIP-ingested
// `references` edges' provenance; `defines` edges give the definition file(s). Sites
// are sorted by file for determinism. ok=false when ref does not resolve.
func (g *Graph) Refs(ref string) (types.KnowledgeRefsOutput, bool) {
	id, ok := g.resolveSymbol(ref)
	if !ok {
		return types.KnowledgeRefsOutput{}, false
	}
	g.ensureAdj()
	n, _ := g.node(id)
	out := types.KnowledgeRefsOutput{
		Definition: types.KnowledgeRefsDefinition,
		APIVersion: types.KnowledgeAPIVersion,
		Symbol:     id,
		Label:      n.Label,
	}
	if sig := n.Attrs[AttrSignature]; sig != "" {
		out.Signature = &sig
	}
	// The definition's line lives on the symbol node's Source ("path:line"); the
	// defines edge provenance carries only the path. Surface the line on the def site
	// so an agent can jump straight to the definition and edit it without reading the
	// whole file, the same file:line refs already gives for references.
	defFile, defLine, _ := splitPathLine(n.Source)
	for _, e := range g.incoming(id) {
		file := strings.TrimPrefix(e.Source, types.KindFile+":")
		switch e.Relation {
		case types.RelationDefines:
			site := types.KnowledgeRefSite{File: file}
			if defLine > 0 && file == defFile {
				site.Lines = []int{defLine}
			}
			out.Defs = append(out.Defs, site)
		case types.RelationReferences:
			// Only a SCIP-ingested reference edge carries the count/lines provenance;
			// skip any other references edge into this node rather than emit a phantom
			// count-0 site that would inflate FileCount.
			count, lines, ok := parseRefProvenance(e.Provenance)
			if !ok {
				continue
			}
			out.Refs = append(out.Refs, types.KnowledgeRefSite{File: file, Count: count, Lines: lines})
			out.RefCount += count
		case types.RelationAnnotates, types.RelationAuthored, types.RelationCalls, types.RelationCoChanges, types.RelationConsumes, types.RelationContains, types.RelationDependsOn, types.RelationDepicts, types.RelationDocuments, types.RelationEmits, types.RelationImplements, types.RelationImports, types.RelationOwns, types.RelationProduces, types.RelationRationaleFor, types.RelationSplits, types.RelationUses:
		}
	}
	slices.SortFunc(out.Defs, func(a, b types.KnowledgeRefSite) int { return cmp.Compare(a.File, b.File) })
	slices.SortFunc(out.Refs, func(a, b types.KnowledgeRefSite) int { return cmp.Compare(a.File, b.File) })
	out.FileCount = len(out.Refs)
	return out, true
}

// SymbolsNamed returns, sorted, the ID of every symbol labeled exactly name that a file in
// the workspace defines. More than one means the bare name does not pick a symbol.
func (g *Graph) SymbolsNamed(name string) []string {
	g.ensureAdj()
	var out []string
	for id, n := range g.nodes {
		if n.Kind != types.KindSymbol || n.Label != name {
			continue
		}
		if hasDefinition(g.incoming(id)) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// Definitions resolves ref to a symbol and lists each file that defines it, with the
// line range the index recorded where it recorded one. Every site is
// DefinitionUnverified: checking a range against the tree reads files, which the graph
// does not do. ok=false when ref does not resolve.
func (g *Graph) Definitions(ref string) (types.KnowledgeDefinitionsOutput, bool) {
	refs, ok := g.Refs(ref)
	if !ok {
		return types.KnowledgeDefinitionsOutput{}, false
	}
	n, _ := g.node(refs.Symbol)
	endLine, _ := strconv.Atoi(n.Attrs[attrDefEndLine])
	out := types.KnowledgeDefinitionsOutput{
		Definition: types.KnowledgeDefinitionsDefinition,
		APIVersion: types.KnowledgeAPIVersion,
		Symbol:     refs.Symbol,
		Label:      refs.Label,
	}
	for _, d := range refs.Defs {
		site := types.KnowledgeDefinitionSite{File: d.File, Status: types.DefinitionUnverified}
		if len(d.Lines) > 0 {
			site.StartLine = d.Lines[0]
			if endLine >= site.StartLine {
				site.EndLine = endLine
			}
		}
		out.Definitions = append(out.Definitions, site)
	}
	return out, true
}

// splitPathLine splits a "path:line" provenance string (as carried on a symbol node's
// Source) into the path and its 1-based line, keying on the LAST colon so a drive
// letter or scheme in the path does not confuse it. ok is false (path/line zero) when
// there is no trailing ":<int>" to parse.
func splitPathLine(s string) (path string, line int, ok bool) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(s[i+1:])
	if err != nil {
		return "", 0, false
	}
	return s[:i], n, true
}

// --- resolution & traversal helpers ---

// resolveOne is resolve without the resolution.
func (g *Graph) resolveOne(ref string) (string, bool) {
	id, _, ok := g.resolve(ref)
	return id, ok
}

// resolve maps a ref to a single node ID: an exact ID first, then the dir or file node
// at exactly that path when ref is path-shaped, and only then the top-ranked match for
// ref as a query, so a path never loses to a similarly named target.
func (g *Graph) resolve(ref string) (string, types.KnowledgeResolution, bool) {
	if _, ok := g.node(ref); ok {
		return ref, types.ResolvedID, true
	}
	if id, ok := g.pathNode(ref); ok {
		return id, types.ResolvedPath, true
	}
	// A file: or dir: id names one node. The closest node of another kind
	// would be a wrong answer that looks right.
	if kind, _, ok := strings.Cut(ref, ":"); ok && (kind == types.KindFile || kind == types.KindDir) {
		return "", "", false
	}
	matches := g.Resolve(ref, 1)
	if len(matches) == 0 {
		return "", "", false
	}
	return matches[0].ID, types.ResolvedFuzzy, true
}

// pathNode returns the dir or file node at exactly the workspace path ref names.
func (g *Graph) pathNode(ref string) (string, bool) {
	if !pathShaped(ref) {
		return "", false
	}
	p, ok := file.NormalizeWorkspacePath(strings.TrimSpace(ref), g.root)
	if !ok {
		return "", false
	}
	for _, id := range []string{dirID(p), fileID(p)} {
		if _, ok := g.node(id); ok {
			return id, true
		}
	}
	return "", false
}

// pathShaped reports whether input is one workspace-path token: it holds a separator and
// no whitespace, wildcard, field matcher or kind prefix. A bare word is not a path, so
// `explain build` keeps resolving the target rather than a build/ directory.
func pathShaped(input string) bool {
	s := strings.TrimSpace(input)
	if s == "" || strings.ContainsAny(s, " \t*") || strings.Contains(s, "://") || !strings.ContainsAny(s, `/\`) {
		return false
	}
	// Any colon but a drive letter's is a node ID or a field matcher.
	if i := strings.IndexByte(s, ':'); i >= 0 && i != 1 {
		return false
	}
	_, _, _, matcher := parseMatcher(s)
	return !matcher
}

// reservedMarkerAttrs are the attrs every marker carries; the rest are its stamp pairs.
var reservedMarkerAttrs = []string{
	types.AttrMarkerFamily, types.AttrMarkerVerb, types.AttrMarkerArgs, types.AttrLine, types.AttrEndLine,
}

// matchesStamp applies the stamp field. A value "k=v" asks that stamp pair k equal v; a
// bare value asks that some pair's value equal it; a regex runs against each "k=v". Only
// a marker carries stamp pairs, so any other node fails a positive stamp constraint.
func matchesStamp(n types.KnowledgeNode, q parsedQuery) bool {
	pos, neg, res := q.fields["stamp"], q.negFields["stamp"], q.reFields["stamp"]
	if len(pos) == 0 && len(neg) == 0 && len(res) == 0 {
		return true
	}
	var pairs []string
	if n.Kind == types.KindMarker {
		for _, k := range slices.Sorted(maps.Keys(n.Attrs)) {
			if !slices.Contains(reservedMarkerAttrs, k) {
				pairs = append(pairs, fmt.Sprintf("%s=%s", k, n.Attrs[k]))
			}
		}
	}
	hit := func(want string) bool {
		if _, _, keyed := strings.Cut(want, "="); keyed {
			return slices.Contains(pairs, want)
		}
		return slices.ContainsFunc(pairs, func(p string) bool { return strings.SplitN(p, "=", 2)[1] == want })
	}
	for _, v := range pos {
		if !hit(v) {
			return false
		}
	}
	if slices.ContainsFunc(neg, hit) {
		return false
	}
	return len(res) == 0 || slices.ContainsFunc(pairs, func(p string) bool { return matchesAnyRe(p, res) })
}

// relationSet is the set of relations a walk may follow, nil for every relation.
func relationSet(rels []types.RelationID) map[types.RelationID]bool {
	if len(rels) == 0 {
		return nil
	}
	set := make(map[types.RelationID]bool, len(rels))
	for _, r := range rels {
		set[r] = true
	}
	return set
}

// FocusNeighborhood walks outward from focus up to opts.Depth hops (0 means 1) along
// opts.Relations only and in opts.Direction only, then folds every source-level node
// under an opts.Collapse prefix into that prefix's dir node. ok is false when focus
// resolves to nothing. Answer is left for the caller, which knows what it loaded.
func (g *Graph) FocusNeighborhood(focus string, opts types.KnowledgeNeighborhoodOptions) (types.KnowledgeNeighborhoodOutput, bool) {
	id, how, ok := g.resolve(focus)
	if !ok {
		return types.KnowledgeNeighborhoodOutput{}, false
	}
	g.ensureAdj()
	opts.Depth = max(opts.Depth, 1)
	rels := relationSet(opts.Relations)
	hops := map[string]int{id: 0}
	queue := []string{id}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if hops[cur] == opts.Depth {
			continue
		}
		step := func(e types.KnowledgeEdge, next string) {
			if rels != nil && !rels[e.Relation] {
				return
			}
			if _, seen := hops[next]; !seen {
				hops[next] = hops[cur] + 1
				queue = append(queue, next)
			}
		}
		if opts.Direction != types.EdgeIn {
			for _, e := range g.outgoing(cur) {
				step(e, e.Target)
			}
		}
		if opts.Direction != types.EdgeOut {
			for _, e := range g.incoming(cur) {
				step(e, e.Source)
			}
		}
	}

	prefixes := make([]string, 0, len(opts.Collapse))
	for _, p := range opts.Collapse {
		prefixes = append(prefixes, path.Clean(strings.TrimPrefix(p, types.KindDir+":")))
	}
	rep := make(map[string]string, len(hops))
	folded := map[string]int{}
	sub := NewGraph()
	for nid := range hops {
		n, _ := g.node(nid)
		rep[nid] = nid
		prefix, under := longestPrefix(foldPath(nid, n), prefixes)
		if !under {
			sub.AddNode(n)
			continue
		}
		rep[nid] = dirID(prefix)
		if nid != rep[nid] {
			folded[prefix]++
		}
		stand, ok := g.node(rep[nid])
		if !ok {
			stand = types.KnowledgeNode{ID: rep[nid], Kind: types.KindDir, Label: prefix, Source: prefix}
		}
		sub.AddNode(stand)
	}
	for nid := range hops {
		for _, e := range g.outgoing(nid) {
			if _, in := hops[e.Target]; !in || (rels != nil && !rels[e.Relation]) {
				continue
			}
			e.Source, e.Target = rep[e.Source], rep[e.Target]
			if e.Source != e.Target {
				sub.AddEdge(e)
			}
		}
	}

	graph := sub.Output()
	out := types.KnowledgeNeighborhoodOutput{
		Definition: types.KnowledgeNeighborhoodDefinition,
		APIVersion: types.KnowledgeAPIVersion,
		Focus:      id,
		Resolution: how,
		Options:    opts,
		Nodes:      graph.Nodes,
		Links:      graph.Links,
	}
	for _, p := range slices.Sorted(maps.Keys(folded)) {
		out.Folds = append(out.Folds, types.KnowledgeFold{Prefix: p, Node: dirID(p), Folded: folded[p]})
	}
	return out, true
}

// foldableKinds are the kinds a collapse prefix absorbs: the ones a workspace path
// locates. A target or spell under the prefix is a declaration about the tree, not part
// of it, and keeps its own node.
var foldableKinds = []string{
	types.KindDir, types.KindFile, types.KindDoc, types.KindDocSection, types.KindFunction,
	types.KindSymbol, types.KindRationale, types.KindMarker,
}

// foldPath is the workspace path a collapse prefix is held against, "" for a node that
// has none.
func foldPath(id string, n types.KnowledgeNode) string {
	if !slices.Contains(foldableKinds, n.Kind) {
		return ""
	}
	switch n.Kind {
	case types.KindDir, types.KindFile, types.KindDoc:
		return trimKind(id)
	}
	src, _, _ := strings.Cut(n.Source, ":")
	return src
}

// longestPrefix returns the longest of prefixes that p equals or lies under.
func longestPrefix(p string, prefixes []string) (string, bool) {
	best, found := "", false
	if p == "" {
		return best, found
	}
	for _, pre := range prefixes {
		if (p == pre || strings.HasPrefix(p, pre+"/")) && (!found || len(pre) > len(best)) {
			best, found = pre, true
		}
	}
	return best, found
}

// Dir returns the record for the workspace directory p ("internal/httpx", "dir:" prefix
// optional). Layer falls back to layers when no shard stamped the node; layers is the
// workspace's magus.project "layers" declarations and may be nil. A path with no dir node
// fails with DirNotInGraph, naming the nearest dir when one is a typo away.
func (g *Graph) Dir(p string, layers map[string]string) (types.Dir, error) {
	p = g.cleanDirPath(p)
	n, ok := g.node(dirID(p))
	if !ok || n.Kind != types.KindDir {
		if near := g.nearest(p, func(kind string) bool { return kind == types.KindDir }); near != "" {
			return types.Dir{}, types.DiagnosticErrorf(types.DirNotInGraph, "no dir node for %q; did you mean %q?", p, trimKind(near))
		}
		return types.Dir{}, types.DiagnosticErrorf(types.DirNotInGraph,
			"no dir node for %q: it is outside every project, or no graph build has reached it", p)
	}
	g.ensureAdj()
	return g.dirRecord(n, g.dirTree(), layers), nil
}

// Dirs returns the record of every dir node whose path matches glob, sorted by path.
// opts.Depth bounds how many segments a match sits below glob's literal prefix. A layer
// filter naming a layer layers does not declare fails with LayerNotDeclared rather than
// matching nothing.
func (g *Graph) Dirs(glob string, opts types.DirsOptions, layers map[string]string) ([]types.Dir, error) {
	if !doublestar.ValidatePattern(glob) {
		return nil, fmt.Errorf("%q is not a valid glob", glob)
	}
	if opts.Layer != "" && len(layerDeclarations(opts.Layer, layers)) == 0 {
		return nil, errorLayerNotDeclared(opts.Layer, layers)
	}
	g.ensureAdj()
	tree := g.dirTree()
	base := globBase(glob)
	out := []types.Dir{}
	for id, n := range g.nodes {
		if n.Kind != types.KindDir {
			continue
		}
		p := trimKind(id)
		if ok, _ := doublestar.Match(glob, p); !ok {
			continue
		}
		if opts.Depth > 0 && segmentsBelow(base, p) > opts.Depth {
			continue
		}
		d := g.dirRecord(n, tree, layers)
		if (opts.Layer != "" && d.Layer != opts.Layer) || (opts.Language != "" && d.Language != opts.Language) {
			continue
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b types.Dir) int { return cmp.Compare(a.Path, b.Path) })
	return out, nil
}

// Layer returns the layer name declares and every dir it covers. A name no entry of
// layers declares fails with LayerNotDeclared.
func (g *Graph) Layer(name string, layers map[string]string) (types.Layer, error) {
	declared := layerDeclarations(name, layers)
	if len(declared) == 0 {
		return types.Layer{}, errorLayerNotDeclared(name, layers)
	}
	dirs, err := g.Dirs("**", types.DirsOptions{Layer: name}, layers)
	if err != nil {
		return types.Layer{}, err
	}
	return types.Layer{Name: name, Declared: declared, Dirs: dirs}, nil
}

// layerDeclarations returns the sorted directories and globs layers maps to name.
func layerDeclarations(name string, layers map[string]string) []string {
	var out []string
	for dir, layer := range layers {
		if layer == name {
			out = append(out, dir)
		}
	}
	slices.Sort(out)
	return out
}

func errorLayerNotDeclared(name string, layers map[string]string) error {
	names := slices.Compact(slices.Sorted(maps.Values(layers)))
	if len(names) == 0 {
		return types.DiagnosticErrorf(types.LayerNotDeclared,
			"layer %q is not declared: no magus.project declares \"layers\"", name)
	}
	return types.DiagnosticErrorf(types.LayerNotDeclared,
		"layer %q is not declared; declared layers: %s", name, strings.Join(names, ", "))
}

// cleanDirPath reduces a dir argument to the workspace-relative form dir IDs carry.
func (g *Graph) cleanDirPath(p string) string {
	p = strings.TrimPrefix(strings.TrimSpace(p), types.KindDir+":")
	if out, ok := file.NormalizeWorkspacePath(p, g.root); ok {
		return out
	}
	return path.Clean(p)
}

// dirTree indexes each dir's immediate child dirs and direct file count, so a batch of
// Dir records costs one node scan rather than one per record.
type dirTree struct {
	children map[string][]string
	files    map[string]int
}

func (g *Graph) dirTree() dirTree {
	t := dirTree{children: map[string][]string{}, files: map[string]int{}}
	for id, n := range g.nodes {
		switch n.Kind {
		case types.KindDir:
			if p := trimKind(id); p != "." {
				t.children[path.Dir(p)] = append(t.children[path.Dir(p)], p)
			}
		case types.KindFile:
			t.files[path.Dir(trimKind(id))]++
		}
	}
	for _, c := range t.children {
		slices.Sort(c)
	}
	return t
}

// dirRecord builds n's Dir. Callers hold ensureAdj.
func (g *Graph) dirRecord(n types.KnowledgeNode, tree dirTree, layers map[string]string) types.Dir {
	p := trimKind(n.ID)
	d := types.Dir{
		Path:       p,
		ID:         n.ID,
		Layer:      n.Attrs[types.AttrLayer],
		Language:   n.Attrs[types.AttrLanguage],
		Imports:    []string{},
		ImportedBy: []string{},
		Calls:      []types.DirCall{},
		CalledBy:   []types.DirCall{},
		Children:   append([]string{}, tree.children[p]...),
		Files:      tree.files[p],
	}
	if d.Layer == "" {
		d.Layer, _ = types.ResolveLayer(layers, p)
	}
	// The language attr is folded from the same indexed package the imports are, so a
	// dir without one was never read for imports.
	d.ImportsIndexed = d.Language != ""
	for _, e := range g.outgoing(n.ID) {
		if other, ok := strings.CutPrefix(e.Target, types.KindDir+":"); ok {
			switch e.Relation {
			case types.RelationImports:
				d.Imports = append(d.Imports, other)
			case types.RelationCalls:
				d.Calls = append(d.Calls, g.declaredCalls(e, other)...)
			case types.RelationAnnotates, types.RelationAuthored, types.RelationCoChanges, types.RelationConsumes, types.RelationContains, types.RelationDefines, types.RelationDependsOn, types.RelationDepicts, types.RelationDocuments, types.RelationEmits, types.RelationImplements, types.RelationOwns, types.RelationProduces, types.RelationRationaleFor, types.RelationReferences, types.RelationSplits, types.RelationUses:
			}
		}
	}
	for _, e := range g.incoming(n.ID) {
		if other, ok := strings.CutPrefix(e.Source, types.KindDir+":"); ok {
			switch e.Relation {
			case types.RelationImports:
				d.ImportedBy = append(d.ImportedBy, other)
			case types.RelationCalls:
				d.CalledBy = append(d.CalledBy, g.declaredCalls(e, other)...)
			case types.RelationAnnotates, types.RelationAuthored, types.RelationCoChanges, types.RelationConsumes, types.RelationContains, types.RelationDefines, types.RelationDependsOn, types.RelationDepicts, types.RelationDocuments, types.RelationEmits, types.RelationImplements, types.RelationOwns, types.RelationProduces, types.RelationRationaleFor, types.RelationReferences, types.RelationSplits, types.RelationUses:
			}
		}
	}
	slices.Sort(d.Imports)
	slices.Sort(d.ImportedBy)
	byDirThenSource := func(a, b types.DirCall) int {
		return cmp.Or(cmp.Compare(a.Dir, b.Dir), cmp.Compare(a.Source, b.Source))
	}
	slices.SortFunc(d.Calls, byDirThenSource)
	slices.SortFunc(d.CalledBy, byDirThenSource)
	return d
}

// declaredCalls expands one dir -calls-> dir edge into a DirCall per `magus:calls` marker
// declaring it: a marker in a file directly under the caller that references the callee.
// Parallel edges collapse in the graph, so the markers are the only record of how many
// declarations there are. An edge no marker explains still yields one DirCall.
func (g *Graph) declaredCalls(e types.KnowledgeEdge, other string) []types.DirCall {
	caller := trimKind(e.Source)
	var out []types.DirCall
	for _, r := range g.incoming(e.Target) {
		if r.Relation != types.RelationReferences {
			continue
		}
		m, ok := g.node(r.Source)
		if !ok || m.Kind != types.KindMarker || m.Attrs[types.AttrMarkerFamily] != string(types.MarkerCalls) {
			continue
		}
		site := strings.TrimPrefix(r.Source, types.KindMarker+":")
		i := strings.LastIndexByte(site, ':')
		if i < 0 || path.Dir(site[:i]) != caller {
			continue
		}
		transport := e.Attrs[types.AttrTransport]
		if args := strings.Fields(m.Attrs[types.AttrMarkerArgs]); len(args) > 1 {
			transport = args[1]
		}
		out = append(out, types.DirCall{Dir: other, Transport: transport, Marker: r.Source, Source: site})
	}
	if len(out) == 0 {
		out = append(out, types.DirCall{Dir: other, Transport: e.Attrs[types.AttrTransport]})
	}
	return out
}

// globBase is the literal directory prefix of glob, "" when its first segment is a
// pattern. A glob with no metacharacter is its own base.
func globBase(glob string) string {
	i := strings.IndexAny(glob, "*?[{")
	if i < 0 {
		return glob
	}
	if j := strings.LastIndexByte(glob[:i], '/'); j >= 0 {
		return glob[:j]
	}
	return ""
}

// segmentsBelow counts the path segments p sits below base.
func segmentsBelow(base, p string) int {
	rel := p
	if base != "" {
		rel = strings.TrimPrefix(strings.TrimPrefix(p, base), "/")
	}
	if rel == "" {
		return 0
	}
	return strings.Count(rel, "/") + 1
}

// HasSymbols reports whether the graph holds any ingested code symbol node. refs
// and a symbol-seeded query load the @symbols shards lazily, so when this returns
// false after that load, no SCIP index has been ingested at all. Callers use it to
// tell "no index built" apart from "index built, but this symbol is absent": the
// former is fixed by building the index, the latter by correcting the symbol.
func (g *Graph) HasSymbols() bool {
	for _, n := range g.nodes {
		if n.Kind == types.KindSymbol {
			return true
		}
	}
	return false
}

// resolveSymbol maps a ref to a SYMBOL node specifically, so `magus refs Foo` resolves
// to the ingested symbol rather than a same-named buzz function or target. An exact
// symbol-ID hit wins; otherwise ref is resolved as-is and the highest-ranked SYMBOL
// match is taken. The ref is NOT concatenated into the query grammar (that would let
// a ref like "kind:file x" widen the kind filter and resolve a non-symbol); it is
// resolved plainly and filtered by kind here. No symbol match yields ok=false.
func (g *Graph) resolveSymbol(ref string) (string, bool) {
	if n, ok := g.node(ref); ok && n.Kind == types.KindSymbol {
		return ref, true
	}
	if id, ok := g.supersedingSymbol(ref); ok {
		return id, true
	}
	for _, m := range g.Resolve(ref, 0) {
		if m.Kind != types.KindSymbol {
			continue
		}
		// Ranking also matches docs. A symbol that only mentions ref is not it.
		if n, ok := g.node(m.ID); ok && (n.Label == ref || strings.HasSuffix(ref, "."+n.Label)) {
			return m.ID, true
		}
	}
	return "", false
}

// Dependents returns every node that transitively DEPENDS ON id, as ids, nearest first.
//
// Deliberately narrower than blastRadius below, which is a different question wearing a similar
// name: blastRadius counts everything that reaches a node by ANY relation, so a doc that
// documents a spell is in it. This walks `depends_on` alone, which is what "what rebuilds if I
// change this" means, and the two diverge hard. Nothing depends_on a spell (a target USES one),
// so a spell's blastRadius is in the hundreds while its Dependents is empty, and both are
// correct answers to their own question.
//
// Ids rather than a count, because the caller highlights them. Unbudgeted: the result is bounded
// by the depends_on subgraph, which is the build DAG rather than the whole knowledge graph.
func (g *Graph) Dependents(id string) []string {
	g.ensureAdj()
	if _, ok := g.node(id); !ok {
		return nil
	}
	seen := map[string]bool{id: true}
	out := []string{}
	queue := []string{id}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range g.incoming(cur) { // predecessors: e.Source depends_on cur
			if e.Relation != types.RelationDependsOn || seen[e.Source] {
				continue
			}
			seen[e.Source] = true
			out = append(out, e.Source)
			queue = append(queue, e.Source)
		}
	}
	return out
}

// blastRadius returns how many other nodes can reach id by walking edges in their
// natural direction, over ANY relation. It is unbounded (walks the whole reachable
// component); a budget/cap for hub nodes on very large graphs is Phase 8 scale work.
//
// A REACH measure, not a rebuild one; see Dependents above, which answers "what rebuilds"
// over depends_on alone. The two diverge to the point of contradiction on a spell.
func (g *Graph) blastRadius(id string) int {
	g.ensureAdj()
	seen := map[string]bool{id: true}
	queue := []string{id}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range g.incoming(cur) { // predecessors: e.Source -> cur
			if !seen[e.Source] {
				seen[e.Source] = true
				queue = append(queue, e.Source)
			}
		}
	}
	return len(seen) - 1 // exclude the node itself
}

// shortestPath runs a BFS treating edges as undirected, reconstructing the hop
// list oriented as walked. rels, when non-nil, is the only relations a hop may use.
// Returns (nil, false) when unconnected.
func (g *Graph) shortestPath(from, to string, rels map[types.RelationID]bool) ([]types.KnowledgePathStep, bool) {
	g.ensureAdj()
	if from == to {
		return nil, true
	}
	type crumb struct {
		prev string
		edge types.KnowledgeEdge
		fwd  bool
	}
	back := map[string]crumb{from: {}}
	queue := []string{from}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == to {
			break
		}
		// Deterministic neighbor order: outgoing (already sorted) then incoming.
		for _, e := range g.outgoing(cur) {
			if rels != nil && !rels[e.Relation] {
				continue
			}
			if _, seen := back[e.Target]; !seen {
				back[e.Target] = crumb{prev: cur, edge: e, fwd: true}
				queue = append(queue, e.Target)
			}
		}
		for _, e := range g.incoming(cur) {
			if rels != nil && !rels[e.Relation] {
				continue
			}
			if _, seen := back[e.Source]; !seen {
				back[e.Source] = crumb{prev: cur, edge: e, fwd: false}
				queue = append(queue, e.Source)
			}
		}
	}
	if _, ok := back[to]; !ok {
		return nil, false
	}
	var rev []types.KnowledgePathStep
	for cur := to; cur != from; {
		c := back[cur]
		rev = append(rev, types.KnowledgePathStep{From: c.prev, To: cur, Relation: c.edge.Relation, Forward: c.fwd})
		cur = c.prev
	}
	slices.Reverse(rev)
	return rev, true
}

func (g *Graph) edgeRef(e types.KnowledgeEdge, dir types.EdgeDirection, other string) types.KnowledgeEdgeRef {
	n, _ := g.node(other)
	return types.KnowledgeEdgeRef{
		Relation:   e.Relation,
		Direction:  dir,
		Other:      other,
		OtherKind:  n.Kind,
		OtherLabel: n.Label,
		Provenance: e.Provenance,
		Attrs:      e.Attrs,
	}
}

// touchesRelationIn reports whether id is an endpoint of any edge whose relation is in
// relSet. The caller built relSet once and ensured the adjacency once: this runs per node
// of a relation-only query, where toSet and the adjacency lock per call were the cost.
func (g *Graph) touchesRelationIn(id string, relSet map[string]bool) bool {
	for _, e := range g.outgoing(id) {
		if relSet[string(e.Relation)] {
			return true
		}
	}
	for _, e := range g.incoming(id) {
		if relSet[string(e.Relation)] {
			return true
		}
	}
	return false
}

// matchesProject reports whether a node's owning project path matches any of the
// given values: a value with '*' by glob, otherwise by exact path (project paths
// are a small fixed set, so substring would over-match).
func matchesProject(proj string, vals []string) bool {
	for _, v := range vals {
		if hasWildcard(v) {
			if globMatch(v, proj) {
				return true
			}
		} else if proj == v {
			return true
		}
	}
	return false
}

// The project that owns a node is resolved by the search index (searchIndex.owners,
// owningProject): the path itself for a project node, the declaring project for a
// target, and for every other kind the longest project path prefixing its source (files,
// functions, docs, and symbols all carry one). This is what makes `project:web
// kind:function` select the functions INSIDE web, not just the project node and its
// targets. A node with no source (e.g. an unresolved import) is owned by nothing.

// An id= value matches by glob when it has a '*', otherwise by case-insensitive
// substring (the pre-wildcard behavior); see compileNeedles and anyIn.

// hasWildcard reports whether a term or field value uses the '*' glob metacharacter.
func hasWildcard(s string) bool { return strings.IndexByte(s, '*') >= 0 }

// matchesAnyRe reports whether s matches at least one of the regexes (OR within a field's
// =~ values). An empty target never matches, so a =~ on a node lacking the attr excludes it.
func matchesAnyRe(s string, res []*regexp.Regexp) bool {
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// globMatch reports whether s matches a case-insensitive glob where '*' matches any run
// of characters, separators ('/', ':') included; node IDs are full of them, so path.Match's
// slash-significance would surprise. No '*' means exact match. Middle segments match
// leftmost without backtracking, which is correct because the surrounding '*' absorb any slack.
func globMatch(pattern, s string) bool {
	return compileGlob(pattern).matchLower(strings.ToLower(s))
}

// matchesKind reports whether kind matches any of vals: a val with '*' by glob, else
// by exact match (kinds are a small fixed set, so substring would over-match).
func matchesKind(kind string, vals []string) bool {
	for _, v := range vals {
		if hasWildcard(v) {
			if globMatch(v, kind) {
				return true
			}
		} else if v == kind {
			return true
		}
	}
	return false
}

// nodeProjectPath returns the workspace-relative project path a node ID belongs to: the
// path itself for a project node, or the owning project for a target node.
func nodeProjectPath(id string) (string, bool) {
	if p, ok := strings.CutPrefix(id, types.KindProject+":"); ok {
		return p, true
	}
	return projectOfTargetID(id)
}

func toSet(vals []string) map[string]bool {
	if len(vals) == 0 {
		return nil
	}
	m := make(map[string]bool, len(vals))
	for _, v := range vals {
		m[v] = true
	}
	return m
}
