package bindings

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/parsecache"
	"github.com/egladman/magus/internal/spell"
	remotespell "github.com/egladman/magus/internal/spell/remote"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

// resolveProjectImport resolves `import "project/<path>"` to a module of the named
// project's targets, each a callable cross-project handle: a function value that
// dispatches the target across the boundary when invoked, and that ctx.needs
// recognizes by identity (via ext) to declare the dependency. The path is
// dot-relative to the importing magusfile's directory (matching how the graph and
// runtime resolve cross deps). Target names are read statically by scanning the
// dependency's `export fun` declarations — no VM load, so no import-time recursion.
// Returns ok=false for any non-"project/" import.
func resolveProjectImport(ctx context.Context, importPath string, ext *externalHandles) (vm.Value, bool) {
	const prefix = "project/"
	if !strings.HasPrefix(importPath, prefix) {
		return vm.Null, false
	}
	raw := strings.TrimPrefix(importPath, prefix)
	src := interp.SourceFromContext(ctx)
	if src == nil || raw == "" {
		return vm.Null, false
	}
	depDir := filepath.Clean(filepath.Join(src.Dir, filepath.FromSlash(raw)))
	srcs, err := interp.FindAll(depDir)
	if err != nil {
		return vm.Null, false
	}
	norm := types.Normalize
	m := vm.NewMap()
	for _, s := range srcs {
		if s.Engine != "buzz" {
			continue
		}
		for _, f := range s.Files {
			b, rerr := os.ReadFile(f)
			if rerr != nil {
				continue
			}
			prog, perr := parsecache.Shared().ParseEmbedded(string(b))
			if perr != nil || prog == nil {
				continue
			}
			// Member key is the raw `export fun` identifier (so <alias>.build_playground
			// resolves); the handle's target is the kebab-normalized run name. Each
			// member is a real function value: invoking it dispatches the cross-project
			// target, and ctx.needs recognizes it by identity through ext.
			for _, stmt := range prog.Stmts {
				fn, ok := stmt.(*ast.FunDecl)
				if !ok || !fn.IsExported {
					continue
				}
				ref := externalTarget{Project: raw, Target: norm(fn.Name)}
				handle := vm.DirectValue(fmt.Sprintf("%s.%s", raw, fn.Name), func(callCtx context.Context, _ []vm.Value) (vm.Value, error) {
					return vm.Null, dispatchBuzzExternal(callCtx, ref)
				})
				ext.register(handle, ref)
				m.MapSet(fn.Name, handle)
			}
		}
	}
	// The reserved `.file(rel)` member: a general cross-project path resolver, not a
	// target. It returns the authoritative WORKSPACE-relative path of a file in the
	// imported project, resolved with the SAME file.ResolveImport formula describe.go
	// applies to the extracted ref, so a ctx.readsFiles(<alias>.file(...)) declaration agrees
	// between static analysis and runtime. (The extractor itself stores the path as
	// written and never resolves; resolution happens in describe.go.) The returned path is a usable value: pass it to ctx.readsFiles
	// to declare a cross-project input, or use it directly (e.g. an exec argv). It
	// registers nothing itself.
	// Set after the target loop so it reserves the name even if a target is called file.
	m.MapSet(types.CrossFileMember, vm.DirectValue(fmt.Sprintf("%s.%s", raw, types.CrossFileMember), func(callCtx context.Context, args []vm.Value) (vm.Value, error) {
		var rel string
		if len(args) > 0 && args[0].IsString() {
			rel = args[0].AsString()
		}
		joined := path.Join(raw, filepath.ToSlash(rel))
		// No workspace in context (a bare `magus buzz` script): degrade to a cleaned
		// relative path rather than error. The real run path always carries the workspace.
		ws := types.WorkspaceFromContext(callCtx)
		if ws == nil {
			return vm.StringValue(path.Clean(joined)), nil
		}
		callerRel, err := filepath.Rel(ws.Root(), src.Dir)
		if err != nil {
			return vm.StringValue(path.Clean(joined)), nil //nolint:nilerr // best-effort: degrade to the cleaned path rather than aborting the target
		}
		resolved, err := file.ResolveImport(joined, filepath.ToSlash(callerRel))
		if err != nil {
			// Match the static extractor's best-effort drop and the branches above:
			// degrade to the cleaned path rather than aborting the target at runtime.
			return vm.StringValue(path.Clean(joined)), nil //nolint:nilerr // deliberate best-effort degradation, see comment above
		}
		return vm.StringValue(resolved), nil
	}))
	return m, true
}

