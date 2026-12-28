package knowledge

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/docs"
	"github.com/egladman/magus/internal/hint"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"gopkg.in/yaml.v3"
)

// docsShardName is the singleton shard holding markdown doc nodes and the edges
// that tie them to what they document.
const docsShardName = "@docs"

// attrUnknownTargets lists, on a doc node, each "<project>:<target>@<line>" a fenced run
// command names in a project of this workspace that does not define it.
const attrUnknownTargets = "unknown_targets"

// attrUnknownRef prefixes a doc node's attrs "unknown_ref.0", ".1" and on, each one
// JSON [unknownRef]. One attr per name, because every attr is cut at maxLabelLen.
const attrUnknownRef = "unknown_ref."

var (
	// mgsRe finds MGS#### diagnostic-code mentions in doc bodies.
	mgsRe = regexp.MustCompile(`\bMGS\d{4}\b`)
	// mgsExactRe matches a filename stem that is exactly a diagnostic code.
	mgsExactRe = regexp.MustCompile(`^MGS\d{4}$`)
	// mdLinkRe finds markdown inline links: the captured group is the target.
	mdLinkRe = regexp.MustCompile(`\]\(([^)]+)\)`)
)

// assembleDocs scans the workspace's markdown docs and links each to what it
// documents. Path-convention edges (docs/codes/**/MGSxxxx.md, docs/spells/<name>.md,
// docs/buzz/modules/<name>.md) are EXTRACTED; in-body mentions (MGS#### codes,
// backtick-wrapped spell names) are INFERRED; markdown links to other scanned docs
// are references. Extracted edges win over inferred on dedup, so a code page's own
// path edge is not weakened by the same code appearing in its body.
//
// It also returns the citations it does NOT resolve: absolute URLs, and the source a
// generated page declares in its `generated_from` frontmatter. Both point outside the doc
// tree, so both are classified in @links, which owns that question for prose and code alike.
func assembleDocs(root string, spells []types.Spell, projects []types.TargetGraphProject, notesPath string) (Shard, docCitations) {
	return assembleDocsIn(WalkTree(root), spells, projects, notesPath, types.CommandTree{})
}

