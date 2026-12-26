package render

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/deps"
	"github.com/egladman/magus/types"
)

// Edge direction folds into a verb, active from the source and passive from the
// target. Full node IDs are listed: they are the token the next explain takes.

// The labels live in types.KnowledgeRelationDefinitions, not here. This file used to
// carry its own copy of all fifteen forward/reverse pairs, which made the registry's
// claim to be the one source of truth false in the one place a person actually reads a
// relation: two tables, free to disagree, and only the wrong one visible on screen.

// proseFirst are the in-edges hoisted above every other group on a node's card.
//
// A note is the only thing on this card a person wrote, and the only thing a rebuild cannot
// recover. Left in first-seen order it sorted after the out-edges, which on a real project
// meant landing past 65 `contains` and 104 `depends on` entries, present in the output and
// unreadable in practice. Delivery is the whole problem this store has: prose nobody meets
// at the moment they need it may as well not be written, so the one group that carries it
// goes first.
var proseFirst = map[types.RelationID]bool{types.RelationAnnotates: true}

// phrase returns the natural-language verb for a relation in the given direction,
// read from the relation registry.
//
// An UNDECLARED relation still renders, as its own name with a "-> "/"<- " marker so
// the direction survives. That is deliberate: a graph on disk can carry an edge this
// binary's vocabulary does not know (an older store, or a shard a newer magus wrote),
// and a reader meeting it should see the edge, not a blank.
func phrase(relation types.RelationID, active bool) string {
	if d, ok := types.KnowledgeRelation(relation); ok {
		return d.Label(active)
	}
	if active {
		return string(relation) + " ->"
	}
	return "<- " + string(relation)
}

// wrapCol is the target line width for wrapped ID lists.
const wrapCol = 80

// ExplainText renders one node's context card: its identity and attrs, then its
// relationships grouped by natural-language verb, each group listing the full IDs.
func ExplainText(out types.KnowledgeExplainOutput) string {
	var b strings.Builder
	n := out.Node
	fmt.Fprintf(&b, "%s   %s\n", n.ID, n.Kind)
	if n.Doc != "" {
		fmt.Fprintf(&b, "%s\n", n.Doc)
	}
	if n.Source != "" {
		fmt.Fprintf(&b, "source: %s\n", n.Source)
	}
	for _, k := range slices.Sorted(maps.Keys(n.Attrs)) {
		fmt.Fprintf(&b, "%s: %s\n", k, strings.ReplaceAll(n.Attrs[k], "\n", "\n  "))
	}
	if len(n.Diagnostics) > 0 {
		fmt.Fprintf(&b, "diagnostics: %s\n", joinCodes(n.Diagnostics))
	}
	if len(n.Cut) > 0 {
		fmt.Fprintf(&b, "cut: %s\n", strings.Join(n.Cut, ", "))
	}
	for _, u := range packageDocs(out) {
		fmt.Fprintf(&b, "docs: %s\n", u)
	}
	if out.BlastRadius > 0 {
		reach := "nodes reach"
		if out.BlastRadius == 1 {
			reach = "node reaches"
		}
		fmt.Fprintf(&b, "%d %s this\n", out.BlastRadius, reach)
	}
	writePlacement(&b, out.Placement)
	writePublicAPI(&b, out)

	groups := relationGroups(out)
	if len(groups) > 0 {
		b.WriteByte('\n')
		w := 0
		for _, g := range groups {
			if len(g.header) > w {
				w = len(g.header)
			}
		}
		if w > 18 { // keep a runaway phrase from blowing out the column
			w = 18
		}
		for _, g := range groups {
			writeGroup(&b, g.header, g.ids, w)
		}
	}
	writeEdgeDiagnostics(&b, out)
	return b.String()
}

// writeEdgeDiagnostics prints one line per edge that carries a code, below the groups. The
// ID lists then stay tokens a reader can pass to the next explain.
func writeEdgeDiagnostics(b *strings.Builder, out types.KnowledgeExplainOutput) {
	var lines []string
	add := func(edges []types.KnowledgeEdgeRef, active bool) {
		for _, e := range edges {
			if len(e.Diagnostics) > 0 {
				lines = append(lines, fmt.Sprintf("%s %s: %s", phrase(e.Relation, active), e.Other, joinCodes(e.Diagnostics)))
			}
		}
	}
	add(out.Out, true)
	add(out.In, false)
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(b, "\nedge diagnostics:\n  %s\n", strings.Join(lines, "\n  "))
}

func joinCodes(codes []types.DiagnosticCode) string {
	s := make([]string, len(codes))
	for i, c := range codes {
		s[i] = string(c)
	}
	return strings.Join(s, ", ")
}

// writePlacement prints a dir's audience, owner and reach. A reach no spell declares says
// so, rather than reading as no limit.
func writePlacement(b *strings.Builder, p *types.DirPlacement) {
	if p == nil {
		return
	}
	b.WriteString("\nplacement\n")
	if len(p.Audience) == 0 {
		b.WriteString("  audience  none\n")
	} else {
		fmt.Fprintf(b, "  audience  %d: %s\n", len(p.Audience), strings.Join(p.Audience, ", "))
	}
	switch {
	case p.Owner != "":
		fmt.Fprintf(b, "  owner     %s\n", p.Owner)
	case len(p.Audience) > 0:
		b.WriteString("  owner     none: shared\n")
	}
	if p.ReachDeclared {
		fmt.Fprintf(b, "  reach     %s\n", p.Reach)
	} else {
		b.WriteString("  reach     not declared: no spell names the path segments that narrow it\n")
	}
}

