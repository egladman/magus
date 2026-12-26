//go:build !wasm

package std

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/text/buf"
	"github.com/egladman/magus/types"
	difftypes "github.com/egladman/magus/types/diff"
	"github.com/egladman/magus/types/feedback"
	typesvcs "github.com/egladman/magus/types/vcs"
	"github.com/egladman/magus/vcs"
)

// MagusWorkspaceOpen backs magus\workspace(dir): the workspace on ctx, and
// the checkout whose branch its job facts read, the root when dir is "".
func MagusWorkspaceOpen(ctx context.Context, dir string) (types.MagusWorkspace, error) {
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		if jobs.HasSnapshot(ctx) {
			return types.MagusWorkspace{Dir: dir}, nil
		}
		return types.MagusWorkspace{}, errorNoWorkspace("workspace")
	}
	if dir == "" {
		dir = ws.Root()
	}
	return types.MagusWorkspace{Root: ws.Root(), Dir: dir}, nil
}

// MagusGraphOpen backs magus\graph(): the symbol index the graph's answers
// come from, which every Graph method holds the index to. projects scopes the
// Graph to those projects' symbols; empty is every project, since the binding
// passes an omitted list as empty. A path no project has raises.
func MagusGraphOpen(ctx context.Context, languages, projects []string) (types.SymbolIndexDigest, error) {
	scope, err := graphScope(ctx, projects)
	if err != nil {
		return types.SymbolIndexDigest{}, err
	}
	d, err := MagusSymbolIndexDigest(ctx, languages, scope)
	if err != nil {
		return types.SymbolIndexDigest{}, err
	}
	d.Scope = scope
	return d, nil
}

// graphScope checks the projects magus\graph() was given and returns them sorted.
func graphScope(ctx context.Context, projects []string) ([]string, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	if types.WorkspaceFromContext(ctx) == nil {
		return nil, errorNoWorkspace("graph")
	}
	known := workspaceProjectPaths(ctx)
	for _, p := range projects {
		if !slices.Contains(known, p) {
			return nil, fmt.Errorf("magus\\graph: no project is at %q, the projects are %s", p, strings.Join(known, ", "))
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(projects))), nil
}

// unscoped refuses a member whose answer can need any project's symbols on a Graph scoped
// to projects, rather than answering from the shards it loaded.
func unscoped(g types.SymbolIndexDigest, member string) error {
	if len(g.Scope) == 0 {
		return nil
	}
	return fmt.Errorf("magus\\Graph.%s: this Graph is scoped to projects %s, and %s can need any project's symbols, so ask magus\\graph() without projects",
		member, strings.Join(g.Scope, ", "), member)
}

// MagusHistoryOpen backs magus\history(opts): the window its metrics read.
func MagusHistoryOpen(ctx context.Context, opts types.HistoryMetricsOptions) (types.History, error) {
	if types.WorkspaceFromContext(ctx) == nil {
		return types.History{}, errorNoWorkspace("history")
	}
	return types.History(opts), nil
}

// MagusSessionOpen backs magus\session(opts): which session's feedback a
// read covers. The window is checked when it is read.
func MagusSessionOpen(ctx context.Context, opts feedback.ReadOptions) (types.Session, error) {
	if types.WorkspaceFromContext(ctx) == nil {
		return types.Session{}, errorNoWorkspace("session")
	}
	return types.Session(opts), nil
}

// MagusJobOpen backs magus\job(id): the stored row. An id no row carries
// raises, since a handle on a row that is not there answers nothing.
func MagusJobOpen(ctx context.Context, id string) (types.Job, error) {
	list, err := MagusListJob(ctx)
	if err != nil {
		return types.Job{}, err
	}
	i := slices.IndexFunc(list.Jobs, func(j jobtypes.Job) bool { return j.ID == id })
	if i < 0 {
		return types.Job{}, fmt.Errorf("magus\\job: no row has id %q, and `magus job ls` lists the ids", id)
	}
	return types.NewJob(list.Jobs[i])
}

// MagusChangeOpen backs magus\change(base, opts): base "" is the configured
// base, as `magus affected` reads it. It records the tree it was built on.
func MagusChangeOpen(ctx context.Context, base string, opts types.ChangeOptions) (types.Change, error) {
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return types.Change{}, errorNoWorkspace("change")
	}
	at, files, err := changeTree(ctx, ws)
	if err != nil {
		return types.Change{}, fmt.Errorf("magus\\change: %w", err)
	}
	return types.Change{Since: base, Rev: opts.Rev, Hunks: opts.Patch, At: at, Digests: files}, nil
}

// changeTree is the checkpoint of ws's tree and a digest of each dirty path.
func changeTree(ctx context.Context, ws types.WorkspaceRepository) (typesvcs.Checkpoint, map[string]string, error) {
	res, err := vcs.Resolve(ctx, ws.Root(), "", ws.VCSOptions())
	if err != nil {
		return typesvcs.Checkpoint{}, nil, err
	}
	at, err := vcs.Checkpoint(ctx, ws.Root(), res, false)
	if err != nil {
		return typesvcs.Checkpoint{}, nil, err
	}
	paths, err := res.VCS.DirtyFiles(ctx, ws.Root(), nil)
	if err != nil {
		return typesvcs.Checkpoint{}, nil, err
	}
	return at, digestFiles(ws.Root(), paths), nil
}

