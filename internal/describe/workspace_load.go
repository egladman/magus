package describe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

// loadSkipDirs are the directory names the walk never descends. Every one of them holds
// a foreign or generated tree, and a magusfile inside one is not a magusfile THIS
// workspace loads: it belongs to a vendored dependency, a sibling checkout parked under
// .claude/worktrees, or a package manager's cache.
var loadSkipDirs = []string{
	".claude", ".git", ".hg", ".jj", ".magus", ".sl",
	"__pycache__", "dist", "node_modules", "target", "vendor",
}

// magusYAML and the two magusfile forms, spelled once. FindAll in internal/interp owns
// the same two forms for LOADING them; this package cannot import it (interp reaches the
// engine, and the guard and the job store both read this), so the names are repeated and
// the divergence risk is stated rather than hidden.
const (
	magusYAML     = "magus.yaml"
	magusfileName = "magusfile.buzz"
	magusfilesDir = "magusfiles"
)

// WorkspaceLoadFiles names every file under root that magus must READ before any target
// in the workspace can run: each project's magusfile (either the single-file
// magusfile.buzz or the magusfiles/ directory form), the magus.yaml beside it, and every
// workspace-local spell source those magusfiles import.
//
// It is the classification behind the shared-checkout refusal, and the reason that
// refusal is not a hardcoded list. A half-saved file in this set does not break the
// worker that saved it; it breaks the WORKSPACE, so every other worker in the checkout
// loses `magus run`, `magus ls` and its own tests until the save lands. Which files those
// are is a fact about the tree, and a workspace that adds a project or a spell adds to
// this set without anyone remembering to.
//
// Paths are workspace-relative, slash-separated and sorted, and only files that EXIST are
// returned: an import that resolves to nothing cannot be half-saved.
//
// STATIC, like the rest of this package: the imports are read off the parsed source and
// no target body runs, so the answer is the same whether or not the workspace currently
// loads. That matters here more than anywhere else, since the case this serves is a
// workspace that has already stopped loading.
func WorkspaceLoadFiles(root string) []string {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	found := map[string]bool{}
	add := func(rel string) {
		if rel == "" {
			return
		}
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			return
		}
		found[rel] = true
	}
	for _, dir := range loadDirs(root) {
		add(path.Join(dir, magusYAML))
		for _, src := range magusfileSources(root, dir) {
			add(src)
			for _, spell := range importedSpellSources(root, src) {
				add(spell)
			}
		}
	}
	out := make([]string, 0, len(found))
	for rel := range found {
		out = append(out, rel)
	}
	slices.Sort(out)
	return out
}

// IsProjectRoot reports whether rel, a workspace-relative directory, is the root of a
// project this workspace loads: it holds a magusfile in either form, or a magus.yaml. A
// directory under one of loadSkipDirs is never one, for the reason loadDirs skips them.
func IsProjectRoot(root, rel string) bool {
	rel = path.Clean(filepath.ToSlash(rel))
	for _, seg := range strings.Split(rel, "/") {
		if slices.Contains(loadSkipDirs, seg) {
			return false
		}
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	for _, name := range []string{magusfileName, magusYAML} {
		if info, err := os.Stat(filepath.Join(abs, name)); err == nil && !info.IsDir() {
			return true
		}
	}
	entries, err := filepath.Glob(filepath.Join(abs, magusfilesDir, "*.buzz"))
	return err == nil && len(entries) > 0
}

// loadDirs returns every workspace-relative directory the walk considers, "." first.
// Skipping loadSkipDirs is what keeps a vendored tree's magusfile, and a sibling
// worktree parked under .claude, out of this workspace's load set.
func loadDirs(root string) []string {
	dirs := []string{"."}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		// An unreadable directory holds no load file this walk can name, and a classifier
		// that fails on one would be useless exactly where it is needed: the case it
		// serves is a workspace already in a state nothing else can read.
		if err != nil || d == nil || !d.IsDir() {
			return nil //nolint:nilerr // see above: a directory this walk cannot read declares nothing
		}
		rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimPrefix(p, root)), "/")
		if rel == "" {
			return nil
		}
		if slices.Contains(loadSkipDirs, d.Name()) {
			return filepath.SkipDir
		}
		dirs = append(dirs, rel)
		return nil
	})
	return dirs
}

// magusfileSources returns dir's magusfile sources, workspace-relative. The directory
// form wins where both exist, matching the load path, which refuses the pair outright:
// this is a classifier and never the thing that reports that conflict.
func magusfileSources(root, dir string) []string {
	abs := filepath.Join(root, filepath.FromSlash(dir))
	if entries, err := filepath.Glob(filepath.Join(abs, magusfilesDir, "*.buzz")); err == nil && len(entries) > 0 {
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			out = append(out, path.Join(dir, magusfilesDir, filepath.Base(e)))
		}
		slices.Sort(out)
		return out
	}
	return []string{path.Join(dir, magusfileName)}
}