// assembleDocsIn is assembleDocs over a walk already taken, judging a page's
// `magus <cmd>` against cli.
func assembleDocsIn(w *TreeWalk, spells []types.Spell, projects []types.TargetGraphProject, notesPath string, cli types.CommandTree) (Shard, docCitations) {
	root := w.root
	s := Shard{Name: docsShardName, Text: map[string]string{}}
	var cites docCitations
	files := w.docFiles(notesPath)
	scanned := make(map[string]bool, len(files))
	for _, f := range files {
		scanned[f] = true
	}
	spellNames := make([]string, 0, len(spells))
	for _, sp := range spells {
		spellNames = append(spellNames, sp.Name)
	}
	slices.Sort(spellNames)

	knownCode := knownDiagnosticCodes()

	spellSet := make(map[string]bool, len(spellNames))
	for _, n := range spellNames {
		spellSet[n] = true
	}

	// "magus <sub>" -> the manpage doc documenting it; a doc mentioning `magus run` then
	// references that manpage (the command's doc IS its node). Sorted keys -> deterministic.
	manCmds, manDoc := manpageCommands(files)
	targets := newRunIndex(projects)
	refs := newRefIndex(w, knownCode, cli)

	for _, rel := range files {
		src, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			continue
		}
		content := string(src)
		dID := docID(rel)
		node := types.KnowledgeNode{ID: dID, Kind: types.KindDoc, Label: rel, Source: rel}

		// Every doc carries a role, what the markdown IS (readme/agent/changelog/...),
		// from a universal filename convention, plus its frontmatter title/tags where
		// present, so a query result reads as the doc's human name and an agent can ask
		// `kind=doc role=agent` in any repo. A page with no frontmatter (a README, a stub)
		// simply carries no title/tags.
		docAttrs := map[string]string{attrRole: roleFromRel(rel)}
		if sec := sectionFromRel(rel); sec != "" {
			docAttrs[attrSection] = sec
		}
		if fm, ok := docs.ParseFrontmatter(content); ok {
			if fm.Title != "" {
				docAttrs[attrTitle] = fm.Title
			}
			if len(fm.Tags) > 0 {
				docAttrs[attrTags] = strings.Join(fm.Tags, ",")
			}
			for _, spec := range strings.Split(fm.GeneratedFrom, ",") {
				if spec = strings.TrimSpace(spec); spec != "" {
					cites.Sources = append(cites.Sources, docSourceCite{Doc: rel, Spec: spec})
				}
			}
		}
		node.Attrs = docAttrs

		// Attach the doc to the project whose directory holds it: structural containment,
		// exactly as a source file attaches (project -> contains -> file). This is the
		// contextual link: from a project you reach its README and design notes, with the
		// role attr telling you which is which. It never claims the doc "documents" the
		// project (a spell page documents the spell, not the root project it sits under).
		if owner, ok := owningProjectPath(rel, projects); ok {
			dn, de := containsChain(owner, rel, dID)
			s.Nodes = append(s.Nodes, dn...)
			s.Edges = append(s.Edges, de...)
		}

		if code, ok := diagnosticFromPath(rel); ok && knownCode[code] {
			s.Edges = append(s.Edges, extractedEdge(dID, diagnosticID(code), types.RelationDocuments, rel))
		}
		if name, ok := spellFromPath(rel, spellSet); ok {
			s.Edges = append(s.Edges, extractedEdge(dID, spellID(name), types.RelationDocuments, rel))
		}
		if name, ok := moduleFromPath(rel); ok {
			s.Edges = append(s.Edges, extractedEdge(dID, moduleID(name), types.RelationDocuments, rel))
		}

		// A body mention of an MGS#### code links to its diagnostic node only when
		// the code is registered. A mention of an unregistered code (typo, removed,
		// never defined) has no node to link to, so record it on the doc as MGS7002
		// instead of emitting a dangling edge to a phantom diagnostic.
		var unknownCodes []string
		for _, code := range uniqSortedStrings(mgsRe.FindAllString(content, -1)) {
			if knownCode[code] {
				s.Edges = append(s.Edges, inferredEdge(dID, diagnosticID(code), types.RelationDocuments, rel, 0.6))
			} else {
				unknownCodes = append(unknownCodes, code)
			}
		}
		if len(unknownCodes) > 0 {
			if node.Attrs == nil {
				node.Attrs = map[string]string{}
			}
			node.Diagnostics = append(node.Diagnostics, types.DanglingDocReference)
			node.Attrs["unknown_codes"] = strings.Join(unknownCodes, ",")
		}

		body := docs.StripFrontmatter(content)
		headings, runs := parseDocBody([]byte(body))
		for anchor, text := range sectionBodies([]byte(body), headings) {
			id := dID
			if anchor != "" {
				id = docSectionID(rel, anchor)
			}
			s.Text[id] = text
		}
		bodyLine := strings.Count(content[:len(content)-len(body)], "\n")
		seenRun := map[[2]string]bool{}
		var unknownTargets []string
		for _, r := range runs {
			from := dID
			if r.anchor != "" {
				from = docSectionID(rel, r.anchor)
			}
			ids, missing := targets.resolve(r.cmd)
			for _, id := range ids {
				if k := [2]string{from, id}; !seenRun[k] {
					seenRun[k] = true
					s.Edges = append(s.Edges, extractedEdge(from, id, types.RelationDocuments, rel))
				}
			}
			for _, m := range missing {
				unknownTargets = append(unknownTargets, fmt.Sprintf("%s@%s", m, strconv.Itoa(bodyLine+r.line)))
			}
		}
		if len(unknownTargets) > 0 {
			node.Attrs[attrUnknownTargets] = strings.Join(unknownTargets, ",")
		}
		extents := sectionExtents([]byte(body), headings, bodyLine)
		refs.collect(len(s.Nodes), rel, content, []byte(body), bodyLine, sectionFinder(rel, dID, headings, extents))
		s.Nodes = append(s.Nodes, node)

		// Index each markdown heading as its own node so an agent retrieves the relevant
		// SECTION of a page rather than the whole file. The anchor is goldmark's own
		// auto-heading-id (the same one the site renders), so a section node IS a citable
		// pointer into the page (its Source is "<rel>#<anchor>"), and a reader can slice the
		// body between one heading and the next. A page `contains` its sections; a heading
		// `contains` the deeper headings nested under it, so the tree mirrors the outline.
		type frame struct {
			level int
			id    string
		}
		stack := []frame{{level: 0, id: dID}}
		for i, h := range headings {
			sID := docSectionID(rel, h.anchor)
			attrs := map[string]string{attrAnchor: h.anchor, attrLevel: strconv.Itoa(h.level)}
			if x := extents[i]; x.StartLine > 0 {
				attrs[attrStartLine] = strconv.Itoa(x.StartLine)
				attrs[attrEndLine] = strconv.Itoa(x.EndLine)
				attrs[attrBodyEndLine] = strconv.Itoa(x.BodyEndLine)
				attrs[attrDigest] = x.Digest
			}
			s.Nodes = append(s.Nodes, types.KnowledgeNode{
				ID:     sID,
				Kind:   types.KindDocSection,
				Label:  h.text,
				Source: fmt.Sprintf("%s#%s", rel, h.anchor),
				Attrs:  attrs,
			})
			for len(stack) > 0 && stack[len(stack)-1].level >= h.level {
				stack = stack[:len(stack)-1]
			}
			parent := dID
			if len(stack) > 0 {
				parent = stack[len(stack)-1].id
			}
			s.Edges = append(s.Edges, extractedEdge(parent, sID, types.RelationContains, rel))
			stack = append(stack, frame{level: h.level, id: sID})
		}

		for _, name := range spellNames {
			if strings.Contains(content, fmt.Sprintf("`%s`", name)) {
				s.Edges = append(s.Edges, inferredEdge(dID, spellID(name), types.RelationDocuments, rel, 0.5))
			}
		}
		for _, m := range mdLinkRe.FindAllStringSubmatch(content, -1) {
			if target, ok := resolveDocLink(rel, m[1], scanned); ok {
				s.Edges = append(s.Edges, extractedEdge(dID, docID(target), types.RelationReferences, rel))
				continue
			}
			// An absolute URL is the one link resolveDocLink drops that still carries
			// meaning: it is the page citing something outside itself. A markdown target
			// may carry a title after the URL, so cut at the first space.
			link := strings.TrimSpace(m[1])
			if i := strings.IndexAny(link, " \t"); i >= 0 {
				link = link[:i]
			}
			if strings.Contains(link, "://") {
				cites.URLs = append(cites.URLs, docURLCite{Doc: rel, URL: link})
			}
		}

		// A body mention of a `magus <sub>` command references its manpage doc, the
		// doc<->command interconnection. Skip the manpage's self-reference.
		for _, cmd := range manCmds {
			docPath := manDoc[cmd]
			if docPath == rel {
				continue
			}
			if strings.Contains(content, fmt.Sprintf("`%s`", cmd)) {
				s.Edges = append(s.Edges, inferredEdge(dID, docID(docPath), types.RelationReferences, rel, 0.6))
			}
		}
	}
	cites.Claims = refs.record(s.Nodes)
	return s, cites
}

// sectionFinder returns the section a body line belongs to: the last heading starting at or
// above it. Lines above the first heading belong to the doc itself.
func sectionFinder(rel, doc string, headings []docHeading, extents []types.MarkdownSection) func(line int) string {
	return func(line int) string {
		from := doc
		for i, x := range extents {
			if x.StartLine > 0 && x.StartLine <= line {
				from = docSectionID(rel, headings[i].anchor)
			}
		}
		return from
	}
}

// headingMD mirrors the site's markdown config (std/markdown.go) for the one thing the graph
// needs from it: the ids goldmark's auto-heading-id assigns. Parsing with the same library
// and options the renderer uses is what makes a section node's anchor byte-identical to the
// rendered page's (including the "-1"/"-2" suffixes goldmark adds to a repeated heading)
// rather than reproducing the slug algorithm and risking drift. Only WithAutoHeadingID affects
// the id; GFM is included because it is what headings are parsed under on the site.
var headingMD = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
)

type docHeading struct {
	level  int
	text   string
	anchor string
	// start and end are byte offsets into the body: the start of the heading's first line
	// and the start of the line after its last, where its section's text begins.
	start, end int
}

// docHeadings returns the headings of a markdown body (frontmatter already stripped), each
// with the anchor the site renders and the plain text of the heading. Content inside a fenced
// code block is not a heading, because the parser does not treat it as one.
func docHeadings(body []byte) []docHeading {
	h, _ := parseDocBody(body)
	return h
}

