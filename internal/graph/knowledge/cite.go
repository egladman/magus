package knowledge

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
)

// attrClaim prefixes a doc or section node's attrs "claim.0", ".1" and on, each one
// JSON [symbolClaim]. A claim carries no verdict until a symbol index is merged.
const attrClaim = "claim."

// docClaim is a name a page's code span cites that the tree holds. It is a path,
// or a path and the dotted name of a symbol under it.
type docClaim struct {
	From   string // the doc or section node the span sits in
	Doc    string
	Line   int
	Path   string
	Symbol []string
}

// symbolClaim is a docClaim's symbol as a node attr, with its verdict once judged.
type symbolClaim struct {
	Path    string                     `json:"path"`
	Symbol  string                     `json:"symbol"`
	Line    int                        `json:"line"`
	Verdict types.KnowledgeCiteVerdict `json:"verdict,omitempty"`
	Reason  string                     `json:"reason,omitempty"`
}

// Cite judges one cited name against the graph and never ranks. A name that picks
// several nodes is unknown, with the candidates. A path is present when a file,
// dir or doc node sits at it. The graph does not hold the tracked tree, so a path
// with no node is unknown.
func (g *Graph) Cite(name string) types.KnowledgeCiteOutput {
	out := types.KnowledgeCiteOutput{
		Definition: types.KnowledgeCiteDefinition,
		APIVersion: types.KnowledgeAPIVersion,
		Name:       name,
		Verdict:    types.CiteUnknown,
	}
	clean := path.Clean(strings.TrimSuffix(strings.TrimSpace(name), "/"))
	if id, ok := g.pathID(clean); ok {
		out.Verdict, out.Node = types.CitePresent, id
		return out
	}
	defined := g.symbolsByPath()
	dir, last := path.Split(clean)
	parts := strings.Split(last, ".")
	for i := len(parts) - 1; i >= 1; i-- {
		prefix := path.Join(dir, strings.Join(parts[:i], "."))
		if _, held := g.pathID(prefix); !held && !defined.covers(prefix) {
			continue
		}
		if !allIdentifiers(parts[i:]) {
			continue
		}
		out.Verdict, out.Node, out.Candidates, out.Reason = defined.cite(prefix, parts[i:])
		return out
	}
	out.Reason = fmt.Sprintf("no node sits at %s, and the graph does not hold the tracked tree", clean)
	return out
}

// pathID returns the file, dir or doc node at exactly the workspace path p.
func (g *Graph) pathID(p string) (string, bool) {
	for _, id := range []string{fileID(p), dirID(p), docID(p)} {
		if _, ok := g.node(id); ok {
			return id, true
		}
	}
	return "", false
}

// symbolsByPath maps each file, and each directory holding one, to the symbols
// its files define.
type symbolsByPath struct {
	byFile map[string][]string
	byDir  map[string][]string
}

func (g *Graph) symbolsByPath() symbolsByPath {
	d := symbolsByPath{byFile: map[string][]string{}, byDir: map[string][]string{}}
	for _, e := range g.edges {
		if e.Relation != types.RelationDefines {
			continue
		}
		if n, ok := g.nodes[e.Target]; !ok || n.Kind != types.KindSymbol {
			continue
		}
		file := strings.TrimPrefix(e.Source, types.KindFile+":")
		d.byFile[file] = append(d.byFile[file], e.Target)
		d.byDir[path.Dir(file)] = append(d.byDir[path.Dir(file)], e.Target)
	}
	return d
}

func (d symbolsByPath) covers(p string) bool {
	return len(d.byFile[p]) > 0 || len(d.byDir[p]) > 0
}