// importedSpellSources resolves src's path-style imports to workspace-local spell
// sources, workspace-relative.
//
// The resolution mirrors the loader's: a bare `import "spells/house"` is searched at every
// level from the workspace root down to the importing file's own directory, in both
// accepted layouts (`<path>.buzz` and `<path>/spell.buzz`). Unlike the loader this keeps
// EVERY level that exists rather than the root-most one alone: precedence decides which
// source the workspace binds, and a shadowing source is still a file whose half-saved
// state stops the load.
func importedSpellSources(root, src string) []string {
	body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(src)))
	if err != nil {
		return nil
	}
	prog, perr := buzz.ParseEmbedded(string(body))
	if perr != nil || prog == nil {
		return nil // best-effort, as Extract is: an unparsable source yields nothing
	}
	var out []string
	for _, stmt := range prog.Stmts {
		imp, ok := stmt.(*ast.ImportStmt)
		if !ok || !localSpellImport(imp.Path) {
			continue
		}
		for _, level := range spellSearchLevels(path.Dir(src)) {
			for _, rel := range []string{imp.Path + ".buzz", path.Join(imp.Path, "spell.buzz")} {
				candidate := path.Join(level, rel)
				if _, serr := os.Stat(filepath.Join(root, filepath.FromSlash(candidate))); serr == nil {
					out = append(out, candidate)
				}
			}
		}
	}
	return out
}

// localSpellImport reports whether an import path can name a workspace-local spell
// source. The three reserved prefixes are resolved by the runtime and live in no file a
// worker can save: a built-in spell is compiled into the binary, a project import names
// another magusfile, and a host module is Go. A remote spell lives in the user cache.
func localSpellImport(p string) bool {
	if p == "" || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") || path.IsAbs(p) || spell.IsRemoteImport(p) {
		return false
	}
	for _, reserved := range []string{"magus/", "project/", "std/"} {
		if strings.HasPrefix(p, reserved) {
			return false
		}
	}
	return true
}

// spellSearchLevels returns the directory chain from the workspace root down to dir,
// root-most first, as workspace-relative paths.
func spellSearchLevels(dir string) []string {
	levels := []string{"."}
	if dir = path.Clean(dir); dir == "." || dir == "/" {
		return levels
	}
	parts := strings.Split(dir, "/")
	for i := range parts {
		levels = append(levels, path.Join(parts[:i+1]...))
	}
	return levels
}

// BrokenImport is an import in File that resolved to Source before a plan and to nothing
// after. MovedTo is empty for a removal. A set Reason means File could not be read or
// parsed, so whether it holds such an import is unknown.
type BrokenImport struct {
	File    string
	Line    int
	Column  int
	Import  string
	Source  string
	MovedTo string
	Reason  string
}

// ImportsAfter reads the tree under root as a plan would leave it, edits holding new
// bytes, nil for a removal. It returns each import a magusfile, or a source one reaches,
// would hold whose source the plan takes away.
//
// It is static, as WorkspaceLoadFiles is: nothing runs, so it answers for a plan that
// leaves the workspace unable to load.
func ImportsAfter(root string, moves []types.Move, removes []string, edits map[string][]byte) []BrokenImport {
	t := plannedTree{root: root, gone: map[string]bool{}, movedTo: map[string]string{}, movedFrom: map[string]string{}, written: edits}
	var stems []string
	take := func(rel string) {
		t.gone[rel] = true
		if base := path.Base(rel); base == "spell.buzz" {
			stems = append(stems, path.Base(path.Dir(rel)))
		} else if strings.HasSuffix(base, ".buzz") {
			stems = append(stems, strings.TrimSuffix(base, ".buzz"))
		}
	}
	for _, m := range moves {
		take(m.From)
		t.movedTo[m.From], t.movedFrom[m.To] = m.To, m.From
	}
	for _, rel := range removes {
		take(rel)
	}
	if len(stems) == 0 {
		return nil
	}
	var out []BrokenImport
	seen := map[string]bool{}
	queue := t.entries()
	for len(queue) > 0 {
		e := queue[0]
		queue = queue[1:]
		if seen[e.file] {
			continue
		}
		seen[e.file] = true
		body, ok, err := t.read(e.file)
		if err != nil {
			out = append(out, undecided(e.file, body, stems, fmt.Sprintf("cannot be read: %v", err)))
			continue
		}
		if !ok {
			continue
		}
		prog, perr := buzz.ParseEmbedded(string(body))
		if perr != nil || prog == nil {
			out = append(out, undecided(e.file, body, stems, fmt.Sprintf("does not parse: %v", perr)))
			continue
		}
		for _, stmt := range prog.Stmts {
			imp, isImport := stmt.(*ast.ImportStmt)
			if !isImport {
				continue
			}
			found, broken := t.resolve(e, imp)
			for _, rel := range found {
				queue = append(queue, loadEntry{file: rel, project: e.project})
			}
			if broken.Source != "" {
				out = append(out, broken)
			}
		}
	}
	return slices.DeleteFunc(out, func(b BrokenImport) bool { return b.File == "" })
}