// The docsection attrs beyond anchor and level: 1-based file lines and a
// digest. Lines count the frontmatter so they match what a reader sees.
const (
	attrStartLine   = "start_line"
	attrEndLine     = "end_line"
	attrBodyEndLine = "body_end_line"
	attrDigest      = "digest"
)

// DocSections returns the sections of a markdown file. Anchors come from
// the graph's goldmark pass. A fenced "#" is no heading, and a repeated
// heading gets goldmark's suffix.
func DocSections(source string) []types.MarkdownSection {
	body := docs.StripFrontmatter(source)
	heads, _ := parseDocBody([]byte(body))
	offset := strings.Count(source[:len(source)-len(body)], "\n")
	out := []types.MarkdownSection{}
	for _, s := range sectionExtents([]byte(body), heads, offset) {
		if s.StartLine > 0 {
			out = append(out, s)
		}
	}
	return out
}

// sectionExtents returns one section per heading. A heading with no text
// has no lines, so its StartLine stays 0.
func sectionExtents(body []byte, heads []docHeading, lineOffset int) []types.MarkdownSection {
	newlines := newlineOffsets(body)
	// trimmed is the end of the last non-blank byte before limit.
	// Trailing blank lines belong to no section.
	trimmed := func(limit int) int { return len(bytes.TrimRight(body[:limit], " \t\r\n")) }
	lineOf := func(end int) int {
		n, _ := slices.BinarySearch(newlines, end-1)
		return n + 1 + lineOffset
	}
	out := make([]types.MarkdownSection, len(heads))
	for i, h := range heads {
		out[i] = types.MarkdownSection{Anchor: h.anchor, Level: h.level}
		if h.start < 0 {
			continue
		}
		bodyLimit, endLimit := len(body), len(body)
		seenNext := false
		for _, n := range heads[i+1:] {
			if n.start < 0 {
				continue
			}
			if !seenNext {
				bodyLimit, seenNext = n.start, true
			}
			if n.level <= h.level {
				endLimit = n.start
				break
			}
		}
		end := trimmed(endLimit)
		sum := sha256.Sum256(body[h.start:end])
		out[i].StartLine = lineOf(h.start + 1)
		out[i].BodyEndLine = lineOf(trimmed(bodyLimit))
		out[i].EndLine = lineOf(end)
		out[i].Digest = hex.EncodeToString(sum[:])
	}
	return out
}

// headingSpan returns where h's lines start and where the text after them starts, or -1, -1
// for a heading with no text, which leaves its section's text to the section before it.
func headingSpan(h *ast.Heading, body []byte) (start, end int) {
	lines := h.Lines()
	if lines.Len() == 0 {
		return -1, -1
	}
	first, last := lines.At(0).Start, lines.At(lines.Len()-1).Stop
	start = bytes.LastIndexByte(body[:first], '\n') + 1
	end = lineEnd(body, last)
	if last > 0 && body[last-1] == '\n' {
		end = last
	}
	// A setext heading's underline is part of the heading, not its section's text.
	if next := lineEnd(body, end); end < len(body) && len(bytes.Trim(body[end:next], "=- \t\n")) == 0 &&
		len(bytes.TrimSpace(body[end:next])) > 0 {
		end = next
	}
	return start, end
}

// lineEnd is the offset just past the newline ending the line holding offset i, or the end of body.
func lineEnd(body []byte, i int) int {
	if j := bytes.IndexByte(body[i:], '\n'); j >= 0 {
		return i + j + 1
	}
	return len(body)
}

// sectionBodies maps each heading's anchor to its section's text: everything from the line
// after the heading to the next heading of any level, so a section holds none of the text
// of the sections nested under it. The key "" holds the page's text before its first
// heading. Text is trimmed, and a section with none has no entry.
func sectionBodies(body []byte, headings []docHeading) map[string]string {
	out := map[string]string{}
	put := func(anchor string, from, to int) {
		if from >= to {
			return
		}
		if text := strings.TrimSpace(string(body[from:to])); text != "" {
			out[anchor] = text
		}
	}
	anchor, from := "", 0
	for _, h := range headings {
		if h.start < 0 {
			continue
		}
		put(anchor, from, h.start)
		anchor, from = h.anchor, h.end
	}
	put(anchor, from, len(body))
	return out
}

// docRun is one `magus run` command in a fenced shell block, under the heading whose
// anchor it carries (empty before the first heading), at a 1-based line of the body.
type docRun struct {
	anchor string
	line   int
	cmd    runCommand
}

// shellFences are the fence languages whose lines are commands a reader types. An
// unlabeled or text fence may hold output as well as input, so it states no command.
var shellFences = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "shell": true, "console": true,
	"shell-session": true, "powershell": true, "pwsh": true,
}

