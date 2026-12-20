package layout

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/termkit"
	"github.com/egladman/magus/libs/termkit/internal/cells"
)

const (
	// MaxLabel caps the column [Columns] aligns metadata to.
	MaxLabel = 60
	// minLabel is the narrowest a label is clipped to so its metadata fits.
	minLabel = 8
	// gap separates the longest label from its metadata.
	gap = 2
	// Separator joins metadata items and hints.
	Separator = " · "
)

// Cols is the display width of s in terminal columns. Escape sequences count
// for nothing and a multi-byte rune counts as one.
func Cols(s string) int { return cells.Cols(s) }

// Fit shortens text to width columns, ending in "..." when it cut. A width of
// zero or less returns "".
func Fit(text string, width int) string { return cells.Fit(text, width) }

// Clip shortens s to cols columns without an ellipsis, never cutting inside an
// escape sequence and closing any style the cut left open.
func Clip(s string, cols int) string { return cells.Clip(s, cols) }

// ClipBytes shortens plain text to nBytes bytes, ellipsis included, never
// splitting a rune. Styled text needs [Clip].
func ClipBytes(s string, nBytes int) string { return cells.ClipBytes(s, nBytes) }

// Row is one record before [Columns] aligns it: a label read first, then dim
// metadata. A row with no Meta is drawn as its label alone.
type Row struct {
	Label    []termkit.Span
	Meta     string
	Selected bool
}

// Columns starts the metadata of every row one column after the longest label,
// capped at [MaxLabel]. On a narrow terminal the label gives way, never the
// metadata. The gap sits between two words, so no row ends in a space. A width
// of 0 means no limit. Every span of a selected row takes the selected style.
func Columns(rows []Row, width int, meta, selected termkit.SGR) []termkit.Line {
	labelW, metaW := 0, 0
	for _, r := range rows {
		if r.Meta == "" {
			continue
		}
		labelW = max(labelW, spansCols(r.Label))
		metaW = max(metaW, Cols(r.Meta))
	}
	labelW = min(labelW, MaxLabel)
	if width > 0 {
		labelW = min(labelW, max(width-gap-metaW, minLabel))
	}
	lines := make([]termkit.Line, 0, len(rows))
	for _, r := range rows {
		spans := slices.Clone(r.Label)
		if r.Meta != "" {
			spans = clipSpans(spans, labelW)
			pad := labelW - spansCols(spans) + gap
			spans = append(spans,
				termkit.Span{Text: strings.Repeat(" ", pad)},
				termkit.Span{Text: r.Meta, Style: meta})
		}
		if r.Selected {
			for i := range spans {
				spans[i].Style = selected
			}
		}
		lines = append(lines, termkit.Line{Spans: spans})
	}
	return lines
}

func spansCols(spans []termkit.Span) int {
	n := 0
	for _, sp := range spans {
		n += Cols(sp.Text)
	}
	return n
}

// clipSpans shortens spans to w columns from the end, marking each cut.
func clipSpans(spans []termkit.Span, w int) []termkit.Span {
	out := slices.Clone(spans)
	excess := spansCols(out) - w
	for i := len(out) - 1; i >= 0 && excess > 0; i-- {
		c := Cols(out[i].Text)
		out[i].Text = Fit(out[i].Text, max(c-excess, 0))
		excess -= c - Cols(out[i].Text)
	}
	return out
}

// Change is how a [Branch] differs between two trees. [Tree] draws it as one
// ASCII glyph in a gutter before the row, so it copies and reads without color.
type Change string

const (
	ChangeNone    Change = ""
	ChangeAdded   Change = "added"   // drawn +
	ChangeRemoved Change = "removed" // drawn -
	ChangeMoved   Change = "moved"   // drawn ~
)

// Tag marks a [Branch] a walk reached again. [Tree] writes it as a word after
// the label, "(cycle)" or "(repeat)". A branch can carry a Change and a Tag at
// once.
type Tag string

