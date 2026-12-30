package edit

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/egladman/magus/types"
)

// ErrRefused is returned by [Plan.Apply] for a plan with refusals. Nothing was written;
// [Plan.Refused] says why.
var ErrRefused = errors.New("edit: refused, nothing written")

// ErrRestoreFailed marks a [Plan.Apply] error after which some file could not be put
// back, so the tree holds part of the edit.
var ErrRestoreFailed = errors.New("edit: restore failed")

const (
	noSuchFile     = "no such file"
	notLocal       = "not a path inside the workspace"
	createdMode    = fs.FileMode(0o644)
	executableMode = fs.FileMode(0o755)
	createdDirMode = fs.FileMode(0o755)
)

// Site replaces the bytes at [Start, End) of Path, which must be Old, with New.
type Site struct {
	Path       string
	Start, End types.EditPosition
	Old, New   string
	// Digest pins an external fix to the complete original UTF-8 file.
	Digest string
}

// Request lists the writes in one plan. Sites at either end of a
// move use the original source coordinates. The request must empty
// every directory in RemovesDirs. Kept lists files a recursive
// removal leaves in place.
type Request struct {
	Sites       []Site
	Creates     []Creation
	Removes     []string
	RemovesDirs []string
	Moves       []types.Move
	Kept        []types.Refusal
}

// Option configures [Resolve].
type Option func(*options)

type options struct {
	grade  func(path string, before, after []byte) (rule, reason string)
	spend  func(path string, before, after []byte) (rule, reason string)
	rename func(root *os.Root, oldpath, newpath string) error
}

// WithGrade refuses every file for which grade returns a reason.
// It sees each file's bytes before and after, so a grader can
// place the change. It runs only for files whose every site
// resolved. Before is nil for a created file, and after for a removed one.
func WithGrade(grade func(path string, before, after []byte) (rule, reason string)) Option {
	return func(o *options) { o.grade = grade }
}

// WithSpend grades every file again in [Plan.Apply], once each is
// staged and before the first is published. A grader that records a
// use, such as a lease entry, records it here, so a plan refused or
// stale before Apply records nothing. The first file it refuses stops
// Apply with [ErrRefused]; files graded before it stay spent.
func WithSpend(spend func(path string, before, after []byte) (rule, reason string)) Option {
	return func(o *options) { o.spend = spend }
}

// Plan is a set of sites resolved against the files they name, holding each file's bytes
// before and after. A plan with refusals cannot be applied.
type Plan struct {
	opts    options
	root    string
	files   []*fileEdit
	moves   []types.Move
	dirs    []removedDir
	kept    []types.Refusal
	refused []types.Refusal
}

type fileEdit struct {
	path          string // workspace-relative, slash-separated
	mode          fs.FileMode
	before, after []byte
	digestBefore  string
	digestAfter   string
	spans         []types.EditSpan
	created       bool
	// createdAs is a created file's mode as its change set it.
	createdAs types.FileMode
	removed   bool
	// makesDirs are the missing parents of a created file.
	makesDirs []string
}

// span is a resolved site as byte offsets into the file's original bytes, end exclusive.
type span struct {
	start, end int
	at, until  types.EditPosition
	repl       string
}