// resolveLocalSpellImport resolves a path-style import (e.g. "spells/hello") to a
// workspace-local spell, returning the spell handle and ok=true when a file exists
// and parses as a spell; otherwise ok=false, leaving the import to the normal file
// search. "./spells/hello" resolves as "spells/hello" does; upstream Buzz's search
// treats the two alike.
//
// Resolution walks a spells dir at every level from the workspace root down to the
// importing file's directory, root-first (see spellSearchLevels). This accrues
// spells along a nested project's path: a spell at the workspace root is shared by
// every project, one at an intermediate dir is shared by that subtree, and one next
// to a project's magusfile is private to it. Precedence is ROOT-WINS: the first
// (root-most) match is canonical, so a shared name means one spell workspace-wide.
// A deeper level defining a name an ancestor already owns is a shadow footgun,
// guarded separately by the shadow ward at preload.
//
// The walk is hermetic: a "../" import joined onto a shallow level can land above
// the workspace root, and that candidate is skipped without being probed. An import
// whose every candidate lands outside the root is refused with MGS1047.
func resolveLocalSpellImport(ctx context.Context, im *remotespell.Imports, importPath string) (vm.Value, bool) {
	probes := interp.ImportProbesFromContext(ctx)
	levels, root := spellSearchLevels(ctx)
	escapedFrom, probed := "", false
	for _, dir := range levels {
		bounded := root != "" && within(root, dir)
		// Two layouts are accepted: a flat spells/<name>.buzz, and the directory
		// convention spells/<name>/spell.buzz (preferred — keeps a spell's source
		// and any future companion files together, easy to discover).
		for _, rel := range []string{importPath + ".buzz", filepath.Join(importPath, "spell.buzz")} {
			path := rel
			if dir != "" {
				path = filepath.Join(dir, rel)
			}
			if bounded && !within(root, path) {
				escapedFrom = dir
				continue
			}
			probed = true
			m, ok, err := resolveSpellCandidate(ctx, probes, path)
			if err != nil {
				return importFailed(ctx, err)
			}
			if !ok {
				continue
			}
			if err := embeddedShadow(im, m.Name, filepath.Dir(path)); err != nil {
				return importFailed(ctx, err)
			}
			return spellHandleFromMeta(m), true
		}
	}
	if !probed && escapedFrom != "" {
		return importFailed(ctx, types.DiagnosticErrorf(types.SpellImportEscapesWorkspace,
			"import %q resolves outside the workspace: from %s it reaches above the workspace root %s, and an import never loads a file outside the root; import a path inside the workspace",
			importPath, escapedFrom, root))
	}
	return vm.Null, false
}

// ResolveSpellDirectory binds importPath to the spell at <importPath>/spell.buzz, found
// from the importing file's directory or the working directory. It returns false when
// there is none. `magus buzz --check` calls it: a file search finds only <importPath>.buzz.
func ResolveSpellDirectory(ctx context.Context, importPath string) (vm.Value, bool) {
	levels, root := spellSearchLevels(ctx)
	for _, dir := range levels {
		path := filepath.Join(dir, importPath, "spell.buzz")
		if root != "" && !within(root, path) {
			continue
		}
		m, ok, err := resolveSpellCandidate(ctx, interp.ImportProbesFromContext(ctx), path)
		if err != nil {
			return importFailed(ctx, err)
		}
		if ok {
			return spellHandleFromMeta(m), true
		}
	}
	return vm.Null, false
}

// resolveSpellCandidate loads the spell at path. The probes answer an absent file
// from a directory listing and a plain module from a stat; a compiled spell is
// remembered by compileBuzzSpell, which records nothing when the compile fails.
func resolveSpellCandidate(ctx context.Context, probes *interp.ImportProbes, path string) (spells.Descriptor, bool, error) {
	read := interp.ApprovedReader(ctx)
	found, err := spellFileExists(probes, read, path)
	if err != nil || !found {
		return spells.Descriptor{}, false, err
	}
	if read != nil {
		ctx = context.WithValue(ctx, spellReaderKey{}, read)
	}
	// loadLocalSpell absolutizes a relative path and registers the Buzz spell
	// with handler op support, so the returned handle's name resolves to a
	// handler op-capable spell whether it is bound to a project or wired as
	// the remote cache backend.
	m, ok := loadLocalSpell(ctx, path)
	return m, ok, nil
}

