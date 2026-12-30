package edit

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/egladman/magus/types"
)

// Creation writes a new file at Path holding Content. Mode is
// regular when empty.
type Creation struct {
	Path, Content string
	Mode          types.FileMode
}

// Expansion is what [Expand] made of a list of changes: the
// request to resolve, the changes the tree already holds, and
// the changes it refused. Kept are the files a recursive removal
// leaves in place, each with why.
type Expansion struct {
	Sites       []Site
	Creates     []Creation
	Removes     []string
	RemovesDirs []string
	Moves       []types.Move
	Kept        []types.Refusal
	Already     []types.SpliceChange
	Refused     []types.Refusal
}

// CommittedFile reads a workspace-relative path as the committed
// revision holds it. Any error, an absent path included, means
// the revision holds none of its text.
type CommittedFile func(rel string) (string, error)

// Tree is what version control knows of the workspace. The zero
// Tree is a workspace outside version control.
type Tree struct {
	// Committed is nil outside version control.
	Committed CommittedFile
	// Tracked lists the workspace-relative files version control
	// tracks under dir.
	Tracked func(dir string) ([]string, error)
	// Removable says why rel may not be removed, or "" when it may.
	Removable func(rel string) string
}

// Expand reads each file once to build a [Request] without writing.
// Old inside new is skipped, so `a -> ab` applies once.
// Absent deletions and unmatched patterns are Already only if the
// tree's committed revision proves a prior match. A change that
// would apply again is refused.
func Expand(ctx context.Context, root string, changes []types.SpliceChange, tree Tree) Expansion {
	x := expander{root: root, files: map[string]readResult{}, tree: tree}
	if len(changes) == 0 {
		x.refuse(types.SpliceChange{}, "nothing to edit")
	}
	// Index moves first so replacements at either endpoint share one
	// source snapshot, regardless of the order the caller chose.
	for i := range changes {
		if changes[i].Kind == types.ChangeMove {
			x.move(changes[i])
		}
	}
	for i, c := range changes {
		if err := ctx.Err(); err != nil {
			return Expansion{Refused: []types.Refusal{{Path: c.Path, Reason: err.Error()}}}
		}
		x.current = i
		x.expand(c)
	}
	// Convergence over a partly refused plan would judge output
	// the plan never writes.
	if len(x.out.Refused) == 0 {
		x.converge(ctx, changes)
	}
	if err := ctx.Err(); err != nil {
		return Expansion{Refused: []types.Refusal{{Reason: err.Error()}}}
	}
	return x.out
}

type readResult struct {
	body   []byte
	reason string
}

type committedRead struct {
	text string
	err  error
}

type expander struct {
	root  string
	files map[string]readResult
	tree  Tree
	heads map[string]committedRead
	out   Expansion

	// Each move maps both endpoints to its original file.
	sources map[string]string

	// spans and owners run parallel to out.Sites: each site's byte
	// offsets, and the index of the change that made it.
	spans   []span
	owners  []int
	current int

	// lines and texts hold one line index and one string copy per
	// path, so a plan of many changes to a file builds each once.
	lines map[string]lineOffsets
	texts map[string]string
}

func (x *expander) lineIndex(rel string, body []byte) lineOffsets {
	lines, ok := x.lines[rel]
	if !ok {
		if x.lines == nil {
			x.lines = map[string]lineOffsets{}
		}
		lines = indexLines(body)
		x.lines[rel] = lines
	}
	return lines
}

func (x *expander) text(rel string, body []byte) string {
	text, ok := x.texts[rel]
	if !ok {
		if x.texts == nil {
			x.texts = map[string]string{}
		}
		text = string(body)
		x.texts[rel] = text
	}
	return text
}

func (x *expander) refuse(c types.SpliceChange, reason string) {
	x.out.Refused = append(x.out.Refused, types.Refusal{Path: c.Path, Reason: reason})
}

func (x *expander) already(c types.SpliceChange) { x.out.Already = append(x.out.Already, c) }

func (x *expander) read(rel string) readResult {
	r, ok := x.files[rel]
	if !ok {
		body, _, reason := readRegular(x.root, rel)
		r = readResult{body: body, reason: reason}
		x.files[rel] = r
	}
	return r
}

func (x *expander) readCommitted(rel string) (string, error) {
	r, ok := x.heads[rel]
	if !ok {
		r.text, r.err = x.tree.Committed(rel)
		if x.heads == nil {
			x.heads = map[string]committedRead{}
		}
		x.heads[rel] = r
	}
	return r.text, r.err
}