// Resolve reads every file req names under root and resolves
// every site and creation. It collects every refusal rather
// than stopping at the first, and writes nothing. An empty
// request is an applicable plan that writes nothing.
func Resolve(root string, req Request, opts ...Option) *Plan {
	p := &Plan{root: root}
	for _, opt := range opts {
		opt(&p.opts)
	}
	byPath := map[string][]Site{}
	for _, s := range req.Sites {
		rel, ok := localPath(s.Path)
		if !ok {
			p.refuse(types.Refusal{Path: s.Path, Reason: notLocal})
			continue
		}
		byPath[rel] = append(byPath[rel], s)
	}
	creates := map[string]Creation{}
	for _, c := range req.Creates {
		rel, ok := localPath(c.Path)
		_, edited := byPath[rel]
		_, twice := creates[rel]
		switch {
		case !ok:
			p.refuse(types.Refusal{Path: c.Path, Reason: notLocal})
		case edited:
			p.refuse(types.Refusal{Path: rel, Reason: "both created and edited; create it with its final content"})
		case twice:
			p.refuse(types.Refusal{Path: rel, Reason: "created twice; keep one creation"})
		default:
			creates[rel] = c
		}
	}
	p.kept = slices.Clone(req.Kept)
	removes := map[string]bool{}
	for _, r := range req.Removes {
		rel, ok := localPath(r)
		_, edited := byPath[rel]
		_, created := creates[rel]
		switch {
		case !ok:
			p.refuse(types.Refusal{Path: r, Reason: notLocal})
		case edited, created:
			p.refuse(types.Refusal{Path: rel, Reason: "both removed and written; keep one change"})
		default:
			removes[rel] = true
		}
	}
	if len(req.Moves) > 0 {
		p.resolveMoves(req.Moves, byPath, func(rel string) bool {
			_, created := creates[rel]
			return created || removes[rel]
		})
	}
	for _, rel := range slices.Sorted(maps.Keys(byPath)) {
		if f := p.readFile(rel, byPath[rel]); f != nil {
			p.files = append(p.files, f)
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(creates)) {
		if f := p.createFile(rel, creates[rel]); f != nil {
			p.files = append(p.files, f)
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(removes)) {
		if f := p.removeFile(rel); f != nil && p.graded(f) != nil {
			p.files = append(p.files, f)
		}
	}
	slices.SortFunc(p.files, func(a, b *fileEdit) int { return cmp.Compare(a.path, b.path) })
	dirs := p.MakesDirs()
	for _, f := range p.files {
		if f.created && slices.Contains(dirs, f.path) {
			p.refuse(types.Refusal{Path: f.path, Reason: "created as a file and as the parent of another creation"})
		}
	}
	p.resolveDirs(req.RemovesDirs)
	return p
}

func (p *Plan) refuse(r types.Refusal) { p.refused = append(p.refused, r) }

func (p *Plan) abs(rel string) string { return filepath.Join(p.root, filepath.FromSlash(rel)) }

// localPath cleans p to slash form, or reports that it leaves the
// workspace.
func localPath(p string) (string, bool) {
	rel := path.Clean(filepath.ToSlash(p))
	return rel, p != "" && filepath.IsLocal(filepath.FromSlash(rel))
}

// readRegular reads rel under root, or says why a rename could
// not safely replace it.
func readRegular(root, rel string) ([]byte, fs.FileMode, string) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, 0, err.Error()
	}
	defer r.Close()
	info, err := r.Lstat(filepath.FromSlash(rel))
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		// a.go/b under a regular a.go is as absent as any missing path.
		return nil, 0, noSuchFile
	case err != nil:
		return nil, 0, err.Error()
	case !info.Mode().IsRegular():
		// A rename over a symlink replaces the link, not the file it names.
		return nil, 0, fmt.Sprintf("not a regular file (%s)", info.Mode().Type().String())
	}
	body, err := r.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return nil, 0, err.Error()
	}
	return body, info.Mode().Perm(), ""
}

// readFile resolves every site of one file, or refuses and returns nil.
func (p *Plan) readFile(rel string, sites []Site) *fileEdit {
	before, mode, reason := readRegular(p.root, rel)
	if reason != "" {
		p.refuse(types.Refusal{Path: rel, Reason: reason})
		return nil
	}

	f := &fileEdit{path: rel, mode: mode, before: before, digestBefore: digest(before)}
	f.after = p.resolveSites(f, sites)
	if f.after == nil {
		return nil
	}
	f.digestAfter = digest(f.after)
	return p.graded(f)
}