const (
	TagNone   Tag = ""
	TagCycle  Tag = "cycle"
	TagRepeat Tag = "repeat"
)

// Branch is one row of a [Tree], in pre-order. Depth 0 is a root and draws no
// guide; a child sits one deeper than its parent.
//
// Note follows the label in parentheses. A ChangeMoved branch names the other
// side there ("was internal/foo"); with no Note it prints "(moved)".
type Branch struct {
	Depth  int
	Label  []termkit.Span
	Change Change
	Tag    Tag
	Note   string
}

// Guides is the glyph set a tree is drawn with. Fork goes before a node with a
// later sibling, Last before the final one. Each column above takes Continue
// while that ancestor has a later sibling, and Space after. Every glyph is four
// columns wide in both sets.
type Guides struct {
	Fork, Last, Continue, Space string
}

// ASCIIGuides is the fallback glyph set for a terminal that is not UTF-8.
// Callers ask [termkit.WantsUnicode] and pick between it and [UnicodeGuides]. A
// caller that lays out its own rows takes its prefix from one of the two, so
// every tree a tool draws looks alike.
var ASCIIGuides = Guides{Fork: "|-- ", Last: "`-- ", Continue: "|   ", Space: "    "}

// UnicodeGuides is the glyph set [Tree] draws on a UTF-8 terminal.
var UnicodeGuides = Guides{Fork: "├── ", Last: "╰── ", Continue: "│   ", Space: "    "}

// Tree draws branches, one line each, in the order given. The guides take the
// guide style; label spans keep their own. When any branch carries a Change,
// every row gets a one-column gutter, blank where nothing changed. Otherwise
// there is no gutter. Note and Tag follow the label in the guide style. No row
// ends in a space.
func Tree(branches []Branch, ascii bool, guide termkit.SGR) []termkit.Line {
	g := UnicodeGuides
	if ascii {
		g = ASCIIGuides
	}
	gutter := slices.ContainsFunc(branches, func(b Branch) bool { return b.Change != ChangeNone })
	prefixes := make([]string, len(branches))
	// more[d] is true while a later row sits at depth d with nothing shallower
	// in between, so that column still has a sibling to reach.
	var more []bool
	for i := len(branches) - 1; i >= 0; i-- {
		d := max(branches[i].Depth, 0)
		for len(more) <= d {
			more = append(more, false)
		}
		var b strings.Builder
		for col := 1; col < d; col++ {
			b.WriteString(pick(more[col], g.Continue, g.Space))
		}
		if d > 0 {
			b.WriteString(pick(more[d], g.Fork, g.Last))
		}
		prefixes[i] = b.String()
		more = more[:d+1]
		more[d] = true
	}
	lines := make([]termkit.Line, 0, len(branches))
	for i, br := range branches {
		var spans []termkit.Span
		if gutter {
			spans = append(spans, termkit.Span{Text: changeGlyph(br.Change)})
		}
		if prefixes[i] != "" {
			spans = append(spans, termkit.Span{Text: prefixes[i], Style: guide})
		}
		spans = append(spans, br.Label...)
		note := br.Note
		if note == "" && br.Change == ChangeMoved {
			note = string(ChangeMoved)
		}
		if note != "" {
			spans = append(spans, termkit.Span{Text: " (" + note + ")", Style: guide})
		}
		if br.Tag != TagNone {
			spans = append(spans, termkit.Span{Text: " (" + string(br.Tag) + ")", Style: guide})
		}
		lines = append(lines, termkit.Line{Spans: trimTrailing(spans)})
	}
	return lines
}

func pick(cond bool, yes, no string) string {
	if cond {
		return yes
	}
	return no
}

// changeGlyph draws an unknown Change as "?", never as unchanged.
func changeGlyph(c Change) string {
	switch c {
	case ChangeNone:
		return " "
	case ChangeAdded:
		return "+"
	case ChangeRemoved:
		return "-"
	case ChangeMoved:
		return "~"
	}
	return "?"
}