func (x *expander) site(rel string, body []byte, start, end int, repl string) {
	lines := x.lineIndex(rel, body)
	x.out.Sites = append(x.out.Sites, Site{
		Path:  rel,
		Start: lines.position(start),
		End:   lines.position(end),
		Old:   string(body[start:end]),
		New:   repl,
	})
	x.spans = append(x.spans, span{start: start, end: end, repl: repl})
	x.owners = append(x.owners, x.current)
}

// unrendered refuses a change whose template nothing rendered: this
// package plans text and knows no encodings.
const unrendered = "carries a template this planner cannot render; plan it with splice\\plan"

// absentFromBoth opens the refusal of a file holding neither old nor
// new, which a replacement across files skips.
const absentFromBoth = "not found; the file holds neither old nor new"

func templated(c types.SpliceChange) bool { return len(c.Template.Strings) > 0 }

// expand dispatches c on its kind. A kind not built yet refuses in
// its own file, naming what to plan in its place.
func (x *expander) expand(c types.SpliceChange) {
	switch c.Kind {
	case types.ChangeMove:
		// The first pass already indexed this move.
		return
	case types.ChangeRename:
		x.refuse(c, "plan symbol renames with splice\\plan so the workspace verifies each occurrence")
		return
	case types.ChangeCreate:
		x.atPath(c, x.planCreate)
		return
	case types.ChangeReplace:
		if len(c.Paths) > 0 {
			x.replaceAcross(c)
			return
		}
		x.atPath(c, x.planReplace)
		return
	case types.ChangeRemove:
		x.atPath(c, x.planRemove)
		return
	case types.ChangeFix:
		x.refuse(c, "a fix requires read policy checks in splice\\plan")
		return
	case types.ChangePatch:
		x.patch(c)
		return
	case types.ChangeJSONPatch:
		x.jsonPatch(c)
		return
	}
	x.refuse(c, fmt.Sprintf("%q is not a change kind; build the change with a splice constructor", string(c.Kind)))
}

// atPath runs plan on c with its path cleaned, or refuses a path
// that leaves the workspace.
func (x *expander) atPath(c types.SpliceChange, plan func(types.SpliceChange)) {
	rel, ok := localPath(c.Path)
	if !ok {
		x.refuse(c, notLocal)
		return
	}
	c.Path = rel
	if x.sources[rel] != "" && c.Kind != types.ChangeReplace {
		x.refuse(c, "cannot create or remove an endpoint of a move")
		return
	}
	plan(c)
}

func (x *expander) planCreate(c types.SpliceChange) {
	switch {
	case c.Old != "" || c.Count != "" || c.Syntax != "":
		x.refuse(c, "a creation carries no old text, count or syntax; drop them, or plan a replacement")
	case templated(c):
		x.refuse(c, unrendered)
	case c.Mode == types.FileExecutable:
		x.createExecutable(c)
	case c.Mode != "" && c.Mode != types.FileRegular:
		x.refuse(c, fmt.Sprintf("mode %q is neither regular nor executable; leave it unset", string(c.Mode)))
	default:
		x.create(c)
	}
}

func (x *expander) planReplace(c types.SpliceChange) {
	c.Path = cmp.Or(x.sources[c.Path], c.Path)
	regex := c.Syntax == types.MatchRegex
	switch {
	case c.Count != types.ReplaceOnce && c.Count != types.ReplaceEvery:
		x.refuse(c, fmt.Sprintf("count %q is neither once nor every; build the change with splice\\replace", string(c.Count)))
		return
	case c.Syntax != types.MatchLiteral && !regex:
		x.refuse(c, fmt.Sprintf("syntax %q is neither literal nor regex; build the change with splice\\replace", string(c.Syntax)))
		return
	case templated(c):
		x.refuse(c, unrendered)
		return
	case c.Old == "":
		x.refuse(c, "old is empty: name the text to replace; a new file is a creation")
		return
	case !regex && c.Old == c.New:
		x.refuse(c, "old and new are the same text, so the change changes nothing")
		return
	}
	r := x.read(c.Path)
	switch {
	case r.reason == noSuchFile:
		x.refuse(c, "no such file; a new file is a creation")
	case r.reason != "":
		x.refuse(c, r.reason)
	case regex:
		x.regex(c, r.body)
	default:
		x.literal(c, r.body)
	}
}

func (x *expander) planRemove(c types.SpliceChange) {
	switch {
	case c.Old != "" || c.New != "" || c.Count != "" || c.Syntax != "" || templated(c):
		x.refuse(c, "a removal carries only its path and options; drop old, new, count and syntax")
	case c.Recursive:
		x.removeRecursive(c)
	default:
		x.remove(c)
	}
}