// cite judges the symbol names spell out under the file or directory p. A name
// matches a symbol whose descriptors after its namespace spell exactly names, so
// a method never answers for a top-level name.
func (d symbolsByPath) cite(p string, names []string) (verdict types.KnowledgeCiteVerdict, node string, candidates []string, reason string) {
	symbols := d.byFile[p]
	if len(symbols) == 0 {
		symbols = d.byDir[p]
	}
	dotted := strings.Join(names, ".")
	if len(symbols) == 0 {
		return types.CiteUnknown, "", nil, fmt.Sprintf("no loaded symbol index covers %s", p)
	}
	for _, id := range symbols {
		if slices.Equal(descriptorNames(id), names) && !slices.Contains(candidates, id) {
			candidates = append(candidates, id)
		}
	}
	slices.Sort(candidates)
	switch len(candidates) {
	case 0:
		return types.CiteAbsent, "", nil, fmt.Sprintf("%s defines no symbol named %s", p, dotted)
	case 1:
		return types.CitePresent, candidates[0], nil, ""
	}
	return types.CiteUnknown, "", candidates, fmt.Sprintf("%s names %s symbols under %s", dotted, strconv.Itoa(len(candidates)), p)
}

// descriptorNames is a symbol's name within its package or file: its type, term and
// method descriptors in order. Nil for an id the descriptor grammar does not describe.
func descriptorNames(id string) []string {
	parsed, ok := parseDescriptors(id)
	if !ok {
		return nil
	}
	var names []string
	for _, d := range afterNamespace(parsed) {
		switch d.Suffix {
		case '#', '.', '(':
			names = append(names, d.Name)
		}
	}
	return names
}

func allIdentifiers(parts []string) bool {
	for _, p := range parts {
		if p == "" || strings.ContainsFunc(p, func(r rune) bool {
			return r != '_' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r < 0x80
		}) || (p[0] >= '0' && p[0] <= '9') {
			return false
		}
	}
	return true
}

// HasUnjudgedClaims reports whether ref resolves to a doc or section with a symbol
// claim that carries no verdict. A caller then merges the symbol shards.
func (g *Graph) HasUnjudgedClaims(ref string) bool {
	id, ok := g.resolveOne(ref)
	if !ok {
		return false
	}
	n, _ := g.node(id)
	for i := 0; ; i++ {
		raw, ok := n.Attrs[attrClaim+strconv.Itoa(i)]
		if !ok {
			return false
		}
		var c symbolClaim
		if err := codecUnmarshal(raw, &c); err == nil && c.Verdict == "" {
			return true
		}
	}
}

// citeSymbolClaims judges every symbol claim against the symbols g holds. A present
// claim becomes a documents edge from its doc or section to the symbol. Any other
// verdict goes back onto the claim with its reason.
func (g *Graph) citeSymbolClaims() {
	var citing []string
	for id, n := range g.nodes {
		if _, ok := n.Attrs[attrClaim+"0"]; ok && (n.Kind == types.KindDoc || n.Kind == types.KindDocSection) {
			citing = append(citing, id)
		}
	}
	if len(citing) == 0 {
		return
	}
	slices.Sort(citing)
	defined := g.symbolsByPath()
	g.own()
	var edges []types.KnowledgeEdge
	for _, id := range citing {
		n := g.nodes[id]
		// The read cache may hold this map too.
		attrs := make(map[string]string, len(n.Attrs))
		for k, v := range n.Attrs {
			attrs[k] = v
		}
		doc, _, _ := strings.Cut(n.Source, "#")
		for i := 0; ; i++ {
			key := attrClaim + strconv.Itoa(i)
			raw, ok := attrs[key]
			if !ok {
				break
			}
			var c symbolClaim
			if err := codecUnmarshal(raw, &c); err != nil {
				continue
			}
			var node string
			c.Verdict, node, _, c.Reason = defined.cite(c.Path, strings.Split(c.Symbol, "."))
			if c.Verdict == types.CitePresent {
				edges = append(edges, extractedEdge(id, node, types.RelationDocuments, fmt.Sprintf("%s:%s", doc, strconv.Itoa(c.Line))))
			}
			attrs[key] = encodeClaim(c)
		}
		n.Attrs = attrs
		g.nodes[id] = n
	}
	g.search = nil
	for _, e := range edges {
		g.AddEdge(e)
	}
}

func codecUnmarshal(raw string, c *symbolClaim) error {
	return codecjson.Unmarshal([]byte(raw), c)
}

func encodeClaim(c symbolClaim) string {
	raw, _ := codecjson.Marshal(c) // strings and an int always marshal
	return string(raw)
}