// digestFiles maps each path to a digest of its content, "" for one that
// no longer exists.
func digestFiles(root string, paths []string) map[string]string {
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			out[p] = ""
			continue
		}
		sum := sha256.Sum256(b)
		out[p] = hex.EncodeToString(sum[:])
	}
	return out
}

// heldChange refuses a Change whose tree moved since it was built, naming
// the moved paths, and returns the workspace it was checked against.
func heldChange(ctx context.Context, c types.Change, member string) (types.WorkspaceRepository, error) { //nolint:ireturn // the workspace on ctx: *magus.Magus or a wrapper of it
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return nil, errorNoWorkspace("Change." + member)
	}
	if c.At.Revision == "" {
		return nil, fmt.Errorf("magus\\Change.%s: this Change records no tree, so build it with magus\\change(...)", member)
	}
	at, files, err := changeTree(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("magus\\Change.%s: %w", member, err)
	}
	if moved := movedPaths(c, at, files); len(moved) > 0 {
		return nil, fmt.Errorf("magus\\Change.%s: the tree moved since magus\\change(...) built this Change: %s, so build a new one",
			member, strings.Join(moved, ", "))
	}
	return ws, nil
}

// movedPaths names what differs between the tree c was built on and now:
// each path whose content digest moved, and a moved revision.
func movedPaths(c types.Change, at typesvcs.Checkpoint, files map[string]string) []string {
	var moved []string
	if c.At.Revision != at.Revision {
		moved = append(moved, fmt.Sprintf("HEAD %s -> %s", shortRev(c.At.Revision), shortRev(at.Revision)))
	}
	for _, p := range slices.Sorted(maps.Keys(unionKeys(c.Digests, files))) {
		then, wasDirty := c.Digests[p]
		now, isDirty := files[p]
		if then != now || wasDirty != isDirty {
			moved = append(moved, p)
		}
	}
	if len(moved) == 0 && (c.At.PatchDigest != at.PatchDigest || c.At.UntrackedDigest != at.UntrackedDigest) {
		moved = append(moved, "the uncommitted patch")
	}
	return moved
}

