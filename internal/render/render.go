package render

import (
	"io"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/termkit"
	"github.com/egladman/magus/libs/termkit/layout"
	"github.com/egladman/magus/types"
)

// RenderOption configures a WriteTree call.
type RenderOption func(*renderConfig)

type renderConfig struct {
	roots    []string
	dir      types.Direction
	maxDepth int
	spell    string
}

// WithRoots restricts the tree to subtrees rooted at the named projects.
func WithRoots(paths ...string) RenderOption {
	return func(c *renderConfig) { c.roots = paths }
}

// WithDirection sets the traversal direction (Downstream or Upstream).
func WithDirection(d types.Direction) RenderOption {
	return func(c *renderConfig) { c.dir = d }
}

// WithMaxDepth caps the depth of the rendered tree. 0 means unlimited.
func WithMaxDepth(depth int) RenderOption {
	return func(c *renderConfig) { c.maxDepth = depth }
}

// WithSpell filters the tree to projects of the given spell name
// ("go", "rust", "typescript"). Projects of other spells are skipped
// from display, and their subtrees are not traversed.
func WithSpell(name string) RenderOption {
	return func(c *renderConfig) { c.spell = name }
}

// WriteTree writes a deterministic dependency tree to w, drawn by
// [layout.Tree]. A project reached again under one root is not expanded: it
// ends in "(cycle)" or "(repeat)". Writer-first, like its
// WriteGraph*/WriteTargetGraph* siblings.
func WriteTree(w io.Writer, g *types.Graph, opts ...RenderOption) error {
	cfg := &renderConfig{}
	for _, o := range opts {
		o(cfg)
	}

	adjFn := func(path string) []string {
		if cfg.dir == types.Downstream {
			return g.Successors(path)
		}
		return g.Predecessors(path)
	}

	roots := cfg.roots
	if len(roots) == 0 {
		roots = resolveRoots(g, cfg)
	}
	slices.Sort(roots)

	for _, root := range roots {
		p := g.Project(root)
		if p == nil {
			continue
		}
		if cfg.spell != "" && !hasSpellName(p, cfg.spell) {
			continue
		}
		walk := &treeWalk{adjFn: adjFn, g: g, cfg: cfg, visited: map[string]bool{}, onPath: map[string]bool{}}
		walk.visit(root, 0)
		if err := writeLines(w, layout.Tree(walk.branches, false, "")); err != nil {
			return err
		}
	}
	return nil
}

func resolveRoots(g *types.Graph, cfg *renderConfig) []string {
	if cfg.spell != "" {
		var roots []string
		for _, path := range g.Nodes() {
			p := g.Project(path)
			if p == nil || !hasSpellName(p, cfg.spell) {
				continue
			}
			hasSameSpellPred := false
			for _, predPath := range g.Predecessors(path) {
				pp := g.Project(predPath)
				if pp != nil && hasSpellName(pp, cfg.spell) {
					hasSameSpellPred = true
					break
				}
			}
			if !hasSameSpellPred {
				roots = append(roots, path)
			}
		}
		if len(roots) == 0 {
			for _, path := range g.Nodes() {
				if p := g.Project(path); p != nil && hasSpellName(p, cfg.spell) {
					roots = append(roots, path)
				}
			}
		}
		return roots
	}

	var roots []string
	if cfg.dir == types.Downstream {
		for _, path := range g.Nodes() {
			if len(g.Predecessors(path)) == 0 {
				roots = append(roots, path)
			}
		}
	} else {
		for _, path := range g.Nodes() {
			if len(g.Successors(path)) == 0 {
				roots = append(roots, path)
			}
		}
	}
	if len(roots) == 0 {
		roots = append(roots, g.Nodes()...)
	}
	return roots
}

func hasSpellName(p *types.Project, name string) bool {
	return p.Spell == name || slices.Contains(p.Spells, name)
}

// treeWalk collects one root's branches. A project reached again is tagged
// and not expanded: a cycle when it is still on the path from the root, a
// repeat otherwise.
type treeWalk struct {
	adjFn    func(string) []string
	g        *types.Graph
	cfg      *renderConfig
	visited  map[string]bool
	onPath   map[string]bool
	branches []layout.Branch
}

func (t *treeWalk) visit(path string, depth int) {
	b := layout.Branch{Depth: depth, Label: []termkit.Span{{Text: path}}}
	switch {
	case t.onPath[path]:
		b.Tag = layout.TagCycle
	case t.visited[path]:
		b.Tag = layout.TagRepeat
	}
	t.branches = append(t.branches, b)
	if b.Tag != layout.TagNone {
		return
	}
	t.visited[path] = true
	if t.cfg.maxDepth > 0 && depth >= t.cfg.maxDepth {
		return
	}
	t.onPath[path] = true
	defer delete(t.onPath, path)
	for _, child := range t.children(path) {
		t.visit(child, depth+1)
	}
}

func (t *treeWalk) children(path string) []string {
	children := t.adjFn(path)
	if t.cfg.spell == "" {
		return children
	}
	var filtered []string
	for _, c := range children {
		if cp := t.g.Project(c); cp != nil && hasSpellName(cp, t.cfg.spell) {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

func writeLines(w io.Writer, lines []termkit.Line) error {
	for _, l := range lines {
		var b strings.Builder
		for _, sp := range l.SpansCopy() {
			b.WriteString(sp.Text)
		}
		b.WriteByte('\n')
		if _, err := io.WriteString(w, b.String()); err != nil {
			return err
		}
	}
	return nil
}

// WriteGraphDOT emits a deterministic Graphviz DOT digraph to w (rankdir=LR, paths quoted).
func WriteGraphDOT(w io.Writer, out types.GraphOutput) error {
	return writeDOT(w, projectGraphIR(out))
}

// projectGraphIR maps the project dependency graph onto a dotGraph. Nodes are grouped
// by spell and sorted by path within a group, which keeps the output stable.
func projectGraphIR(out types.GraphOutput) dotGraph {
	spellOf := make(map[string]string, len(out.Nodes))
	bucketSet := map[string]bool{}
	for _, n := range out.Nodes {
		key := n.SpellName
		if key == "" {
			key = "unspelled"
		}
		spellOf[n.Path] = key
		bucketSet[key] = true
	}
	bucketKeys := make([]string, 0, len(bucketSet))
	for k := range bucketSet {
		bucketKeys = append(bucketKeys, k)
	}
	slices.Sort(bucketKeys)

	g := dotGraph{Name: "magus"}
	for _, key := range bucketKeys {
		var bucket []string
		for _, n := range out.Nodes {
			if spellOf[n.Path] == key {
				bucket = append(bucket, n.Path)
			}
		}
		slices.Sort(bucket)
		g.Nodes = append(g.Nodes, bucket...)
	}
	for _, n := range out.Nodes {
		for _, child := range n.Children {
			g.Edges = append(g.Edges, [2]string{n.Path, child})
		}
	}
	return g
}