// parseDocBody parses a markdown body once for its headings and its fenced run commands.
func parseDocBody(body []byte) ([]docHeading, []docRun) {
	root := headingMD.Parser().Parse(text.NewReader(body))
	var heads []docHeading
	var runs []docRun
	var lineStarts []int
	anchor := ""
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch t := n.(type) {
		case *ast.Heading:
			raw, ok := t.AttributeString("id")
			if !ok {
				return ast.WalkSkipChildren, nil
			}
			id, _ := raw.([]byte)
			if len(id) == 0 {
				return ast.WalkSkipChildren, nil
			}
			anchor = string(id)
			start, end := headingSpan(t, body)
			heads = append(heads, docHeading{level: t.Level, text: headingText(t, body), anchor: anchor, start: start, end: end})
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			if !shellFences[strings.ToLower(string(t.Language(body)))] {
				return ast.WalkSkipChildren, nil
			}
			for i := 0; i < t.Lines().Len(); i++ {
				seg := t.Lines().At(i)
				cmds := runCommands(string(seg.Value(body)))
				if len(cmds) == 0 {
					continue
				}
				if lineStarts == nil {
					lineStarts = newlineOffsets(body)
				}
				line, _ := slices.BinarySearch(lineStarts, seg.Start)
				for _, c := range cmds {
					runs = append(runs, docRun{anchor: anchor, line: line + 1, cmd: c})
				}
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return heads, runs
}

// newlineOffsets returns the byte offset of every newline in b, so the count of those
// before an offset is its 0-based line.
func newlineOffsets(b []byte) []int {
	var out []int
	for i, c := range b {
		if c == '\n' {
			out = append(out, i)
		}
	}
	return out
}

// runCommand is one `magus run <target> [project...]`: the target without its charms,
// and the projects named before the first flag, or "/" for --all. Past a flag a token may
// be that flag's value, so nothing after one is read as a project.
type runCommand struct {
	target   string
	projects []string
}

// shellSplit cuts a shell line at the operators that start another command.
var shellSplit = strings.NewReplacer("&&", "\n", "||", "\n", "|", "\n", ";", "\n")

// runCommands returns the `magus run` and `./magus run` commands on one shell line,
// leaving out a spell op (`go::go-test`), a --stdin target, and any command whose target
// or project is a placeholder or variable.
func runCommands(line string) []runCommand {
	line = strings.TrimPrefix(strings.TrimSpace(line), "$ ")
	var out []runCommand
	for _, seg := range strings.Split(shellSplit.Replace(line), "\n") {
		f := strings.Fields(seg)
		if i := slices.IndexFunc(f, func(s string) bool { return strings.HasPrefix(s, "#") }); i >= 0 {
			f = f[:i]
		}
		if len(f) < 3 || (f[0] != "magus" && f[0] != "./magus") || f[1] != "run" {
			continue
		}
		if c, ok := parseRunArgs(f[2:]); ok {
			out = append(out, c)
		}
	}
	return out
}

func parseRunArgs(args []string) (runCommand, bool) {
	ref := args[0]
	if strings.HasPrefix(ref, "-") || strings.Contains(ref, "::") || !shellLiteral(ref) {
		return runCommand{}, false
	}
	t, err := types.ParseTarget(ref)
	// `magus run ls` lists the selection; it is the CLI's, not a magusfile's.
	if err != nil || t.Name == "ls" {
		return runCommand{}, false
	}
	c := runCommand{target: t.Name}
	flagged := false
	for _, a := range args[1:] {
		switch {
		case a == "--":
			return c, true
		case a == "--all":
			// "/" is every project to runTargets, the resolver's own spelling.
			c.projects = []string{"/"}
			return c, true
		case strings.HasPrefix(a, "-"):
			flagged = true
		case flagged:
		case !shellLiteral(a):
			return runCommand{}, false
		default:
			c.projects = append(c.projects, path.Clean(a))
		}
	}
	return c, true
}

// shellLiteral reports whether a token is the same word after the shell expands it.
func shellLiteral(s string) bool {
	return !strings.ContainsAny(s, "<>$\"'`{}()*?[]~\\")
}

// runIndex answers which target nodes a run command selects, from the workspace root:
// the targets each project defines, keyed by project path.
type runIndex struct {
	defines map[string]map[string]bool
	paths   []string
}

func newRunIndex(projects []types.TargetGraphProject) runIndex {
	ix := runIndex{defines: make(map[string]map[string]bool, len(projects))}
	for _, p := range projects {
		names := make(map[string]bool, len(p.Nodes))
		for _, n := range p.Nodes {
			names[n.Name] = true
		}
		ix.defines[p.Path] = names
		ix.paths = append(ix.paths, p.Path)
	}
	slices.Sort(ix.paths)
	return ix
}

// resolve returns the target nodes c runs, and as "<project>:<target>" each target it
// names in a workspace project that does not define it. With no project named, a missing
// target claims nothing; a project this workspace lacks is an illustration and resolves
// to nothing.
func (ix runIndex) resolve(c runCommand) (ids, missing []string) {
	all := func() []string {
		var out []string
		for _, p := range ix.paths {
			if ix.defines[p][c.target] {
				out = append(out, targetID(p, c.target))
			}
		}
		return out
	}
	if len(c.projects) == 0 {
		if root, ok := ix.defines["."]; ok {
			if root[c.target] {
				ids = append(ids, targetID(".", c.target))
			}
			return ids, nil
		}
		return all(), nil
	}
	for _, p := range c.projects {
		if p == "/" {
			found := all()
			if len(found) == 0 {
				missing = append(missing, "/:"+c.target)
			}
			ids = append(ids, found...)
			continue
		}
		names, ok := ix.defines[p]
		switch {
		case !ok:
		case names[c.target]:
			ids = append(ids, targetID(p, c.target))
		default:
			missing = append(missing, fmt.Sprintf("%s:%s", p, c.target))
		}
	}
	return ids, missing
}

// headingText is the plain text of a heading: every text and code-span segment under it,
// concatenated, so "Run `magus build`" reads as "Run magus build" for the node label.
func headingText(h *ast.Heading, source []byte) string {
	var b strings.Builder
	_ = ast.Walk(h, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch t := n.(type) {
		case *ast.Text:
			b.Write(t.Segment.Value(source))
		case *ast.String:
			b.Write(t.Value)
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// manpageCommands indexes the manpage docs by the command they document: "magus <sub>" ->
// the <...>/manpage/magus-<sub>.md rel path, with sorted command keys for deterministic
// iteration. The manpage doc serves as the command's node for cross-referencing, so no
// separate command node kind is needed to interconnect docs with commands.
func manpageCommands(files []string) ([]string, map[string]string) {
	doc := map[string]string{}
	for _, f := range files {
		base := filepath.Base(f)
		if !hasPathSegment(f, "manpage") || !strings.HasPrefix(base, "magus-") || !strings.HasSuffix(base, ".md") {
			continue
		}
		sub := strings.TrimSuffix(strings.TrimPrefix(base, "magus-"), ".md")
		if sub == "" {
			continue
		}
		doc["magus "+sub] = f
	}
	cmds := make([]string, 0, len(doc))
	for c := range doc {
		cmds = append(cmds, c)
	}
	slices.Sort(cmds)
	return cmds, doc
}

// diagnosticFromPath returns the diagnostic code a page named MGSxxxx.md documents. The
// match is on the FILENAME, directory-agnostic: a code page documents its code wherever the
// docs tree puts it, so a docs reorg cannot silently sever the edge. The call site gates on
// the code being registered, so a stray MGSxxxx.md for an unknown code links nothing.
func diagnosticFromPath(rel string) (string, bool) {
	stem := strings.TrimSuffix(filepath.Base(rel), ".md")
	if mgsExactRe.MatchString(stem) {
		return stem, true
	}
	return "", false
}

// spellFromPath returns the spell a <...>/spells/<name>.md page documents, anchored on a
// "spells" path SEGMENT (not a fixed prefix) so it survives a docs reorg, and validated
// against the known spell set so a non-spell page under a spells dir links nothing.
func spellFromPath(rel string, known map[string]bool) (string, bool) {
	if !hasPathSegment(rel, "spells") {
		return "", false
	}
	if stem, ok := entityStem(rel); ok && known[stem] {
		return stem, true
	}
	return "", false
}

// moduleFromPath returns the module a <...>/buzz/<name>.md page documents, anchored on a
// "buzz" path segment so it survives a reorg (docs/buzz/modules -> docs/reference/buzz).
func moduleFromPath(rel string) (string, bool) {
	if !hasPathSegment(rel, "buzz") {
		return "", false
	}
	return entityStem(rel)
}

// entityStem returns a page's basename stem, rejecting section landing pages (index/README)
// that name a section rather than an entity.
func entityStem(rel string) (string, bool) {
	if !strings.HasSuffix(rel, ".md") {
		return "", false
	}
	stem := strings.TrimSuffix(filepath.Base(rel), ".md")
	switch strings.ToLower(stem) {
	case "readme", "index":
		return "", false
	}
	return stem, true
}

// hasPathSegment reports whether rel contains seg as a full slash-delimited path segment,
// so a match anchors on a meaningful directory ("spells", "buzz") without hardcoding the
// full prefix that a docs reorg would break.
func hasPathSegment(rel, seg string) bool {
	for _, p := range strings.Split(filepath.ToSlash(rel), "/") {
		if p == seg {
			return true
		}
	}
	return false
}

// resolveDocLink resolves a markdown link target (relative to the linking doc) to
// a scanned doc's rel path, dropping anchors, external URLs, and non-doc targets.
func resolveDocLink(fromRel, link string, scanned map[string]bool) (string, bool) {
	if link == "" || strings.HasPrefix(link, "#") || strings.Contains(link, "://") {
		return "", false
	}
	if i := strings.IndexByte(link, '#'); i >= 0 {
		link = link[:i]
	}
	if !strings.HasSuffix(link, ".md") {
		return "", false
	}
	target := filepath.ToSlash(filepath.Clean(filepath.Join(filepath.Dir(fromRel), link)))
	if scanned[target] {
		return target, true
	}
	return "", false
}

// findDocFiles returns every authored markdown path (rel to root), sorted, by walking
// the whole workspace. Skipped: the build and dependency dirs skipDocWalkDir names,
// any secondary checkout, MAGUS.md at any level, and anything the VCS ignores.
// Generated markdown is NOT skipped wholesale: a generated page under a tracked path
// is ingested and self-labeled by its producing target's `produces` edge (see
// assembleIO); only true build-output dirs and the fixpoint file below are dropped.
//
// The ignore filter is what keeps this reproducible, and it was missing. The walk
// descends into hidden dirs on purpose (.claude/skills holds SKILL.md agent files,
// .github holds templates), which also swept up the INSTALLED agent skills that
// `magus agent install` writes into .agents/, .opencode/, and .claude/, untracked
// renderings of internal/agent/skills/. The committed graph then carried whichever
// provider trees the last person to regenerate it happened to have installed, so the
// drift gate failed for everyone else and a clean CI checkout could never reproduce
// it. .gitignore already declared all three as generated; nothing consulted it.
//
// Ignored, not untracked, and the distinction is load-bearing: a doc being written
// but not yet committed is untracked too, and dropping it would make the graph go
// blind to new work. The ignore rules are the written-down statement of which is
// which. A backend with no ignore support filters nothing and behaves as before.
//
// MAGUS.md is the one exclusion by name. It is a generated catalog (rendered by
// `magus describe graph -o markdown`) whose body carries live node/edge counts, so its
// doc node would emit body-derived edges (MGS codes, backticked spell names, markdown
// links). Ingesting it makes it both an input and an output: regenerating the counts
// changes the body, which changes the edge count, which changes the counts: no
// single-pass fixpoint. Everything in MAGUS.md is already a first-class node, so
// excluding it loses nothing.
func findDocFiles(root, notesPath string) []string { return WalkTree(root).docFiles(notesPath) }

// docFiles is findDocFiles over the walk. The walk never skips its root, which matters
// because the workspace being indexed is often a secondary checkout (a git worktree, hg
// share, or jj workspace) that skipDocWalkDir's guard would otherwise skip whole; the guard
// applies only to checkouts found BELOW the root.
func (w *TreeWalk) docFiles(notesPath string) []string {
	// The workspace's declared notes store is markdown, but it is NOT documentation: a
	// note is human-authored knowledge anchored to graph entities, and indexing it here
	// would give it a kind:doc node and collapse the distinction the store exists to
	// draw. Excluded by DECLARED path rather than by name, so a workspace that declares
	// nothing keeps indexing a directory that merely happens to be called notes.
	var notesPrefix string
	if p := strings.TrimSpace(notesPath); p != "" && !filepath.IsAbs(p) {
		rel := filepath.ToSlash(filepath.Clean(p))
		if rel == "." {
			return nil // the notes store is the whole workspace, so nothing in it is a doc
		}
		notesPrefix = rel + "/"
	}
	return w.scan(walkDocs, func(f treeFile) bool {
		if notesPrefix != "" && strings.HasPrefix(f.rel, notesPrefix) {
			return false
		}
		return strings.HasSuffix(f.rel, ".md") && path.Base(f.rel) != "MAGUS.md"
	})
}

// dropVCSIgnored removes the paths the workspace's VCS ignores. One batched query
// after the walk rather than a check per directory: the answer is identical, and a
// subprocess per directory would cost more than the walk it is pruning.
//
// Every failure mode returns files unchanged. A workspace with no VCS, a backend
// without ignore support, or a git invocation that errors all mean "no answer", and
// the safe reading of no answer is to index what was found, the previous behavior.
// Silently dropping docs because git was unavailable would be far worse than
// carrying a few extra nodes.
func dropVCSIgnored(root string, files []string) []string {
	if len(files) == 0 {
		return files
	}
	res, err := vcs.Resolve(context.Background(), root, "", types.VCSOptions{})
	if err != nil || res.VCS == nil {
		return files
	}
	ignored, err := res.VCS.IgnoredFiles(context.Background(), root, files)
	if err != nil || len(ignored) == 0 {
		return files
	}
	drop := make(map[string]struct{}, len(ignored))
	for _, p := range ignored {
		drop[filepath.ToSlash(p)] = struct{}{}
	}
	kept := files[:0:0]
	for _, f := range files {
		if _, skip := drop[f]; !skip {
			kept = append(kept, f)
		}
	}
	return kept
}

// skipDocWalkDir reports whether the doc walk should not descend into dir. Unlike
// project.IsIgnoreDir (which skips ALL dot-dirs), the doc walk DOES descend into
// meaningful hidden dirs (.claude/skills holds SKILL.md agent files, .github holds
// templates) and skips only genuine noise: VCS internals, the magus cache, build and
// dependency trees, and any secondary checkout of the same repo (a git worktree, hg
// share, or jj workspace) whose files would otherwise be indexed twice.
func skipDocWalkDir(path, name string) bool {
	return skipDocWalkName(name) || vcs.IsSecondaryCheckout(path)
}

// skipDocWalkName is the half of skipDocWalkDir a directory's name decides.
func skipDocWalkName(name string) bool {
	switch name {
	case ".git", ".magus", "node_modules", "vendor", "gen", "target", "dist":
		return true
	}
	return false
}

// roleFromRel classifies a markdown file by what it IS, from cross-ecosystem filename
// conventions, never magus-specific names, so the same rule is meaningful in any repo.
// Anything without a recognized convention is a plain "doc".
func roleFromRel(rel string) string {
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(rel), ".md"))
	switch stem {
	case "readme":
		return "readme"
	case "agents", "claude":
		return "agent"
	case "skill":
		return "skill"
	case "changelog":
		return "changelog"
	case "contributing":
		return "contributing"
	// Both spellings on purpose: the value is a FILENAME off disk, and a repo may ship either.
	case "license", "licence":
		return "license"
	default:
		return "doc"
	}
}

// sectionFromRel returns a doc's top-level section under a docs/ tree (docs/guides/mcp.md
// -> "guides"), so a page is queryable by where it lives without hand-tagging. Empty for
// docs outside docs/ and for top-level docs (docs/glossary.md) that name no section.
func sectionFromRel(rel string) string {
	const prefix = "docs/"
	if !strings.HasPrefix(rel, prefix) {
		return ""
	}
	rest := rel[len(prefix):]
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[:i]
	}
	return ""
}

// uniqSortedStrings returns the sorted unique values of xs.
func uniqSortedStrings(xs []string) []string {
	slices.Sort(xs)
	return slices.Compact(xs)
}

func knownDiagnosticCodes() map[string]bool {
	known := make(map[string]bool)
	for _, c := range types.AllDiagnosticCodes() {
		known[string(c)] = true
	}
	return known
}

// The kinds of name a doc cites that the workspace can answer for.
const (
	refPath      = "path"
	refCommand   = "command"
	refCode      = "code"
	refConfigKey = "config-key"
	// refUnjudged is the one ref a docs shard built with no command tree records,
	// in place of calling every command it cites unknown.
	refUnjudged = "unjudged"
)

const unjudgedCommands = "commands not judged: this open had no command tree"

// unknownRef is one cited name that does not exist, at a 1-based file line, with
// the closest real name when one is close enough.
type unknownRef struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Line    int    `json:"line"`
	Nearest string `json:"nearest,omitempty"`
}

// docSpan is one inline code span, or one line of a shell fence.
type docSpan struct {
	text  string
	line  int
	shell bool
}

// docSpans returns the code a markdown body shows, at 1-based lines of the body.
func docSpans(body []byte) []docSpan {
	newlines := newlineOffsets(body)
	lineAt := func(offset int) int {
		n, _ := slices.BinarySearch(newlines, offset)
		return n + 1
	}
	var out []docSpan
	_ = ast.Walk(headingMD.Parser().Parse(text.NewReader(body)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch t := n.(type) {
		case *ast.CodeSpan:
			var b strings.Builder
			start := -1
			for c := t.FirstChild(); c != nil; c = c.NextSibling() {
				if seg, ok := c.(*ast.Text); ok {
					if start < 0 {
						start = seg.Segment.Start
					}
					b.Write(seg.Segment.Value(body))
				}
			}
			if start >= 0 {
				out = append(out, docSpan{text: strings.TrimSpace(strings.ReplaceAll(b.String(), "\n", " ")), line: lineAt(start)})
			}
			return ast.WalkSkipChildren, nil
		case *ast.FencedCodeBlock:
			if shellFences[strings.ToLower(string(t.Language(body)))] {
				for i := 0; i < t.Lines().Len(); i++ {
					seg := t.Lines().At(i)
					out = append(out, docSpan{text: strings.TrimSpace(string(seg.Value(body))), line: lineAt(seg.Start), shell: true})
				}
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	}) // the walker above never returns an error
	return out
}

// refIndex gathers the unknown references of every scanned doc. Path claims wait
// for record, which asks the VCS about all of them at once.
type refIndex struct {
	tree  *TreeWalk
	found map[int][]unknownRef
	// paths holds, per path claim, the root-relative spellings it may name.
	paths []pathClaim
	known map[string]bool
	// codes is every registered diagnostic code, sorted once for suggestions.
	codes []string
	cli   types.CommandTree
	// unjudged is set once a page cites a command and there is no cli to judge it.
	unjudged bool
	held     func() heldTree
	claims   []docClaim
}

// recordSymbolClaims writes each symbol claim onto its doc or section node. A
// domain build holds no symbol index, so the claim waits unjudged.
func recordSymbolClaims(nodes []types.KnowledgeNode, claims []docClaim) {
	at := make(map[string]int, len(nodes))
	for i, n := range nodes {
		at[n.ID] = i
	}
	count := map[string]int{}
	seen := map[[3]string]bool{}
	for _, c := range claims {
		i, ok := at[c.From]
		if !ok || len(c.Symbol) == 0 {
			continue
		}
		symbol := strings.Join(c.Symbol, ".")
		k := [3]string{c.From, c.Path, symbol}
		if seen[k] {
			continue
		}
		seen[k] = true
		if nodes[i].Attrs == nil {
			nodes[i].Attrs = map[string]string{}
		}
		nodes[i].Attrs[attrClaim+strconv.Itoa(count[c.From])] = encodeClaim(symbolClaim{Path: c.Path, Symbol: symbol, Line: c.Line})
		count[c.From]++
	}
}

// citeBases are the directories a span's path may be relative to: the root, the
// page's own directory, and the page's top directory.
func citeBases(rel string) []string {
	top, _, nested := strings.Cut(rel, "/")
	bases := []string{".", path.Dir(rel)}
	if nested {
		bases = append(bases, top)
	}
	return slices.Compact(bases)
}

// citedPath returns the path a code span names, without its anchor, line range or
// target. ok is false for a span that is not one path.
func citedPath(span string) (string, bool) {
	if !strings.Contains(span, "/") || strings.ContainsAny(span, " \t<>{}$*?|()[]\"'=,\\…") ||
		strings.Contains(span, "://") || strings.Contains(span, "::") || strings.Contains(span, "...") ||
		strings.ContainsAny(span[:1], "/~-@:#+") || strings.HasPrefix(span, "..") {
		return "", false
	}
	name, _, _ := strings.Cut(span, "#")
	// What follows a colon is a line range or a target, not the path.
	name, _, _ = strings.Cut(name, ":")
	return name, true
}

// claim returns the held path a span names, and the symbol names after it. After
// a file, any dotted identifiers are a symbol. After a directory only a capitalized
// name is: a lowercase one reads as a file extension.
func (ix *refIndex) claim(rel, span string) (held string, symbol []string, ok bool) {
	name, ok := citedPath(span)
	if !ok {
		return "", nil, false
	}
	clean := path.Clean(strings.TrimSuffix(name, "/"))
	if clean == "." || clean == ".." {
		return "", nil, false
	}
	tree := ix.held()
	bases := citeBases(rel)
	for _, base := range bases {
		if full := path.Join(base, clean); tree.all[full] {
			return full, nil, true
		}
	}
	dir, last := path.Split(clean)
	parts := strings.Split(last, ".")
	for _, base := range bases {
		for i := len(parts) - 1; i >= 1; i-- {
			prefix := path.Join(base, dir, strings.Join(parts[:i], "."))
			if !tree.all[prefix] || !allIdentifiers(parts[i:]) {
				continue
			}
			if tree.dirs[prefix] && !symbolSuffixRe.MatchString(name) {
				continue
			}
			return prefix, parts[i:], true
		}
	}
	return "", nil, false
}

// heldTree is every file the walk holds that the VCS does not ignore, and every
// directory above one. A citation is judged by it and never by the disk, so the
// shard depends only on the walk its stamp folds.
type heldTree struct {
	paths []string // sorted
	all   map[string]bool
	dirs  map[string]bool
}

type pathClaim struct {
	node  int
	ref   unknownRef
	forms []string
}

func newRefIndex(w *TreeWalk, known map[string]bool, cli types.CommandTree) *refIndex {
	return &refIndex{tree: w, found: map[int][]unknownRef{}, known: known, codes: slices.Sorted(maps.Keys(known)), cli: cli,
		held: sync.OnceValue(func() heldTree {
			h := heldTree{all: map[string]bool{}, dirs: map[string]bool{}}
			for _, f := range w.scan(walkAll, func(treeFile) bool { return true }) {
				h.all[f] = true
				for p := path.Dir(f); p != "." && !h.dirs[p]; p = path.Dir(p) {
					h.all[p], h.dirs[p] = true, true
				}
			}
			h.paths = slices.Sorted(maps.Keys(h.all))
			return h
		})}
}

// collect records the names the doc at rel cites that do not exist. node is the
// index of its doc node.
func (ix *refIndex) collect(node int, rel, content string, body []byte, bodyLine int, from func(line int) string) {
	seen := map[unknownRef]bool{}
	add := func(r unknownRef) {
		if !seen[r] {
			seen[r] = true
			ix.found[node] = append(ix.found[node], r)
		}
	}
	for i, line := range strings.Split(content, "\n") {
		for _, code := range mgsRe.FindAllString(line, -1) {
			if !ix.known[code] {
				add(unknownRef{Kind: refCode, Name: code, Line: i + 1, Nearest: hint.Nearest(code, ix.codes)})
			}
		}
	}
	for _, sp := range docSpans(body) {
		line := bodyLine + sp.line
		cmds := ix.unknownCommands(sp)
		if ix.cli.Name == "" && len(cmds) > 0 {
			cmds = nil
			if !ix.unjudged {
				ix.unjudged = true
				cmds = []unknownRef{{Kind: refUnjudged, Name: unjudgedCommands}}
			}
		}
		for _, c := range cmds {
			c.Line = line
			add(c)
		}
		if sp.shell {
			continue
		}
		if key, nearest, ok := unknownConfigKey(sp.text); ok {
			add(unknownRef{Kind: refConfigKey, Name: key, Line: line, Nearest: nearest})
		}
		if held, symbol, ok := ix.claim(rel, sp.text); ok {
			ix.claims = append(ix.claims, docClaim{From: from(line), Doc: rel, Line: line, Path: held, Symbol: symbol})
			continue
		}
		if name, forms := ix.missingPath(rel, sp.text); len(forms) > 0 {
			ix.paths = append(ix.paths, pathClaim{node: node, ref: unknownRef{Kind: refPath, Name: name, Line: line}, forms: forms})
		}
	}
}

// record writes each node's unknown references onto its attrs and returns the
// symbol claims behind them. A path the VCS ignores is build output a fresh checkout
// lacks, so it claims nothing.
func (ix *refIndex) record(nodes []types.KnowledgeNode) []docClaim {
	var forms []string
	for _, c := range ix.paths {
		forms = append(forms, c.forms...)
	}
	slices.Sort(forms)
	forms = slices.Compact(forms)
	kept := map[string]bool{}
	for _, f := range ix.tree.dropIgnored(slices.Clone(forms)) {
		kept[f] = true
	}
	for _, c := range ix.paths {
		if slices.ContainsFunc(c.forms, func(f string) bool { return !kept[f] }) {
			continue
		}
		c.ref.Nearest = nearestPath(c.ref.Name, ix.held().paths)
		ix.found[c.node] = append(ix.found[c.node], c.ref)
	}
	for i, refs := range ix.found {
		slices.SortFunc(refs, func(a, b unknownRef) int {
			return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
		})
		for n, r := range refs {
			nodes[i].Attrs[attrUnknownRef+strconv.Itoa(n)] = encodeRef(r)
		}
	}
	recordSymbolClaims(nodes, ix.claims)
	return ix.claims
}

// encodeRef gives up the suggested name before the graph would cut the record.
func encodeRef(r unknownRef) string {
	raw, _ := codecjson.Marshal(r) // strings and an int always marshal
	if len(raw) > maxLabelLen {
		r.Nearest = ""
		raw, _ = codecjson.Marshal(r) // strings and an int always marshal
	}
	return string(raw)
}

// symbolSuffixRe matches a package directory followed by one of its exported
// names, as in "internal/hint.Nearest".
var symbolSuffixRe = regexp.MustCompile(`^(.*/[a-z0-9_]+)\.[A-Z]\w*(\.\w+)*$`)

// missingPath returns a cited path nothing holds, and the spellings tried. Its
// first segment must be a real directory, so example paths claim nothing.
// Beside the doc only a file name claims, as import specifiers look like dirs.
func (ix *refIndex) missingPath(rel, span string) (string, []string) {
	name, ok := citedPath(span)
	if !ok {
		return "", nil
	}
	if m := symbolSuffixRe.FindStringSubmatch(name); m != nil {
		name = m[1]
	}
	name = strings.TrimSuffix(name, "/")
	clean := path.Clean(name)
	if name == "" || clean == "." || clean == ".." {
		return "", nil
	}
	held := ix.held()
	first, _, _ := strings.Cut(clean, "/")
	var forms []string
	for _, base := range citeBases(rel) {
		full := path.Join(base, clean)
		if held.all[full] {
			return "", nil
		}
		if held.dirs[path.Join(base, first)] && (base == "." || path.Ext(clean) != "") {
			forms = append(forms, full)
		}
	}
	return name, forms
}

// nearestPath prefers a path with the same base name, since a moved file keeps it.
func nearestPath(name string, candidates []string) string {
	base := path.Base(name)
	best, bestDist := "", 0
	for _, c := range candidates {
		if path.Base(c) != base {
			continue
		}
		if d := hint.Distance(name, c); best == "" || d < bestDist {
			best, bestDist = c, d
		}
	}
	return cmp.Or(best, hint.Nearest(name, candidates))
}

var (
	// commandWordRe is a word that can only be a subcommand, never a placeholder,
	// path or value.
	commandWordRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	// closedGroupRe matches a usage line that enumerates its subcommands, so a
	// word outside them is no free positional.
	closedGroupRe = regexp.MustCompile(`<[^<>]*\|[^<>]*>`)
)

// unknownCommands returns the `magus <cmd>` calls ix.cli lacks. Unlike the
// guard's resolver it stops at any word it cannot be sure of, since prose holds
// placeholders.
func (ix *refIndex) unknownCommands(sp docSpan) []unknownRef {
	line := strings.TrimPrefix(sp.text, "$ ")
	segments := []string{line}
	if sp.shell {
		segments = strings.Split(shellSplit.Replace(line), "\n")
	}
	var out []unknownRef
	for _, seg := range segments {
		f := strings.Fields(seg)
		if len(f) < 2 || (f[0] != "magus" && f[0] != "./magus") {
			continue
		}
		level := ix.cli.Children
		var path []string
		var parent types.CommandTree
		for i := 1; i < len(f); i++ {
			w := f[i]
			if len(path) == 0 && strings.HasPrefix(w, "-") {
				if ix.takesValue(w) {
					i++
				}
				continue
			}
			if !commandWordRe.MatchString(w) {
				break
			}
			at := slices.IndexFunc(level, func(c types.CommandTree) bool { return c.Name == w })
			if at < 0 {
				if len(path) > 0 && !closedGroupRe.MatchString(parent.Usage) {
					break
				}
				names := make([]string, len(level))
				for j, c := range level {
					names[j] = c.Name
				}
				r := unknownRef{Kind: refCommand, Name: strings.Join(append([]string{"magus"}, append(path, w)...), " ")}
				if near := hint.Nearest(w, names); near != "" {
					r.Nearest = strings.Join(append([]string{"magus"}, append(path, near)...), " ")
				}
				out = append(out, r)
				break
			}
			parent = level[at]
			path = append(path, w)
			level = parent.Children
			if len(level) == 0 {
				break
			}
		}
	}
	return out
}

// takesValue reports whether the global flag word w consumes the next word.
func (ix *refIndex) takesValue(w string) bool {
	name := strings.TrimLeft(w, "-")
	return slices.ContainsFunc(ix.cli.Flags, func(f types.CommandFlag) bool {
		return f.Name == name && f.TakesValue
	})
}

// configKeys is every key config.Spec lists, sorted, for suggestions.
var configKeys = sync.OnceValue(config.KnownKeys)

// configDecodes reports whether magus.yaml may nest the keys of path. It runs
// loading's strict decode, so docs and loader agree. A key under a map, a list
// or a self-decoding value passes.
func configDecodes(path []string) bool {
	var doc strings.Builder
	for i, p := range path {
		fmt.Fprintf(&doc, "%s%s:\n", strings.Repeat("  ", i), p)
	}
	dec := yaml.NewDecoder(strings.NewReader(doc.String()))
	dec.KnownFields(true)
	var cfg config.Config
	var terr *yaml.TypeError
	if err := dec.Decode(&cfg); !errors.As(err, &terr) {
		return true
	}
	return !slices.ContainsFunc(terr.Errors, func(issue string) bool {
		_, msg, _ := strings.Cut(issue, ": ")
		into, isMap := strings.CutPrefix(msg, "cannot unmarshal !!map into ")
		return strings.Contains(msg, " not found in type ") || isMap && !strings.HasPrefix(into, "[]")
	})
}

var (
	configKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)+$`)
	// fileExtensions are the endings that make a dotted word a file name.
	fileExtensions = map[string]bool{
		"buzz": true, "db": true, "go": true, "js": true, "json": true, "jsonl": true,
		"lock": true, "log": true, "md": true, "mod": true, "pid": true, "sh": true,
		"sock": true, "sum": true, "token": true, "toml": true, "ts": true, "txt": true, "yaml": true, "yml": true,
	}
)

// unknownConfigKey reports the config key span names when no such key exists. A
// dotted word is a claim only when its first part is a top-level key.
func unknownConfigKey(span string) (key, nearest string, unknown bool) {
	key, _, _ = strings.Cut(span, "=")
	key, _, _ = strings.Cut(key, ": ")
	if !configKeyRe.MatchString(key) || fileExtensions[key[strings.LastIndexByte(key, '.')+1:]] {
		return "", "", false
	}
	parts := strings.Split(key, ".")
	if !configDecodes(parts[:1]) || configDecodes(parts) {
		return "", "", false
	}
	return key, hint.Nearest(key, configKeys()), true
}