func unionKeys(a, b map[string]string) map[string]bool {
	out := make(map[string]bool, len(a)+len(b))
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

func shortRev(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

// changeBase is c's base, the configured one when c names none.
func changeBase(ctx context.Context, ws types.WorkspaceRepository, c types.Change) (string, error) {
	if c.Since != "" {
		return c.Since, nil
	}
	res, err := vcs.Resolve(ctx, ws.Root(), "", ws.VCSOptions())
	if err != nil {
		return "", err
	}
	return res.Base, nil
}

// MagusChangeTier is Change.tier(target, opts): the tier magus proves for
// the change against target's gate, measured from c's base.
func MagusChangeTier(ctx context.Context, c types.Change, target string, opts types.TierOptions) (types.TierReport, error) {
	if _, err := heldChange(ctx, c, "tier"); err != nil {
		return types.TierReport{}, err
	}
	return MagusRiskAssess(ctx, target, tierOptions(c, opts))
}

// tierOptions is opts measured from c's base. A TierOptions record always
// carries paths, so an empty list named none: the VCS diff, not no change.
func tierOptions(c types.Change, opts types.TierOptions) types.TierOptions {
	opts.Base = c.Since
	if len(opts.Paths) == 0 {
		opts.Paths = nil
	}
	return opts
}

// MagusChangeDiff is Change.diff(opts): the review of c, its rev or patch
// standing in for the working tree when opts names neither.
func MagusChangeDiff(ctx context.Context, c types.Change, opts types.MagusDiffOptions) (difftypes.Diff, error) {
	if _, err := heldChange(ctx, c, "diff"); err != nil {
		return difftypes.Diff{}, err
	}
	if opts.Rev == "" && opts.Patch == "" {
		opts.Rev, opts.Patch = c.Rev, c.Hunks
	}
	return MagusDiff(ctx, opts)
}

// MagusChangeImpact is Change.impact(opts): `magus affected --impact`
// against c's base.
func MagusChangeImpact(ctx context.Context, c types.Change, opts types.MagusCommandOptions) (types.ImpactResult, error) {
	if _, err := heldChange(ctx, c, "impact"); err != nil {
		return types.ImpactResult{}, err
	}
	return MagusImpact(ctx, c.Since, opts)
}

// MagusChangeAffected is Change.affected(): the affected set against c's base.
func MagusChangeAffected(ctx context.Context, c types.Change) (types.AffectedResult, error) {
	if _, err := heldChange(ctx, c, "affected"); err != nil {
		return types.AffectedResult{}, err
	}
	return MagusAffected(ctx, c.Since)
}

// MagusChangeConformance is Change.conformance(): the conformance lens over
// the working tree.
func MagusChangeConformance(ctx context.Context, c types.Change) (types.ConformanceReport, error) {
	if _, err := heldChange(ctx, c, "conformance"); err != nil {
		return types.ConformanceReport{}, err
	}
	return MagusConformance(ctx)
}

// MagusChangeConformanceBase is Change.conformanceBase(): the measure
// mergeBase kept of the merge base of c's base and HEAD, and the files
// changed since it.
func MagusChangeConformanceBase(ctx context.Context, c types.Change) (types.ConformanceBase, error) {
	ws, err := heldChange(ctx, c, "conformanceBase")
	if err != nil {
		return types.ConformanceBase{}, err
	}
	base, err := changeBase(ctx, ws, c)
	if err != nil {
		return types.ConformanceBase{}, fmt.Errorf("magus\\Change.conformanceBase: %w", err)
	}
	return MagusKeptConformanceBase(ctx, base)
}

// MagusChangeMergeBase is Change.mergeBase(): measures the merge base of
// c's base and HEAD for conformanceBase and returns the commit.
func MagusChangeMergeBase(ctx context.Context, c types.Change) (string, error) {
	ws, err := heldChange(ctx, c, "mergeBase")
	if err != nil {
		return "", err
	}
	base, err := changeBase(ctx, ws, c)
	if err != nil {
		return "", fmt.Errorf("magus\\Change.mergeBase: %w", err)
	}
	return MagusConformanceBase(ctx, base)
}

// lastPassed is magus.BaseLastPassed, which std cannot import.
const lastPassed = "last-passed"

// MagusChangeBase is Change.base(): the ref c measures from, where it came
// from, and its merge base with c's head. A base that resolves to no commit
// is an error naming the ref it tried, never an empty commit.
func MagusChangeBase(ctx context.Context, c types.Change) (types.ChangeBase, error) {
	r, err := readChange(ctx, c, "base")
	if err != nil {
		return types.ChangeBase{}, err
	}
	return r.base, nil
}

// MagusChangeFiles is Change.files(): each path changed since base().commit
// and what the change did to it.
func MagusChangeFiles(ctx context.Context, c types.Change) (types.ChangedFiles, error) {
	r, err := readChange(ctx, c, "files")
	if err != nil {
		return types.ChangedFiles{}, err
	}
	paths, err := r.paths(ctx)
	if err != nil {
		return types.ChangedFiles{}, err
	}
	out := types.ChangedFiles{Files: make([]types.ChangedFile, 0, len(paths))}
	for _, p := range paths {
		s, err := r.sides(ctx, p)
		if err != nil {
			return types.ChangedFiles{}, err
		}
		status, err := r.status(p, s)
		if err != nil {
			return types.ChangedFiles{}, err
		}
		out.Files = append(out.Files, types.ChangedFile{Path: p, Status: status})
	}
	return out, nil
}

// MagusChangePatch is Change.patch(paths): the zero-context unified diff
// since base().commit of each changed path one of globs matches, every
// changed path when globs is empty.
func MagusChangePatch(ctx context.Context, c types.Change, globs []string) (string, error) {
	r, err := readChange(ctx, c, "patch")
	if err != nil {
		return "", err
	}
	for _, g := range globs {
		if !doublestar.ValidatePattern(g) {
			return "", r.errorf("%q is not a glob", g)
		}
	}
	paths, err := r.paths(ctx)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, p := range paths {
		if len(globs) > 0 && !slices.ContainsFunc(globs, func(g string) bool { return doublestar.MatchUnvalidated(g, p) }) {
			continue
		}
		s, err := r.sides(ctx, p)
		if err != nil {
			return "", err
		}
		writeZeroContextPatch(&out, p, s)
	}
	return out.String(), nil
}

// MagusChangeRead is Change.read(path): path's text at base().commit, nil
// when the base lacks it.
func MagusChangeRead(ctx context.Context, c types.Change, path string) (*string, error) {
	r, err := readChange(ctx, c, "read")
	if err != nil {
		return nil, err
	}
	if !filepath.IsLocal(filepath.FromSlash(path)) || path != filepath.ToSlash(filepath.Clean(filepath.FromSlash(path))) {
		return nil, r.errorf("%q is not a clean repository-relative path", path)
	}
	text, ok, err := r.revisionText(ctx, r.base.Commit, path)
	if err != nil {
		return nil, err
	}
	var out *string
	if ok {
		out = &text
	}
	return out, nil
}

// changeReader reads a held Change through the VCS driver its base resolved with.
type changeReader struct {
	v      types.VCSDriver
	root   string
	c      types.Change
	base   types.ChangeBase
	head   string
	member string
}

// fileSides is one path's text at the base commit and at the head, each
// with whether that side holds the path.
type fileSides struct {
	before, after   string
	inBase, inAfter bool
}

// readChange vouches for c's tree and resolves its base.
func readChange(ctx context.Context, c types.Change, member string) (changeReader, error) {
	ws, err := heldChange(ctx, c, member)
	if err != nil {
		return changeReader{}, err
	}
	r := changeReader{root: ws.Root(), c: c, member: member}
	revBase, head, err := changeRange(c)
	if err != nil {
		return changeReader{}, r.errorf("%w", err)
	}
	r.head = head
	runtime := c.Since
	if runtime == "" {
		runtime = revBase
	}
	opts := ws.VCSOptions()
	res, err := vcs.Resolve(ctx, r.root, runtime, opts)
	if err != nil {
		return changeReader{}, r.errorf("resolve the base: %w", err)
	}
	if res.VCS == nil {
		return changeReader{}, r.errorf("version control is disabled, so no base resolves")
	}
	r.v = res.VCS
	r.base = types.ChangeBase{Ref: res.Base, Source: baseSource(c, revBase, opts, res.Name)}
	if r.base.Ref == lastPassed {
		// Affected is the one resolution of last-passed: the CLI's --base and
		// Change.affected() reach it too.
		got, err := ws.Affected(ctx, lastPassed)
		if err != nil {
			return changeReader{}, r.errorf("base %q (from %s): %w", lastPassed, r.base.Source, err)
		}
		r.base.Ref, r.base.Source = got.Base, lastPassed
	}
	commit, ok, err := r.v.MergeBase(ctx, r.root, r.base.Ref, head)
	if err != nil {
		return changeReader{}, r.errorf("base %q (from %s): its merge base with %s: %w", r.base.Ref, r.base.Source, shortRev(head), err)
	}
	if !ok {
		return changeReader{}, r.errorf("base %q (from %s) and %s share no single merge base", r.base.Ref, r.base.Source, shortRev(head))
	}
	r.base.Commit = commit
	return r, nil
}

// changeRange is the base and head of c's committed range, written
// base...head as `magus diff --rev` reads it. With no rev the head is the
// revision c's tree was built on.
func changeRange(c types.Change) (base, head string, err error) {
	if c.Rev == "" {
		return "", c.At.Revision, nil
	}
	base, head, ok := strings.Cut(c.Rev, "...")
	if !ok || base == "" || head == "" {
		return "", "", fmt.Errorf("rev %q is not a range written base...head", c.Rev)
	}
	return base, head, nil
}

// baseSource names where vcs.Resolve took c's base from. The order copies
// vcs.Resolve's precedence, which reports the base and not its source.
func baseSource(c types.Change, revBase string, opts types.VCSOptions, name string) string {
	global := os.Getenv("MAGUS_VCS_BASE_REF")
	perVCS := fmt.Sprintf("MAGUS_VCS_%s_BASE_REF", strings.ToUpper(name))
	switch {
	case c.Since != "":
		return "change"
	case revBase != "":
		return "rev"
	case opts.BaseRef != "" && opts.BaseRef != global:
		return "vcs.base_ref"
	case opts.BaseRef != "" || global != "":
		return "MAGUS_VCS_BASE_REF"
	case os.Getenv(perVCS) != "":
		return perVCS
	}
	return "default"
}

func (r changeReader) errorf(format string, args ...any) error {
	return fmt.Errorf("magus\\Change.%s: "+format, append([]any{r.member}, args...)...)
}

// paths is every path changed since the base commit, sorted: the committed
// range's for a rev, else the working tree's. A patch names no head to
// compare the base with, so it is refused.
func (r changeReader) paths(ctx context.Context) ([]string, error) {
	if r.c.Hunks != "" {
		return nil, r.errorf("this Change carries a patch, which names no head to compare with the base, so build one without opts.patch")
	}
	var (
		paths []string
		err   error
	)
	if r.c.Rev != "" {
		paths, err = r.v.RangeFiles(ctx, r.root, r.base.Commit, r.head, nil)
	} else {
		paths, err = r.v.ChangedFiles(ctx, r.root, r.base.Commit)
	}
	if err != nil {
		return nil, r.errorf("the files changed since %s: %w", shortRev(r.base.Commit), err)
	}
	return slices.Compact(slices.Sorted(slices.Values(paths))), nil
}

// sides reads p at the base commit and at the head: the rev's head for a
// committed range, else the working tree.
func (r changeReader) sides(ctx context.Context, p string) (fileSides, error) {
	var s fileSides
	var err error
	if s.before, s.inBase, err = r.revisionText(ctx, r.base.Commit, p); err != nil {
		return fileSides{}, err
	}
	if r.c.Rev != "" {
		s.after, s.inAfter, err = r.revisionText(ctx, r.head, p)
		return s, err
	}
	b, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(p)))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return fileSides{}, r.errorf("read %s: %w", p, err)
	}
	s.after, s.inAfter = string(b), true
	return s, nil
}