// resolveSites records spans in the original file and returns the edited
// bytes, or nil on refusal. A move publishes those bytes at another path.
func (p *Plan) resolveSites(f *fileEdit, sites []Site) []byte {
	rel, before := f.path, f.before
	ok := true
	spans := make([]span, 0, len(sites))
	lines := indexLines(before)
	original := digest(before)
	checkedUTF8 := false
	for _, s := range sites {
		if s.Digest != "" {
			if s.Digest != original {
				p.refuse(types.Refusal{Path: rel, Reason: "fix digest does not match the original file"})
				return nil
			}
			if !checkedUTF8 && !utf8.Valid(before) {
				p.refuse(types.Refusal{Path: rel, Reason: "fix requires a UTF-8 file"})
				return nil
			}
			checkedUTF8 = true
		}
		start, end, reason := lines.byteRange(before, s)
		if reason != "" {
			p.refuse(types.Refusal{Path: rel, Line: s.Start.Line, Column: s.Start.Column, Reason: reason})
			ok = false
			continue
		}
		spans = append(spans, span{start: start, end: end, at: s.Start, until: s.End, repl: s.New})
	}
	if !ok {
		return nil
	}
	slices.SortFunc(spans, func(a, b span) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end))
	})
	for k := 1; k < len(spans); k++ {
		// Two spans starting together overlap even when one is empty: which lands first is
		// not something the sites say.
		if prev, cur := spans[k-1], spans[k]; cur.start < prev.end || cur.start == prev.start {
			p.refuse(types.Refusal{Path: rel, Line: cur.at.Line, Column: cur.at.Column,
				Reason: fmt.Sprintf("overlaps the site at %d:%d", prev.at.Line, prev.at.Column)})
			ok = false
		}
	}
	if !ok {
		return nil
	}

	for _, s := range spans {
		f.spans = append(f.spans, types.EditSpan{Path: rel, Start: s.at, End: s.until})
	}
	return compose(before, spans)
}

// createFile plans a new file and the parents it needs, or
// refuses and returns nil.
func (p *Plan) createFile(rel string, c Creation) *fileEdit {
	mode := createdMode
	if c.Mode == types.FileExecutable {
		mode = executableMode
	}
	return p.newFile(rel, []byte(c.Content), mode, c.Mode)
}

func (p *Plan) newFile(rel string, after []byte, mode fs.FileMode, as types.FileMode) *fileEdit {
	refuseFile := func(reason string) {
		p.refuse(types.Refusal{Path: rel, Reason: reason})
	}
	var missing []string
	root, err := os.OpenRoot(p.root)
	if err != nil {
		refuseFile(err.Error())
		return nil
	}
	defer root.Close()
	if parent := path.Dir(rel); parent != "." {
		parts := strings.Split(parent, "/")
		for i := range parts {
			dir := strings.Join(parts[:i+1], "/")
			info, err := root.Stat(filepath.FromSlash(dir))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				missing = append(missing, dir)
			case err != nil:
				if !insideRoot(p.root, p.abs(dir)) {
					refuseFile("resolves outside the workspace through a symlinked directory")
					return nil
				}
				refuseFile(err.Error())
				return nil
			case !info.IsDir():
				refuseFile(dir + " is not a directory")
				return nil
			}
		}
	}
	if _, err := root.Lstat(filepath.FromSlash(rel)); err == nil {
		refuseFile("already exists; change it with old and new")
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		refuseFile(err.Error())
		return nil
	}
	return p.graded(&fileEdit{
		path: rel, mode: mode, after: after, digestAfter: digest(after),
		created: true, createdAs: as, makesDirs: missing,
	})
}

// removeFile plans the removal of a regular file, or refuses and
// returns nil.
func (p *Plan) removeFile(rel string) *fileEdit {
	before, mode, reason := readRegular(p.root, rel)
	if reason != "" {
		p.refuse(types.Refusal{Path: rel, Reason: reason})
		return nil
	}
	return &fileEdit{path: rel, mode: mode, before: before, digestBefore: digest(before), removed: true}
}