// undecided is the unknown answer for a file it could not read or parse. It is the zero
// BrokenImport when the bytes name no taken stem: an import must spell its file's stem.
func undecided(file string, body []byte, stems []string, why string) BrokenImport {
	if body != nil && !slices.ContainsFunc(stems, func(stem string) bool { return strings.Contains(string(body), stem) }) {
		return BrokenImport{}
	}
	return BrokenImport{File: file, Reason: why}
}

// plannedTree is the tree under root with a plan's moves, removals and writes laid over it.
type plannedTree struct {
	root      string
	gone      map[string]bool
	movedTo   map[string]string // source to destination
	movedFrom map[string]string // destination to source
	written   map[string][]byte
}

// loadEntry is a load file and the project directory whose magusfile reached it. The
// loader also searches that directory for a relative import.
type loadEntry struct{ file, project string }

func (t plannedTree) read(rel string) ([]byte, bool, error) {
	if body, ok := t.written[rel]; ok {
		return body, body != nil, nil
	}
	if from, ok := t.movedFrom[rel]; ok {
		rel = from
	} else if t.gone[rel] {
		return nil, false, nil
	}
	body, err := os.ReadFile(filepath.Join(t.root, filepath.FromSlash(rel)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return body, err == nil, err
}

func (t plannedTree) exists(rel string) bool {
	if body, ok := t.written[rel]; ok {
		return body != nil
	}
	if _, ok := t.movedFrom[rel]; ok {
		return true
	}
	return !t.gone[rel] && t.existedBefore(rel)
}

func (t plannedTree) existedBefore(rel string) bool {
	info, err := os.Stat(filepath.Join(t.root, filepath.FromSlash(rel)))
	return err == nil && !info.IsDir()
}

// entries are the magusfile sources of every project directory after the plan, the
// directories a plan writes into included.
func (t plannedTree) entries() []loadEntry {
	dirs := loadDirs(t.root)
	added := make([]string, 0, len(t.written)+len(t.movedFrom))
	for rel := range t.written {
		added = append(added, rel)
	}
	for rel := range t.movedFrom {
		added = append(added, rel)
	}
	slices.Sort(added)
	for _, rel := range added {
		for dir := path.Dir(rel); dir != "." && !slices.Contains(dirs, dir); dir = path.Dir(dir) {
			dirs = append(dirs, dir)
		}
	}
	var out []loadEntry
	for _, dir := range dirs {
		form := path.Join(dir, magusfilesDir)
		var sources []string
		if found, err := filepath.Glob(filepath.Join(t.root, filepath.FromSlash(form), "*.buzz")); err == nil {
			for _, f := range found {
				sources = append(sources, path.Join(form, filepath.Base(f)))
			}
		}
		for _, rel := range added {
			if path.Dir(rel) == form && path.Ext(rel) == ".buzz" {
				sources = append(sources, rel)
			}
		}
		sources = slices.DeleteFunc(sources, func(rel string) bool { return !t.exists(rel) })
		if len(sources) == 0 {
			sources = []string{path.Join(dir, magusfileName)}
		}
		slices.Sort(sources)
		for _, rel := range slices.Compact(sources) {
			out = append(out, loadEntry{file: rel, project: dir})
		}
	}
	return out
}

// resolve returns the files imp reaches after the plan, or, reaching none, the break when
// the plan took away a file it reached before.
func (t plannedTree) resolve(e loadEntry, imp *ast.ImportStmt) ([]string, BrokenImport) {
	candidates := importCandidates(e, imp.Path)
	found := slices.DeleteFunc(slices.Clone(candidates), func(rel string) bool { return !t.exists(rel) })
	if len(found) > 0 {
		return found, BrokenImport{}
	}
	for _, rel := range candidates {
		if t.gone[rel] && t.existedBefore(rel) {
			return nil, BrokenImport{File: e.file, Line: imp.Line, Column: imp.Col, Import: imp.Path, Source: rel, MovedTo: t.movedTo[rel]}
		}
	}
	return nil, BrokenImport{}
}

// importCandidates are the workspace files p may name from e. The loader searches a
// relative import in the importer's directory, then the project's.
func importCandidates(e loadEntry, p string) []string {
	var out []string
	switch {
	case strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../"):
		for _, dir := range []string{path.Dir(e.file), e.project} {
			out = append(out, path.Join(dir, p+".buzz"))
		}
	case localSpellImport(p):
		for _, level := range spellSearchLevels(path.Dir(e.file)) {
			out = append(out, path.Join(level, p+".buzz"), path.Join(level, p, "spell.buzz"))
		}
	}
	return slices.DeleteFunc(slices.Compact(out), func(rel string) bool { return rel == ".." || strings.HasPrefix(rel, "../") })
}