// revisionText is p's text at rev, and false when rev lacks p.
func (r changeReader) revisionText(ctx context.Context, rev, p string) (string, bool, error) {
	text, err := r.v.ReadFileAt(ctx, r.root, rev, p)
	switch {
	case errors.Is(err, vcs.ErrObjectMissing):
		return "", false, nil
	case err != nil:
		return "", false, r.errorf("read %s at %s: %w", p, shortRev(rev), err)
	}
	return text, true, nil
}

// status is what the change did to p. Renames are not detected: no VCS
// capability reports them, so a rename is a delete and an add.
func (r changeReader) status(p string, s fileSides) (jobtypes.ChangeStatus, error) {
	switch {
	case s.inBase && s.inAfter:
		return jobtypes.ChangeModified, nil
	case s.inAfter:
		return jobtypes.ChangeAdded, nil
	case s.inBase:
		return jobtypes.ChangeDeleted, nil
	}
	return "", r.errorf("%s is listed as changed, but neither %s nor the head holds it", p, shortRev(r.base.Commit))
}

// writeZeroContextPatch writes p's change as a unified diff with no context
// lines, as `git diff -U0` prints it. It is rendered here because no VCS
// capability diffs a commit against the working tree.
func writeZeroContextPatch(w *strings.Builder, p string, s fileSides) {
	a, b := []byte(s.before), []byte(s.after)
	hunks := buf.LineDiff(a, b)
	if len(hunks) == 0 && s.inBase == s.inAfter {
		return
	}
	oldName, newName := "a/"+p, "b/"+p
	if !s.inBase {
		oldName = "/dev/null"
	}
	if !s.inAfter {
		newName = "/dev/null"
	}
	if bytes.IndexByte(a, 0) >= 0 || bytes.IndexByte(b, 0) >= 0 {
		fmt.Fprintf(w, "Binary files %s and %s differ\n", oldName, newName)
		return
	}
	fmt.Fprintf(w, "--- %s\n+++ %s\n", oldName, newName)
	for _, h := range hunks {
		oldStart, oldLines := hunkLines(a, h.A0, h.A1)
		newStart, newLines := hunkLines(b, h.B0, h.B1)
		fmt.Fprintf(w, "@@ -%s +%s @@\n", hunkRange(oldStart, len(oldLines)), hunkRange(newStart, len(newLines)))
		writePatchLines(w, "-", oldLines)
		writePatchLines(w, "+", newLines)
	}
}