// graded returns f, or nil when the grader refuses it.
func (p *Plan) graded(f *fileEdit) *fileEdit {
	if p.opts.grade != nil {
		if rule, reason := p.opts.grade(f.path, f.before, f.after); reason != "" {
			p.refuse(types.Refusal{Path: f.path, Rule: rule, Reason: reason})
			return nil
		}
	}
	return f
}

func insideRoot(root, abs string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realRoot, real)
	return err == nil && filepath.IsLocal(rel)
}

// byteRange resolves a site's positions to offsets into content and checks that they hold
// Old, or says why not.
func (lines lineOffsets) byteRange(content []byte, s Site) (int, int, string) {
	start, ok := lines.offset(content, s.Start)
	if !ok {
		return 0, 0, fmt.Sprintf("%d:%d is not a position in the file", s.Start.Line, s.Start.Column)
	}
	end, ok := lines.offset(content, s.End)
	if !ok || end < start {
		return 0, 0, fmt.Sprintf("%d:%d is not a position in the file after the start", s.End.Line, s.End.Column)
	}
	if s.Digest != "" && ((start < len(content) && !utf8.RuneStart(content[start])) ||
		(end < len(content) && !utf8.RuneStart(content[end]))) {
		return 0, 0, "fix positions must be UTF-8 byte boundaries"
	}
	if got := string(content[start:end]); got != s.Old {
		return 0, 0, fmt.Sprintf("holds %q, not %q: the file changed since it was read", got, s.Old)
	}
	return start, end, ""
}

// lineOffsets includes the empty line after a final newline.
type lineOffsets []int

func indexLines(content []byte) lineOffsets {
	lines := make(lineOffsets, 1, bytes.Count(content, []byte{'\n'})+1)
	for offset, c := range content {
		if c == '\n' {
			lines = append(lines, offset+1)
		}
	}
	return lines
}

// offset is the byte offset of a 1-based line and column. A column may sit one past the
// line's last byte, where an exclusive end lands, but never past its terminator.
func (lines lineOffsets) offset(content []byte, at types.EditPosition) (int, bool) {
	if at.Line < 1 || at.Line > len(lines) || at.Column < 1 {
		return 0, false
	}
	lineStart := lines[at.Line-1]
	lineEnd := len(content)
	if at.Line < len(lines) {
		lineEnd = lines[at.Line] - 1
	}
	if at.Column-1 > lineEnd-lineStart {
		return 0, false
	}
	return lineStart + (at.Column - 1), true
}

// position is the 1-based line and byte column of offset.
func (lines lineOffsets) position(offset int) types.EditPosition {
	// The first line start past offset is one past the line holding it.
	line, _ := slices.BinarySearch(lines, offset+1)
	return types.EditPosition{Line: line, Column: offset - lines[line-1] + 1}
}

// compose writes spans, sorted and disjoint, into before.
func compose(before []byte, spans []span) []byte {
	// optimization: allocate the exact output size before copying.
	//   measured: BenchmarkSpliceLiteral/suffix/plan -2.66% B/op overall (benchstat, n=10).
	//   trade-off: an extra pass over spans.
	//   assumes: sorted, disjoint spans.
	size := len(before)
	for _, s := range spans {
		size += len(s.repl) - (s.end - s.start)
	}
	// Not nil even when empty: a grader reads a nil after as a removed file.
	after := make([]byte, 0, size)
	prev := 0
	for _, s := range spans {
		after = append(after, before[prev:s.start]...)
		after = append(after, s.repl...)
		prev = s.end
	}
	return append(after, before[prev:]...)
}