// spellFileExists asks read when it is non-nil, so an approved load finds the spell its
// revision holds and misses one only on disk. Any failure but absence is the error.
func spellFileExists(probes *interp.ImportProbes, read func(string) ([]byte, error), path string) (bool, error) {
	if read == nil {
		return probes.IsFile(path), nil
	}
	_, err := read(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, fmt.Errorf("read the approved %s: %w", path, err)
}

// spellReaderKey carries the reader a workspace spell's compile reads its file and the
// modules beside it through. A remote spell or a magus.yaml override still reads the disk.
type spellReaderKey struct{}

func spellReader(ctx context.Context) func(string) ([]byte, error) {
	read, _ := ctx.Value(spellReaderKey{}).(func(string) ([]byte, error))
	return read
}

// resolveRemoteSpellImport binds a spell imported by registry path from its verified
// copy under the workspace's view. It always claims the import, binding null on
// failure: returning false would let a crafted local directory answer the path.
func resolveRemoteSpellImport(ctx context.Context, im *remotespell.Imports, importPath string) (vm.Value, bool) {
	dir, err := im.Dir(importPath)
	if err != nil {
		return importFailed(ctx, err)
	}
	if _, module := im.Module(importPath); module {
		return importFailed(ctx, fmt.Errorf("remote artifact %s is a module library, and this session imports only spells by registry path", importPath))
	}
	m, ok := loadLocalSpell(ctx, filepath.Join(dir, "spell.buzz"))
	if !ok {
		return importFailed(ctx, fmt.Errorf("remote spell %s: its spell.buzz does not load as a spell", importPath))
	}
	if err := embeddedShadow(im, m.Name, dir); err != nil {
		return importFailed(ctx, err)
	}
	return spellHandleFromMeta(m), true
}

// resolveOverrideImport binds the workspace copy magus.yaml declares for importPath. An
// embedded spell's copy must carry that spell's name, and takes over its registry entry,
// so every use of the name runs the copy; a remote spell's copy registers like any
// workspace spell.
func resolveOverrideImport(ctx context.Context, im *remotespell.Imports, importPath, dir string) (vm.Value, bool) {
	spec, sp, err := newBuzzSpell(ctx, filepath.Join(dir, "spell.buzz"))
	if err != nil {
		return importFailed(ctx, types.WrapDiagnostic(types.SpellOverrideInvalid, err,
			"magus.yaml spells.%s: %s does not load as a spell: %v", importPath, dir, err))
	}
	name, embedded := strings.CutPrefix(importPath, spells.ModulePrefix)
	switch {
	case embedded && spec.Name != name:
		return importFailed(ctx, types.DiagnosticErrorf(types.SpellOverrideInvalid,
			"magus.yaml spells.%s: %s holds the spell %q, not %q, so it cannot replace it", importPath, dir, spec.Name, name))
	case embedded:
		project.DefaultSpellRegistry().ReplaceSpell(sp)
	default:
		if err := embeddedShadow(im, spec.Name, dir); err != nil {
			return importFailed(ctx, err)
		}
		project.DefaultSpellRegistry().RegisterIfAbsent(sp)
	}
	return spellHandleFromMeta(spec), true
}

// embeddedShadow refuses a workspace or remote spell carrying an embedded spell's name
// unless magus.yaml declares it as that spell's replacement. Registration is by name,
// so an undeclared one would silently bind the embedded spell under a handle that
// reads like the workspace copy.
func embeddedShadow(im *remotespell.Imports, name, dir string) error {
	if _, builtin := spell.Builtins()[name]; !builtin {
		return nil
	}
	module := spells.ModulePath(name)
	if declared, ok := im.Override(module); ok && filepath.Clean(declared) == filepath.Clean(dir) {
		return nil
	}
	return types.DiagnosticErrorf(types.SpellShadowed,
		"spell %q at %s has the name of the embedded spell %s; declare `spells: {%s: {path: <dir>}}` in magus.yaml to replace it (`magus spell pull %s <dir>` writes a copy to start from), or rename it",
		name, dir, module, module, module)
}

// importFailed claims an import the resolver could not bind, reporting err to the load
// in progress so it fails with the cause; outside a load, it is logged.
func importFailed(ctx context.Context, err error) (vm.Value, bool) {
	if !interp.ReportImportError(ctx, err) {
		slog.ErrorContext(ctx, "spell import", "err", err)
	}
	return vm.Null, true
}

// spellSearchLevels returns the directories a path-style spell import is searched
// against, in resolution order: the workspace root first, then each nested level
// down to the importing file's own directory (root-wins), then "" (the process
// cwd) as an out-of-workspace fallback for a `magus buzz` script with no workspace.
// It also returns the absolute workspace root that bounds the walk, "" without a
// workspace.
func spellSearchLevels(ctx context.Context) (levels []string, root string) {
	var start string
	if src := interp.SourceFromContext(ctx); src != nil {
		start = src.Dir
	}
	if ws := types.WorkspaceFromContext(ctx); ws != nil {
		root = absOrEmpty(ws.Root())
	}
	levels = rootFirstLevels(root, start)
	if root == "" {
		levels = append(levels, "")
	}
	return levels, root
}

// within reports whether the clean absolute path p is root or lies under it.
func within(root, p string) bool {
	rest, ok := strings.CutPrefix(p, root)
	return ok && (rest == "" || rest[0] == filepath.Separator || strings.HasSuffix(root, string(filepath.Separator)))
}

// rootFirstLevels returns the directory chain from root down to start inclusive,
// root-most first, so a root-wins search visits the shared level before nested
// ones. It is bounded to root and its descendants: an empty root yields just start
// (or nothing), and a start outside root yields only start, so the walk never
// escapes the workspace.
func rootFirstLevels(root, start string) []string {
	absStart := absOrEmpty(start)
	absRoot := absOrEmpty(root)
	if absStart == "" {
		if absRoot != "" {
			return []string{absRoot}
		}
		return nil
	}
	if absRoot == "" || !within(absRoot, absStart) {
		return []string{absStart} // importing file is outside the workspace root
	}
	var up []string
	for cur := absStart; ; cur = filepath.Dir(cur) {
		up = append(up, cur)
		if cur == absRoot {
			break
		}
	}
	slices.Reverse(up)
	return up
}

// absOrEmpty returns filepath.Abs(p), or p unchanged when it cannot be resolved,
// or "" for an empty input.
func absOrEmpty(p string) string {
	if p == "" {
		return ""
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}