// hunkLines is the 1-based line text[from:to] starts on, and its lines.
func hunkLines(text []byte, from, to int) (int, []string) {
	lines := strings.SplitAfter(string(text[from:to]), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return bytes.Count(text[:from], []byte("\n")) + 1, lines
}

// hunkRange is one side of a hunk header. An empty side names the line
// before it, as unified diff does.
func hunkRange(start, n int) string {
	if n == 0 {
		return fmt.Sprintf("%d,0", start-1)
	}
	return fmt.Sprintf("%d,%d", start, n)
}

func writePatchLines(w *strings.Builder, prefix string, lines []string) {
	for _, l := range lines {
		w.WriteString(prefix + l)
		if !strings.HasSuffix(l, "\n") {
			w.WriteString("\n\\ No newline at end of file\n")
		}
	}
}

// heldGraph refuses a Graph whose symbol index moved since magus\graph()
// built it, naming the projects whose index came or went.
func heldGraph(ctx context.Context, g types.SymbolIndexDigest, member string) error {
	now, err := MagusSymbolIndexDigest(ctx, g.Languages, g.Scope)
	if err != nil {
		return err
	}
	if now.Digest == g.Digest {
		return nil
	}
	moved := symmetricDifference(g.Projects, now.Projects)
	if len(moved) == 0 {
		moved = now.Projects
	}
	return fmt.Errorf("magus\\Graph.%s: the symbol index moved since magus\\graph() built this Graph, in %s, so build a new one",
		member, strings.Join(moved, ", "))
}

func symmetricDifference(a, b []string) []string {
	var out []string
	for _, p := range a {
		if !slices.Contains(b, p) {
			out = append(out, p)
		}
	}
	for _, p := range b {
		if !slices.Contains(a, p) {
			out = append(out, p)
		}
	}
	return out
}

// graphMethod holds g to its index, then answers read.
func graphMethod[T any](ctx context.Context, g types.SymbolIndexDigest, member string, read func() (T, error)) (T, error) {
	if err := heldGraph(ctx, g, member); err != nil {
		var zero T
		return zero, err
	}
	return read()
}

// wholeGraphMethod is graphMethod for a member that can need any project's symbols, so it
// raises on a scoped g.
func wholeGraphMethod[T any](ctx context.Context, g types.SymbolIndexDigest, member string, read func() (T, error)) (T, error) {
	if err := unscoped(g, member); err != nil {
		var zero T
		return zero, err
	}
	return graphMethod(ctx, g, member, read)
}

// MagusGraphQuery answers Graph.query.
// It raises once the index g holds moved.
func MagusGraphQuery(ctx context.Context, g types.SymbolIndexDigest, query types.KnowledgeQuery, opts types.KnowledgeQueryOptions) (types.KnowledgeQueryOutput, error) {
	if sel, err := knowledge.CompileQuery(query, opts); err == nil && sel.SeedsSymbols() {
		return wholeGraphMethod(ctx, g, "query", func() (types.KnowledgeQueryOutput, error) { return MagusQuery(ctx, query, opts) })
	}
	return graphMethod(ctx, g, "query", func() (types.KnowledgeQueryOutput, error) { return MagusQuery(ctx, query, opts) })
}

// MagusGraphExplain answers Graph.explain.
// It raises once the index g holds moved.
func MagusGraphExplain(ctx context.Context, g types.SymbolIndexDigest, node string) (types.KnowledgeExplainOutput, error) {
	return wholeGraphMethod(ctx, g, "explain", func() (types.KnowledgeExplainOutput, error) { return MagusExplain(ctx, node) })
}

// MagusGraphPath answers Graph.path.
// It raises once the index g holds moved.
func MagusGraphPath(ctx context.Context, g types.SymbolIndexDigest, node, to string, opts types.KnowledgePathOptions) (types.KnowledgePathOutput, error) {
	return wholeGraphMethod(ctx, g, "path", func() (types.KnowledgePathOutput, error) { return MagusPath(ctx, node, to, opts) })
}

// MagusGraphRefs answers Graph.refs.
// It raises once the index g holds moved.
func MagusGraphRefs(ctx context.Context, g types.SymbolIndexDigest, symbol string, opts types.KnowledgeRefsOptions) (types.KnowledgeRefsOutput, error) {
	return wholeGraphMethod(ctx, g, "refs", func() (types.KnowledgeRefsOutput, error) { return MagusRefs(ctx, symbol, opts) })
}

// MagusGraphRelated holds the index across successive requests for neighbors.
func MagusGraphRelated(ctx context.Context, g types.SymbolIndexDigest, ref types.KnowledgeFocus, opts types.KnowledgeRelatedOptions) (types.KnowledgeRelated, error) {
	return wholeGraphMethod(ctx, g, "related", func() (types.KnowledgeRelated, error) { return MagusRelated(ctx, ref, opts) })
}

// MagusRelated reads just the layers needed by the supplied focus.
func MagusRelated(ctx context.Context, ref types.KnowledgeFocus, opts types.KnowledgeRelatedOptions) (types.KnowledgeRelated, error) {
	if (ref.ID == "") == (ref.Path == "") {
		return types.KnowledgeRelated{}, fmt.Errorf("related: choose one node ID or workspace path")
	}
	focus := ref.ID
	if ref.Path != "" {
		focus = ref.Path
	}

	graphs, err := graphsFromContext(ctx, "related")
	if err != nil {
		return types.KnowledgeRelated{}, err
	}
	req := types.GraphRequest{Symbols: knowledge.RelatedSymbols(focus)}
	kg, err := graphs.KnowledgeGraph(ctx, req)
	if err != nil {
		return types.KnowledgeRelated{}, err
	}
	return kg.RelatedFocus(ref, opts.Limit)
}

// MagusGraphRouting answers Graph.routing from the graph held for this evaluation.
func MagusGraphRouting(ctx context.Context, g types.SymbolIndexDigest) (types.KnowledgeRouting, error) {
	return graphMethod(ctx, g, "routing", func() (types.KnowledgeRouting, error) { return MagusRouting(ctx) })
}

// MagusRouting reads the workspace map without loading symbol shards.
func MagusRouting(ctx context.Context) (types.KnowledgeRouting, error) {
	graphs, err := graphsFromContext(ctx, "routing")
	if err != nil {
		return types.KnowledgeRouting{}, err
	}
	kg, err := graphs.KnowledgeGraph(ctx, types.GraphRequest{})
	if err != nil {
		return types.KnowledgeRouting{}, err
	}
	return kg.Routing(), nil
}

// MagusGraphStats answers Graph.stats.
// It raises once the index g holds moved.
func MagusGraphStats(ctx context.Context, g types.SymbolIndexDigest, kind string) (types.KnowledgeStats, error) {
	return graphMethod(ctx, g, "stats", func() (types.KnowledgeStats, error) { return MagusStats(ctx, kind) })
}

// MagusGraphNeighborhood answers Graph.neighborhood.
// It raises once the index g holds moved.
func MagusGraphNeighborhood(ctx context.Context, g types.SymbolIndexDigest, focus string, opts types.KnowledgeNeighborhoodOptions) (types.KnowledgeNeighborhoodOutput, error) {
	return wholeGraphMethod(ctx, g, "neighborhood", func() (types.KnowledgeNeighborhoodOutput, error) { return MagusNeighborhood(ctx, focus, opts) })
}

// MagusGraphDir answers Graph.dir.
// It raises once the index g holds moved.
func MagusGraphDir(ctx context.Context, g types.SymbolIndexDigest, path string) (types.Dir, error) {
	return graphMethod(ctx, g, "dir", func() (types.Dir, error) { return scopedDir(ctx, g.Scope, path) })
}

// MagusGraphDirs answers Graph.dirs.
// It raises once the index g holds moved.
func MagusGraphDirs(ctx context.Context, g types.SymbolIndexDigest, glob string, opts types.DirsOptions) ([]types.Dir, error) {
	return graphMethod(ctx, g, "dirs", func() ([]types.Dir, error) { return scopedDirs(ctx, g.Scope, glob, opts) })
}

// MagusGraphLayer answers Graph.layer.
// It raises once the index g holds moved.
func MagusGraphLayer(ctx context.Context, g types.SymbolIndexDigest, name string) (types.Layer, error) {
	return wholeGraphMethod(ctx, g, "layer", func() (types.Layer, error) { return MagusLayer(ctx, name) })
}

// MagusGraphProjectGraph answers Graph.projectGraph.
// It raises once the index g holds moved.
func MagusGraphProjectGraph(ctx context.Context, g types.SymbolIndexDigest) (types.ProjectGraph, error) {
	return graphMethod(ctx, g, "projectGraph", func() (types.ProjectGraph, error) { return MagusProjectGraph(ctx) })
}

// MagusGraphImports answers Graph.imports.
// It raises once the index g holds moved.
func MagusGraphImports(ctx context.Context, g types.SymbolIndexDigest) (types.ImportGraph, error) {
	return wholeGraphMethod(ctx, g, "imports", func() (types.ImportGraph, error) { return MagusImportGraph(ctx) })
}

// MagusGraphSymbols answers Graph.symbols.
// It raises once the index g holds moved.
func MagusGraphSymbols(ctx context.Context, g types.SymbolIndexDigest) (types.Symbols, error) {
	return graphMethod(ctx, g, "symbols", func() (types.Symbols, error) { return MagusSymbols(ctx, g.Languages, g.Scope) })
}

// MagusGraphPrecedents answers Graph.precedents.
// It raises once the index g holds moved.
func MagusGraphPrecedents(ctx context.Context, g types.SymbolIndexDigest) (types.Holds, error) {
	return wholeGraphMethod(ctx, g, "precedents", func() (types.Holds, error) { return MagusPrecedents(ctx, g.Languages) })
}

// MagusGraphUnreferenced answers Graph.unreferenced.
// It raises once the index g holds moved.
func MagusGraphUnreferenced(ctx context.Context, g types.SymbolIndexDigest) (types.Unreferenced, error) {
	return wholeGraphMethod(ctx, g, "unreferenced", func() (types.Unreferenced, error) { return MagusUnreferenced(ctx) })
}

// MagusGraphDuplication answers Graph.duplication.
// It raises once the index g holds moved.
func MagusGraphDuplication(ctx context.Context, g types.SymbolIndexDigest) (types.Duplication, error) {
	return wholeGraphMethod(ctx, g, "duplication", func() (types.Duplication, error) { return MagusDuplication(ctx) })
}

// MagusHistoryHotspots answers History.hotspots.
// It reads the git window h holds.
func MagusHistoryHotspots(ctx context.Context, h types.History) (types.Hotspots, error) {
	return MagusHotspots(ctx, h.Options())
}

// MagusHistoryAffinity answers History.affinity.
// It reads the git window h holds.
func MagusHistoryAffinity(ctx context.Context, h types.History) (types.Affinity, error) {
	return MagusAffinity(ctx, h.Options())
}

// MagusHistoryOwnership answers History.ownership.
// It reads the git window h holds.
func MagusHistoryOwnership(ctx context.Context, h types.History) (types.Ownership, error) {
	return MagusOwnership(ctx, h.Options())
}

// MagusHistoryTrend answers History.trend.
// It reads the git window h holds.
func MagusHistoryTrend(ctx context.Context, h types.History) (types.Trend, error) {
	return MagusTrend(ctx, h.Options())
}

// MagusSessionTrail answers Session.trail.
// It reads this repository's activity logs.
func MagusSessionTrail(ctx context.Context, s types.Session) (feedback.Report, error) {
	return MagusFeedbackRead(ctx, feedback.ReadOptions(s))
}

// MagusSessionMarks is Session.marks: every mark in the repository.
func MagusSessionMarks(ctx context.Context, _ types.Session) ([]feedback.Mark, error) {
	return MagusFeedbackMarks(ctx)
}

// MagusSessionMark answers Session.mark.
// It writes this repository's mark store.
func MagusSessionMark(ctx context.Context, _ types.Session, mark map[string]any) (feedback.Mark, error) {
	return MagusFeedbackMark(ctx, mark)
}

// MagusWorkspaceJobs answers Workspace.jobs.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceJobs(ctx context.Context, _ types.MagusWorkspace) (types.JobList, error) {
	list, err := MagusListJob(ctx)
	if err != nil {
		return types.JobList{}, err
	}
	return types.NewJobList(list)
}