func (x *expander) create(c types.SpliceChange) {
	r := x.read(c.Path)
	switch {
	case r.reason == noSuchFile:
		x.out.Creates = append(x.out.Creates, Creation{Path: c.Path, Content: c.New, Mode: c.Mode})
	case r.reason != "":
		x.refuse(c, r.reason)
	case string(r.body) == c.New:
		x.already(c)
	default:
		x.refuse(c, "exists and holds other content; change it with old and new, or remove it first")
	}
}

func (x *expander) remove(c types.SpliceChange) {
	switch r := x.read(c.Path); r.reason {
	case noSuchFile:
		x.removeAbsent(c)
	case "":
		x.out.Removes = append(x.out.Removes, c.Path)
	default:
		x.removeOther(c, r.reason)
	}
}

func (x *expander) literal(c types.SpliceChange, body []byte) {
	content := x.text(c.Path, body)
	olds := occurrences(content, c.Old)
	if strings.Contains(c.New, c.Old) {
		// Old inside an applied New is not Old: without this, replacing
		// "a" with "ab" grows the file on every rerun.
		olds = outside(olds, len(c.Old), occurrences(content, c.New), len(c.New))
	}
	switch {
	case len(olds) == 0:
		x.absent(c, content)
	case c.Count == types.ReplaceOnce && len(olds) > 1:
		x.ambiguous(c, body, olds, "old occurs", ambiguousFix(content, c, len(olds)))
	default:
		for _, at := range olds {
			x.site(c.Path, body, at, at+len(c.Old), c.New)
		}
	}
}

// absent places a literal change whose old text the file does not
// hold: applied already, or a miss whose fix the refusal names.
func (x *expander) absent(c types.SpliceChange, content string) {
	if c.New == "" {
		x.unproven(c, func(committed string) int {
			return strings.Count(committed, c.Old)
		},
			"old is absent", "this deletion", fmt.Sprintf("name a line that stays, in old and in new, such as "+
				"old \"<line that stays>\\n\" + %q and new \"<line that stays>\\n\"", c.Old))
		return
	}
	news := strings.Count(content, c.New)
	switch {
	case news == 1, c.Count == types.ReplaceEvery && news > 1:
		x.already(c)
	case news > 1:
		x.refuse(c, fmt.Sprintf("old is absent and new occurs %d times, so whether "+
			"this change was applied cannot be told: %s", news, absentFix(c)))
	default:
		r := types.Refusal{Path: c.Path, Reason: absentFromBoth}
		if line, text, ok := nearest(content, c.Old); ok {
			r.Line, r.Column = line, 1
			r.Reason += fmt.Sprintf("; the nearest text is line %d: %q", line, text)
		}
		x.out.Refused = append(x.out.Refused, r)
	}
}

// trimmed drops the whole lines old and new share at their start and
// end, which is the change without its padding. ok is false when
// nothing was shared, or when nothing is left of old.
func trimmed(old, new string) (shortOld, shortNew string, ok bool) {
	o, n := strings.SplitAfter(old, "\n"), strings.SplitAfter(new, "\n")
	head := 0
	for head < len(o) && head < len(n) && o[head] == n[head] {
		head++
	}
	tail := 0
	for tail < len(o)-head && tail < len(n)-head && o[len(o)-1-tail] == n[len(n)-1-tail] {
		tail++
	}
	if head+tail == 0 || head+tail == len(o) {
		return "", "", false
	}
	return strings.Join(o[head:len(o)-tail], ""), strings.Join(n[head:len(n)-tail], ""), true
}

// ambiguousFix names the call that changes every one of the sites:
// the trimmed pair, when it matches exactly where old did.
func ambiguousFix(content string, c types.SpliceChange, sites int) string {
	fix := "pass the line's own text, or set count to every"
	if o, n, ok := trimmed(c.Old, c.New); ok && strings.Count(content, o) == sites {
		fix += fmt.Sprintf("; the lines around the change repeat, so send old %q new %q with count every", o, n)
	}
	return fix
}

// absentFix names the change without its padding: new repeats, so the
// call needs the one unchanged line that places it.
func absentFix(c types.SpliceChange) string {
	fix := "pass more of the line's text"
	if o, n, ok := trimmed(c.Old, c.New); ok {
		fix += fmt.Sprintf("; the change itself is old %q new %q, so add the one unchanged line next to it that tells its place", o, n)
	}
	return fix
}