// writePublicAPI prints a dir's public API, one row per symbol (label, signature on one
// line, how many files outside the dir use it), or the gap that left it unlisted.
func writePublicAPI(b *strings.Builder, out types.KnowledgeExplainOutput) {
	if out.PublicAPIGap != "" {
		fmt.Fprintf(b, "\npublic API unknown: %s\n", out.PublicAPIGap)
		return
	}
	if len(out.PublicAPI) == 0 {
		return
	}
	fmt.Fprintf(b, "\npublic API (%d)\n", len(out.PublicAPI))
	w := 0
	for _, s := range out.PublicAPI {
		w = max(w, len(s.Label))
	}
	w = min(w, 18)
	for _, s := range out.PublicAPI {
		row := fmt.Sprintf("  %-*s  ", w, s.Label)
		if sig := strings.Join(strings.Fields(s.Signature), " "); sig != "" {
			row += sig + "  "
		}
		fmt.Fprintf(b, "%sused by %d\n", row, s.UsedBy)
	}
}

// packageDocs is one docs URL per version a package node pins across the workspace:
// out.DocsURL alone, or one per version in the node's version_conflict attr, so a
// reader of a split package sees the page for each release in use. The attr keys are
// the ones internal/graph/knowledge/packages.go writes.
func packageDocs(out types.KnowledgeExplainOutput) []string {
	if out.DocsURL == "" {
		return nil
	}
	versions := strings.Split(out.Node.Attrs["version_conflict"], ",")
	if len(versions) < 2 {
		return []string{out.DocsURL}
	}
	urls := make([]string, 0, len(versions))
	for _, v := range versions {
		if u, ok := deps.DocsURL(out.Node.Attrs["manager"], out.Node.Label, v); ok {
			urls = append(urls, u)
		}
	}
	return urls
}

type relationGroup struct {
	header   string
	relation types.RelationID
	ids      []string
}

// relationGroups buckets a node's edges by (direction, relation) in first-seen
// order (out edges (active voice) first, then in edges (passive)), and labels
// each with its verb plus a count when more than one, so a reader never miscounts
// a long list. The bucket order within out/in follows the deterministic edge order
// Explain already produces.
func relationGroups(out types.KnowledgeExplainOutput) []relationGroup {
	build := func(edges []types.KnowledgeEdgeRef, active bool) []relationGroup {
		var order []types.RelationID
		byRel := map[types.RelationID][]string{}
		for _, e := range edges {
			if _, seen := byRel[e.Relation]; !seen {
				order = append(order, e.Relation)
			}
			byRel[e.Relation] = append(byRel[e.Relation], e.Other)
		}
		groups := make([]relationGroup, 0, len(order))
		for _, rel := range order {
			ids := byRel[rel]
			header := phrase(rel, active)
			if len(ids) > 1 {
				header = fmt.Sprintf("%s (%d)", header, len(ids))
			}
			groups = append(groups, relationGroup{header: header, relation: rel, ids: ids})
		}
		return groups
	}
	in := build(out.In, false)
	// Hoisted from the in-edges, keeping every other group's order untouched.
	var prose, rest []relationGroup
	for _, g := range in {
		if proseFirst[g.relation] {
			prose = append(prose, g)
		} else {
			rest = append(rest, g)
		}
	}
	groups := append(prose, build(out.Out, true)...)
	return append(groups, rest...)
}

// writeGroup prints "<header>  <id>, <id>, ...", wrapping the ID list at wrapCol
// with a hanging indent aligned under the first ID, so a group reads as one
// labeled row however long its list. The trailing comma on a wrapped line signals
// the list continues.
func writeGroup(b *strings.Builder, header string, ids []string, w int) {
	indent := w + 2
	line := fmt.Sprintf("%-*s  ", w, header)
	col := indent
	for i, id := range ids {
		sep := ""
		if i > 0 {
			sep = ", "
		}
		if i > 0 && col+len(sep)+len(id) > wrapCol {
			line += ","
			b.WriteString(line)
			b.WriteByte('\n')
			line = strings.Repeat(" ", indent)
			col = indent
			sep = ""
		}
		line += sep + id
		col += len(sep) + len(id)
	}
	b.WriteString(line)
	b.WriteByte('\n')
}

// PathText renders a shortest path as the chain of natural-language steps from the
// source to the target, one labeled step per hop (direction folded into the verb).
func PathText(out types.KnowledgePathOutput) string {
	var b strings.Builder
	steps := "no path"
	if out.Found {
		steps = fmt.Sprintf("%d step", len(out.Steps))
		if len(out.Steps) != 1 {
			steps += "s"
		}
	}
	fmt.Fprintf(&b, "%s -> %s  (%s)\n", out.From, out.To, steps)
	if !out.Found {
		fmt.Fprintf(&b, "\nno path connects these nodes\n")
		return b.String()
	}
	w := 0
	for _, s := range out.Steps {
		if p := phrase(s.Relation, s.Forward); len(p) > w {
			w = len(p)
		}
	}
	fmt.Fprintf(&b, "\n%s\n", out.From)
	for _, s := range out.Steps {
		fmt.Fprintf(&b, "  %-*s  %s\n", w, phrase(s.Relation, s.Forward), s.To)
	}
	return b.String()
}