// MagusWorkspacePutJob answers Workspace.putJob.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspacePutJob(ctx context.Context, _ types.MagusWorkspace, id string, opts map[string]any) (types.Job, error) {
	put, err := jobs.DecodePut(opts)
	if err != nil {
		return types.Job{}, err
	}
	row, err := MagusPutJob(ctx, id, put)
	if err != nil {
		return types.Job{}, err
	}
	return types.NewJob(row)
}

// MagusWorkspaceClearJobs answers Workspace.clearJobs.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceClearJobs(ctx context.Context, _ types.MagusWorkspace) (int, error) {
	return MagusClearJob(ctx)
}

// MagusWorkspaceForkObservations is Workspace.forkObservations, about w's checkout.
func MagusWorkspaceForkObservations(ctx context.Context, w types.MagusWorkspace) (jobtypes.ForkObservations, error) {
	return MagusForkObservationsJob(ctx, w.Dir)
}

// MagusWorkspaceUnmerged is Workspace.unmerged, about w's checkout.
func MagusWorkspaceUnmerged(ctx context.Context, w types.MagusWorkspace) (jobtypes.UnmergedReport, error) {
	return MagusUnmergedJob(ctx, w.Dir)
}

// MagusWorkspaceTierOutcomes answers Workspace.tierOutcomes.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceTierOutcomes(ctx context.Context, _ types.MagusWorkspace) (types.ModelTiers, error) {
	return MagusModelTiers(ctx)
}