// trimTrailing drops the spaces a blank gutter or guide leaves at the end of a
// row with no label.
func trimTrailing(spans []termkit.Span) []termkit.Span {
	for len(spans) > 0 {
		last := &spans[len(spans)-1]
		last.Text = strings.TrimRight(last.Text, " ")
		if last.Text != "" {
			break
		}
		spans = spans[:len(spans)-1]
	}
	return spans
}

// PathNodes builds the branches of a tree of slash-separated paths, children
// sorted by name. The directory every path shares is the one root, written
// whole. With none shared, each top component is a root. A directory that is
// not itself one of paths ends in "/". A single path is one branch.
func PathNodes(paths []string) []Branch {
	branches, _ := pathBranches(paths)
	return branches
}

type pathNode struct {
	name   string
	full   string
	listed bool
	kids   map[string]*pathNode
}

// pathBranches is [PathNodes] plus the cleaned path each branch stands for,
// or "" for a directory that is not one of paths.
func pathBranches(paths []string) ([]Branch, []string) {
	if len(paths) == 0 {
		return nil, nil
	}
	split := make([][]string, len(paths))
	for i, p := range paths {
		split[i] = strings.Split(path.Clean(p), "/")
	}
	common := split[0]
	for _, s := range split[1:] {
		n := 0
		for n < len(common) && n < len(s) && common[n] == s[n] {
			n++
		}
		common = common[:n]
	}
	joined := strings.Join(common, "/")
	root := &pathNode{name: joined, full: joined, kids: map[string]*pathNode{}}
	for _, s := range split {
		n := root
		for i := len(common); i < len(s); i++ {
			kid := n.kids[s[i]]
			if kid == nil {
				kid = &pathNode{name: s[i], full: strings.Join(s[:i+1], "/"), kids: map[string]*pathNode{}}
				n.kids[s[i]] = kid
			}
			n = kid
		}
		n.listed = true
	}
	var branches []Branch
	var fulls []string
	var walk func(n *pathNode, depth int)
	walk = func(n *pathNode, depth int) {
		label, full := n.name, n.full
		if !n.listed {
			label, full = label+"/", ""
		}
		branches = append(branches, Branch{Depth: depth, Label: []termkit.Span{{Text: label}}})
		fulls = append(fulls, full)
		for _, k := range slices.Sorted(maps.Keys(n.kids)) {
			walk(n.kids[k], depth+1)
		}
	}
	if len(common) > 0 {
		walk(root, 0)
		return branches, fulls
	}
	for _, k := range slices.Sorted(maps.Keys(root.kids)) {
		walk(root.kids[k], 0)
	}
	return branches, fulls
}

// Hint is one instruction in a hint row. A non-empty Key makes the span a
// click target that [termkit.Zone.HitSpan] reports.
type Hint struct {
	Text string
	Key  string
}

// Hints joins hints into one row no wider than width columns. Hints that do not
// fit are dropped whole from the right, and the last one always stays, since it
// is the way out. A width of 0 means no limit.
func Hints(hints []Hint, width int, style termkit.SGR) termkit.Line {
	if len(hints) == 0 {
		return termkit.Line{}
	}
	rest, last := hints[:len(hints)-1], hints[len(hints)-1]
	keep := len(rest)
	for keep > 0 && width > 0 && hintsCols(rest[:keep], last) > width {
		keep--
	}
	var spans []termkit.Span
	for _, h := range append(rest[:keep:keep], last) {
		if len(spans) > 0 {
			spans = append(spans, termkit.Span{Text: Separator, Style: style})
		}
		spans = append(spans, termkit.Span{Text: h.Text, Style: style, Key: h.Key})
	}
	return termkit.Line{Spans: spans}
}

func hintsCols(hints []Hint, last Hint) int {
	n := Cols(last.Text)
	for _, h := range hints {
		n += Cols(h.Text) + Cols(Separator)
	}
	return n
}