func (x *expander) ambiguous(c types.SpliceChange, body []byte, at []int, what, fix string) {
	where := make([]string, len(at))
	lines := x.lineIndex(c.Path, body)
	for i, off := range at {
		pos := lines.position(off)
		where[i] = fmt.Sprintf("%s:%d:%d", c.Path, pos.Line, pos.Column)
	}
	x.refuse(c, fmt.Sprintf("%s %d times, at %s: %s", what, len(at), strings.Join(where, ", "), fix))
}

func (x *expander) regex(c types.SpliceChange, body []byte) {
	re, err := regexp.Compile(c.Old)
	if err != nil {
		x.refuse(c, fmt.Sprintf("the pattern is not RE2: %v", err))
		return
	}
	matches := re.FindAllSubmatchIndex(body, -1)
	var found []span
	for _, m := range matches {
		repl := string(re.Expand(nil, []byte(c.New), body, m))
		// A match that already reads as its expansion is applied.
		if repl != string(body[m[0]:m[1]]) {
			found = append(found, span{start: m[0], end: m[1], repl: repl})
		}
	}
	switch {
	case len(matches) == 0:
		x.unproven(c, func(committed string) int {
			return len(re.FindAllStringIndex(committed, 2))
		}, "the pattern matches nothing", "this change",
			"write the pattern to match its own output too, such as `(?:old|new)`, so a rerun reads as applied")
	case c.Count == types.ReplaceOnce && len(matches) > 1:
		starts := make([]int, len(matches))
		for i, m := range matches {
			starts[i] = m[0]
		}
		x.ambiguous(c, body, starts, "the pattern matches", "anchor it to one match, or set count to every")
	case len(found) == 0:
		x.already(c)
	default:
		for _, f := range found {
			x.site(c.Path, body, f.start, f.end, f.repl)
		}
	}
}

// unproven places a change its absence cannot prove applied. It is
// Already when holds finds the text in the committed revision.
func (x *expander) unproven(c types.SpliceChange, count func(committed string) int, what, change, fix string) {
	cannot := fmt.Sprintf("so whether %s was applied cannot be told: %s", change, fix)
	if x.tree.Committed == nil {
		x.refuse(c, fmt.Sprintf("%s and no version control holds a committed revision to compare, %s", what, cannot))
		return
	}
	text, err := x.readCommitted(c.Path)
	switch {
	case err != nil:
		x.refuse(c, fmt.Sprintf("%s and the committed revision cannot be read (%v), %s", what, err, cannot))
	default:
		switch n := count(text); {
		case n == 0:
			x.refuse(c, fmt.Sprintf("%s here and in the committed revision, %s", what, cannot))
		case n > 1 && c.Count == types.ReplaceOnce:
			x.refuse(c, fmt.Sprintf("%s and the committed revision has multiple matches, %s", what, cannot))
		default:
			x.already(c)
		}
	}
}

// converge refuses each change that would apply again to the
// plan's own output. A file whose sites overlap is left to
// [Resolve], which refuses the overlap.
func (x *expander) converge(ctx context.Context, changes []types.SpliceChange) {
	after := map[string][]byte{}
	texts := map[string]string{}
	for rel, spans := range x.spansByFile(-1) {
		if ctx.Err() != nil {
			return
		}
		if body, ok := composed(x.files[rel].body, spans); ok {
			after[rel] = body
		}
	}
	for i, c := range changes {
		if ctx.Err() != nil {
			return
		}
		if c.Kind != types.ChangeReplace {
			continue
		}
		paths := []string{c.Path}
		if len(c.Paths) > 0 {
			paths = c.Paths
		}
		for _, p := range paths {
			rel, _ := localPath(p)
			rel = cmp.Or(x.sources[rel], rel)
			body, edited := after[rel]
			if !edited {
				continue
			}
			at := singleFile(c, rel)
			if left, again := x.reapply(at, rel, body, texts); again {
				x.diverges(i, at, rel, left)
			}
		}
	}
}

// spansByFile groups the spans of change owner's sites by file,
// or every change's for owner -1.
func (x *expander) spansByFile(owner int) map[string][]span {
	out := map[string][]span{}
	for i, s := range x.out.Sites {
		if owner < 0 || x.owners[i] == owner {
			out[s.Path] = append(out[s.Path], x.spans[i])
		}
	}
	return out
}

// reapply expands c alone over body, the text of rel once edited,
// and returns the first site it would still make.
func (x *expander) reapply(c types.SpliceChange, rel string, body []byte, texts map[string]string) (Site, bool) {
	// optimization: skip absence diagnostics when checking convergence.
	//   measured: BenchmarkSpliceLiteral/distinct/plan -47.34% (benchstat, n=10).
	//   trade-off: literals still present require a second search.
	//   assumes: an absent literal produces no sites.
	if c.Syntax == types.MatchLiteral && !bytes.Contains(body, []byte(c.Old)) {
		return Site{}, false
	}
	again := expander{root: x.root, files: map[string]readResult{rel: {body: body}}, texts: texts}
	again.expand(c)
	if len(again.out.Sites) == 0 {
		return Site{}, false
	}
	return again.out.Sites[0], true
}