// MagusWorkspaceGrouping answers Workspace.grouping.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceGrouping(ctx context.Context, _ types.MagusWorkspace) (types.Grouping, error) {
	return MagusGrouping(ctx)
}

// MagusWorkspaceVolatility answers Workspace.volatility.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceVolatility(ctx context.Context, _ types.MagusWorkspace) (types.Volatility, error) {
	return MagusVolatility(ctx)
}

// MagusWorkspaceAttention answers Workspace.attention.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceAttention(ctx context.Context, _ types.MagusWorkspace, args []string, opts types.MagusCommandOptions) (types.AttentionList, error) {
	return MagusAttention(ctx, args, opts)
}

// MagusWorkspaceFileDiskAttention answers Workspace.fileDiskAttention.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceFileDiskAttention(ctx context.Context, _ types.MagusWorkspace, message string) error {
	return MagusFileDiskAttention(ctx, message)
}

// MagusWorkspaceDiskReclaim answers Workspace.diskReclaim.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceDiskReclaim(ctx context.Context, _ types.MagusWorkspace) (types.DiskReclaim, error) {
	return MagusDiskReclaim(ctx)
}

// MagusWorkspaceBustCache answers Workspace.bustCache.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceBustCache(ctx context.Context, _ types.MagusWorkspace, projectPath string) error {
	return MagusBustCache(ctx, projectPath)
}

