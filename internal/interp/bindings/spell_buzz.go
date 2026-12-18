package bindings

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/parsecache"
	"github.com/egladman/magus/internal/spell"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/std"
)

// CheckSpellFile compiles the Buzz spell at path without registering it and returns
// why it fails to load. Import resolution swallows that error (see
// loadLocalBuzzSpell), so a caller that must see every broken spell asks here. A
// module that is not a spell is not a failure.
func CheckSpellFile(ctx context.Context, path string) error {
	_, _, err := compileBuzzSpell(ctx, path)
	if errors.Is(err, spell.ErrNotASpell) {
		return nil
	}
	return err
}

func compileBuzzSpell(ctx context.Context, path string) (spells.Descriptor, string, error) {
	// Every import statement reaches the resolver, even of a module already loaded, so
	// a library imported by ten files would otherwise be read ten times to learn the
	// same answer. The answers last as long as the load or run that attached the probes.
	probes := interp.ImportProbesFromContext(ctx)
	approved := spellReader(ctx)
	if approved == nil && probes.NotSpell(path) {
		return spells.Descriptor{}, "", spell.ErrNotASpell
	}
	src, stamp, err := readSpellSource(path, approved)
	if err != nil {
		return spells.Descriptor{}, "", fmt.Errorf("load spell %q: %w", path, err)
	}
	if approved == nil {
		interp.LogSource(ctx, path, []byte(src))
	}
	// A spell exports mgs_getName, and only the file's own source can export a name, so
	// without the text it is a plain module. Executing one to find that out doubled the
	// cost of every bare-path library import, since the file search runs it again.
	if !strings.Contains(src, spell.NameFunc) {
		// A mark is checked against a stat of the disk, which an approved read has not taken.
		if stamp != nil {
			probes.MarkNotSpell(path, stamp.Size(), stamp.ModTime())
		}
		return spells.Descriptor{}, "", spell.ErrNotASpell
	}
	// The importing directory is a search root for the spell's own imports.
	var importer string
	if source := interp.SourceFromContext(ctx); source != nil {
		importer = source.Dir
	}
	if spec, notSpell, known := probes.SpellAt(path, importer, src); known {
		if notSpell {
			return spells.Descriptor{}, "", spell.ErrNotASpell
		}
		return spec, src, nil
	}
	resolved, err := resolveWithModules(ctx, src, filepath.Dir(path))
	if err == nil {
		var spec spells.Descriptor
		if spec, err = resolved.Descriptor(); err == nil {
			// The VM polls cancellation only every few hundred jumps, so a short
			// compile under a cut-short step succeeds; its answer is not trusted.
			if ctx.Err() == nil {
				probes.RecordSpellAt(path, importer, src, spec)
			}
			return spec, src, nil
		}
	}
	if errors.Is(err, spell.ErrNotASpell) && ctx.Err() == nil {
		probes.RecordNotSpellAt(path, importer, src)
	}
	return spells.Descriptor{}, "", fmt.Errorf("load spell %q: %w", path, hint.ExplainImplicitMagus(err))
}

// readSpellSource reads the spell file and returns the stat taken from the open file
// before the read, the stamp a not-a-spell mark is checked against. Through a non-nil
// read nothing is statted, and the stamp is nil.
func readSpellSource(path string, read func(string) ([]byte, error)) (string, fs.FileInfo, error) {
	if read != nil {
		data, err := read(path)
		return string(data), nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return "", nil, err
	}
	return string(data), info, nil
}

// loadBuzzSpell reads, extracts (with host modules registered), and idempotently
// registers a Buzz spell with handler op support, returning its spec and the
// registered driver. This is the single place a Buzz spell becomes a registered
// spell — whether reached by `import "spells/<name>"` or the remote-cache
// resolver — so every imported Buzz spell carries handler ops uniformly, not
// only those wired through the cache.
//
// Registering at load time (rather than deferring to project bind) is what lets
// the handler op invoker capture the spell source; the spec-only handle
// can't. Op bodies re-read their inputs each invocation, so a fixed captured
// source is correct, and the registration is idempotent for re-imports.
func loadBuzzSpell(ctx context.Context, path string) (spells.Descriptor, *spells.Spell, error) {
	spec, sp, err := newBuzzSpell(ctx, path)
	if err != nil {
		return spells.Descriptor{}, nil, err
	}
	// Register-if-absent (not Lookup-then-Register): two imports of the same spell
	// racing here must not both reach RegisterSpell's duplicate panic. First wins;
	// a re-import gets the existing handle. Op bodies re-read inputs per call, so a
	// fixed captured source is correct.
	return spec, registerSpell(ctx, sp), nil
}