// diverges refuses change i, which would apply again at left. The
// fix depends on whose output it rematches: its own or another's.
func (x *expander) diverges(i int, c types.SpliceChange, rel string, left Site) {
	alone, _ := composed(x.files[rel].body, x.spansByFile(i)[rel])
	// alone is not the body the plan writes, so it shares no text.
	_, self := x.reapply(c, rel, alone, nil)
	var what, fix string
	switch {
	case self && c.Syntax == types.MatchRegex:
		what, fix = "the pattern matches its own output",
			"write the pattern so its output does not match it, or matches as itself"
	case self:
		what, fix = "the replacement forms old again",
			"replace the whole run in one change, such as a pattern that matches every repeat"
	default:
		what, fix = "another change in the plan writes text this change replaces (a chain or a swap)",
			"write one change from the text the file holds to the text it should hold"
	}
	x.refuse(c, fmt.Sprintf("%s at line %d of the edited file, so a rerun would apply it again: %s", what, left.Start.Line, fix))
}

// composed writes spans into body, or reports that two overlap.
func composed(body []byte, spans []span) ([]byte, bool) {
	sorted := slices.Clone(spans)
	slices.SortFunc(sorted, func(a, b span) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end))
	})
	for k := 1; k < len(sorted); k++ {
		if sorted[k].start < sorted[k-1].end || sorted[k].start == sorted[k-1].start {
			return nil, false
		}
	}
	return compose(body, sorted), true
}

// occurrences are the offsets of every non-overlapping s in content.
func occurrences(content, s string) []int {
	var at []int
	for off := 0; ; {
		i := strings.Index(content[off:], s)
		if i < 0 {
			return at
		}
		at = append(at, off+i)
		off += i + len(s)
	}
}

// outside drops each n-byte occurrence that lies within an m-byte
// occurrence starting at one of within.
func outside(at []int, n int, within []int, m int) []int {
	// optimization: scan the two occurrence lists together.
	//   measured: BenchmarkSpliceLiteral/suffix/plan -92.00% (benchstat, n=10).
	//   trade-off: filtering overwrites at.
	//   assumes: occurrences returns offsets in ascending order.
	out := at[:0]
	for _, a := range at {
		// Both lists are sorted. Once a replacement ends too early
		// to contain this match it cannot contain a later match.
		for len(within) > 0 && within[0]+m < a+n {
			within = within[1:]
		}
		if len(within) == 0 || within[0] > a {
			out = append(out, a)
		}
	}
	return out
}

// nearMissLimit caps the old text the near-miss search reads; past
// it the refusal names no nearest text.
const nearMissLimit = 2048

// nearest is the run of lines in content, as many as old holds,
// closest to old by edit distance. It reports none past a few
// characters, a tenth of old for long text.
func nearest(content, old string) (int, string, bool) {
	if len(old) > nearMissLimit {
		return 0, "", false
	}
	lines := strings.Split(content, "\n")
	n := strings.Count(old, "\n") + 1
	best := max(4, len(old)/10) + 1
	line, text := 0, ""
	for i := 0; i+n <= len(lines); i++ {
		window := strings.Join(lines[i:i+n], "\n")
		if d := distance(window, old, best); d < best {
			best, line, text = d, i+1, window
		}
	}
	return line, text, line > 0
}

// distance is the Levenshtein distance between a and b in bytes,
// or limit when it is limit or more. Only the band of width limit
// around the diagonal can stay under it, so only that is computed.
func distance(a, b string, limit int) int {
	if d := len(a) - len(b); d >= limit || -d >= limit {
		return limit
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = min(j, limit)
	}
	for i := 1; i <= len(a); i++ {
		lo, hi := max(1, i-limit), min(len(b), i+limit)
		cur[lo-1] = limit
		if lo == 1 {
			cur[0] = min(i, limit)
		}
		rowBest := cur[lo-1]
		for j := lo; j <= hi; j++ {
			sub := prev[j-1]
			if a[i-1] != b[j-1] {
				sub++
			}
			cur[j] = min(sub, prev[j]+1, cur[j-1]+1, limit)
			rowBest = min(rowBest, cur[j])
		}
		if hi < len(b) {
			cur[hi+1] = limit
		}
		if rowBest >= limit {
			return limit
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