// MagusWorkspaceDiagnoseDrift answers Workspace.diagnoseDrift.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceDiagnoseDrift(ctx context.Context, _ types.MagusWorkspace, outputs, inputs []string) (types.DriftResult, error) {
	return MagusDiagnoseDrift(ctx, outputs, inputs)
}

// SkillCatalog answers Workspace.skills. internal/agent holds the catalog
// and imports std, so the bindings set it.
var SkillCatalog func(ctx context.Context, opts types.SkillsOptions) ([]types.Skill, error)

// MagusWorkspaceSkills answers Workspace.skills.
// It reads the workspace on ctx and raises MGS1022 outside one.
func MagusWorkspaceSkills(ctx context.Context, _ types.MagusWorkspace, opts types.SkillsOptions) ([]types.Skill, error) {
	if SkillCatalog == nil {
		return nil, errors.New("magus\\Workspace.skills: this build wires no skill catalog")
	}
	return SkillCatalog(ctx, opts)
}

// MagusJobExit is Job.exit(result): files result, or no_return when it is
// empty.
func MagusJobExit(ctx context.Context, j types.Job, result map[string]any) (types.Job, error) {
	var (
		row jobtypes.Job
		err error
	)
	if len(result) == 0 {
		row, err = MagusAbandonJob(ctx, j.ID)
	} else {
		var decoded jobtypes.Result
		if decoded, err = decodeJobResult(result); err != nil {
			return types.Job{}, err
		}
		row, err = MagusExitJob(ctx, j.ID, decoded)
	}
	if err != nil {
		return types.Job{}, err
	}
	return types.NewJob(row)
}

// MagusJobWait is Job.wait(result): verifies result, or the one exit filed
// when it is empty.
func MagusJobWait(ctx context.Context, j types.Job, result map[string]any) (jobtypes.Status, error) {
	if len(result) == 0 {
		return MagusWaitJob(ctx, j.ID, nil)
	}
	decoded, err := decodeJobResult(result)
	if err != nil {
		return jobtypes.Status{}, err
	}
	return MagusWaitJob(ctx, j.ID, &decoded)
}

// decodeJobResult reads a result map through the strict, versioned decoder
// a JSON result uses, so an unknown field is refused here too.
func decodeJobResult(result map[string]any) (jobtypes.Result, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return jobtypes.Result{}, fmt.Errorf("magus\\Job: encode result: %w", err)
	}
	return jobs.DecodeResult(bytes.NewReader(raw))
}

// MagusJobRegister is Job.register(): takes the job in this checkout.
func MagusJobRegister(ctx context.Context, j types.Job) (types.JobRegistration, error) {
	row, advice, err := MagusRegisterJob(ctx, j.ID)
	if err != nil {
		return types.JobRegistration{}, err
	}
	view, err := types.NewJob(row)
	if err != nil {
		return types.JobRegistration{}, err
	}
	return types.JobRegistration{Job: view, Advice: advice}, nil
}