// newBuzzSpell compiles the Buzz spell at path into a spell that is not yet
// registered, so an override of an embedded spell can replace the entry by name where
// loadBuzzSpell would keep the first one.
func newBuzzSpell(ctx context.Context, path string) (spells.Descriptor, *spells.Spell, error) {
	spec, src, err := compileBuzzSpell(ctx, path)
	if err != nil {
		return spells.Descriptor{}, nil, err
	}
	sp := spells.New(spec.Name, append(localSpellBaseOptions(spec),
		spells.WithInvoker(newBuzzSpellInvoker(spec)), spells.WithFuncSource(src), spells.WithAssets(os.DirFS(filepath.Dir(path))))...)
	return spec, sp, nil
}

// resolveWithModules runs the spell module in a session with the host modules registered,
// the load-time twin of execSpellSource's session, then resolves its mgs_ functions.
// dir is the spell's own directory, on the import search path so sibling helper modules
// resolve during discovery.
func resolveWithModules(ctx context.Context, src, dir string) (spell.Resolved, error) {
	roots := []string{dir}
	if source := interp.SourceFromContext(ctx); source != nil && source.Dir != dir {
		roots = append(roots, source.Dir)
	}
	prelude, err := std.PreludeOption()
	if err != nil {
		return spell.Resolved{}, err
	}
	opts := []buzz.Option{buzz.WithEmbedded(), buzz.WithParseCache(parsecache.Shared()), buzz.WithSearchPaths(spellSearchPaths(roots...)...), prelude}
	// The modules beside an approved spell come from its revision too.
	approved := spellReader(ctx)
	if approved != nil {
		opts = append(opts, interp.ImportExists(approved))
	}
	sess := buzz.NewSession(ctx, opts...)
	defer sess.Close()
	if approved == nil {
		approved = func(path string) ([]byte, error) {
			data, err := os.ReadFile(path)
			if err == nil {
				interp.LogSource(ctx, path, data)
			}
			return data, err
		}
	}
	sess.SetSourceReader(approved)
	interp.AttachSessionObservers(ctx, sess, interp.ModeSpell)
	sess.AddCompileObserver(buzz.ProfileFromContext(ctx))
	// A spell gets SCRIPT mode, the same one `magus buzz` sees: the members that
	// declare into a workspace being loaded raise MGS1022, the rest work. Without this
	// `import "magus"` fails outright with BZZ2001, which reads as "the module does not
	// exist": the failure mode buildMagus explicitly rejects for script mode.
	// Note the in-process readers (ls, targets, graph) still raise here: a spell has no
	// workspace on its context, so it must reach for the forking members (cmd, describe).
	// It registers before the modules, which set the magus enums on this namespace.
	RegisterMagusNamespace(ctx, sess)
	if err := registerMagusModules(ctx, sess); err != nil {
		return spell.Resolved{}, err
	}
	if err := interp.TimeExec(ctx, interp.ModeSpell, func() error { return sess.Exec(ctx, src) }); err != nil {
		return spell.Resolved{}, err
	}
	return spell.Resolve(ctx, sess, src)
}

// spellSearchPaths resolves imports from the candidate and its magusfile's directory.
func spellSearchPaths(roots ...string) []string {
	templates := []string{
		"?.buzz",
		filepath.Join("?", "main.buzz"),
		filepath.Join("?", "src", "main.buzz"),
		filepath.Join("?", "src", "?.buzz"),
	}
	paths := make([]string, 0, len(roots)*len(templates))
	for _, root := range roots {
		for _, t := range templates {
			paths = append(paths, filepath.Join(root, t))
		}
	}
	return paths
}

// newBuzzSpellInvoker dispatches a request against a Buzz spell: a declared command op
// (from mgs_listTargets) runs its command through the shared bridge, and any other name is
// a no-op, the fan-out skip of a target the spell does not declare. Provider ops and the
// harness contract's functions do not come through here: they go through CallOp and
// callHarness.
func newBuzzSpellInvoker(spec spells.Descriptor) func(context.Context, spells.InvokeRequest) (any, error) {
	return func(ctx context.Context, req spells.InvokeRequest) (any, error) {
		if _, ok := spec.Ops[req.Target]; ok {
			return dispatchOp(ctx, spec, req)
		}
		return nil, nil
	}
}