// digest is the `sha256:<hex>` of content.
func digest(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Refused lists every reason the plan cannot be applied, in the order found.
func (p *Plan) Refused() []types.Refusal { return slices.Clone(p.refused) }

// Files are the files the plan writes, sorted by path.
// DigestBefore is empty for a created file. Empty for a refused
// plan.
func (p *Plan) Files() []types.EditedFile {
	if len(p.refused) > 0 {
		return nil
	}
	out := make([]types.EditedFile, 0, len(p.files))
	for _, f := range p.files {
		out = append(out, types.EditedFile{Path: f.path, DigestBefore: f.digestBefore, DigestAfter: f.digestAfter, Mode: f.createdAs})
	}
	return out
}

// Spans is where every site resolved, by file then position. Empty for a refused plan.
func (p *Plan) Spans() []types.EditSpan {
	if len(p.refused) > 0 {
		return nil
	}
	var out []types.EditSpan
	for _, f := range p.files {
		out = append(out, f.spans...)
	}
	return out
}

// Digest is `sha256:` over each file's path, digest before and
// digest after, sorted by path, and each removed directory's
// entries. Two plans with one digest write the same bytes over the
// same bytes. Empty for a refused plan.
func (p *Plan) Digest() string {
	if len(p.refused) > 0 {
		return ""
	}
	h := sha256.New()
	for _, f := range p.files {
		fmt.Fprintf(h, "%s\x00%s\x00%s\n", f.path, f.digestBefore, f.digestAfter)
		fmt.Fprintf(h, "%o\n", f.mode)
	}
	for _, m := range p.moves {
		fmt.Fprintf(h, "move\x00%s\x00%s\n", m.From, m.To)
	}
	for _, d := range p.dirs {
		fmt.Fprintf(h, "rmdir\x00%s\x00%s\n", d.path, strings.Join(d.entries, "\x00"))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// MakesDirs are the workspace-relative directories [Plan.Apply]
// creates for new files, sorted, so a parent comes before its
// children. Empty for a refused plan.
func (p *Plan) MakesDirs() []string {
	if len(p.refused) > 0 {
		return nil
	}
	var dirs []string
	for _, f := range p.files {
		dirs = append(dirs, f.makesDirs...)
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}

// Kept are the files a recursive removal leaves in place, each with
// why, as the request carried them. Empty for a refused plan.
func (p *Plan) Kept() []types.Refusal {
	if len(p.refused) > 0 {
		return nil
	}
	return slices.Clone(p.kept)
}

// Apply stages every file before publishing them individually. On failure
// it attempts to restore preceding writes. Readers may see intermediate states.
func (p *Plan) Apply() error {
	if len(p.refused) > 0 {
		return ErrRefused
	}
	var made []string
	if len(p.files) == 0 && len(p.dirs) == 0 {
		return nil
	}
	root, err := os.OpenRoot(p.root)
	if err != nil {
		return err
	}
	defer root.Close()
	rename := p.opts.rename
	if rename == nil {
		rename = (*os.Root).Rename
	}
	staged := make([]string, len(p.files))
	discard := func() error {
		var errs []error
		for _, s := range staged {
			if s != "" {
				errs = append(errs, root.Remove(s))
			}
		}
		return errors.Join(append(errs, removeDirs(root, made))...)
	}
	for _, dir := range p.MakesDirs() {
		err := root.Mkdir(dir, createdDirMode)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return errors.Join(fmt.Errorf("make %s, nothing written: %w", dir, err), discard())
		}
		if err == nil {
			made = append(made, dir)
		}
	}
	if err := p.stageAll(root, staged); err != nil {
		return errors.Join(err, discard())
	}
	if p.opts.spend != nil {
		for _, f := range p.files {
			if rule, reason := p.opts.spend(f.path, f.before, f.after); reason != "" {
				p.refuse(types.Refusal{Path: f.path, Rule: rule, Reason: reason})
				return errors.Join(ErrRefused, discard())
			}
		}
	}
	if err := p.checkDirsUnchanged(root); err != nil {
		return errors.Join(ErrRefused, err, discard())
	}
	for i, f := range p.files {
		err := checkUnchanged(root, f)
		if err == nil {
			switch {
			case f.removed:
				err = root.Remove(f.path)
			case f.created:
				err = root.Link(staged[i], f.path)
			default:
				err = rename(root, staged[i], f.path)
			}
		}
		if err != nil {
			failed := fmt.Errorf("edit: write %s: %w", f.path, err)
			rerr := errors.Join(restore(root, rename, p.files[:i]), discard())
			if rerr != nil {
				return errors.Join(failed, fmt.Errorf("%w: %w", ErrRestoreFailed, rerr))
			}
			return fmt.Errorf("every file written before it was restored: %w", failed)
		}
		if !f.created {
			staged[i] = ""
		}
	}
	made = nil
	if err := p.removeDirsPlanned(root); err != nil {
		return errors.Join(err, discard())
	}
	return discard()
}

// removeDirs removes the directories Apply made, innermost first.
// stagers bounds the files staged at once. A stage ends in a sync,
// which waits on the disk, so staging in turn costs one wait per file.
const stagers = 8

// stageAll stages every file the plan writes and records each temp
// name in staged at the file's index. It returns the failure of the
// first file in plan order; the others stay recorded for discarding.
func (p *Plan) stageAll(root *os.Root, staged []string) error {
	errs := make([]error, len(p.files))
	slots := make(chan struct{}, stagers)
	var wg sync.WaitGroup
	for i, f := range p.files {
		if f.removed {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			staged[i], errs[i] = stage(root, f.path, f.after, f.mode)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return fmt.Errorf("stage %s, nothing written: %w", p.files[i].path, err)
		}
	}
	return nil
}

func removeDirs(root *os.Root, made []string) error {
	var errs []error
	for _, d := range slices.Backward(made) {
		if err := root.Remove(d); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// checkUnchanged refuses a file another writer changed between Resolve and its rename,
// which the rename would otherwise silently discard.
func checkUnchanged(root *os.Root, f *fileEdit) error {
	if f.created {
		if _, err := root.Lstat(f.path); !errors.Is(err, fs.ErrNotExist) {
			return errors.New("created on disk since it was planned")
		}
		return nil
	}
	info, err := root.Lstat(f.path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != f.mode {
		return errors.New("file type or permissions changed since planning")
	}
	now, err := root.ReadFile(f.path)
	if err != nil {
		return err
	}
	if d := digest(now); d != f.digestBefore {
		return fmt.Errorf("changed on disk since it was read (%s, was %s)", d, f.digestBefore)
	}
	return nil
}

func restore(root *os.Root, rename func(*os.Root, string, string) error, files []*fileEdit) error {
	var errs []error
	for _, f := range files {
		if f.created {
			if err := root.Remove(f.path); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", f.path, err))
			}
			continue
		}
		s, err := stage(root, f.path, f.before, f.mode)
		if err == nil && f.removed {
			err = errors.Join(root.Link(s, f.path), root.Remove(s))
		} else if err == nil {
			err = rename(root, s, f.path)
			if err != nil {
				err = errors.Join(err, root.Remove(s))
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f.path, err))
		}
	}
	return errors.Join(errs...)
}

// stage writes content to a synced temp sibling of abs, so the rename that lands it stays
// on one filesystem.
func stage(root *os.Root, rel string, content []byte, mode fs.FileMode) (string, error) {
	name := path.Join(path.Dir(rel), fmt.Sprintf(".%s.magus-edit-%s", path.Base(rel), rand.Text()))
	tmp, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = tmp.Write(content)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", errors.Join(err, root.Remove(name))
	}
	return name, nil
}

// FormatRefusal renders a refusal as one line.
func FormatRefusal(r types.Refusal) string {
	var b strings.Builder
	switch {
	case r.Path != "" && r.Line > 0:
		fmt.Fprintf(&b, "%s:%d:%d: ", r.Path, r.Line, r.Column)
	case r.Path != "":
		b.WriteString(r.Path + ": ")
	}
	b.WriteString(r.Reason)
	if r.Rule != "" {
		fmt.Fprintf(&b, " [%s]", r.Rule)
	}
	return b.String()
}
