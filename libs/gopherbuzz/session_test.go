package buzz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/libs/diagnostics"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/token"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestAChildReadsTheModulesItsParentDeclared(t *testing.T) {
	ctx := context.Background()
	p, err := ParsePrelude("import Result from \"m\";\n")
	require.NoError(t, err)
	parent := NewSession(ctx, WithPrelude(p))
	defer func() { _ = parent.Close() }()
	parent.SetModuleDecls("m", "export object Result::<T> { value: T? = null }\n")

	child := parent.NewChild()
	defer func() { _ = child.Close() }()
	require.NoError(t, child.Exec(ctx, "final r: Result::<int> = Result::<int>{ value = 2 };\nfinal got = r.value!;\n"))
	assert.Equal(t, "2", child.GetGlobal("got").String())
}

func TestAChildsDeclarationsStayInTheChild(t *testing.T) {
	ctx := context.Background()
	parent := NewSession(ctx)
	defer func() { _ = parent.Close() }()
	child := parent.NewChild()
	defer func() { _ = child.Close() }()
	child.SetModuleDecls("only", "export fun one() > int { return 1; }\n")

	require.NoError(t, child.Exec(ctx, "import \"only\";\n"))
	assert.Error(t, parent.Exec(ctx, "import \"only\";\n"))
}

func TestSelectiveSourceImport(t *testing.T) {
	const src = `namespace fixture;
final secret = 20;
export final extra = 3;
export fun twice() > int { return secret * 2; }
export object Box { n: int = 2, }
`
	for _, source := range []string{"file", "declarations"} {
		t.Run(source, func(t *testing.T) {
			ctx := context.Background()
			s := NewSession(ctx, WithEmbedded())
			defer s.Close()
			if source == "file" {
				dir := t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "fixture.buzz"), []byte(src), 0644))
				s.SetIncludeDirs([]string{dir})
			} else {
				s.SetModuleDecls("fixture", src)
			}
			require.NoError(t, s.Exec(ctx, `import twice, Box from "fixture"; final sum = twice() + Box{}.n;`))
			assert.Equal(t, "42", s.Globals()["sum"].String())
			for _, hidden := range []string{"extra", "secret", "fixture"} {
				assert.NotContains(t, s.Globals(), hidden)
			}
			assert.ErrorContains(t, s.Exec(ctx, `import secret from "fixture";`), "no exported member")
			require.NoError(t, s.Exec(ctx, `import extra from "fixture"; final n = extra;`))
			assert.Equal(t, "3", s.Globals()["n"].String())
		})
	}
}

func TestStrictGenericCallRequiresTypeArguments(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx)
	defer s.Close()
	const decl = `fun id::<T>(v: T) > T { return v; }`
	require.NoError(t, s.Exec(ctx, decl+` final n: int = id::<int>(7);`))
	assert.Equal(t, "7", s.Globals()["n"].String())
	assert.ErrorContains(t, s.Exec(ctx, decl+` final n: int = id(7);`), "requires explicit type arguments")
}

func TestImportedOptionalAndInferredGenericCall(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	defer s.Close()
	s.SetModuleDecls("maybe", `namespace maybe; export fun number() > int? { return null; }`)
	require.NoError(t, s.Exec(ctx, `import "maybe"; fun id::<T>(v: T) > T { return v; } final n: int = id(maybe\number() ?? 7);`))
	assert.Equal(t, "7", s.Globals()["n"].String())
	assert.Error(t, s.Exec(ctx, `import "maybe"; fun invalid() > int { return maybe\number(); }`))
}

// TestImport_AliasKeepsAnExportThatShadowsTheImporter covers an aliased module
// exporting a name the importer already bound. The parent globals are copied into
// the module's sub-session so it can see host APIs, and the alias map used to skip
// every one of those names, so the module's own export was missing and the
// qualified call read null. A second alias of the same file reads the cached map.
func TestImport_AliasKeepsAnExportThatShadowsTheImporter(t *testing.T) {
	dir := writeTxtar(t, `
-- cursor.buzz --
export fun id() > str { return "spell"; }
-- lib.buzz --
export fun cursor(n: int) > int { return n + 1; }
export fun other(n: int) > int { return n + 2; }
`)

	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetIncludeDirs([]string{dir})

	require.NoError(t, sess.Exec(ctx, `
import "cursor";
import "lib" as lib;
import "lib" as again;
final fromLib = lib\cursor(1);
final fromAgain = again\cursor(1);
final other = lib\other(1);
final spell = cursor\id();
`))
	globals := sess.Globals()
	for name, want := range map[string]string{
		"fromLib":   "2",
		"fromAgain": "2",
		"other":     "3",
		"spell":     "spell",
	} {
		got, ok := globals[name]
		require.True(t, ok, "%s not set", name)
		assert.Equal(t, want, got.String(), name)
	}
}

func TestSession_GetGlobalFindsANamespacedEntrysUnexportedMain(t *testing.T) {
	s := NewSession(context.Background())
	require.NoError(t, s.Exec(context.Background(), "namespace x;\nfun main(args: [str]) > int { return 3; }\n"))
	assert.True(t, s.GetGlobal("main").IsFun(), "a main the namespace hides is still the script's entry")
}

func TestSession_DiagnosticsKeepTheReasonOfAnUnterminatedInterpolation(t *testing.T) {
	s := NewSession(context.Background())
	diags := s.Diagnostics("var s = \"a { b\";\n")
	require.Len(t, diags, 1)
	assert.Contains(t, diags[0].Msg, "unterminated interpolation")
}

func TestNewSession(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	require.NotNil(t, s, "NewSession returned nil")
	assert.NotNil(t, s.Targets(), "Targets() should return a non-nil map")
}

func TestSession_ExecSimpleAssignment(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	require.NoError(t, s.Exec(context.Background(), `var x: int = 42;`), "Exec")
	globals := s.Globals()
	v, ok := globals["x"]
	require.True(t, ok, "global 'x' not found after exec")
	require.True(t, v.IsInt(), "x.IsInt() = false, got Kind() = %q", v.Kind())
	assert.Equal(t, int64(42), v.AsInt(), "x.AsInt()")
}

func TestSession_EvalExpression(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	// Use a function that returns a value to test Eval's return path.
	require.NoError(t, s.Exec(context.Background(), `fun sum() > int { return 1 + 2; }`), "Exec")
	v, err := s.Eval(context.Background(), `return sum()`)
	require.NoError(t, err, "Eval(return sum())")
	require.True(t, v.IsInt(), "Eval(return sum()) = %v, want 3", v)
	assert.Equal(t, int64(3), v.AsInt(), "Eval(return sum()) = %v, want 3", v)
}

func TestSession_NativeModule(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	mod := vm.NewMap()
	mod.MapSet("answer", vm.IntValue(42))
	// Host registers the module under an import path; it resolves with no file
	// on disk and no include dirs configured.
	s.SetNativeModule("example/demo", mod)

	require.NoError(t, s.Exec(context.Background(), `
import "example/demo";
var x = demo\answer;
`), "Exec")
	v, ok := s.Globals()["x"]
	require.True(t, ok, "global 'x' not bound; native import did not resolve")
	require.True(t, v.IsInt(), "x = %v, want 42", v)
	assert.Equal(t, int64(42), v.AsInt(), "x = %v, want 42", v)
}

// TestExecUnusedImportStillRuns is the whole point of warning rather than erroring on
// an unused import (BZZ3001): Exec must still run the program and return no error.
func TestExecUnusedImportStillRuns(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	s.SetNativeModule("unused/mod", vm.NewMap())

	err := s.Exec(context.Background(), `import "unused/mod";
var x = 1;`)
	require.NoError(t, err, "Exec must not fail on an unused import")
	v, ok := s.Globals()["x"]
	require.True(t, ok, "global 'x' not bound; the program did not actually run")
	assert.Equal(t, int64(1), v.AsInt())
}

// TestCompileUnusedImportStillCompiles is Compile's sibling of the Exec test above.
func TestCompileUnusedImportStillCompiles(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	s.SetNativeModule("unused/mod", vm.NewMap())

	_, err := s.Compile(`import "unused/mod";`)
	require.NoError(t, err, "Compile must not fail on an unused import")
}

func TestSession_ModuleResolver(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	mod := vm.NewMap()
	mod.MapSet("answer", vm.IntValue(7))
	// The resolver gets first refusal on a path-style import that is neither
	// bound nor a native module; it binds the returned module under the
	// path's basename.
	var gotPath string
	s.SetModuleResolver(func(importPath string) (vm.Value, bool) {
		gotPath = importPath
		if importPath == "spells/widget" {
			return mod, true
		}
		return vm.Null, false
	})

	require.NoError(t, s.Exec(context.Background(), `
import "spells/widget";
var x = widget.answer;
`), "Exec")
	assert.Equal(t, "spells/widget", gotPath, "resolver called with %q", gotPath)
	v, ok := s.Globals()["x"]
	require.True(t, ok, "global 'x' not bound; resolver import did not resolve")
	require.True(t, v.IsInt(), "x = %v, want 7", v)
	assert.Equal(t, int64(7), v.AsInt(), "x = %v, want 7", v)
}

// The file a host names loads as a file import, ahead of the module resolver. Its types
// reach the importer's checker, and its sibling resolves beside it.
func TestSession_ImportFile(t *testing.T) {
	lib := filepath.Join(t.TempDir(), "reg.example", "team", "widget")
	require.NoError(t, os.MkdirAll(lib, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(lib, "helper.buzz"), []byte(`export fun twice(n: int) > int { return n * 2; }`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(lib, "widget.buzz"), []byte(`import "helper";
export object Part { size: int }
export fun make(n: int) > Part { return Part{ size = twice(n) }; }
`), 0o644))
	entry := filepath.Join(lib, "widget.buzz")

	for _, src := range []string{
		"import \"reg.example/team/widget\";\nvar p = make(3);\nvar q = Part{ size = p.size + 1 };\nvar x = q.size;\n",
		"import \"reg.example/team/widget\" as w;\nvar p = w\\make(3);\nvar x = p.size + 1;\n",
	} {
		var asked []string
		s := NewSession(context.Background(), WithEmbedded(), WithImportFile(func(importPath string) (string, bool) {
			asked = append(asked, importPath)
			return entry, importPath == "reg.example/team/widget"
		}))
		s.SetModuleResolver(func(importPath string) (vm.Value, bool) {
			assert.NotEqual(t, "reg.example/team/widget", importPath, "the module resolver was asked for the named file")
			return vm.Null, false
		})
		require.NoError(t, s.Exec(context.Background(), src), src)
		assert.Contains(t, asked, "reg.example/team/widget", src)
		v, ok := s.Globals()["x"]
		require.True(t, ok, src)
		assert.Equal(t, int64(7), v.AsInt(), src)
	}
}

// A path the host declines still reaches the module resolver.
func TestSession_ImportFileDeclined(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded(), WithImportFile(func(string) (string, bool) { return "", false }))
	mod := vm.NewMap()
	mod.MapSet("answer", vm.IntValue(7))
	s.SetModuleResolver(func(importPath string) (vm.Value, bool) { return mod, importPath == "spells/widget" })
	require.NoError(t, s.Exec(context.Background(), "import \"spells/widget\";\nvar x = widget.answer;\n"))
	assert.Equal(t, int64(7), s.Globals()["x"].AsInt())
}

// The file search still picks the path; the reader only supplies its bytes, so a host can
// evaluate a revision's copy of a file that also exists on disk.
func TestSession_ImportProbe(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "local.buzz"), []byte("invalid"), 0o600))
	s := NewSession(t.Context(), WithEmbedded(), WithSearchPaths(filepath.Join(dir, "?.buzz")),
		WithImportExists(func(path string) bool { return filepath.Base(path) == "snapshot.buzz" }))
	defer s.Close()
	s.SetSourceReader(func(string) ([]byte, error) { return []byte("export final answer = 2;"), nil })
	require.NoError(t, s.Exec(t.Context(), `import "snapshot";`))
	require.Error(t, s.Exec(t.Context(), `import "local";`))
}

func TestSession_SourceReader(t *testing.T) {
	dir := t.TempDir()
	onDisk := filepath.Join(dir, "widget.buzz")
	require.NoError(t, os.WriteFile(onDisk, []byte(`export final answer = 1;`), 0o644))

	s := NewSession(context.Background(), WithEmbedded(), WithSearchPaths(filepath.Join(dir, "?.buzz")))
	var read []string
	s.SetSourceReader(func(path string) ([]byte, error) {
		read = append(read, path)
		return []byte(`export final answer = 2;`), nil
	})

	require.NoError(t, s.Exec(context.Background(), `
import "widget";
var x = answer;
`))
	abs, err := filepath.Abs(onDisk)
	require.NoError(t, err)
	assert.Equal(t, []string{abs}, absAll(t, read), "the reader is asked for the path the search found")
	v, ok := s.Globals()["x"]
	require.True(t, ok)
	assert.Equal(t, int64(2), v.AsInt(), "the bytes come from the reader, not the disk")
}

func absAll(t *testing.T, paths []string) []string {
	t.Helper()
	out := make([]string, len(paths))
	for i, p := range paths {
		abs, err := filepath.Abs(p)
		require.NoError(t, err)
		out[i] = abs
	}
	return out
}

// A host declares a module's types lazily, from its resolver, into the session it
// holds. An aliased import runs in a sub-session that copied the root's types
// before that call, and must still see them, however deep the alias sits.
func TestSession_HostTypesReachAnAliasedImport(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for name, src := range map[string]string{
		"good":  `import "host"; export fun f(s: host\Site) > str { return s.file; }`,
		"bad":   `import "host"; fun f(s: host\Site) > str { return s.file; } export final n = f("x");`,
		"outer": `import "bad" as bad; export final n = 1;`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".buzz"), []byte(src), 0o644))
	}
	exec := func(src string) error {
		s := NewSession(ctx, WithEmbedded(), WithSearchPaths(filepath.Join(dir, "?.buzz")))
		declared := false
		s.SetModuleResolver(func(importPath string) (vm.Value, bool) {
			if importPath != "host" {
				return vm.Null, false
			}
			if !declared {
				declared = true
				s.DeclareModuleTypes("host", `export object Site { file: str = "" }`)
			}
			return vm.NewMap(), true
		})
		return s.Exec(ctx, src)
	}

	require.NoError(t, exec(`import "good" as good;`))
	for _, src := range []string{`import "bad" as bad;`, `import "outer" as outer;`} {
		err := exec(src)
		require.Error(t, err, src)
		assert.Contains(t, err.Error(), `cannot pass str as argument "s" of type Site`, src)
	}
}

func TestSession_Compile_And_ExecChunk(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	chunk, err := s.Compile(`var y: str = "hello";`)
	require.NoError(t, err, "Compile")
	require.NoError(t, s.ExecChunk(context.Background(), chunk), "ExecChunk")
	v, ok := s.Globals()["y"]
	require.True(t, ok, "global 'y' not set after ExecChunk")
	assert.Equal(t, "hello", v.AsString(), "y")
}

// importModuleSrc is a flat-importable module: an exported function that reads a
// non-exported (captured) module var, plus a non-exported helper function. Under
// exports-only import visibility (M4) only `pub` crosses the import boundary; the
// module's own code still reads `secret` live at runtime.
const importModuleSrc = `
var secret = 42;
export fun pub() > int { return secret; }
fun privHelper() > int { return 7; }
`

func newImporter(t *testing.T) *Session {
	t.Helper()
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	s.SetPromoteTopLevel(true) // magusfile execution mode
	s.SetModuleDecls("mymod", importModuleSrc)
	return s
}

// TestImportVisibility_ExportedCrosses verifies an exported function is callable
// through a flat import and still reads its module's non-exported state live —
// the runtime Env is untouched; only the importer's checker view is narrowed.
func TestImportVisibility_ExportedCrosses(t *testing.T) {
	s := newImporter(t)
	v, err := s.Eval(context.Background(), `import "mymod"; return pub();`)
	require.NoError(t, err, "calling exported pub() across import failed")
	require.True(t, v.IsInt(), "pub() = %v, want 42 (exported fn must read its module's live secret)", v)
	assert.Equal(t, int64(42), v.AsInt(), "pub() = %v, want 42 (exported fn must read its module's live secret)", v)
}

// TestImportVisibility_NonExportedVarHidden verifies a module's non-exported var
// is invisible to the importer, and that the error names `export` as the fix.
func TestImportVisibility_NonExportedVarHidden(t *testing.T) {
	s := newImporter(t)
	_, err := s.Eval(context.Background(), `import "mymod"; return secret;`)
	require.Error(t, err, "referencing a module's non-exported var should fail under exports-only imports")
	assert.Contains(t, err.Error(), "export", "error should point at the missing export")
}

// TestImportVisibility_NonExportedFuncHidden verifies a module's non-exported
// function is likewise not callable through the import.
func TestImportVisibility_NonExportedFuncHidden(t *testing.T) {
	s := newImporter(t)
	_, err := s.Eval(context.Background(), `import "mymod"; return privHelper();`)
	require.Error(t, err, "calling a module's non-exported function should fail under exports-only imports")
	assert.Contains(t, err.Error(), "export", "error should point at the missing export")
}

// TestImportVisibility_ImporterMayShadow verifies the boundary hides only the
// imported binding: the importer can still declare its own same-named top-level
// var without colliding with the module's hidden one.
func TestImportVisibility_ImporterMayShadow(t *testing.T) {
	s := newImporter(t)
	v, err := s.Eval(context.Background(), `import "mymod"; var secret = 99; return secret;`)
	require.NoError(t, err, "importer declaring its own 'secret' should be fine")
	require.True(t, v.IsInt(), "importer's own secret = %v, want 99", v)
	assert.Equal(t, int64(99), v.AsInt(), "importer's own secret = %v, want 99", v)
}

// magusfileSrc mirrors the shape of a real magusfile: a top-level config var read
// by an exported target (so it is captured and must stay an Env binding), plus a
// chunk-private scratch loop (promotable to a slot under PromoteTopLevel).
const magusfileSrc = `
var config = 42;
export fun getConfig() > int { return config; }
var scratch = 0;
var i = 0;
while (i < 100) { scratch = scratch + i; i = i + 1; }
`

// TestPromoteSession_MagusfileShape exercises the M2 wiring: a session with
// SetPromoteTopLevel(true) (the magusfile execution path) must run a magusfile
// unchanged — the captured config stays live for its target, and the promoted
// scratch var simply drops out of the global namespace.
func TestPromoteSession_MagusfileShape(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	s.SetPromoteTopLevel(true)
	require.NoError(t, s.Exec(ctx, magusfileSrc), "Exec")

	// The exported target still resolves the captured top-level config (live Env).
	exports := s.Exports()
	getConfig, ok := exports["getConfig"]
	require.True(t, ok, "exported target getConfig missing")
	v, err := s.CallValue(ctx, getConfig, nil)
	require.NoError(t, err, "CallValue(getConfig)")
	require.True(t, v.IsInt(), "getConfig() = %v, want 42", v)
	assert.Equal(t, int64(42), v.AsInt(), "getConfig() = %v, want 42", v)

	// config is captured by getConfig, so it stays an Env binding (visible).
	_, ok = s.Globals()["config"]
	assert.True(t, ok, "captured top-level 'config' should remain a visible Env global")
	// scratch is chunk-private and promoted to a slot, so it is no longer a global.
	_, ok = s.Globals()["scratch"]
	assert.False(t, ok, "chunk-private 'scratch' should be slot-promoted out of the global namespace")
}

// TestPromoteSession_DefaultOffKeepsGlobals confirms the REPL/default path is
// unchanged: without SetPromoteTopLevel every top-level var stays an Env global,
// so a later Exec (a subsequent prompt line) can still see it.
func TestPromoteSession_DefaultOffKeepsGlobals(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	require.NoError(t, s.Exec(ctx, magusfileSrc), "Exec")
	_, ok := s.Globals()["scratch"]
	assert.True(t, ok, "without promotion, 'scratch' must remain a visible Env global for later chunks")
	// A later chunk referencing the earlier scratch var compiles and runs.
	require.NoError(t, s.Exec(ctx, `scratch = scratch + 1;`), "later chunk referencing earlier top-level var failed")
}

// TestFlatImportBindsNamespaceObject verifies that a flat `import "<mod>"`
// binds both the splatted unqualified exports AND a namespace object, so an
// importer can reach an export either way: `foo()` or `mod\foo()`. Upstream
// Buzz only accepts the qualified form, so this is what lets the same source
// run on both runtimes.
func TestFlatImportBindsNamespaceObject(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	s.SetModuleDecls("greet", `
namespace greet;
export fun hello(name: str) > str { return "hi " + name; }
`)
	require.NoError(t, s.Exec(ctx, `import "greet";`), "import")

	// Unqualified (splat) still works.
	v, err := s.Eval(ctx, `return hello("a")`)
	require.NoError(t, err, "unqualified call")
	assert.Equal(t, "hi a", v.String(), "unqualified hello")

	// Qualified (namespace object) resolves the same export.
	v, err = s.Eval(ctx, `return greet\hello("b")`)
	require.NoError(t, err, "qualified call")
	assert.Equal(t, "hi b", v.String(), "qualified greet\\hello")
}

// TestImportBindsDeclaredMultiSegmentNamespace covers the upstream-conformance
// fix: a module's exports are reachable under its full declared `namespace a\b`
// path, not only the import-path basename. The import path (modx) deliberately
// differs from the namespace (alpha\beta) so the declared-namespace binding is
// what resolves the access, not the basename object.
func TestImportBindsDeclaredMultiSegmentNamespace(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	s.SetModuleDecls("modx", `
namespace alpha\beta;
export fun hello(name: str) > str { return "hi " + name; }
`)
	require.NoError(t, s.Exec(ctx, `import "modx";`), "import")

	v, err := s.Eval(ctx, `return alpha\beta\hello("z")`)
	require.NoError(t, err, "declared-namespace call alpha\\beta\\hello")
	assert.Equal(t, "hi z", v.String(), "alpha\\beta\\hello")
}

// TestImportSiblingNamespacesSharePrefix verifies two modules whose declared
// namespaces share a leading segment (shared\one, shared\two) both resolve —
// the second must merge into the `shared` object the first created, not clobber
// it. Matches upstream, where distinct full namespaces coexist under a prefix.
func TestImportSiblingNamespacesSharePrefix(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	s.SetModuleDecls("sib1", `
namespace shared\one;
export final a = "A";
`)
	s.SetModuleDecls("sib2", `
namespace shared\two;
export final b = "B";
`)
	require.NoError(t, s.Exec(ctx, `import "sib1"; import "sib2";`), "import")

	v, err := s.Eval(ctx, `return shared\one\a`)
	require.NoError(t, err, "shared\\one\\a")
	assert.Equal(t, "A", v.String(), "shared\\one\\a")
	v, err = s.Eval(ctx, `return shared\two\b`)
	require.NoError(t, err, "shared\\two\\b (merged into existing `shared`)")
	assert.Equal(t, "B", v.String(), "shared\\two\\b")
}

// TestDuplicateNamespaceErrors verifies gopherbuzz now rejects two imports that
// declare the same namespace, matching upstream's "namespace already exists"
// (E92). Before the fix, gopherbuzz silently accepted the second and failed
// later with a confusing "undefined".
func TestDuplicateNamespaceErrors(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	s.SetModuleDecls("d1", `
namespace dup;
export final x = "1";
`)
	s.SetModuleDecls("d2", `
namespace dup;
export final y = "2";
`)
	err := s.Exec(ctx, `import "d1"; import "d2";`)
	require.Error(t, err, "duplicate namespace must error")
	assert.Contains(t, err.Error(), "already exists", "duplicate-namespace diagnostic")
}

// TestPrivateGlobalsDoNotCollideAcrossModules guards the per-module mangling of
// private top-level names. Two namespaced modules each declare a private `var
// panel` and a private `var items`; in SharedGlobals mode every module's top-level
// vars land in one shared Env, so without namespace-qualified keys moda's `panel`
// and modb's `panel` would be the same slot. The real-world symptom (bubblegum-wm): the
// status bar sets its `panel`, then an overlay module's `if (panel != null) return`
// sees it, skips building its `items`/`labels` list, and indexing it crashes.
func TestPrivateGlobalsDoNotCollideAcrossModules(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	s.SetModuleDecls("moda", `
namespace moda;
var panel: int? = null;
export fun setIt() > void { panel = 7; }
`)
	s.SetModuleDecls("modb", `
namespace modb;
var panel: int? = null;
var items = mut [<int>];
export fun build() > void {
    if (panel != null) { return; } // moda set ITS panel — must not be seen here
    foreach (i in 0..3) { items.append(i); }
}
export fun count() > int { return items.len(); }
`)
	require.NoError(t, s.Exec(ctx, `import "moda"; import "modb";`), "import")
	_, err := s.Eval(ctx, `return moda\setIt()`)
	require.NoError(t, err, "moda\\setIt")
	_, err = s.Eval(ctx, `return modb\build()`)
	require.NoError(t, err, "modb\\build")
	v, err := s.Eval(ctx, `return modb\count()`)
	require.NoError(t, err, "modb\\count")
	assert.Equal(t, "3", v.String(), "modb items count (moda's private panel leaked into modb)")
}

// TestPrivateFuncsDoNotCollideAcrossModules is the function-name facet of the same
// bug: two modules each declare a private `fun tag()` returning their own name. In
// the shared Env both would bind the key "tag", so whichever loaded last wins and a
// caller in the other module would invoke the wrong body. (In bubblegum-wm this is the
// real `fun labelAt` shared verbatim by cheatsheet and inspector.) Each module must
// call its OWN private function.
func TestPrivateFuncsDoNotCollideAcrossModules(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	// The exported entry points have distinct names (whoOne/whoTwo) so the test
	// isolates the PRIVATE `tag` collision; a shared export name would instead trip
	// a separate namespace-object issue unrelated to this fix.
	s.SetModuleDecls("mone", `
namespace mone;
fun tag() > str { return "one"; }
export fun whoOne() > str { return tag(); }
`)
	s.SetModuleDecls("mtwo", `
namespace mtwo;
fun tag() > str { return "two"; }
export fun whoTwo() > str { return tag(); }
`)
	require.NoError(t, s.Exec(ctx, `import "mone"; import "mtwo";`), "import")
	v, err := s.Eval(ctx, `return mone\whoOne()`)
	require.NoError(t, err, "mone\\whoOne")
	assert.Equal(t, "one", v.String(), "mone\\whoOne() (mtwo's private tag() shadowed mone's)")
	v, err = s.Eval(ctx, `return mtwo\whoTwo()`)
	require.NoError(t, err, "mtwo\\whoTwo")
	assert.Equal(t, "two", v.String(), "mtwo\\whoTwo()")
}

// TestSharedExportNameAcrossModules guards the namespace-object builder against
// the case where two modules export the SAME identifier. The builder used to
// diff the session-wide export set against a pre-import snapshot to find a
// module's exports; once `who` was in that set, the second module's `who` looked
// already-present and was dropped from its namespace object. The fix builds each
// namespace object from the chunk's own export list, so each module's `who`
// resolves to its own body.
func TestSharedExportNameAcrossModules(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	s.SetModuleDecls("alpha", `
namespace alpha;
export fun who() > str { return "alpha"; }
`)
	s.SetModuleDecls("beta", `
namespace beta;
export fun who() > str { return "beta"; }
`)
	require.NoError(t, s.Exec(ctx, `import "alpha"; import "beta";`), "import")
	v, err := s.Eval(ctx, `return alpha\who()`)
	require.NoError(t, err, "alpha\\who")
	assert.Equal(t, "alpha", v.String(), "alpha\\who() (beta's export dropped alpha's from its namespace?)")
	v, err = s.Eval(ctx, `return beta\who()`)
	require.NoError(t, err, "beta\\who")
	assert.Equal(t, "beta", v.String(), "beta\\who() (beta's shared export was dropped from its namespace)")
}

// TestNativeModuleEnumIsAValueNotJustAType covers the first of two breaks that made
// an inferred enum case reach a host method empty.
//
// A native module registers a Go map for the runtime and a declaration source for the
// checker, and resolveImport deliberately does not EXECUTE that source: executing
// would redefine the functions the native value already provides. An enum has no
// native counterpart to collide with, and skipping it left the compiler's lowering of
// `.case` (a real member lookup, ns\Enum.case) with nothing to find.
//
// Upstream Buzz never hits this: its stdlib is Buzz SOURCE that gets executed, so its
// enums are ordinary values. This is the behaviour being restored.
func TestNativeModuleEnumIsAValueNotJustAType(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	defer s.Close()

	mod := vm.NewMap()
	mod.MapSet("pick", vm.DirectValue("pick", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		return args[0], nil
	}))
	s.SetNativeModule("demo/sign", mod)
	s.SetModuleDecls("demo/sign", `
export enum<str> SignAlgorithm {
    Ed25519 = "ed25519",
}

export extern fun pick(alg: SignAlgorithm) > SignAlgorithm;
`)

	require.NoError(t, s.Exec(ctx, `
import "demo/sign";
final qualified = sign\SignAlgorithm.Ed25519;
final inferred = sign\pick(.Ed25519);
`), "Exec")

	qualified, ok := s.Globals()["qualified"]
	require.True(t, ok)
	require.False(t, qualified.IsNull(), "a declared enum must be reachable as a value, not null")

	inferred, ok := s.Globals()["inferred"]
	require.True(t, ok)
	backing, isEnum := inferred.EnumValue()
	require.True(t, isEnum, "an inferred case must arrive as an enum value")
	assert.Equal(t, "ed25519", backing.AsString())
}

// TestNativeModuleEnumRejectsAnUnknownCase: the point of declaring the enum is that a
// case it does not have fails at CHECK time, not as an empty string at the host.
func TestNativeModuleEnumRejectsAnUnknownCase(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	defer s.Close()

	mod := vm.NewMap()
	mod.MapSet("pick", vm.DirectValue("pick", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		return args[0], nil
	}))
	s.SetNativeModule("demo/sign", mod)
	s.SetModuleDecls("demo/sign", `
export enum<str> SignAlgorithm {
    Ed25519 = "ed25519",
}

export extern fun pick(alg: SignAlgorithm) > SignAlgorithm;
`)

	err := s.Exec(ctx, `
import "demo/sign";
final bad = sign\pick(.Sha256);
`)
	require.Error(t, err, "an unknown case must not reach the host")
	assert.Contains(t, err.Error(), `has no case "Sha256"`)
}

// busyLoopModuleSrc's top-level body loops long enough that, if the caller's
// ctx deadline never reaches it, Exec keeps running well past the bound below.
const busyLoopModuleSrc = `
var i = 0;
while (i < 50000000) { i = i + 1; }
`

// TestExecCtxBoundsImportExecution is the regression for imports resolving AND
// EXECUTING under the session's own stored ctx instead of the caller's per-call
// Exec ctx (session.go: compileShared -> checkShared -> loadFileImports ->
// resolveImport -> execImport). NewSession is given context.Background() (never
// expires); Exec is given a ctx with a short deadline. Before the fix,
// resolveImport's moduleDecls branch ran the imported module's busy loop under
// s.ctx (never expires), so the deadline on Exec's own ctx had no effect on the
// import and the call ran the loop to completion instead of aborting. Run via
// `select` + `time.After` per the repo's hang-test idiom (pool_test.go
// TestDispatchRejectsCycle) so a regression fails rather than wedging
// the suite.
func TestExecCtxBoundsImportExecution(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	s.SetModuleDecls("busymod", busyLoopModuleSrc)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- s.Exec(ctx, `import "busymod";`)
	}()

	select {
	case err := <-done:
		require.Error(t, err, "want the import's execution to abort on the caller's ctx deadline")
	case <-time.After(2 * time.Second):
		t.Fatal("Exec did not return within bound: the import's ctx deadline was not honored")
	}
}

// Close releases every heap slot a session's values occupied, so a process that
// opens sessions in a loop (the daemon, one per invocation) holds a bounded
// number of heap objects. Before sessions owned their slots, each session's
// stdlib bindings, closures and literals stayed in the table for the life of
// the process.
func TestSessionCloseReleasesItsHeapObjects(t *testing.T) {
	const src = `
var xs = [1, 2, 3];
var m = {"a": xs, "b": {"c": true}};
fun count() > int { return xs.len(); }
object Point { x: int, y: int }
var p = Point{ x = 1, y = 2 };
`
	run := func() {
		s := NewSession(context.Background(), WithEmbedded())
		require.NoError(t, s.Exec(context.Background(), src))
		require.NoError(t, s.Close())
	}
	run()
	base := vm.ReadHeapStats().Objects
	const sessions = 50
	for range sessions {
		run()
	}
	if got := vm.ReadHeapStats().Objects; got > base {
		t.Fatalf("%d sessions grew the live heap by %d objects; a closed session must leave none", sessions, got-base)
	}
}

// TestSession_Warnings_VisibleAfterExec reproduces the gap this fix closes: BZZ3001
// was computed by compileShared and then thrown away (a comment there says so
// explicitly), so nothing on the normal Exec path could ever see it; only the
// separate Diagnostics call could, and that one re-executes every import, which is
// unsafe to call after a real run. Warnings() must expose the SAME warning
// compileShared already computed for this Exec, without re-resolving anything.
func TestSession_Warnings_VisibleAfterExec(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	s.SetNativeModule("unused/mod", vm.NewMap())

	err := s.Exec(context.Background(), `import "unused/mod";`)
	require.NoError(t, err, "a warning must never fail Exec")

	got := s.Warnings()
	require.Len(t, got, 1, "the unused import should surface as exactly one warning")
	assert.Equal(t, SeverityWarning, got[0].Severity)
	assert.Equal(t, diagnostics.Code("BZZ3001"), got[0].Code)
	assert.Contains(t, got[0].Msg, "unused/mod")
}

// TestSession_Warnings_LastCompileNotAccumulated verifies a second Exec call
// replaces, rather than appends to, the warning set. A Session is reused across many
// compiles (a session pool, NewChild sub-sessions, the REPL evaluating one line at a
// time), so accumulating would grow the slice unbounded over a long-lived session's
// life.
func TestSession_Warnings_LastCompileNotAccumulated(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	s.SetNativeModule("unused/mod", vm.NewMap())

	require.NoError(t, s.Exec(context.Background(), `import "unused/mod";`))
	require.Len(t, s.Warnings(), 1)

	require.NoError(t, s.Exec(context.Background(), `var x = 1;`))
	assert.Empty(t, s.Warnings(), "a clean second compile must clear the prior warning, not append to it")
}

// TestSession_Warnings_NilBeforeAnyCompile pins the zero-cost/zero-value contract: a
// session that never compiles anything pays nothing beyond the nil slice.
func TestSession_Warnings_NilBeforeAnyCompile(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded())
	assert.Nil(t, s.Warnings())
}

// TestSession_Warnings_ReplSuppressed confirms a REPL session (WithREPL) still
// reports no warnings through the Exec path either, matching Diagnostics' existing
// REPL suppression (checkShared gates both on s.repl).
func TestSession_Warnings_ReplSuppressed(t *testing.T) {
	s := NewSession(context.Background(), WithEmbedded(), WithREPL())
	s.SetNativeModule("unused/mod", vm.NewMap())

	require.NoError(t, s.Exec(context.Background(), `import "unused/mod";`))
	assert.Empty(t, s.Warnings(), "a REPL session must not warn on an import unused so far")
}

func TestWithoutFileImports(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded(), WithoutFileImports())
	defer func() { _ = sess.Close() }()
	err := sess.Exec(ctx, `import "./helper.buzz";`)
	require.ErrorIs(t, err, UnresolvedImport)
	assert.ErrorContains(t, err, "file imports are unavailable")
}

type sessionFFISuite struct{ suite.Suite }

func TestSessionFFISuite(t *testing.T) { suite.Run(t, new(sessionFFISuite)) }

// sqrtLib is a system library exporting sqrt, as zdef names it on this platform.
func (s *sessionFFISuite) sqrtLib() string {
	if vm.GetFFIProvider() == nil {
		s.T().Skip("FFI unsupported in this build")
	}
	switch runtime.GOOS {
	case "darwin":
		return "/usr/lib/libSystem.B.dylib"
	case "linux":
		return "libm"
	}
	s.T().Skipf("no sqrt library known on %s", runtime.GOOS)
	return ""
}

func (s *sessionFFISuite) TestDefaultSessionRefusesZdef() {
	ctx := s.T().Context()
	sess := NewSession(ctx, WithEmbedded())
	defer func() { _ = sess.Close() }()
	err := sess.Exec(ctx, `final lib = zdef("libm", "double sqrt(double x);");`)
	s.Require().ErrorIs(err, FFIDisabled)
	s.ErrorContains(err, "buzz_ffi")
	s.ErrorContains(err, "Buzz CLI")
}

func (s *sessionFFISuite) TestChildOfDefaultSessionRefusesZdef() {
	ctx := s.T().Context()
	sess := NewSession(ctx, WithEmbedded())
	defer func() { _ = sess.Close() }()
	child := sess.NewChild()
	defer func() { _ = child.Close() }()
	_, err := child.CallValue(ctx, child.GetGlobal("zdef"), nil)
	s.ErrorIs(err, FFIDisabled)
}

func (s *sessionFFISuite) TestWithFFIResolvesSymbol() {
	lib := s.sqrtLib()
	ctx := s.T().Context()
	sess := NewSession(ctx, WithEmbedded(), WithFFI())
	defer func() { _ = sess.Close() }()
	s.Require().NoError(sess.Exec(ctx, fmt.Sprintf(`final lib = zdef(%q, "double sqrt(double x);");
final root = lib.sqrt(9.0);
`, lib)))
	root := sess.GetGlobal("root")
	s.Require().True(root.IsFloat(), "sqrt returns a double, got %s", root)
	s.InDelta(3.0, root.AsFloat(), 1e-9)
}

// The filter sees the entry alone: a module keeps what the entry's kept code
// calls into.
func TestEntryFilterSkipsImportedModules(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lib.buzz"), []byte("fun helper() > int { return 2; }\nexport fun two() > int { return helper(); }\n"), 0o644))
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded(), WithSearchPaths(filepath.Join(dir, "?.buzz")))
	defer func() { _ = sess.Close() }()
	var seen int
	sess.SetEntryFilter("test", func(prog *ast.Program, _ ImportLookup) {
		seen++
		kept := prog.Stmts[:0]
		for _, stmt := range prog.Stmts {
			if _, isFun := stmt.(*ast.FunDecl); !isFun {
				kept = append(kept, stmt)
			}
		}
		prog.Stmts = kept
	})
	require.NoError(t, sess.Exec(ctx, "import \"lib\";\nfun dropped() > void {}\nvar n = two();\n"))
	assert.Equal(t, 1, seen)
	assert.True(t, sess.GetGlobal("dropped").IsNull())
	assert.Equal(t, int64(2), sess.GetGlobal("n").AsInt())
}

func TestRejectImportMatchesEitherSpelling(t *testing.T) {
	rejected := errors.New("not offered here")
	for _, tc := range []struct{ rejected, imported string }{
		{"os", `import "os";`},
		{"os", `import "buzz:os";`},
		{"buzz:os", `import "os";`},
		{"buzz:os", `import "buzz:os";`},
	} {
		t.Run(fmt.Sprintf("%s %s", tc.rejected, tc.imported), func(t *testing.T) {
			ctx := context.Background()
			sess := NewSession(ctx, WithEmbedded())
			defer func() { _ = sess.Close() }()
			sess.RejectImport(tc.rejected, rejected)
			require.ErrorIs(t, sess.Exec(ctx, tc.imported), rejected)
		})
	}
}

// A check that redeclares an imported type in a nested scope rewrites that type's
// methods. The session's later checks share the imported types, so the rewrite
// must stay inside the check that made it.
func TestSession_NestedRedeclarationStaysInItsCheck(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	sess.SetModuleDecls("shapes", "export object P { n: int = 0 }\n")
	require.NoError(t, sess.Exec(ctx, "import \"shapes\";\nfun f() > int {\n    object P { fun extra() > int { return 1; } }\n    return 0;\n}\n"))
	err := sess.Exec(ctx, "import \"shapes\";\nfun g(p: P) > int { return p.extra(); }\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "extra")
}

// Two modules may export objects of one name: magus and vcs both export
// CommandOptions, archive and http both export Options. A qualified literal builds
// its own module's record, whichever import ran last, and a bare one is still the
// last import's.
func TestSession_QualifiedObjectBuildsItsOwnModulesRecord(t *testing.T) {
	const src = `import "%s";
import "%s";
import "archive";
import "http";

final m = magus\CommandOptions{};
final v = vcs\CommandOptions{ tty = true };
final a = archive\Options{ strip = 1 };
final h = http\Options{};
`
	fields := func(t *testing.T, sess *Session, name string) map[string]string {
		t.Helper()
		view, ok := sess.GetGlobal(name).MapView()
		require.True(t, ok, name)
		got := map[string]string{}
		for _, k := range view.MapKeys() {
			v, _ := view.MapGet(k)
			got[k] = v.String()
		}
		return got
	}
	decls := map[string]string{
		"magus":   "export object CommandOptions { root: str = \"/\", quiet: bool = true }\nexport extern fun cmd(opts: CommandOptions? = null) > void;\n",
		"vcs":     "export object CommandOptions { quiet: bool = false, tty: bool = false }\nexport extern fun cmd(opts: CommandOptions? = null) > void;\n",
		"archive": "export object Options { strip: int = 0 }\n",
		"http":    "export object Options { fail: bool = true }\n",
	}
	for _, order := range [][2]string{{"magus", "vcs"}, {"vcs", "magus"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			ctx := context.Background()
			sess := NewSession(ctx, WithEmbedded())
			defer func() { _ = sess.Close() }()
			for name, d := range decls {
				sess.SetNativeModule(name, vm.NewMap())
				sess.SetModuleDecls(name, d)
			}
			require.NoError(t, sess.Exec(ctx, fmt.Sprintf(src, order[0], order[1])))
			assert.Equal(t, map[string]string{"root": "/", "quiet": "true"}, fields(t, sess, "m"))
			assert.Equal(t, map[string]string{"quiet": "false", "tty": "true"}, fields(t, sess, "v"))
			assert.Equal(t, map[string]string{"strip": "1"}, fields(t, sess, "a"))
			assert.Equal(t, map[string]string{"fail": "true"}, fields(t, sess, "h"))
		})
	}
}

// An enum against a str is refused wherever it would be silently false: as a list's
// indexOf needle and as an object field's value. Upstream rejects both as type mismatches.
func TestSession_EnumAgainstAStrIsACheckError(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"indexOf needle": {`enum<str> E { a = "a" }
final found = ["a"].indexOf(E.a);
`, "indexOf between an enum and `str` is always false"},
		"field value": {`enum<str> E { a = "a" }
object O { k: E }
final o = O{ k = "a" };
`, "wrong property type: field O.k is E, got str"},
		"list field value": {`enum<str> E { a = "a" }
object O { ks: [E] }
final o = O{ ks = ["a"] };
`, "wrong property type: field O.ks is [E], got [str]"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			sess := NewSession(ctx, WithEmbedded())
			defer func() { _ = sess.Close() }()
			require.ErrorContains(t, sess.Exec(ctx, tc.src), tc.want)
		})
	}
}

// `ns\E(v)` answers the case of a module's enum whose value is v, or null, as `E(v)` does
// for a local one; calling it through the module used to raise "enumdef is not callable".
func TestSession_QualifiedEnumFromValue(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer func() { _ = sess.Close() }()
	sess.SetNativeModule("states", vm.NewMap())
	sess.SetModuleDecls("states", "export enum<str> State { declared = \"declared\", ended = \"ended\" }\n")
	require.NoError(t, sess.Exec(ctx, `import "states";

final found = states\State("declared");
final missing = states\State("gone");
`))
	got, ok := sess.GetGlobal("found").EnumValue()
	require.True(t, ok, "found is an enum case")
	assert.Equal(t, "declared", got.AsString())
	assert.True(t, sess.GetGlobal("missing").IsNull())
}

// hostShapedDecls is declaration source shaped like magus's generated bundles:
// objects whose fields name one another, then one extern per host method.
func hostShapedDecls(prefix string, objects, funcs int) string {
	var b strings.Builder
	for i := range objects {
		fmt.Fprintf(&b, "export object %s%d {\n    n: int = 0,\n    name: str = \"\",\n    tags: [str] = [],\n    next: [%s%d] = [],\n    prev: %s%d? = null,\n}\n\n",
			prefix, i, prefix, (i+1)%objects, prefix, (i+objects-1)%objects)
	}
	for i := range funcs {
		fmt.Fprintf(&b, "export extern fun %s%d(v: str, n: int) > %s%d !> any;\n", strings.ToLower(prefix), i, prefix, i%objects)
	}
	return b.String()
}

// BenchmarkSessionImportedTypes loads one session the way magus loads a
// magusfile: a typed host global, a large flat-imported types module, then a run
// of small files, each checked against both.
func BenchmarkSessionImportedTypes(b *testing.B) {
	typesSrc := hostShapedDecls("T", 120, 0)
	hostSrc := hostShapedDecls("H", 20, 80)
	files := make([]string, 12)
	for i := range files {
		files[i] = fmt.Sprintf("import \"types\";\n"+
			"fun f%d(x: T%d) > int { return x.n; }\n"+
			"fun useHost%d() > H%d !> any { return host\\h%d(\"x\", n: 1); }\n"+
			"export fun g%d() > int { return f%d(T%d{}); }\n", i, i, i, i, i, i, i, i)
	}
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		s := NewSession(ctx, WithEmbedded())
		s.SetGlobal("host", vm.NewMap())
		s.DeclareModuleTypes("host", hostSrc)
		s.SetModuleDecls("types", typesSrc)
		for _, f := range files {
			if err := s.Exec(ctx, f); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkSessionsParallelInt64Boxed runs a boxed int64 sum in a collecting
// session on every -cpu goroutine at once. ns/op against -cpu 1 shows what the
// process-wide heap lock costs a box.
func BenchmarkSessionsParallelInt64Boxed(b *testing.B) {
	ctx := context.Background()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		chunk := sumLoop(vm.KindInt64, 1<<50, 10000)
		s := NewSession(ctx, WithEmbedded(), WithCollection())
		defer func() {
			if err := s.Close(); err != nil {
				b.Error(err)
			}
		}()
		for pb.Next() {
			if err := s.ExecChunk(ctx, chunk); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

// BenchmarkSessionsParallel runs sessions on every -cpu goroutine at once, so
// ns/op against -cpu 1 shows what the process-wide heap lock costs. Load opens
// and closes a session per iteration; Run keeps one session per goroutine and
// allocates inside it. b.Error stands in for b.Fatal, which a RunParallel body
// must not call.
func BenchmarkSessionsParallel(b *testing.B) {
	ctx := context.Background()
	b.Run("Load", func(b *testing.B) {
		typesSrc := hostShapedDecls("T", 120, 0)
		hostSrc := hostShapedDecls("H", 20, 80)
		files := make([]string, 12)
		for i := range files {
			files[i] = fmt.Sprintf("import \"types\";\n"+
				"fun f%d(x: T%d) > int { return x.n; }\n"+
				"fun useHost%d() > H%d !> any { return host\\h%d(\"x\", n: 1); }\n"+
				"export fun g%d() > int { return f%d(T%d{}); }\n", i, i, i, i, i, i, i, i)
		}
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				s := NewSession(ctx, WithEmbedded())
				s.SetGlobal("host", vm.NewMap())
				s.DeclareModuleTypes("host", hostSrc)
				s.SetModuleDecls("types", typesSrc)
				for _, f := range files {
					if err := s.Exec(ctx, f); err != nil {
						b.Error(err)
						return
					}
				}
				if err := s.Close(); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
	b.Run("Run", func(b *testing.B) {
		// The source of BenchmarkListHigherOrder, run whole each iteration:
		// about 4,000 list and closure allocations against the session's owner.
		const src = `var seed = mut [<int>];
foreach (i in 0..2000) {
    seed.append(i);
}
final doubled = seed.map(fun (_: int, v: int) > int => v * 2);
final evens = doubled.filter(fun (_: int, v: int) > bool => v % 4 == 0);
final __r = evens.reduce::<int>(fun (_: int, v: int, acc: int) > int => acc + v, initial: 0);`
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			s := NewSession(ctx, WithEmbedded())
			defer func() {
				if err := s.Close(); err != nil {
					b.Error(err)
				}
			}()
			for pb.Next() {
				if err := s.Exec(ctx, src); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

// churnSource defines build, which makes 1,000 100-byte strings and one list of
// them. run is part of every string, so two calls share content only when they
// pass the same run.
var churnSource = `fun build(run: int) > void {
    final parts: mut [str] = mut [];
    foreach (i in 0..1000) {
        parts.append("` + strings.Repeat("x", 84) + `{10000000 + run}{10000000 + i}");
    }
}`

// churnRun numbers the Distinct runs. Interning is process-wide, so a number
// reused by a later -count pass or by the other churn benchmark would find its
// strings already interned and report nothing kept.
var churnRun atomic.Int64

// churnSample is the process-wide heap state the churn benchmarks difference.
type churnSample struct {
	live, interned, internedBytes int
	inuse                         uint64
	kinds                         map[string]int
}

func sampleChurn() churnSample {
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	hs := vm.ReadHeapStats()
	return churnSample{
		live:          hs.Objects,
		interned:      hs.InternedStrings,
		internedBytes: hs.InternedBytes,
		inuse:         ms.HeapInuse,
		kinds:         vm.HeapProfile(),
	}
}

// reportChurn reports what n runs left behind, per run, and logs the kept slots
// by kind. Under buzz_safe the slot metrics read 0.
func reportChurn(b *testing.B, before, after churnSample, n int) {
	b.Helper()
	per := func(d int) float64 { return float64(d) / float64(n) }
	b.ReportMetric(per(after.live-before.live), "liveslots/op")
	b.ReportMetric(per(after.kinds["str"]-before.kinds["str"]), "strslots/op")
	b.ReportMetric(per(after.interned-before.interned), "internedstrs/op")
	b.ReportMetric(per(after.internedBytes-before.internedBytes), "internedB/op")
	b.ReportMetric((float64(after.inuse)-float64(before.inuse))/float64(n), "heapinuse-B/op")
	var kept []string
	for kind, count := range after.kinds {
		if d := count - before.kinds[kind]; d != 0 {
			kept = append(kept, fmt.Sprintf("%s=%.3f", kind, per(d)))
		}
	}
	sort.Strings(kept)
	b.Logf("slots kept per run by kind: %s", strings.Join(kept, " "))
}

// BenchmarkSessionChurn opens a session, calls build once and closes it. Its
// metrics are what each closed session leaves behind after a forced GC.
// Repeated builds the same strings in every session, so interning finds them
// after the first; Distinct builds strings no earlier session made.
func BenchmarkSessionChurn(b *testing.B) {
	b.Run("Repeated", func(b *testing.B) { benchSessionChurn(b, false) })
	b.Run("Distinct", func(b *testing.B) { benchSessionChurn(b, true) })
}

func benchSessionChurn(b *testing.B, distinct bool) {
	ctx := context.Background()
	churn := func(run int64) {
		s := NewSession(ctx, WithEmbedded())
		if err := s.Exec(ctx, churnSource); err != nil {
			b.Fatal(err)
		}
		if _, err := s.CallValue(ctx, s.Globals()["build"], []vm.Value{vm.IntValue(run)}); err != nil {
			b.Fatal(err)
		}
		if err := s.Close(); err != nil {
			b.Fatal(err)
		}
	}
	// One run outside the samples: it pays the one-time interning of run 0's
	// strings and of the source's own literals.
	churn(0)
	b.ReportAllocs()
	before := sampleChurn()
	var run int64
	n := 0
	for b.Loop() {
		if distinct {
			run = churnRun.Add(1)
		}
		churn(run)
		n++
	}
	reportChurn(b, before, sampleChurn(), n)
}

// skipWithoutHeapAttribution skips a test that reads vm's heap attribution, which only
// the nanbox representation records: under buzz_safe the readers are
// stubs that report nothing.
func skipWithoutHeapAttribution(t *testing.T) {
	t.Helper()
	if jitTagged {
		t.Skip("heap attribution is recorded only by the nanbox Value representation")
	}
}

// A range expression evaluated in a session takes its slot from the
// session's owner, so closing the session frees it. Unowned, it stayed for
// the process: one slot per execution of the expression.
func TestRangeIsReleasedWithItsSession(t *testing.T) {
	skipWithoutHeapAttribution(t)
	ctx := context.Background()
	ranges := func() int { return vm.HeapProfile()["range"] }
	before := ranges()
	for range 10 {
		s := NewSession(ctx, WithEmbedded())
		require.NoError(t, s.Exec(ctx, `var n = 0; foreach (i in 0..10) { n = n + i; }`))
		require.NoError(t, s.Close())
	}
	assert.Equal(t, before, ranges(), "range slots kept by ten closed sessions")
}

// The attribution has to name the loop that is growing the heap. Reporting a
// large heap without saying where leaves the reader bisecting a magusfile by
// hand, which is the whole reason this exists.
//
// The program allocates LINEARLY: one slot per append. An earlier version used
// the pathological `kept = kept + line` shape instead, which drove this one test
// binary to a 13.5GB peak and killed a CI shard. That is an absurd price for a
// test about a diagnostic, and the diagnostic only needs a hot loop that grows.
//
// The assertion is that the loop is SURFACED, not that it ranks first. Sampling
// catches whichever instruction a tick landed on, so the exact ordering and the
// exact line vary by machine speed: an earlier version demanded the top slot and
// passed on macOS while failing on a Linux runner, which is a test asserting a
// probabilistic property as if it were deterministic.
//
// Either line 4 (the foreach) or line 5 (the append) is a correct answer; both put
// the reader on the same two lines, which is the whole job.
func TestHeapHotSitesNamesTheGrowingLine(t *testing.T) {
	skipWithoutHeapAttribution(t)
	const src = `
fun grow() > int {
    var parts = mut [<str>];
    foreach (i in 0..20000) {
        parts.append("a line of coverage profile text");
    }
    return parts.len();
}
grow();
`
	// Both tests here read the same process-global attribution table, and both
	// programs put their loop on the same line number, so without a reset each
	// could be satisfied by the other's samples.
	vm.ResetHeapStats()

	s := NewSession(context.Background())
	_, err := s.Eval(context.Background(), src)
	require.NoError(t, err)

	sites, _ := vm.HeapHotSites(10)
	require.NotEmpty(t, sites, "a loop of 20000 allocating iterations must have been sampled")

	var found *vm.HeapSite
	for i, site := range sites {
		if strings.HasSuffix(site.Site, ":4") || strings.HasSuffix(site.Site, ":5") {
			found = &sites[i]
			break
		}
	}
	require.NotNilf(t, found,
		"the growing loop (line 4 or 5) must appear among the hot sites, got %v", sites)
	assert.Positive(t, found.Objects, "the loop's entry must carry a growth figure")
}

// Every reported site must name a line a reader can actually open. A chunk with no
// line data used to surface as "<main>:?" and, on a runner, outranked the real
// loop; a ranking led by an entry nobody can act on is worse than a shorter one.
func TestHeapHotSitesNamesOnlyRealLines(t *testing.T) {
	skipWithoutHeapAttribution(t)
	vm.ResetHeapStats()

	s := NewSession(context.Background())
	_, err := s.Eval(context.Background(), `
fun churn() > int {
    var xs = mut [<str>];
    foreach (i in 0..20000) { xs.append("x"); }
    return xs.len();
}
churn();
`)
	require.NoError(t, err)

	sites, _ := vm.HeapHotSites(20)
	for _, site := range sites {
		assert.NotContainsf(t, site.Site, ":?",
			"site %q has no line number and cannot be acted on", site.Site)
	}
}

// Answers "what accumulates" for the shape that actually hurts: many independent
// programs in one process, which is what this package's own suite does and why it
// peaks at 13.5GB. Diagnostic, not an assertion. Run with -v.
func TestHeapProfileAcrossManyPrograms(t *testing.T) {
	skipWithoutHeapAttribution(t)
	before := vm.ReadHeapStats().Objects
	for i := range 200 {
		s := NewSession(context.Background())
		src := fmt.Sprintf(`
fun work() > str {
    var parts = mut [<str>];
    foreach (j in 0..50) { parts.append("row %d " + "{j}"); }
    final _m = {"a": parts.len(), "b": %d};
    return parts.join(",");
}
work();
`, i, i)
		if _, err := s.Eval(context.Background(), src); err != nil {
			t.Fatalf("program %d: %v", i, err)
		}
	}
	after := vm.ReadHeapStats().Objects

	p := vm.HeapProfile()
	type row struct {
		kind string
		n    int
	}
	rows := make([]row, 0, len(p))
	total := 0
	for k, n := range p {
		rows = append(rows, row{k, n})
		total += n
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].n > rows[j].n })
	t.Logf("200 programs added %d heap slots (%d -> %d)", after-before, before, after)
	t.Logf("heap slots by kind (%d total):", total)
	for _, r := range rows {
		t.Logf("  %-12s %8d  %5.1f%%", r.kind, r.n, 100*float64(r.n)/float64(total))
	}
}

// Hermetic coverage for the upstream-parity language features. TestUpstreamConformance
// is the broader gate, but it needs a pinned foreign checkout and is deliberately
// opt-in (see magusfile.buzz: the `conformance` target is not part of `ci`), so on
// its own it protects none of this in CI. These cases run in strict (upstream-parity)
// mode with no host wiring, so a regression in any feature below fails `go test`.

// evalParity execs src in a strict session and returns the result of calling
// probe(), the zero-argument function every case declares. Strict mode is the
// point: these features must parse under upstream's rules, not the lenient
// embedded ones. It calls probe through the session rather than eval-ing a
// `return`, which strict mode rightly rejects at the top level.
func evalParity(t *testing.T, src string) vm.Value {
	t.Helper()
	ctx := context.Background()
	s := NewSession(ctx)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.Exec(ctx, src), "Exec")
	probe, ok := s.Globals()["probe"]
	require.True(t, ok, "source must declare a zero-argument probe()")
	v, err := s.CallValue(ctx, probe, nil)
	require.NoError(t, err, "probe()")
	return v
}

func TestParity_ForLoopMultipleClauses(t *testing.T) {
	v := evalParity(t, `
fun probe() > int {
    var sum = 0;
    for (i: int = 0, j: int = 9; i < 10 and j >= 0; i = i + 1, j = j - 1) {
        sum = sum + i + j;
    }
    return sum;
}`)
	assert.Equal(t, int64(90), v.AsInt(), "each clause list runs every iteration")
}

func TestParity_NullableDeclarationDefaultsToNull(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    final hello: int?;
    return hello == null;
}`)
	assert.True(t, v.AsBool(), "a nullable declaration may omit its initializer")
}

func TestParity_ObjectLiteralFieldPunning(t *testing.T) {
	v := evalParity(t, `
object Person {
    name: str,
    age: int,
    sex: bool,
}

fun probe() > bool {
    final name = "joe";
    final age = 24;
    final person = Person{
        name,
        age,
        sex = true,
    };
    return person.name == "joe" and person.age == 24 and person.sex;
}`)
	assert.True(t, v.AsBool(), "a bare field name puns the same-named variable")
}

func TestParity_AnonymousObjectLiteralFieldPunning(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    final data = "hello";
    final info = .{ data };
    return info.data;
}`)
	assert.Equal(t, "hello", v.AsString(), "punning works in a .{} literal too")
}

func TestParity_VoidArrowBodyAndUnannotatedReturn(t *testing.T) {
	// The arrow body is an expression statement, not a return, so `> void` does
	// not reject its own sugar; and `fun ()` must accept a `fun () > void`.
	v := evalParity(t, `
fun upvals() > fun () {
    final upvalue = 12;
    return fun () > void => upvalue + 1;
}

fun probe() > bool {
    upvals()();
    return true;
}`)
	assert.True(t, v.AsBool(), "a void arrow body evaluates for effect")
}

func TestParity_EnumStrBackingType(t *testing.T) {
	v := evalParity(t, `
enum<str> StrEnum {
    one,
    two,
}

fun probe() > str {
    return "{StrEnum.one.value}/{StrEnum.two.value}";
}`)
	assert.Equal(t, "one/two", v.AsString(), "a str-backed case takes its own name as its value")
}

func TestParity_EnumIntExplicitCaseValues(t *testing.T) {
	v := evalParity(t, `
enum<int> IntEnum {
    one = 1,
    two = 2,
    three = 3,
}

fun probe() > int {
    return IntEnum.one.value + IntEnum.two.value + IntEnum.three.value;
}`)
	assert.Equal(t, int64(6), v.AsInt(), "an explicit case value wins over the ordinal")
}

func TestParity_PlainEnumKeepsOrdinalValues(t *testing.T) {
	v := evalParity(t, `
enum NaturalEnum {
    zero,
    one,
    two,
}

fun probe() > int {
    return NaturalEnum.zero.value + NaturalEnum.one.value + NaturalEnum.two.value;
}`)
	assert.Equal(t, int64(3), v.AsInt(), "an unbacked enum still numbers its cases from zero")
}

func TestParity_OptionalChaining(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want any
	}{
		{"member on non-null", `final o: [int]? = [1, 2, 3]; return o?.len();`, int64(3)},
		{"method call on null", `final o: [int]? = null; return o?.len();`, nil},
		{"subscript on non-null", `final o: [int]? = [7, 8]; return o?[1];`, int64(8)},
		{"subscript on null", `final o: [int]? = null; return o?[1];`, nil},
		{"chained hops short-circuit", `final o: {str: [int]}? = null; return o?["k"]?.len();`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf(`fun probe() > any {
%s
}`, tc.src))
			if tc.want == nil {
				assert.True(t, v.IsNull(), "a null receiver yields null, it does not error")
				return
			}
			assert.Equal(t, tc.want, v.AsInt(), "a non-null receiver passes straight through")
		})
	}
}

func TestParity_DefaultArguments(t *testing.T) {
	const decls = `
fun hey(name: str = "Joe", age: int = 12, father: str?, fourth: int = 1) > str
    => "Hello {name} you're {age} {father} {fourth}";
`
	cases := []struct {
		name string
		call string
		want string
	}{
		{"one positional", `hey("John")`, "Hello John you're 12 null 1"},
		{"labeled middle", `hey(age: 25)`, "Hello Joe you're 25 null 1"},
		{"nullable parameter defaults to null", `hey(father: "Doe")`, "Hello Joe you're 12 Doe 1"},
		{"labeled last", `hey(fourth: 42)`, "Hello Joe you're 12 null 42"},
		{"labels out of order", `hey(fourth: 12, age: 44)`, "Hello Joe you're 44 null 12"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf(`%s
fun probe() > str { return %s; }`, decls, tc.call))
			assert.Equal(t, tc.want, v.AsString(), "omitted slots take their declared defaults")
		})
	}
}

func TestParity_MissingArgumentWithoutDefaultStillErrors(t *testing.T) {
	// Defaults must not turn arity checking off: a parameter with no default and
	// no nullable type is still required.
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `
fun need(a: int = 1, b: str) > str => "{a}{b}";
fun probe() > str { return need(); }`)
	require.Error(t, err, "a required parameter cannot be omitted")
	assert.Contains(t, err.Error(), `missing argument "b"`)
}

func TestParity_FunctionTypeErrorSetAndYieldSuffix(t *testing.T) {
	// `!>` and `*>` may follow a function TYPE in parameter position. They are
	// consumed but kept out of the annotation text, so the parameter's type is
	// still `fun(int)int` and an ordinary function is assignable to it.
	v := evalParity(t, `
fun twice(value: int) > int {
    return value * 2;
}

fun callDynamicWithCatch(fn: fun (value: int) > int !>
    str, value: int) > int {
    return fn(value) catch 99;
}

fun probe() > int {
    return callDynamicWithCatch(twice, value: 21);
}`)
	assert.Equal(t, int64(42), v.AsInt(), "the call runs; 99 would mean it threw instead")
}

func TestParity_MultipleTypedCatchClauses(t *testing.T) {
	const decls = `
object SomeError {}

fun willFail(kind: str) > void !> str {
    if (kind == "str") {
        throw "boom";
    }
    throw SomeError{};
}
`
	cases := []struct {
		name string
		kind string
		want string
	}{
		{"first clause matches", "str", "str"},
		{"later clause matches", "obj", "obj"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf(`%s
fun probe() > str {
    try {
        willFail("%s");
    } catch (_: str) {
        return "str";
    } catch (_: SomeError) {
        return "obj";
    }
    return "none";
}`, decls, tc.kind))
			assert.Equal(t, tc.want, v.AsString(), "the first clause whose type matches runs")
		})
	}
}

func TestParity_CatchAnyMatchesEverything(t *testing.T) {
	v := evalParity(t, `
fun willFail() > void !> str {
    throw "Yolo";
}

fun probe() > bool {
    var caught = false;
    try {
        willFail();
    } catch (error: any) {
        caught = error is str;
    }
    return caught;
}`)
	assert.True(t, v.AsBool(), "`any` is inhabited by every value, so it catches everything")
}

func TestParity_UnmatchedCatchRethrows(t *testing.T) {
	// A try whose clauses do not claim the error must not swallow it: the error
	// has to reach the enclosing handler.
	v := evalParity(t, `
fun willFail() > void !> str {
    throw "boom";
}

fun inner() > str !> str {
    try {
        willFail();
    } catch (_: int) {
        return "wrong";
    }
    return "fell through";
}

fun probe() > str {
    return inner() catch "rethrown";
}`)
	assert.Equal(t, "rethrown", v.AsString(), "an unclaimed error propagates outward")
}

func TestParity_LabeledLoops(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int64
	}{
		{
			name: "labeled break",
			body: `
    var i = 0;
    while (i < 100) :here {
        i = i + 1;
        if (i == 10) {
            break here;
        }
    }
    return i;`,
			want: 10,
		},
		{
			// The foreach's iterator state has to come off the stack on the way
			// out, or every later stack offset is wrong.
			name: "labeled break out of a nested loop",
			body: `
    var i = 0;
    foreach (_ in 0..100) :here {
        while (i < 100) {
            i = i + 1;
            if (i == 10) {
                break here;
            }
        }
    }
    return i;`,
			want: 10,
		},
		{
			name: "labeled break out of a deeply nested loop",
			body: `
    var i = 0;
    foreach (j in 0..100) :here {
        while (j < 100) {
            while (i < 100) {
                i = i + 1;
                if (i == 10) {
                    break here;
                }
            }
        }
    }
    return i;`,
			want: 10,
		},
		{
			name: "labeled continue",
			body: `
    var i = 0;
    foreach (j in 0..10) :here {
        if (j == 3) {
            continue here;
        }
        i = i + j;
    }
    return i;`,
			want: 42,
		},
		{
			// The strongest witness that the iterator state is discarded: the
			// OUTER foreach's next step peeks the top of the stack, so an inner
			// state left behind is the one it would advance.
			name: "labeled break leaves the inner iterator state balanced",
			body: `
    var acc = 0;
    foreach (_ in 0..3) {
        foreach (j in 0..3) :inner {
            if (j == 1) {
                break inner;
            }
            acc = acc + 1;
        }
    }
    return acc;`,
			want: 3,
		},
		{
			name: "unlabeled break still targets the innermost loop",
			body: `
    var i = 0;
    foreach (_ in 0..10) :here {
        while (true) {
            i = i + 1;
            break;
        }
    }
    return i;`,
			want: 10,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf(`fun probe() > int {%s
}`, tc.body))
			assert.Equal(t, tc.want, v.AsInt(), "the label selects which loop is left")
		})
	}
}

func TestParity_BreakWithUnknownLabelIsAnError(t *testing.T) {
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `
fun probe() > int {
    while (true) :here {
        break elsewhere;
    }
    return 0;
}`)
	require.Error(t, err, "a label naming no enclosing loop cannot compile")
	assert.Contains(t, err.Error(), "elsewhere")
}

func TestParity_BlockExpressionWithoutOutIsRejected(t *testing.T) {
	// This case used to live in TestParity_BlockExpression asserting the opposite:
	// that `from { final unused = 1; }` evaluates to null. Upstream rejects it
	// (tests/compile_errors/block-expression-partial-out.buzz, "All block expression
	// paths must end with `out`"), and a block expression that silently produces null
	// is the dangerous kind of divergence: the value is consumed somewhere. Nothing
	// in this repo or in magus used the form, so the rule was adopted.
	ctx := context.Background()
	s := NewSession(ctx)
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(ctx, `fun probe() > any { return from { final unused = 1; }; }`)
	require.Error(t, err, "a block expression with no out must be rejected")
	assert.Contains(t, err.Error(), "must end with `out`")
}

func TestParity_BlockExpression(t *testing.T) {
	cases := []struct {
		name string
		body string
		want any
	}{
		{name: "straight out", body: `return from { out "my value"; };`, want: "my value"},
		{
			name: "out from either branch",
			body: `
    final flag = false;
    return from {
        if (flag) {
            out "then";
        } else {
            out "else";
        }
    };`,
			want: "else",
		},
		{
			// The early out must skip the fallback, not fall through to it.
			name: "early out beats the fallback out",
			body: `
    final flag = true;
    return from {
        if (flag) {
            out "early";
        }
        out "fallback";
    };`,
			want: "early",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body
			if body == "" {
				body = tc.name
			}
			v := evalParity(t, fmt.Sprintf(`fun probe() > any {
%s
}`, body))
			if tc.want == nil {
				assert.True(t, v.IsNull(), "a block that never outs is null")
				return
			}
			assert.Equal(t, tc.want, v.AsString(), "the block's value is the out that ran")
		})
	}
}

func TestParity_NestedBlockExpressionOutBindsInnermost(t *testing.T) {
	// Each `out` leaves the block it sits in, so the inner block's value feeds
	// the outer one rather than escaping past it.
	v := evalParity(t, `
fun probe() > str {
    return from {
        final inner = from {
            out "in";
        };
        out "{inner}/out";
    };
}`)
	assert.Equal(t, "in/out", v.AsString(), "out targets the innermost enclosing from block")
}

func TestParity_FreeIdentifiers(t *testing.T) {
	v := evalParity(t, `
object A {
    @"type": str,
}

fun probe() > str {
    final @"non-standard-identifier" = "hello";
    final a = A{
        @"type" = "world",
    };
    return "{@"non-standard-identifier"} {a.@"type"}";
}`)
	assert.Equal(t, "hello world", v.AsString(), "@\"...\" names a binding, a field, and a member")
}

func TestParity_FreeIdentifierMayBeAReservedWord(t *testing.T) {
	// The quotes are the whole point: `type` is reserved, `@"type"` is not.
	v := evalParity(t, `
fun probe() > int {
    final @"type" = 7;
    return @"type";
}`)
	assert.Equal(t, int64(7), v.AsInt(), "the reserved-word rule does not reach a raw identifier")
}

func TestParity_BareReservedWordIsStillRejected(t *testing.T) {
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `fun probe() > int { final type = 7; return type; }`)
	require.Error(t, err, "only the quoted form escapes the reserved-word rule")
	assert.Contains(t, err.Error(), "reserved word")
}

func TestParity_GenericObjectDeclaration(t *testing.T) {
	// Type parameters are erased, so the object's identity stays its bare name:
	// `payload is Payload::<str, int>` has to test against `Payload`.
	v := evalParity(t, `
object Payload::<K, V> {
    data: mut {K: V},
}

fun probe() > bool {
    final payload = Payload::<str, int>{
        data = mut { "one": 1 },
    };
    payload.data["two"] = 2;
    return payload is Payload::<str, int> and payload.data["two"] == 2;
}`)
	assert.True(t, v.AsBool(), "a generic object declares, instantiates, and type-tests")
}

func TestParity_InlineIfExpression(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "constant condition", body: `return if (true) "then" else "else";`, want: "then"},
		{name: "computed condition", body: `return if ("hello".len() == 2) "then" else "else";`, want: "else"},
		{
			name: "else-if chain",
			body: `
    final value = 12;
    return if (value == 14)
        "hello"
    else if (value == 12)
        "yolo"
    else
        "fallback";`,
			want: "yolo",
		},
		{
			name: "nested in a larger expression",
			body: `
    final value = 12;
    return (if (value == 14) "hello" else "yolo") + "!";`,
			want: "yolo!",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf(`fun probe() > str {
%s
}`, tc.body))
			assert.Equal(t, tc.want, v.AsString(), "only the selected branch's value survives")
		})
	}
}

func TestParity_InlineIfBindsAnOptional(t *testing.T) {
	v := evalParity(t, `
fun pick(first: int?, second: int?) > int {
    return if (first -> v) v else if (second -> v) v * 10 else -1;
}
fun probe() > str {
    return "{pick(1, second: 2)} {pick(null, second: 2)} {pick(null, second: null)}";
}`)
	assert.Equal(t, "1 20 -1", v.AsString())
}

func TestParity_InlineIfBindsACast(t *testing.T) {
	v := evalParity(t, `
fun kind(x: any) > str {
    return if (x as n: int) "int {n + 1}" else if (x as s: str) "str {s.len()}" else "other";
}
fun probe() > str {
    return "{kind(4)}, {kind("abc")}, {kind(true)}";
}`)
	assert.Equal(t, "int 5, str 3, other", v.AsString())
}

func TestParity_InlineIfBindingEndsWithItsBranch(t *testing.T) {
	v := evalParity(t, `
fun pick(x: int?) > int {
    final v = 100;
    final picked = if (x -> v) v else v + 1;
    return picked + v;
}
fun probe() > str {
    return "{pick(1)} {pick(null)}";
}`)
	assert.Equal(t, "101 201", v.AsString())
}

func TestParity_InlineIfBindingIsCaptured(t *testing.T) {
	v := evalParity(t, `
fun probe() > int {
    final x: int? = 7;
    final get = if (x -> v) fun () > int => v else fun () > int => 0;
    return 1 + get();
}`)
	assert.Equal(t, int64(8), v.AsInt())
}

func TestParity_InlineIfRequiresBothBranches(t *testing.T) {
	// An expression has to produce a value on every path, so unlike the statement
	// form the else is mandatory.
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `fun probe() > int { return if (true) 1; }`)
	require.Error(t, err, "an inline if without else cannot compile")
}

func TestParity_InlineCatchVoid(t *testing.T) {
	v := evalParity(t, `
fun willFailVoid() > void !> str {
    throw "i'm failing";
}

fun willFail() > int !> str {
    throw "i'm failing";
}

fun probe() > int {
    willFailVoid() catch void;
    return willFail() catch 7;
}`)
	assert.Equal(t, int64(7), v.AsInt(), "catch void swallows the error and yields nothing")
}

func TestParity_InferredEnumCaseFromExpectedType(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int64
	}{
		{
			name: "call argument",
			src: `
enum Suit { hearts, spades }
fun pick(s: Suit) > int => s.value;
fun probe() > int { return pick(.spades); }`,
			want: 1,
		},
		{
			name: "parameter default",
			src: `
enum Suit { hearts, spades }
fun pick(s: Suit = .spades) > int => s.value;
fun probe() > int { return pick(); }`,
			want: 1,
		},
		{
			// The enum is declared AFTER the object, so the method's signature is
			// built before the enum exists and has to be refreshed before the
			// default can resolve against it.
			name: "method default with a forward-declared enum",
			src: `
object Defaults {
    static fun pick(s: Suit = .spades) > int => s.value;
}
enum Suit { hearts, spades }
fun probe() > int { return Defaults.pick(); }`,
			want: 1,
		},
		{
			name: "anonymous object literal field",
			src: `
enum Suit { hearts, spades }
object Setting { suit: Suit }
fun probe() > int {
    final s: Setting = .{ suit = .spades };
    return s.suit.value;
}`,
			want: 1,
		},
		{
			name: "nested in an annotated map literal",
			src: `
enum Suit { hearts, spades }
object Setting { suit: Suit }
fun probe() > int {
    final m: {str: Setting} = { "a": .{ suit = .spades } };
    return m["a"]?.suit.value ?? -1;
}`,
			want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, tc.src)
			assert.Equal(t, tc.want, v.AsInt(), "the expected type says which enum a bare .case names")
		})
	}
}

func TestParity_AnnotatedMapLiteralIsStillAMap(t *testing.T) {
	// The anonymous-object path must not swallow a real map literal: `.{}` and
	// `{}` are different forms and only the first fills an object's fields.
	v := evalParity(t, `
fun probe() > int {
    final m: {str: int} = { "a": 1, "b": 2 };
    return m["a"] ?? 0;
}`)
	assert.Equal(t, int64(1), v.AsInt(), "a brace literal stays a map")
}

func TestParity_EnumFromValue(t *testing.T) {
	v := evalParity(t, `
enum Suit { hearts, spades }

fun probe() > str {
    final found = Suit(1);
    final missing = Suit(9);
    return "{found?.name}/{missing == null}";
}`)
	assert.Equal(t, "spades/true", v.AsString(), "calling an enum looks a case up by value, or yields null")
}

func TestParity_EnumFromValueUsesBackingValuesNotOrdinals(t *testing.T) {
	v := evalParity(t, `
enum<str> Suit { hearts, spades }

fun probe() > str {
    return "{Suit("spades")?.name}/{Suit(1) == null}";
}`)
	assert.Equal(t, "spades/true", v.AsString(), "the lookup is by the case's value, not its position")
}

func TestParity_RangeBindsTighterThanComparison(t *testing.T) {
	// `range == 0..10` must parse as `range == (0..10)`. At a looser precedence
	// it becomes `(range == 0)..10`, which ranges a bool.
	v := evalParity(t, `
fun probe() > bool {
    final limit = 10;
    final r = 0..limit;
    return r == 0..10;
}`)
	assert.True(t, v.AsBool(), "..  binds tighter than ==")
}

func TestParity_RangeEqualityIsStructural(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    return 0..10 == 0..10 and !(0..10 == 10..0);
}`)
	assert.True(t, v.AsBool(), "two ranges are equal when both operands match")
}

func TestParity_RangeMethods(t *testing.T) {
	cases := []struct {
		name string
		expr string
		want int64
	}{
		// low/high report the operands as written, not the smaller and larger.
		{"low", `(0..10).low()`, 0},
		{"high", `(0..10).high()`, 10},
		{"inverted low", `(10..0).low()`, 10},
		{"inverted high", `(10..0).high()`, 0},
		{"len", `(0..10).len()`, 10},
		{"inverted len", `(10..0).len()`, 10},
		{"toList length", `(0..10).toList().len()`, 10},
		{"inverted toList length", `(10..0).toList().len()`, 10},
		{"toList is ascending", `(0..10).toList()[0]`, 0},
		{"inverted toList descends", `(10..0).toList()[0]`, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf("fun probe() > int { return %s; }", tc.expr))
			assert.Equal(t, tc.want, v.AsInt(), "a range runs from low toward high and stops before it")
		})
	}
}

func TestParity_RangeInvertAndContains(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    return (0..10).invert() == 10..0
        and (0..10).contains(0)
        and (0..10).contains(9)
        and !(0..10).contains(10)
        and !(0..10).contains(-1)
        and (10..0).contains(10)
        and !(10..0).contains(0);
}`)
	assert.True(t, v.AsBool(), "contains matches exactly what foreach would yield")
}

func TestParity_RangeMethodsMatchForeach(t *testing.T) {
	// len/toList/contains all have to agree with iteration, in both directions.
	v := evalParity(t, `
fun probe() > str {
    var up = 0;
    foreach (n in 0..10) {
        up = up + n;
    }
    var down = 0;
    foreach (n in 10..0) {
        down = down + n;
    }
    return "{up}/{down}";
}`)
	assert.Equal(t, "45/55", v.AsString(), "0..10 yields 0-9 and 10..0 yields 10-1")
}

func TestParity_VoidArrowBodyAcceptsAnAssignment(t *testing.T) {
	// A `> void` arrow body is a statement position. An assignment is not an
	// expression in Buzz, so this only parses because the void path reads a
	// statement rather than an expression.
	v := evalParity(t, `
fun probe() > int {
    var sum = 0;
    final add = fun (n: int) > void => sum = sum + n;
    add(5);
    return sum;
}`)
	// 5: closures capture by REFERENCE, as upstream does, so the assignment reaches
	// the enclosing sum. This pinned 0 while capture was by value.
	assert.Equal(t, int64(5), v.AsInt(), "the body parses and runs, and the write reaches the enclosing local")
}

// TestParity_MatchCompoundTypeCondition pins that a match arm whose condition is a
// COMPOUND type value actually matches. A type value carries the canonical spelling
// ("[str]") while the runtime test compares the reduced shape ("list"), so passing
// the canonical name through made every such arm silently dead: it fell to `else`
// where the equivalent `is` answered true. Upstream's match.buzz exercises only
// simple arms, which reduce to themselves, so it cannot catch this.
func TestParity_MatchCompoundTypeCondition(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    final xs = [ "a", "b" ];
    final byList = match (xs) { <[str]> -> "L", else -> "none" };
    final byMap = match ({ "k": 1 }) { <{str: int}> -> "M", else -> "none" };
    final mismatch = match (xs) { <{str: int}> -> "M", else -> "none" };
    return "{byList}{byMap}{mismatch}";
}`)
	assert.Equal(t, "LMnone", v.String(), "compound type arms match, and a wrong shape still falls to else")
}

func TestParity_ClosureUpvaluesAreCapturedByReference(t *testing.T) {
	// Matches upstream: a captured local is one shared cell, not a per-closure copy,
	// so a closure assigning to it updates the variable itself. This asserted 0 while
	// gopherbuzz captured by value.
	v := evalParity(t, `
fun probe() > int {
    var sum = 0;
    final add = fun (n: int) > void { sum = sum + n; };
    add(5);
    return sum;
}`)
	assert.Equal(t, int64(5), v.AsInt(), "a closure mutating an enclosing local updates that local")
}

func TestParity_AnonymousObjectLiteralBecomesTheExpectedObject(t *testing.T) {
	// Resolved to a named object, `.{ ... }` gains that type's methods and the
	// defaults of the fields it does not mention. As a plain map it would answer
	// field reads but have neither.
	v := evalParity(t, `
object Payload {
    data: str,
    tag: str = "default",

    fun describe() > str => "{this.data}/{this.tag}";
}

fun take(p: Payload) > str => p.describe();

fun probe() > str {
    return take(.{ data = "hello" });
}`)
	assert.Equal(t, "hello/default", v.AsString(), "the literal is built as the object, not as a map")
}

func TestParity_AnonymousObjectLiteralStaysAMapWithoutAnExpectedObject(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    final info = .{ name = "joe" };
    return info.name;
}`)
	assert.Equal(t, "joe", v.AsString(), "with no object to fill it remains a map")
}

func TestParity_CallWithoutParenthesesAroundAnObjectLiteral(t *testing.T) {
	v := evalParity(t, `
object Payload {
    data: str,

    fun len() => this.data.len();

    fun join(other: Payload) => "{this.data}:{other.data}";
}

fun callMe(payload: Payload) => payload.len();

fun probe() > str {
    final len = callMe .{
        data = "hello",
    };
    final payload = Payload{ data = "hello" };
    final joined = payload.join .{
        data = "world",
    };
    return "{len}/{joined}";
}`)
	assert.Equal(t, "5/hello:world", v.AsString(), "a lone object-literal argument may drop its parentheses")
}

func TestParity_DotStillMeansMemberAccess(t *testing.T) {
	// The paren-free call only triggers on `.` followed by `{`; ordinary member
	// access must be untouched.
	v := evalParity(t, `
object P { data: str }

fun probe() > str {
    final p = P{ data = "ok" };
    return p.data;
}`)
	assert.Equal(t, "ok", v.AsString(), "a dot before an identifier is still member access")
}

// TestParity_ExternFunDeclaresASignature covers `extern fun name(...) > T;`, the
// body-less declaration upstream uses to type its native stdlib. It emits no code by
// design: the implementation is whatever the host already bound to that name, so the
// declaration must not shadow it with an empty closure.
func TestParity_ExternFunDeclaresASignature(t *testing.T) {
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.Exec(context.Background(), `
extern fun native(n: int) > str;
export extern fun exported(value: any) > void;

fun probe() > int { return 1; }`), "a body-less extern declaration parses")

	_, bound := s.Globals()["native"]
	assert.False(t, bound, "an extern declaration must not bind a value: the host owns the implementation")
}

// TestParity_ExternObjectMethodEmitsNoClosure pins the object form of the same
// rule: an extern method pushes no closure, so the method count the def builder
// pops must leave it out, and a static method declared after it still routes to
// the type rather than to instances.
func TestParity_ExternObjectMethodEmitsNoClosure(t *testing.T) {
	v := evalParity(t, `
object Handle {
    n: int,

    extern fun close() > void;

    fun twice() > int {
        return this.n * 2;
    }

    static fun make() > Handle {
        return Handle{ n = 21 };
    }
}

fun probe() > int { return Handle.make().twice(); }`)
	assert.Equal(t, int64(42), v.AsInt())
}

// TestParity_ExternReturnTypeIsChecked is the reason the declaration exists. The
// signature has to reach call sites, or it is decoration: a host call's result
// must type as its declared return, not as Unknown.
func TestParity_ExternReturnTypeIsChecked(t *testing.T) {
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `
extern fun native(n: int) > str;
fun probe() > int { return native(1); }`)
	require.Error(t, err, "the declared return type must reach the call site")
	assert.Contains(t, err.Error(), "return type mismatch")
}

// TestParity_ExternRejectsABody pins the shape: `extern` means the
// implementation is elsewhere, so a body is a contradiction rather than an
// extra. Catching it at the parser keeps the compiler's "extern emits nothing"
// rule from silently discarding real code.
func TestParity_ExternRejectsABody(t *testing.T) {
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `
extern fun native(n: int) > str { return "x"; }
fun probe() > int { return 1; }`)
	require.Error(t, err, "an extern declaration must not carry a body")
}

// TestParity_ExternStaysAnOrdinaryIdentifier guards the contextual lookahead:
// `extern` introduces a declaration only when `fun` follows it. Upstream reserves
// the word from BINDING positions (so an object field named extern is rightly
// refused) while leaving the non-binding ones open, and the new lookahead must
// not narrow that further.
func TestParity_ExternStaysAnOrdinaryIdentifier(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    final m = {"extern": "key"};
    return m["extern"] ?? "missing";
}`)
	assert.Equal(t, "key", v.AsString(), "`extern` is only a keyword directly before `fun`")
}

// TestParity_MapMerge covers `{...} + {...}`, the map counterpart of list
// concatenation (upstream tests/behavior/composite-assign.buzz). The checker
// rejected it outright before, so `m += {...}` could not compile.
func TestParity_MapMerge(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    final a = {"one": 1};
    final b = {"one": 9, "two": 2};
    final m = a + b;
    return "{m.size()}/{m["one"] ?? 0}/{a.size()}";
}`)
	// Right wins the duplicate key, and the left operand is untouched: `+` is an
	// expression, so it must copy rather than mutate in place.
	assert.Equal(t, "2/9/1", v.AsString(), "map merge takes the right operand's value and leaves the left alone")
}

// TestParity_FloatModulo covers `%` on doubles, which raised "not supported for
// float operands". Upstream's composite-assign.buzz asserts `4.0 %= 2.0` is 0,
// so this is fmod, not an integer-only operator.
func TestParity_FloatModulo(t *testing.T) {
	v := evalParity(t, `
fun probe() > double {
    var b = 4.0;
    b %= 2.0;
    return b + (5.5 % 2.0);
}`)
	assert.InDelta(t, 1.5, v.AsFloat(), 1e-9, "4.0 % 2.0 is 0.0 and 5.5 % 2.0 is 1.5")
}

// TestParity_ModuloByZeroReports guards the divisor check added alongside float
// modulo: math.Mod would return NaN, which would propagate silently instead of
// reporting where it went wrong.
func TestParity_ModuloByZeroReports(t *testing.T) {
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `fun probe() > double { return 5.5 % 0.0; }
final __r = probe();`)
	require.Error(t, err, "a zero divisor must report, not yield NaN")
	assert.Contains(t, err.Error(), "modulo by zero")
}

// TestParity_NullCoalescingBindsTighterThanTerm pins `??` at upstream's
// Precedence.NullCoalescing, which sits between Term (`+`/`-`) and Bitwise.
// gopherbuzz had it above `or`, looser than every binary operator, so the
// upstream idiom of coalescing a nullable where it is used raised at runtime:
// the `+` saw the null before `??` could replace it.
func TestParity_NullCoalescingBindsTighterThanTerm(t *testing.T) {
	v := evalParity(t, `
fun probe() > int {
    final n: int? = null;
    return 1 + n ?? 0;
}`)
	assert.Equal(t, int64(1), v.AsInt(), "`1 + n ?? 0` is `1 + (n ?? 0)`")
}

// TestParity_NullCoalescingStillLooserThanBitwise pins the other side of the
// level: moving `??` down must not push it past Bitwise.
func TestParity_NullCoalescingStillLooserThanBitwise(t *testing.T) {
	v := evalParity(t, `
fun probe() > int {
    final n: int? = null;
    return n ?? 1 | 2;
}`)
	assert.Equal(t, int64(3), v.AsInt(), "`n ?? 1 | 2` is `n ?? (1 | 2)`")
}

// TestParity_TypeValues covers `<T>` and `typeof`, upstream's type-as-value pair.
//
// The load-bearing property is that typeof is STATIC. `[]` and `[]` annotated
// `[str]` are the same empty list at runtime, so an implementation that probed
// the value could not tell them apart; upstream compares the type DEFS the
// compiler resolved, and so does this.
func TestParity_TypeValues(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    final list = [];
    final slist: [str] = [];
    final map = {};
    final smap: {str: int} = {};
    return "{typeof list}/{typeof slist}/{typeof map}/{typeof smap}/{typeof 1}";
}`)
	assert.Equal(t, "<[any]>/<[str]>/<{any: any}>/<{str: int}>/<int>", v.AsString(),
		"an unannotated empty collection is [any]/{any: any}; an annotated one keeps its declared types")
}

// TestParity_TypeValueEquality pins the comparison. Two type values are built
// independently (one from a literal, one from typeof), so equality has to be
// structural on the canonical spelling; reference equality would make every
// `typeof x == <T>` false.
func TestParity_TypeValueEquality(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    final slist: [str] = [];
    return typeof slist == <[str]> and <int> != <str> and <{str: int}> == <{str: int}>;
}`)
	assert.True(t, v.AsBool(), "type values compare by what they denote, not by identity")
}

// TestParity_TypeOfDoesNotEvaluateItsOperand guards the static-ness directly: a
// typeof whose operand has a side effect must not run it.
func TestParity_TypeOfDoesNotEvaluateItsOperand(t *testing.T) {
	v := evalParity(t, `
var calls = 0;

fun bump() > int {
    calls = calls + 1;
    return 1;
}

fun probe() > int {
    _ = typeof bump();
    return calls;
}`)
	assert.Equal(t, int64(0), v.AsInt(), "typeof reads a type, it does not call anything")
}

// TestParity_CollectionCloneAliases covers upstream's copyMutable/copyImmutable,
// which obj.zig declares as ALIASES of cloneMutable/cloneImmutable rather than
// as separate operations. Missing them made `list.copyImmutable()` a null call.
func TestParity_CollectionCloneAliases(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    final l = [1, 2, 3];
    final m = {"a": 1};
    return "{l.copyImmutable().len()}/{m.copyImmutable().size()}/{l.cloneMutable().len()}";
}`)
	assert.Equal(t, "3/1/3", v.AsString(), "the copy* names are the clone* operations under upstream's spelling")
}

// TestParity_MapHasKey covers map.hasKey, which upstream declares on the map
// object and gopherbuzz did not implement at all.
func TestParity_MapHasKey(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    final m = {"hello": "world"};
    return m.hasKey("hello") and !m.hasKey("absent");
}`)
	assert.True(t, v.AsBool(), "hasKey reports presence, not the value")
}

// TestParity_ListFillRange covers fill's start/len window. Filling the whole list
// regardless passes the simple case and silently corrupts the windowed one, which
// is why this asserts the UNTOUCHED neighbours rather than only the filled span.
func TestParity_ListFillRange(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    final all = (mut [1, 2, 3]).fill(42);
    final some = (mut [0, 1, 2, 3, 4, 5]).fill(42, start: 2, len: 3);
    return "{all[0]}{all[2]}/{some[1]}{some[2]}{some[4]}{some[5]}";
}`)
	assert.Equal(t, "4242/142425", v.AsString(), "fill without a window covers everything; with one it covers exactly [start, start+len)")
}

// TestParity_ListRemoveOutOfRangeIsNull pins remove's miss behaviour. Upstream
// documents "or null when out of bounds" and asserts `list.remove(12) == null`;
// raising instead made a miss unrecoverable.
func TestParity_ListRemoveOutOfRangeIsNull(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    final l = mut ["a", "b", "c"];
    return l.remove(12) == null and l.len() == 3 and l.remove(1) == "b";
}`)
	assert.True(t, v.AsBool(), "an out-of-range remove yields null and changes nothing")
}

// ── Features this branch added ───────────────────────────────────────────────
//
// Everything below is covered by the upstream behavior suite too, but that suite is
// opt-in (magusfile.buzz keeps `conformance` out of `ci`, since it needs a foreign
// checkout and the network). Without these, protocols, match, the boxed-upvalue
// capture, the typed host modules and the raw-string rules would ship with no gate
// that a plain `go test` runs -- which is how parseProtocolDecl reached 0% coverage.

func TestParity_ProtocolDeclarationAndConformance(t *testing.T) {
	v := evalParity(t, `
protocol Nameable {
    mut fun rename(name: str) > void;
}

protocol Sized {
    fun size() > int;
}

object<Nameable, Sized> Pet {
    name: str,

    mut fun rename(name: str) > void {
        this.name = name;
    }

    fun size() > int => 4;
}

fun probe() > str {
    final bandit = mut Pet{ name = "bandit" };
    // A protocol-typed binding accepts a declared conformer, and dispatch on it is
    // ordinary dynamic dispatch on the object actually there.
    final named: Nameable = bandit;
    named.rename("Chili");
    final sized: [Sized] = [ bandit ];
    return "{bandit.name}:{sized[0].size()}";
}`)
	assert.Equal(t, "Chili:4", v.AsString(), "a protocol declares signatures; the object supplies them")
}

func TestParity_ProtocolRejectsUndeclaredConformer(t *testing.T) {
	// Conformance is DECLARED, not structural: an object with a matching method set
	// that never named the protocol is not assignable to it.
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `
protocol Nameable {
    fun rename(name: str) > void;
}

object Impostor {
    fun rename(name: str) > void {}
}

fun probe() > bool {
    final x: Nameable = Impostor{};
    return true;
}`)
	require.Error(t, err, "structural match alone must not satisfy a protocol")
}

func TestParity_MatchStatementAndExpressionForms(t *testing.T) {
	v := evalParity(t, `
fun classify(n: int) > str {
    return match (n) {
        1, 2 -> "low",
        3 -> "three",
        else -> "high",
    };
}

fun probe() > str {
    // Statement form with block bodies; sibling arms get their own scopes.
    var tag = "unset";
    match (2) {
        1 -> {
            final local = "one";
            tag = local;
        },
        2 -> {
            final local = "two";
            tag = local;
        },
        else -> {
            tag = "other";
        },
    }
    return "{classify(1)}/{classify(2)}/{classify(3)}/{classify(9)}/{tag}";
}`)
	assert.Equal(t, "low/low/three/high/two", v.AsString(),
		"a multi-condition arm matches any of its conditions; a block body runs its statements")
}

func TestParity_MatchComparisonRules(t *testing.T) {
	// Upstream picks the comparison from the operand kinds rather than always using
	// ==: a range tests containment, a pattern against a string tests a regex match
	// (both directions), and a type value tests `is`.
	cases := []struct{ name, src, want string }{
		{"range contains an int", `match (7) { 0..5 -> "low", 5..10 -> "mid", else -> "high" }`, "mid"},
		{"range contains a double", `match (3.14) { 0..3 -> "low", 3..4 -> "mid", else -> "high" }`, "mid"},
		{"pattern condition against a string", `match ("hello joe") { $"hello [a-z]+" -> "rx", else -> "no" }`, "rx"},
		{"string condition against a pattern", `match ($"hello [a-z]+") { "hello joe" -> "rx", else -> "no" }`, "rx"},
		{"type condition tests is", `match ("s") { <int> -> "i", <str> -> "s", else -> "no" }`, "s"},
		{"type subject tests the condition", `match (<str>) { "hello" -> "inhabits", else -> "no" }`, "inhabits"},
		{"equality is the fallback", `match (true) { true -> "yes", false -> "no" }`, "yes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf("fun probe() > str { return %s; }", tc.src))
			assert.Equal(t, tc.want, v.AsString(), "the rule is chosen by the operand kinds")
		})
	}
}

func TestParity_MatchInfersEnumCaseFromSubject(t *testing.T) {
	v := evalParity(t, `
enum Axis { up, down }

fun probe() > str {
    final a = Axis.down;
    // A bare case as a CONDITION resolves against the subject's type; a bare case as
    // a branch VALUE resolves against the match's expected type.
    final byCase = match (a) { .up -> "u", .down -> "d" };
    final asValue: Axis? = match (1) { 1 -> .up, else -> null };
    return "{byCase}{asValue == Axis.up}";
}`)
	assert.Equal(t, "dtrue", v.AsString(), "both positions resolve without naming the enum")
}

func TestParity_MatchWithoutElseIsRejected(t *testing.T) {
	// This test used to assert the opposite: that falling off the last arm yields
	// null. True of the VM, but not parity: upstream rejects the source outright
	// (compile_errors/match-non-exhaustive.buzz), so it never lets the null be
	// observed. The rejection is the guarantee worth pinning.
	//
	// Fall-through-yields-null is deliberately UNCHANGED in the VM, so a `.bo` blob
	// compiled before this check still runs.
	ctx := context.Background()
	s := NewSession(ctx)
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(ctx, `
fun probe() > bool {
    final r = match (99) { 1 -> "one", 2 -> "two" };
    return r == null;
}`)
	require.Error(t, err, "a non-enum, non-bool match with no else must be rejected")
	assert.Contains(t, err.Error(), "non-exhaustive match")
}

func TestParity_MatchExhaustiveWithoutElse(t *testing.T) {
	// The flip side: a subject with a finite case set needs no else. Upstream's
	// match.buzz asserts this for bool in so many words ("boolean match can be
	// exhaustive without else"), and the same reasoning covers a fully-named enum.
	v := evalParity(t, `
enum Side { left, right }

fun probe() > bool {
    final b = match (true) { true -> "y", false -> "n" };
    final e = match (Side.left) { Side.left -> "l", Side.right -> "r" };
    return b == "y" and e == "l";
}`)
	assert.True(t, v.AsBool(), "bool and fully-covered enum matches need no else")
}

func TestParity_MatchEvaluatesSubjectOnce(t *testing.T) {
	// The subject goes into a temp, so a side-effecting subject must not re-run per
	// arm -- otherwise an iterator or counter advances once per condition tested.
	v := evalParity(t, `
var calls = 0;

fun bump() > int {
    calls = calls + 1;
    return 3;
}

fun probe() > int {
    _ = match (bump()) { 1 -> "a", 2 -> "b", 3 -> "c", else -> "d" };
    return calls;
}`)
	assert.Equal(t, int64(1), v.AsInt(), "the subject is evaluated once, not once per arm")
}

func TestParity_ClosureCaptureIsShared(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int64
	}{
		{"writer visible to reader", `
    var n = 0;
    final set = fun () > void { n = 2; };
    final get = fun () > int => n;
    set();
    return get();`, 2},
		{"captured parameter keeps its argument then mutates", `
    return bumped(5);`, 9},
		{"transitive capture through a frame that never names it", `
    return outer();`, 7},
		{"capture inside a match arm", `
    var hit = 0;
    match (1) { 1 -> { final f = fun () > void { hit = 7; }; f(); }, else -> {} }
    return hit;`, 7},
		{"capture inside a catch body", `
    var seen = 0;
    try {
        throw "x";
    } catch (e: str) {
        final f = fun () > void { seen = 4; };
        f();
    }
    return seen;`, 4},
		{"foreach body captures the loop variable", `
    var last = 0;
    final fns = mut [];
    foreach (i in [1, 2, 3]) {
        _ = fns.append(fun () > void { last = i; });
    }
    fns[0]();
    return last;`, 1},
	}
	const decls = `
fun bumped(start: int) > int {
    final f = fun () > void { start = start + 4; };
    f();
    return start;
}

fun outer() > int {
    var target = 0;
    final middle = fun () > void {
        final inner = fun () > void { target = 7; };
        inner();
    };
    middle();
    return target;
}
`
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf(`%s
fun probe() > int {%s
}`, decls, tc.src))
			assert.Equal(t, tc.want, v.AsInt(), "a captured local is one shared cell")
		})
	}
}

func TestParity_MultilineStringRules(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"interpolates an expression", "`sum={1 + 2}`", "sum=3"},
		{"escaped brace stays literal", "`\\{literal\\}`", "{literal}"},
		{"mustache survives as literal text", "`{{name}}`", "{{name}}"},
		{"nested multiline string inside an interpolation", "`outer {`inner`} end`", "outer inner end"},
		{"newlines are literal", "`a\nb`", "a\nb"},
		{"regex classes pass through", "`[0-9]+`", "[0-9]+"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf("fun probe() > str { return %s; }", tc.src))
			assert.Equal(t, tc.want, v.AsString(), "a multiline string interpolates but unescapes only \\{ and \\}")
		})
	}
}

func TestParity_ZdefBlockIsNotInterpolated(t *testing.T) {
	// A zdef declaration block is a multiline string full of Zig braces. Upstream reads it
	// from the raw token and never interpolates it; the two positional arguments are
	// also exempt from the strict argument-labeling rule.
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `
zdef(
    "tests/utils/libforeign",
    `+"`"+`
        const Data = extern struct {
            msg: [*:0]const u8,
            id: i32,
        };
    `+"`"+`
);

fun probe() > bool => true;`)
	// The library cannot be opened in a test environment; what matters is that the
	// block PARSED (braces intact, no labeling error) rather than how dlopen fared.
	if err != nil {
		assert.NotContains(t, err.Error(), "must be labeled", "zdef args are exempt from labeling")
		assert.NotContains(t, err.Error(), "interpolation", "a zdef block is never interpolated")
	}
}

func TestParity_TypedCollectionLiteralsResolveTheirElements(t *testing.T) {
	v := evalParity(t, `
enum Locale { fr, en, it }

fun probe() > bool {
    // The annotation is a hint, not an element: list[0] is the first VALUE after it.
    final list = [ <Locale>, .it, .fr ];
    final map = { <str: Locale>, "it": .it };
    return list[0] == Locale.it and list[1] == Locale.fr and map["it"] == Locale.it;
}`)
	assert.True(t, v.AsBool(), "an explicit element type resolves a bare enum case inside the literal")
}

func TestParity_AnnotatedDiscardAndAsBinding(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    // An annotated discard asserts a shape without binding.
    _: obj{ name: str } = .{ name = "joe" };
    // `+"`"+`as name: Type`+"`"+` binds the cast value only when the cast succeeds.
    final anything: any = "hello";
    var hit = "none";
    if (anything as s: str) {
        hit = s;
    }
    var missed = "none";
    if (anything as n: int) {
        missed = "int";
    }
    return "{hit}/{missed}";
}`)
	assert.Equal(t, "hello/none", v.AsString(), "the branch is taken only when the cast holds")
}

func TestParity_CheckedOptionalCastDoesNotCoerce(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    final n: any = 12;
    // as? is a type TEST, not a conversion: an int is not a str.
    return (n as? int) == 12 and (n as? str) == null;
}`)
	assert.True(t, v.AsBool(), "as? yields null on a type mismatch instead of stringifying")
}

func TestParity_StructuralAnonymousObjectTest(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    final x = .{ f = "a", g = 1 };
    return (x is obj{ f: str })
        and (x is obj{ f: str, g: int })
        and !(x is obj{ f: str, missing: int })
        // A function-typed member contains a bare `+"`"+`>`+"`"+` that must not be read as a
        // bracket closer, or the fields after it are dropped and this answers true.
        and !(x is obj{ f: fun () > str, missing: int });
}`)
	assert.True(t, v.AsBool(), "the structural test checks every named field")
}

func TestParity_TypeValuesAndTypeof(t *testing.T) {
	v := evalParity(t, `
fun probe() > bool {
    // typeof is STATIC: it reports the checker's inferred type, so an annotated
    // empty list and a bare one disagree even though both are empty at run time.
    final bare = [];
    final typed: [str] = [];
    return typeof 3 == <int>
        and typeof "s" == <str>
        and typeof bare == <[any]>
        and typeof typed == <[str]>
        and <int> != <str>;
}`)
	assert.True(t, v.AsBool(), "a type value compares by canonical spelling")
}

func TestParity_MapAndListFunctionalMethods(t *testing.T) {
	v := evalParity(t, `
fun probe() > str {
    // sort reorders the RECEIVER in place and returns it.
    final l = mut [ 3, 1, 2 ];
    _ = l.sort(fun (a: int, b: int) => a < b);
    final m = mut { "b": 2, "a": 1 };
    _ = m.sort(fun (x: str, y: str) => x < y);
    // map builds a new map from {key, value} records.
    final inverted = { "a": 1 }.map(fun (k: str, v: int) => .{ key = "{v}", value = k });
    return "{l[0]}{l[1]}{l[2]}:{m.keys()[0]}:{inverted["1"]}";
}`)
	assert.Equal(t, "123:a:a", v.AsString(), "sort is in place; map rebuilds from records")
}

func TestParity_ImmutableCollectionsRejectSorting(t *testing.T) {
	// This used to assert that `sort` refused at RUNTIME. The checker now rejects an
	// in-place mutator on a receiver it can see is immutable, so the source no longer
	// compiles: an earlier failure for the same rule, and what upstream does.
	//
	// The VM's guard is unchanged and still load-bearing: it catches a receiver whose
	// mutability the checker cannot determine, so errorImmutable is not dead code.
	ctx := context.Background()
	s := NewSession(ctx)
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(ctx, `
fun probe() > bool {
    final l = [ 2, 1 ];
    _ = l.sort(fun (a: int, b: int) => a < b);
    return true;
}`)
	require.Error(t, err, "sorting an immutable list must be rejected")
	assert.Contains(t, err.Error(), "requires a mutable list")
}
func TestParity_StoredMapKeyWinsOverBuiltinMethod(t *testing.T) {
	// An anonymous object literal is represented as a map, so a field whose name
	// collides with a map builtin must still read as the field.
	v := evalParity(t, `
fun probe() > bool {
    final rec = .{ map = "field", keys = "also a field" };
    return rec.map == "field" and rec.keys == "also a field";
}`)
	assert.True(t, v.AsBool(), "a stored key shadows the same-named builtin")
}

// ── Checker false positives, each measured against upstream ──────────────────
//
// Every case below is a program `~/Repos/buzz/zig-out/bin/buzz` compiles clean and
// gopherbuzz rejected. They are grouped because they share a failure MODE that the
// allowlists cannot catch: a strictness check that over-claims rejects correct
// source, and neither upstream suite contains the shape, so both stayed green while
// magus's own tree failed to load.

// TestParity_WriteThroughANameJustifiesItsVar covers the var-not-assigned check's
// blind spot. It fired only for an *ast.IdentExpr target, so `digests[p] = h` and
// `point.x = 2` both read as "never assigned" and the declaration was rejected,
// which is what stopped hack/drift.buzz from loading. Upstream accepts both; where
// it comments at all (W102 on an index-assigned `var`) it warns rather than errors.
func TestParity_WriteThroughANameJustifiesItsVar(t *testing.T) {
	cases := []struct{ name, body string }{
		{"index assignment", `
    var digests: mut {str: str} = mut {<str: str>};
    digests["k"] = "v";
    return digests["k"] ?? "";`},
		{"field assignment", `
    var p = mut Point{ x = 1 };
    p.x = 2;
    return "{p.x}";`},
		{"nested target marks the root", `
    var box = mut Box{ inner = mut Point{ x = 1 } };
    box.inner.x = 9;
    return "{box.inner.x}";`},
	}
	const decls = `
object Point { x: int }
object Box { inner: mut Point }
`
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := evalParity(t, fmt.Sprintf(`%s
fun probe() > str {%s
}`, decls, tc.body))
			assert.NotEmpty(t, v.AsString(), "the program compiles and runs")
		})
	}
}

// TestParity_BreakOutOfADoUntilLeavesLiveCode pins the DoStmt terminal-flow guard.
// `do { ... } until (cond)` runs its body once, so a body that transfers control
// away does end the loop, but a break that exits the DO lands on the statement
// after it, exactly as for while and for. Without the guard everything following a
// `do { break; } until (...)` was reported unreachable.
func TestParity_BreakOutOfADoUntilLeavesLiveCode(t *testing.T) {
	v := evalParity(t, `
fun probe() > int {
    var i = 0;
    do {
        i = i + 1;
        break;
    } until (i > 10)
    // Dead by the old analysis; upstream compiles this clean and reaches it.
    i = i + 100;
    return i;
}`)
	assert.Equal(t, int64(101), v.AsInt(), "the break exits the do and the next statement runs")
}

// TestParity_ClosureMayReuseAnEnclosingFunctionsLocalName pins the shadowing rule's
// scope. It walked every enclosing local scope, so a nested closure could not reuse
// an outer name; upstream scopes the rule to the CURRENT function's locals, so a new
// frame starts the name space over.
func TestParity_ClosureMayReuseAnEnclosingFunctionsLocalName(t *testing.T) {
	v := evalParity(t, `
fun probe() > int {
    final name = 1;
    final f = fun () > int {
        // A different frame, so this is a fresh name rather than a shadow.
        final name = 2;
        return name;
    };
    return name + f();
}`)
	assert.Equal(t, int64(3), v.AsInt(), "a closure's local is its own, and the outer one is untouched")
}

// TestParity_ShadowingWithinOneFunctionIsStillRejected is the other side of that
// boundary: narrowing the walk must not switch the check off. A nested BLOCK in the
// same function is still the same frame.
func TestParity_ShadowingWithinOneFunctionIsStillRejected(t *testing.T) {
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `
fun probe() > int {
    final name = 1;
    if (true) {
        final name = 2;
        return name;
    }
    return name;
}`)
	require.Error(t, err, "a block in the same function still shadows")
	assert.Contains(t, err.Error(), "already exists in an enclosing scope")
}

// TestParity_MutatorThroughAnImmutableAnnotationIsRejected pins the rule that forced
// magus's own 126-site migration, because the tree was what was wrong. Upstream
// rejects this source in the same words ("Method `append` requires mutable list"):
// the ANNOTATION narrows the type, so appending through it is a type error however
// the value was built. Recorded as a test so nobody relaxes the rule to spare
// another migration.
func TestParity_MutatorThroughAnImmutableAnnotationIsRejected(t *testing.T) {
	s := NewSession(context.Background())
	t.Cleanup(func() { _ = s.Close() })
	err := s.Exec(context.Background(), `
fun probe() > int {
    final files: [str] = mut [<str>];
    files.append("x");
    return files.len();
}`)
	require.Error(t, err, "a mut value does not widen an immutable annotation")
	assert.Contains(t, err.Error(), "requires a mutable list")
}

// TestParity_MutAnnotationAcceptsTheMutator is the migration's target shape, and the
// reason the migration is safe: `mut [str]` takes the mut value AND permits the
// mutator, and stays assignable where a plain `[str]` is wanted.
func TestParity_MutAnnotationAcceptsTheMutator(t *testing.T) {
	v := evalParity(t, `
fun consume(xs: [str]) > int => xs.len();

fun probe() > int {
    final files: mut [str] = mut [<str>];
    files.append("x");
    // mut T is assignable to T, never the reverse, so widening the declaration
    // cannot break a call that wanted the immutable one.
    return consume(files);
}`)
	assert.Equal(t, int64(1), v.AsInt(), "the mut annotation permits the write and still satisfies [str]")
}

// TestParity_ConstFoldMustNotSwallowABranchTarget pins the bug behind a wrong answer that
// looked like a precedence problem and was not: `(a ?? 0) + 1` returned `a`.
//
// The parse was always correct (`(a ?? 0) + 1`), and the coalesce's jump lands on the
// `1`. That `1` is also the middle of a foldable `LoadConst; LoadConst; OpAdd` triple, and
// FoldConsts rewrote the trailing two into OpNop without checking branch targets, so the
// non-null path jumped onto a Nop and the operator never ran. Upstream Buzz evaluates
// these to 6 and 15 (measured against ~/.local/bin/buzz).
//
// The multiplication case is the one that proves it is not arithmetic: a mis-associated
// parse could yield 5 for the addition by coincidence, but nothing about `*` yields 5
// except skipping the operator outright.
func TestParity_ConstFoldMustNotSwallowABranchTarget(t *testing.T) {
	add := evalParity(t, `
fun probe() > int {
    final a: int? = 5;
    return (a ?? 0) + 1;
}`)
	assert.Equal(t, int64(6), add.AsInt(), "`(a ?? 0) + 1` with a non-null a")

	mul := evalParity(t, `
fun probe() > int {
    final a: int? = 5;
    return (a ?? 0) * 3;
}`)
	assert.Equal(t, int64(15), mul.AsInt(), "the operator runs, rather than being skipped")

	// The unparenthesised form is the same expression: ?? binds tighter than +.
	bare := evalParity(t, `
fun probe() > int {
    final a: int? = 5;
    return a ?? 0 + 1;
}`)
	assert.Equal(t, int64(6), bare.AsInt(), "`a ?? 0 + 1` is `(a ?? 0) + 1`")

	// The null path always worked; it must keep working, and folding is still allowed
	// where no branch lands inside the triple.
	null := evalParity(t, `
fun probe() > int {
    final a: int? = null;
    return (a ?? 0) + 1;
}`)
	assert.Equal(t, int64(1), null.AsInt(), "the fall-through path is unchanged")

	folded := evalParity(t, `fun probe() > int { return 2 + 3 * 4; }`)
	assert.Equal(t, int64(14), folded.AsInt(), "constant folding still applies off a branch")
}

// protocolPet execs a protocol and a conforming object, then returns the session and
// a protocol-typed instance built inside Buzz, the shape a Go adapter receives.
func protocolPet(t *testing.T) (*Session, vm.Value) {
	t.Helper()
	ctx := context.Background()
	s := NewSession(ctx)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.Exec(ctx, `
protocol Petlike {
    mut fun rename(name: str) > void;
    fun size() > int;
    fun label(prefix: str, n: int) > str;
}

object<Petlike> Pet {
    name: str,
    mut fun rename(name: str) > void { this.name = name; }
    fun size() > int => 4;
    fun label(prefix: str, n: int) > str => "{prefix}{this.name}{n}";
}

fun make() > Petlike {
    return mut Pet{ name = "bandit" };
}`))
	pet, err := s.CallValue(ctx, s.Globals()["make"], nil)
	require.NoError(t, err, "make()")
	t.Cleanup(s.Pin(pet).Release)
	return s, pet
}

func TestSessionCallMethod_ProtocolObject(t *testing.T) {
	ctx := context.Background()
	s, pet := protocolPet(t)

	got, err := s.CallMethod(ctx, pet, "size", nil)
	require.NoError(t, err)
	assert.Equal(t, int64(4), got.AsInt())

	got, err = s.CallMethod(ctx, pet, "label", []vm.Value{vm.StringValue("x-"), vm.IntValue(7)})
	require.NoError(t, err)
	assert.Equal(t, "x-bandit7", got.AsString())

	// A mutating method changes the receiver the next call sees: this is the one
	// instance, not a copy.
	got, err = s.CallMethod(ctx, pet, "rename", []vm.Value{vm.StringValue("Chili")})
	require.NoError(t, err)
	assert.True(t, got.IsNull(), "a void method answers null")
	got, err = s.CallMethod(ctx, pet, "label", []vm.Value{vm.StringValue(""), vm.IntValue(1)})
	require.NoError(t, err)
	assert.Equal(t, "Chili1", got.AsString())
}

func TestSessionConforms(t *testing.T) {
	s, pet := protocolPet(t)

	assert.True(t, s.Conforms(pet, "Petlike"), "the entry's protocol is named bare")
	assert.False(t, s.Conforms(pet, "Pet"), "an object's own type is no protocol")
	assert.False(t, s.Conforms(pet, `pets\Petlike`), "no module pets declared it")

	// Only an object instance declares conformance.
	assert.False(t, s.Conforms(vm.Null, "Petlike"))
	assert.False(t, s.Conforms(vm.StringValue("Petlike"), "Petlike"))
	assert.False(t, s.Conforms(vm.NewMap(), "Petlike"))
	assert.False(t, s.Conforms(s.Globals()["make"], "Petlike"))
	assert.False(t, s.Conforms(s.GetGlobal("Pet"), "Petlike"), "the type is not an instance of it")
}

// conformanceSuite pins that a protocol is the one its module declared. is,
// as?, a match arm and Session.Conforms tell two modules' Named apart, as
// upstream does.
type conformanceSuite struct {
	suite.Suite
}

func TestConformanceSuite(t *testing.T) {
	suite.Run(t, new(conformanceSuite))
}

const namedDecls = `export protocol Named { fun name() > str; }`

// session execs code against two modules that each declare a Named.
func (s *conformanceSuite) session(code string) *Session {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("cats", namedDecls)
	sess.SetModuleDecls("dogs", namedDecls)
	s.Require().NoError(sess.Exec(ctx, code))
	return sess
}

func (s *conformanceSuite) global(sess *Session, name string) string {
	return sess.GetGlobal(name).String()
}

const catProbes = `
object<cats\Named> Cat { fun name() > str { return "cat"; } }
fun make() > any { return Cat{}; }
fun arm(v: any) > str {
    return match (v) { <dogs\Named> -> "dog", <cats\Named> -> "cat", else -> "neither" };
}
final cat: any = Cat{};
final isCat = cat is cats\Named;
final isDog = cat is dogs\Named;
final asCat = (cat as? cats\Named) != null;
final asDog = (cat as? dogs\Named) != null;
final matched = arm(cat);
`

func (s *conformanceSuite) TestIsAndAsTellTwoModulesProtocolsApart() {
	sess := s.session(`import "cats"; import "dogs";` + catProbes)
	s.Equal("true", s.global(sess, "isCat"))
	s.Equal("false", s.global(sess, "isDog"), "is")
	s.Equal("true", s.global(sess, "asCat"))
	s.Equal("false", s.global(sess, "asDog"), "as?")
	s.Equal("cat", s.global(sess, "matched"), "a match arm")
}

func (s *conformanceSuite) TestSessionConformsTellsTwoModulesProtocolsApart() {
	ctx := context.Background()
	sess := s.session(`import "cats"; import "dogs";` + catProbes)
	cat, err := sess.CallValue(ctx, sess.GetGlobal("make"), nil)
	s.Require().NoError(err)
	s.T().Cleanup(sess.Pin(cat).Release)

	s.True(sess.Conforms(cat, `cats\Named`))
	s.False(sess.Conforms(cat, `dogs\Named`), "another module's protocol of the same name")
	s.False(sess.Conforms(cat, "Named"), "the bare name is the entry's protocol, which nothing declared")
}

func (s *conformanceSuite) TestTheEntrysProtocolIsNotAModules() {
	ctx := context.Background()
	sess := s.session(`import "cats" as c;
protocol Named { fun name() > str; }
object<Named> Mine { fun name() > str { return "mine"; } }
object<c\Named> Cat { fun name() > str { return "cat"; } }
fun mine() > any { return Mine{}; }
final own: any = Mine{};
final cat: any = Cat{};
final ownIsOwn = own is Named;
final ownIsModule = own is c\Named;
final catIsOwn = cat is Named;
final catIsModule = cat is c\Named;
`)
	s.Equal("true", s.global(sess, "ownIsOwn"))
	s.Equal("false", s.global(sess, "ownIsModule"), "the entry's Named must not satisfy the module's")
	s.Equal("false", s.global(sess, "catIsOwn"))
	s.Equal("true", s.global(sess, "catIsModule"))

	own, err := sess.CallValue(ctx, sess.GetGlobal("mine"), nil)
	s.Require().NoError(err)
	s.T().Cleanup(sess.Pin(own).Release)
	s.True(sess.Conforms(own, "Named"))
	s.False(sess.Conforms(own, `cats\Named`))
}

// A module with no namespace is qualified by the import path its declarations
// are registered under, and one with a namespace by that.
func (s *conformanceSuite) TestAModulesOwnConformerIsQualifiedByItsModule() {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	const conformer = `
export object<Named> Rex { fun name() > str { return "rex"; } }
export fun rex() > Named { return Rex{}; }`
	sess.SetModuleDecls("shop/toys", namedDecls+conformer)
	sess.SetModuleDecls("kennel", "namespace pets;\n"+namedDecls+conformer)
	s.Require().NoError(sess.Exec(ctx, `import "shop/toys" as toys; import "kennel" as kennel;
fun toy() > any { return toys\rex(); }
fun pet() > any { return kennel\rex(); }
final toyIsToy = toys\rex() is toys\Named;
final toyIsPet = toys\rex() is kennel\Named;
`))
	s.Equal("true", s.global(sess, "toyIsToy"))
	s.Equal("false", s.global(sess, "toyIsPet"))

	toy, err := sess.CallValue(ctx, sess.GetGlobal("toy"), nil)
	s.Require().NoError(err)
	s.T().Cleanup(sess.Pin(toy).Release)
	pet, err := sess.CallValue(ctx, sess.GetGlobal("pet"), nil)
	s.Require().NoError(err)
	s.T().Cleanup(sess.Pin(pet).Release)

	s.True(sess.Conforms(toy, `shop\toys\Named`), "the import path, with a backslash for each slash")
	s.False(sess.Conforms(toy, `toys\Named`), "the importer's alias is not the module's name")
	s.True(sess.Conforms(pet, `pets\Named`), "the namespace")
	s.False(sess.Conforms(pet, `kennel\Named`), "a namespace wins over the import path")
	s.False(sess.Conforms(pet, `shop\toys\Named`))
}

func TestSessionCallMethod_FailsLoudly(t *testing.T) {
	ctx := context.Background()
	s, pet := protocolPet(t)

	_, err := s.CallMethod(ctx, pet, "fly", nil)
	require.ErrorContains(t, err, "unknown method fly", "a missing method is not Null")

	_, err = s.CallMethod(ctx, pet, "label", []vm.Value{vm.StringValue("x")})
	require.ErrorContains(t, err, "takes 2 argument(s), got 1", "too few arguments")

	_, err = s.CallMethod(ctx, pet, "size", []vm.Value{vm.IntValue(1)})
	require.ErrorContains(t, err, "takes 0 argument(s), got 1", "too many arguments")

	_, err = s.CallMethod(ctx, vm.IntValue(3), "size", nil)
	require.ErrorContains(t, err, "unknown method size", "a receiver with no such member")

	// The failures above must not poison the session.
	got, err := s.CallMethod(ctx, pet, "size", nil)
	require.NoError(t, err)
	assert.Equal(t, int64(4), got.AsInt())
}

func TestSessionCallMethod_BuiltinAndThrow(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.Exec(ctx, `
object Boom {
    fun go() > void !> str { throw "boom"; }
}
fun make() > Boom { return Boom{}; }
fun words() > [str] { return ["a", "b"]; }`))

	words, err := s.CallValue(ctx, s.Globals()["words"], nil)
	require.NoError(t, err)
	got, err := s.CallMethod(ctx, words, "len", nil)
	require.NoError(t, err)
	assert.Equal(t, int64(2), got.AsInt(), "a builtin method answers its result, not null")

	boom, err := s.CallValue(ctx, s.Globals()["make"], nil)
	require.NoError(t, err)
	_, err = s.CallMethod(ctx, boom, "go", nil)
	require.Error(t, err, "an uncaught throw surfaces to the caller")
}

// An entry's ../ import resolves beside the entry file, never against the working
// directory: checked from a parent directory, ../../x once escaped the checkout and
// typed another tree's copy of a module.
func TestSession_RelativeImportResolvesBesideTheEntry(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	entryDir := filepath.Join(work, "a", "b")
	require.NoError(t, os.MkdirAll(entryDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "lib.buzz"), []byte("export final which = \"cwd\";\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(work, "a", "lib.buzz"), []byte("export final which = \"entry\";\n"), 0o644))
	t.Chdir(work)

	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer func() { _ = sess.Close() }()
	sess.SetIncludeDirs([]string{entryDir})
	require.NoError(t, sess.Exec(ctx, "import \"../lib\";\nfinal got = which;\n"))
	assert.Equal(t, "entry", sess.GetGlobal("got").String())
}

// A declaration source names another module's type through its own import, as
// upstream resolves `fs\Path` only through the script's own globals. magus declares
// a Path with other fields, so a qualified reference must reach the home module's.
func TestDeclImports(t *testing.T) {
	ctx := context.Background()
	decls := map[string]string{
		"fs":    `export object Path { abs: str = "" } export extern fun glob(p: str) > [Path];`,
		"magus": `export object Path { rel: str = "" } export extern fun here() > Path;`,
		"proc": `import "fs";
export object ExecResult { cwd: fs\Path }
export extern fun run(p: fs\Path) > str;
export extern fun cwd() > fs\Path;
export extern fun exec(c: str) > ExecResult;`,
	}
	compile := func(t *testing.T, decls map[string]string, src string) error {
		t.Helper()
		sess := NewSession(ctx, WithEmbedded())
		t.Cleanup(func() { _ = sess.Close() })
		for _, name := range slices.Sorted(maps.Keys(decls)) {
			sess.SetNativeModule(name, vm.NewMap())
			sess.SetModuleDecls(name, decls[name])
		}
		_, err := sess.Compile(src)
		return err
	}

	for _, tc := range []struct {
		name, src, wantErr string
	}{
		{"a parameter takes the home type", `import "proc"; import "fs"; final _r = proc\run(fs\glob("x")[0]);`, ""},
		{"a parameter refuses another type", `import "proc"; final _r = proc\run(1);`, `cannot pass int as argument "p" of type Path`},
		{"a return is the home type", `import "proc"; final _r: int = proc\cwd().abs;`, `cannot assign str to int variable "_r"`},
		{"a field is the home type", `import "proc"; import "magus"; final _s: str = proc\exec("x").cwd.abs;`, ""},
		{"a field is not the same-named type", `import "magus"; import "proc"; final _s: str = proc\exec("x").cwd.rel;`, `object Path has no field or method "rel"`},
		{"a return is not the same-named type", `import "proc"; import "magus"; final _s: str = proc\cwd().rel;`, `object Path has no field or method "rel"`},
		{"the declarations' import binds nothing in the program", `import "proc"; final _p = fs\glob("x");`, string(UnimportedNamespace)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := compile(t, decls, tc.src)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}

	t.Run("an unimported qualifier names the module", func(t *testing.T) {
		err := compile(t, map[string]string{"proc": `export extern fun run(p: nope\Path) > str;`}, `import "proc";`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), string(UnimportedNamespace))
		assert.Contains(t, err.Error(), `module proc: undefined type "nope\Path": no import binds nope in its declarations`)
	})
	t.Run("a type the home does not declare names the module", func(t *testing.T) {
		err := compile(t, map[string]string{"fs": decls["fs"], "proc": `import "fs"; export extern fun run(p: fs\Nope) > str;`}, `import "proc";`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), string(UndefinedType))
		assert.Contains(t, err.Error(), `module proc: undefined type "fs\Nope": fs declares no type Nope`)
	})
	t.Run("a cycle between two declaration modules is refused", func(t *testing.T) {
		err := compile(t, map[string]string{
			"a": `import "b"; export object A { b: b\B? = null } export extern fun f() > A;`,
			"b": `import "a"; export object B { a: a\A? = null } export extern fun g() > B;`,
		}, `import "a";`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), string(UnresolvedImport))
		assert.Contains(t, err.Error(), "import cycle between declaration modules: a -> b -> a")
	})
	t.Run("a host declaration imports too", func(t *testing.T) {
		sess := NewSession(ctx, WithEmbedded())
		t.Cleanup(func() { _ = sess.Close() })
		sess.SetNativeModule("fs", vm.NewMap())
		sess.SetModuleDecls("fs", decls["fs"])
		sess.SetGlobal("host", vm.NewMap())
		sess.DeclareModuleTypes("host", `import "fs"; export extern fun cwd() > fs\Path;`)
		_, err := sess.Compile(`final _r: int = host\cwd().abs;`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `cannot assign str to int variable "_r"`)
	})
}

// DeclExternsSuite covers upstream's Socket pattern on a native module: an
// object method calls a private top-level extern of its own module.
type DeclExternsSuite struct {
	suite.Suite
	ctx  context.Context
	sess *Session
}

func TestDeclExterns(t *testing.T) {
	suite.Run(t, new(DeclExternsSuite))
}

const boxDecls = `
export object Box {
    w: int = 0,
    h: int = 1,

    fun area() > int {
        return Box__area(this);
    }
}

extern fun Box__area(recv: Box) > int;
`

func (s *DeclExternsSuite) SetupTest() {
	s.ctx = context.Background()
	s.sess = NewSession(s.ctx, WithEmbedded())
	mod := vm.NewMap()
	mod.MapSet("Box__area", vm.DirectValue("Box__area", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		view, _ := args[0].MapView()
		w, _ := view.MapGet("w")
		h, _ := view.MapGet("h")
		return vm.IntValue(w.AsInt() * h.AsInt()), nil
	}))
	s.sess.SetNativeModule("demo/shape", mod)
}

func (s *DeclExternsSuite) TearDownTest() {
	_ = s.sess.Close()
}

func (s *DeclExternsSuite) TestAMethodCallsItsModulesPrivateExtern() {
	s.sess.SetModuleDecls("demo/shape", boxDecls)
	s.Require().NoError(s.sess.Exec(s.ctx, `
import "demo/shape";
final area = shape\Box{ w = 2, h = 3 }.area();
`))
	s.Equal(int64(6), s.sess.Globals()["area"].AsInt())
}

func (s *DeclExternsSuite) TestThePrivateExternStaysHiddenFromTheImporter() {
	s.sess.SetModuleDecls("demo/shape", boxDecls)
	err := s.sess.Exec(s.ctx, `
import "demo/shape";
final area = Box__area(shape\Box{});
`)
	s.Require().Error(err)
	s.Contains(err.Error(), "Box__area")
}

func (s *DeclExternsSuite) TestMethodsThatCannotLoadAreALoadErrorNamingTheModule() {
	s.sess.SetModuleDecls("demo/shape", `
export object Box {
    w: int = 0,

    fun area() > int {
        return Box__area(this);
    }
}

extern fun Box__area(recv: Box) > Missing;
`)
	err := s.sess.Exec(s.ctx, `
import "demo/shape";
final b = shape\Box{};
`)
	s.Require().Error(err)
	s.Contains(err.Error(), "demo/shape")
}

type nativeRebindSuite struct{ suite.Suite }

func TestNativeRebindSuite(t *testing.T) { suite.Run(t, new(nativeRebindSuite)) }

func (s *nativeRebindSuite) session() *Session {
	session := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = session.Close() })
	raising, valued := vm.NewMap(), vm.NewMap()
	raising.MapSet("answer", vm.IntValue(1))
	valued.MapSet("answer", vm.IntValue(2))
	session.SetNativeModule("demo", raising)
	session.SetNativeModule("demo/result", valued)
	return session
}

func (s *nativeRebindSuite) TestAnAliasHoldingAnotherModulesNameBindsItsOwnModule() {
	session := s.session()
	s.Require().NoError(session.Exec(context.Background(), `import "demo"; var first = demo\answer;`))
	s.Require().NoError(session.Exec(context.Background(), `import "demo/result" as demo; var second = demo\answer;`))
	s.Equal(int64(1), session.Globals()["first"].AsInt())
	s.Equal(int64(2), session.Globals()["second"].AsInt())
}

func (s *nativeRebindSuite) TestImportingTheSameModuleTwiceKeepsItBound() {
	session := s.session()
	s.Require().NoError(session.Exec(context.Background(), `import "demo";`))
	s.Require().NoError(session.Exec(context.Background(), `import "demo"; var again = demo\answer;`))
	s.Equal(int64(1), session.Globals()["again"].AsInt())
}

type callingSessionSuite struct{ suite.Suite }

func TestCallingSessionSuite(t *testing.T) { suite.Run(t, new(callingSessionSuite)) }

func (s *callingSessionSuite) TestAHostCallableFindsTheSessionThatRanIt() {
	sess := NewSession(context.Background(), WithEmbedded())
	defer func() { _ = sess.Close() }()
	var found *Session
	sess.SetGlobal("probe", vm.DirectValue("probe", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		var err error
		found, err = SessionFromContext(ctx)
		return vm.Null, err
	}))
	s.Require().NoError(sess.Exec(context.Background(), "probe();"))
	s.Same(sess, found)
}

func (s *callingSessionSuite) TestEachSessionSeesItselfNotAnother() {
	first := NewSession(context.Background(), WithEmbedded())
	defer func() { _ = first.Close() }()
	second := NewSession(context.Background(), WithEmbedded())
	defer func() { _ = second.Close() }()
	var found []*Session
	probe := func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		got, err := SessionFromContext(ctx)
		found = append(found, got)
		return vm.Null, err
	}
	first.SetGlobal("probe", vm.DirectValue("probe", probe))
	second.SetGlobal("probe", vm.DirectValue("probe", probe))
	s.Require().NoError(first.Exec(context.Background(), "probe();"))
	s.Require().NoError(second.Exec(context.Background(), "probe();"))
	s.Equal([]*Session{first, second}, found)
}

func (s *callingSessionSuite) TestAContextWithoutASessionIsRefused() {
	got, err := SessionFromContext(context.Background())
	s.Nil(got)
	s.ErrorContains(err, "no session is running this call")
}

func (s *callingSessionSuite) TestAHostCallInAHostBuiltFiberFindsTheSession() {
	sess := NewSession(context.Background(), WithEmbedded())
	defer func() { _ = sess.Close() }()
	var found *Session
	sess.SetGlobal("probe", vm.DirectValue("probe", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		var err error
		found, err = SessionFromContext(ctx)
		return vm.Null, err
	}))
	fn, err := sess.Eval(context.Background(), "return fun () > void { probe(); };")
	s.Require().NoError(err)
	fiber, err := sess.NewFiber(context.Background(), fn, nil)
	s.Require().NoError(err)
	_, err = sess.ResumeFiber(context.Background(), fiber)
	s.Require().NoError(err)
	s.Same(sess, found)
}

// nestedNamespaceSuite splits a host module into one declaration file per
// namespace: shop declares a type naming shop\order's Step.
type nestedNamespaceSuite struct{ suite.Suite }

func TestNestedNamespaceSuite(t *testing.T) { suite.Run(t, new(nestedNamespaceSuite)) }

const (
	shopOrderDecls = `namespace shop\order;
export object Step { sku: str = "" }
`
	shopDecls = `namespace shop;
import "shop/order";
export object Cart { step: order\Step = order\Step{} }
`
)

func (s *nestedNamespaceSuite) eval(src string) (vm.Value, error) {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("shop/order", shopOrderDecls)
	sess.SetModuleDecls("shop", shopDecls)
	return sess.Eval(context.Background(), src)
}

func (s *nestedNamespaceSuite) TestAFullyQualifiedTypeAnnotatesAParameter() {
	v, err := s.eval(`import "shop/order";
fun sku(step: shop\order\Step) > str { return step.sku; }
return sku(shop\order\Step{ sku = "a" });`)
	s.Require().NoError(err)
	s.Equal("a", v.String())
}

func (s *nestedNamespaceSuite) TestAnAliasedNamespaceAnnotatesAParameter() {
	v, err := s.eval(`import "shop/order" as order;
fun sku(step: order\Step) > str { return step.sku; }
return sku(order\Step{ sku = "b" });`)
	s.Require().NoError(err)
	s.Equal("b", v.String())
}

func (s *nestedNamespaceSuite) TestADeclarationFileNamesAnImportedNamespacesType() {
	v, err := s.eval(`import "shop";
import "shop/order";
final cart = shop\Cart{ step = shop\order\Step{ sku = "c" } };
return cart.step.sku;`)
	s.Require().NoError(err)
	s.Equal("c", v.String())
}

func (s *nestedNamespaceSuite) TestTheChildImportedFirstMergesIntoTheParent() {
	v, err := s.eval(`import "shop/order";
import "shop";
final cart = shop\Cart{ step = shop\order\Step{ sku = "d" } };
return cart.step.sku;`)
	s.Require().NoError(err)
	s.Equal("d", v.String())
}

func (s *nestedNamespaceSuite) TestAMismatchedNestedTypeFailsTheCheck() {
	_, err := s.eval(`import "shop/order";
fun sku(step: shop\order\Step) > str { return step.sku; }
return sku("e");`)
	s.Require().Error(err)
	s.Contains(err.Error(), "Step")
}

func (s *nestedNamespaceSuite) TestAnotherModulesImportDoesNotBindANestedNamespace() {
	_, err := s.eval(`import "shop";
fun sku(step: shop\order\Step) > str { return step.sku; }`)
	s.Require().Error(err)
	s.Contains(err.Error(), `no import binds shop\order`)
}

func (s *nestedNamespaceSuite) TestTwoNestedNamespacesKeepTheirOwnStep() {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("shop/order", shopOrderDecls)
	sess.SetModuleDecls("shop/cart", "namespace shop\\cart;\nexport object Step { line: int = 0 }\n")
	_, err := sess.Eval(context.Background(), `import "shop/order";
import "shop/cart";
final step = shop\cart\Step{ sku = "f" };`)
	s.Require().Error(err)
	s.Contains(err.Error(), `has no field "sku"`)
	v, err := sess.Eval(context.Background(), `fun line(step: shop\cart\Step) > int { return step.line; }
return line(shop\cart\Step{ line = 2 }) + shop\order\Step{ sku = "ab" }.sku.len();`)
	s.Require().NoError(err)
	s.Equal(int64(4), v.AsInt())
}

func (s *nestedNamespaceSuite) TestAHostDeclarationNamesANestedType() {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("shop/order", shopOrderDecls)
	sess.SetNativeModule("shop", vm.NewMap())
	sess.DeclareModuleTypes("shop", shopDecls)
	_, err := sess.Compile(`import "shop";
fun sku(cart: shop\Cart) > int { return cart.step.sku; }`)
	s.Require().Error(err)
	s.Contains(err.Error(), "str")
}

func (s *nestedNamespaceSuite) TestADeclarationWithNoNamespaceNamesTheFullPath() {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("shop/order", shopOrderDecls)
	sess.SetNativeModule("till", vm.NewMap())
	sess.SetModuleDecls("shop/cart", "namespace shop\\cart;\nexport object Step { line: int = 0 }\n")
	sess.SetModuleDecls("till", `import "shop/order";
import "shop/cart";
export extern fun last() > shop\order\Step;
export extern fun next() > shop\cart\Step;
`)
	_, err := sess.Compile(`import "till";
fun line() > int { return till\next().line; }
fun sku() > str { return till\last().sku; }`)
	s.Require().NoError(err)
	_, err = sess.Compile(`import "till";
fun sku() > int { return till\last().sku; }`)
	s.Require().Error(err)
	s.Contains(err.Error(), "str")
}

func (s *nestedNamespaceSuite) TestAnEnumCaseReadsThroughANestedNamespace() {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("shop/size", "namespace shop\\size;\nexport enum<str> Size { small = \"s\", large = \"l\" }\n")
	sess.SetModuleDecls("shop", "namespace shop;\nexport fun open() > str { return \"open\"; }\n")
	sess.SetModuleDecls("menu", `namespace menu;
import "shop/size";
export fun pick() > shop\size\Size { return shop\size\Size.large; }
`)
	v, err := sess.Eval(context.Background(), `import "shop";
import "shop/size";
import "menu";
fun value(size: shop\size\Size) > str { return size.value; }
return value(menu\pick()) + value(shop\size\Size.small) + shop\open();`)
	s.Require().NoError(err)
	s.Equal("lsopen", v.String())
}

func (s *nestedNamespaceSuite) TestAnEnumConvertsAValueThroughANestedNamespace() {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("shop/size", "namespace shop\\size;\nexport enum<str> Size { small = \"s\", large = \"l\" }\n")
	v, err := sess.Eval(context.Background(), `import "shop/size";
final found = shop\size\Size("l");
final missing = shop\size\Size("x");
return (found?.value ?? "none") + (missing?.value ?? "none");`)
	s.Require().NoError(err)
	s.Equal("lnone", v.String())
}

func (s *nestedNamespaceSuite) TestAnAliasedModulesImportLeavesTheEntrysImportWhole() {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("shop/order", shopOrderDecls)
	sess.SetModuleDecls("till", `namespace till;
import "shop/order";
export fun last() > shop\order\Step { return shop\order\Step{ sku = "t" }; }
`)
	v, err := sess.Eval(context.Background(), `import "till" as till;
import "shop/order";
fun sku(step: shop\order\Step) > str { return step.sku; }
return sku(till\last()) + sku(shop\order\Step{ sku = "e" });`)
	s.Require().NoError(err)
	s.Equal("te", v.String())
}

func (s *nestedNamespaceSuite) TestANestedNamespaceLeavesAModuleOfItsLastSegment() {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("shop/order", shopOrderDecls)
	order := vm.NewMap()
	order.MapSet("count", vm.IntValue(7))
	sess.SetNativeModule("order", order)
	v, err := sess.Eval(context.Background(), `import "order";
import "shop/order";
return order\count + shop\order\Step{ sku = "abc" }.sku.len();`)
	s.Require().NoError(err)
	s.Equal(int64(10), v.AsInt())
}

// SessionReleaseSuite pins that a session's slots are freed by one release, whoever
// asks for it and however often.
type SessionReleaseSuite struct {
	suite.Suite
}

func TestSessionReleaseSuite(t *testing.T) {
	suite.Run(t, new(SessionReleaseSuite))
}

func (s *SessionReleaseSuite) keptSession(code string) (*Session, func()) {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	require.NoError(s.T(), sess.Exec(context.Background(), code))
	return sess, sess.Keep()
}

func (s *SessionReleaseSuite) TestSecondReleaseFreesNothing() {
	skipWithoutHeapAttribution(s.T())
	_, release := s.keptSession(`var xs = [1, 2, 3];`)
	before := vm.ReadHeapStats().Objects
	release()
	afterFirst := vm.ReadHeapStats().Objects
	require.Less(s.T(), afterFirst, before, "the first release must free the session's slots")
	release()
	s.Equal(afterFirst, vm.ReadHeapStats().Objects, "the second release freed again")
}

func (s *SessionReleaseSuite) TestCallValueOnAReleasedSessionIsAnError() {
	sess, release := s.keptSession(`fun one() > int { return 1; }`)
	fn := sess.GetGlobal("one")
	got, err := sess.CallValue(context.Background(), fn, nil)
	require.NoError(s.T(), err)
	s.Equal(int64(1), got.AsInt())
	release()
	_, err = sess.CallValue(context.Background(), fn, nil)
	s.Error(err, "CallValue on a released session")
	_, err = sess.CallMethod(context.Background(), fn, "call", nil)
	s.Error(err, "CallMethod on a released session")
}

func (s *SessionReleaseSuite) TestConformsOnAReleasedSessionIsFalse() {
	sess, release := s.keptSession(`protocol Named { fun name() > str; }
object<Named> Cat { fun name() > str { return "cat"; } }
fun make() > Named { return Cat{}; }`)
	cat, err := sess.CallValue(context.Background(), sess.GetGlobal("make"), nil)
	require.NoError(s.T(), err)
	s.True(sess.Conforms(cat, "Named"))
	release()
	s.False(sess.Conforms(cat, "Named"), "Conforms on a released session")
}

func (s *SessionReleaseSuite) TestSecondReleaseLeavesAReusedSlotAlone() {
	skipWithoutHeapAttribution(s.T())
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "-race" && setting.Value == "true" {
				s.T().Skip("the race build poisons a released slot instead of reusing it")
			}
		}
	}
	_, release := s.keptSession(`var xs = [1, 2, 3];`)
	release()
	// Host-built values take the freed slots, unadopted: a rule call's request
	// is in that state. Their generations differ from xs's, so test them all.
	held := make([]vm.Value, 0, 256)
	for range 256 {
		held = append(held, vm.ListValue([]vm.Value{vm.IntValue(7)}))
	}
	release()
	for _, v := range held {
		s.Equal([]vm.Value{vm.IntValue(7)}, v.ListItems(), "the second release freed a slot another value holds")
	}
}

func TestCachedImportKeepsItsOwnExports(t *testing.T) {
	dir := writeTxtar(t, `
-- library.buzz --
namespace shared\common;
export fun answer() > str { return "common"; }
-- rival.buzz --
export fun answer() > str { return "rival"; }
-- first.buzz --
import "library";
export fun read() > str { return library\answer(); }
-- second.buzz --
namespace shared\consumer;
import "rival";
import "library";
export fun basename() > str { return library\answer(); }
export fun absolute() > str { return shared\common\answer(); }
export fun relative() > str { return common\answer(); }
`)
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	defer s.Close()
	s.SetIncludeDirs([]string{dir})
	require.NoError(t, s.Exec(ctx, `
import "first" as first;
import "second" as second;
final initial = first\read();
final basename = second\basename();
final absolute = second\absolute();
final relative = second\relative();
`))
	for _, name := range []string{"initial", "basename", "absolute", "relative"} {
		require.Equal(t, "common", s.Globals()[name].String(), name)
	}
}

func TestCachedDeclarationsKeepTheirOwnExports(t *testing.T) {
	dir := writeTxtar(t, `
-- rival.buzz --
export fun answer() > str { return "rival"; }
-- first.buzz --
import "common";
export fun read() > str { return common\answer(); }
-- second.buzz --
import "rival";
import "common";
export fun read() > str { return common\answer(); }
`)
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	defer s.Close()
	s.SetIncludeDirs([]string{dir})
	s.SetModuleDecls("common", `namespace common; export fun answer() > str { return "common"; }`)
	require.NoError(t, s.Exec(ctx, `
import "first" as first;
import "second" as second;
final initial = first\read();
final cached = second\read();
`))
	for _, name := range []string{"initial", "cached"} {
		require.Equal(t, "common", s.Globals()[name].String(), name)
	}
}

type sessionScannerSuite struct {
	suite.Suite
	quote *token.Scanner
}

func TestSessionScannerSuite(t *testing.T) { suite.Run(t, new(sessionScannerSuite)) }

func (s *sessionScannerSuite) SetupTest() { s.quote = quoteScanner(s.T()) }

func (s *sessionScannerSuite) session(opts ...Option) *Session {
	sess := NewSession(context.Background(), opts...)
	s.T().Cleanup(func() { _ = sess.Close() })
	return sess
}

func (s *sessionScannerSuite) TestSessionAndChildLexWithTheScanner() {
	ctx := context.Background()
	sess := s.session(WithEmbedded(), WithScanner(s.quote))
	s.Require().NoError(sess.Exec(ctx, `var v = q"a\{b"q;`))
	s.Equal(`a\{b`, sess.GetGlobal("v").AsString())

	child := sess.NewChild()
	s.Require().NoError(child.Exec(ctx, `var w = q"c"q;`))
	s.Equal("c", child.GetGlobal("w").AsString())
}

func (s *sessionScannerSuite) TestImportLexesWithTheImportersScanner() {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "lib.buzz"), []byte(`export final answer = q"x}"q;`), 0o644))
	sess := s.session(WithEmbedded(), WithScanner(s.quote), WithSearchPaths(filepath.Join(dir, "?.buzz")))
	sess.SetIncludeDirs(nil)
	s.Require().NoError(sess.Exec(context.Background(), "import \"lib\";\nvar v = answer;"))
	s.Equal("x}", sess.GetGlobal("v").AsString())
}

func (s *sessionScannerSuite) TestSessionWithoutAScannerRefusesTheLiteral() {
	err := s.session(WithEmbedded()).Exec(context.Background(), `var v = q"x"q;`)
	s.ErrorContains(err, "expected ';' after statement, got string literal")
}

func (s *sessionScannerSuite) TestOneParseCacheServesEachScannerItsOwnTokens() {
	ctx := context.Background()
	c := NewParseCache(1 << 20)
	src := padded(`var q = "plain"; var v = q"host"q;`)

	host := s.session(WithEmbedded(), WithParseCache(c), WithScanner(s.quote))
	s.Require().NoError(host.Exec(ctx, src))
	s.Equal("host", host.GetGlobal("v").AsString())

	plain := s.session(WithEmbedded(), WithParseCache(c))
	s.Error(plain.Exec(ctx, src), "a plain session must not read the host's tokens")
	s.Len(c.tokens, 2)
}

// TestNestedImportAliasBindsUnderThePath mirrors upstream t5 (Parser.zig
// parseNamespace after `as`): `as x\y` binds the import as x\y, and two imports
// aliased under one prefix coexist.
func TestNestedImportAliasBindsUnderThePath(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	defer s.Close()
	s.SetModuleDecls("first", `namespace lint; export fun go() > str { return "one"; }`)
	s.SetModuleDecls("second", `namespace lint; export fun go() > str { return "two"; }`)
	require.NoError(t, s.Exec(ctx, `
import "first" as a\lint;
import "second" as b\lint;
final one = a\lint\go();
final two = b\lint\go();
`))
	globals := s.Globals()
	assert.Equal(t, "one", globals["one"].String())
	assert.Equal(t, "two", globals["two"].String())
}

// TestNestedImportAliasOfAFileIsUsedByItsPath covers the file-import binding of
// `as x\y` (upstream t5), and that reaching it as `x\y\name` counts as a use.
func TestNestedImportAliasOfAFileIsUsedByItsPath(t *testing.T) {
	dir := writeTxtar(t, `
-- strings.buzz --
namespace strings;
export fun upper(s: str) > str { return "up:" + s; }
`)
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	defer s.Close()
	s.SetIncludeDirs([]string{dir})
	require.NoError(t, s.Exec(ctx, `
import "strings" as x\y;
final got = x\y\upper("al");
`))
	assert.Equal(t, "up:al", s.Globals()["got"].String())
	assert.Empty(t, s.Warnings(), "x\\y\\upper uses the import")
}

// TestNestedImportAliasNamesItsTypes covers a type annotation, an object
// literal and a return type spelled through a nested alias.
func TestNestedImportAliasNamesItsTypes(t *testing.T) {
	dir := writeTxtar(t, `
-- finding.buzz --
namespace finding;
export object Finding { msg: str }
`)
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded())
	defer s.Close()
	s.SetIncludeDirs([]string{dir})
	require.NoError(t, s.Exec(ctx, `
import "finding" as x\y;
final f: x\y\Finding = x\y\Finding{ msg = "hi" };
fun make(m: str) > x\y\Finding { return x\y\Finding{ msg = m }; }
final g = make("there");
`))
	assert.Contains(t, s.Globals()["f"].String(), "hi")
	assert.Contains(t, s.Globals()["g"].String(), "there")
}

// passThrough runs every call and notes its name and first string argument.
type passThrough struct{ seen []string }

func (p *passThrough) InterceptCall(ctx context.Context, name string, args []vm.Value, call vm.Callable) (vm.Value, error) {
	note := name
	if len(args) > 0 && args[0].IsString() {
		note += " " + args[0].AsString()
	}
	p.seen = append(p.seen, note)
	return call(ctx, args)
}

// everyNativeSource reaches probe.ping through each path a call can take.
const everyNativeSource = `
import "probe";
fun work() > str *> int { return probe\ping("fiber"); }
final viaCall = probe\ping;
final a = viaCall("call");
final b = probe\ping("invoke");
final c = resolve &work();
final d = probe\each(fun () > str => probe\ping("callback"));
final e = ["builtin"].map(fun (_: int, x: str) > str => probe\ping(x));
`

// newNativeSession registers a native module whose natives append to the returned
// log as they run. probe.each runs a Buzz callback through CallValue, and
// probe.wait suspends the fiber it runs in.
func newNativeSession(t *testing.T, opts ...Option) (*Session, vm.Value, *[]string) {
	t.Helper()
	ran := &[]string{}
	s := NewSession(t.Context(), append([]Option{WithEmbedded()}, opts...)...)
	t.Cleanup(func() { _ = s.Close() })
	mod := vm.NewMap()
	mod.MapSet("ping", vm.DirectValue("probe.ping", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		*ran = append(*ran, "ping "+args[0].AsString())
		return args[0], nil
	}))
	mod.MapSet("each", vm.DirectValue("probe.each", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		*ran = append(*ran, "each")
		return s.CallValue(ctx, args[0], nil)
	}))
	mod.MapSet("wait", vm.DirectValue("probe.wait", func(context.Context, []vm.Value) (vm.Value, error) {
		*ran = append(*ran, "wait")
		return vm.Null, vm.Suspend(vm.StringValue("parked"))
	}))
	mod.MapSet("fail", vm.DirectValue("probe.fail", func(context.Context, []vm.Value) (vm.Value, error) {
		*ran = append(*ran, "fail")
		return vm.Null, errors.New("native refused")
	}))
	s.SetNativeModule("probe", mod)
	return s, mod, ran
}

func TestCallInterceptorSeesEveryNative(t *testing.T) {
	obs := &passThrough{}
	s, mod, _ := newNativeSession(t, WithCallInterceptor(obs))
	require.NoError(t, s.Exec(t.Context(), everyNativeSource))

	ping, ok := mod.MapGet("ping")
	require.True(t, ok)
	_, err := s.CallValue(t.Context(), ping, []vm.Value{vm.StringValue("go call")})
	require.NoError(t, err)
	_, err = s.CallMethod(t.Context(), mod, "ping", []vm.Value{vm.StringValue("go invoke")})
	require.NoError(t, err)

	assert.Equal(t, []string{
		"probe.ping call",
		"probe.ping invoke",
		"probe.ping fiber",
		"probe.each",
		"probe.ping callback",
		"probe.ping builtin",
		"probe.ping go call",
		"probe.ping go invoke",
	}, obs.seen, "OpCall, OpInvoke, a fiber, a native's callback, a builtin's callback, VM.Call and VM.Invoke")
}

func TestCallInterceptorSkipsBuiltins(t *testing.T) {
	obs := &passThrough{}
	s, _, _ := newNativeSession(t, WithCallInterceptor(obs))
	require.NoError(t, s.Exec(t.Context(), `
final xs = mut [1, 2];
xs.append(3);
final push = xs.append;
push(4);
final n = xs.len();
final word = "seam";
final up = word.upper();
final size = word.len();
final parts = "a,b".split(",");
final m = {"k": 1};
final keys = m.keys();
fun one() > int *> int { return 1; }
final r = resolve &one();
`))
	assert.Empty(t, obs.seen, "a list, string or map method and resolve belong to the language, not a native")
}

func TestCallInterceptorKeepsSuspend(t *testing.T) {
	obs := &passThrough{}
	s, _, ran := newNativeSession(t, WithCallInterceptor(obs))
	require.NoError(t, s.Exec(t.Context(), `
import "probe";
var reached = "no";
var caught = "no";
fun body() > void *> str !> any {
    reached = probe\wait();
    try { probe\fail(); } catch (e) { caught = "{e}"; }
}
`))
	fiber, err := evalPinned(t, s, `return &body()`)
	require.NoError(t, err)

	parked, err := s.ResumeFiber(t.Context(), fiber)
	require.NoError(t, err)
	assert.Equal(t, "parked", parked.AsString(), "the suspend value still reaches the driver")
	assert.Equal(t, "no", s.Globals()["reached"].AsString(), "the body is parked")

	_, err = s.ResumeFiber(t.Context(), fiber)
	require.NoError(t, err)
	assert.Equal(t, "parked", s.Globals()["reached"].AsString(), "the call evaluates to the suspend value")
	assert.Contains(t, s.Globals()["caught"].AsString(), "native refused", "a native's error still throws into Buzz")
	assert.Equal(t, []string{"wait", "fail"}, *ran, "the suspending native runs once")
	assert.Equal(t, []string{"probe.wait", "probe.fail"}, obs.seen)
}

// The natives run the same calls, in the same order, with no observer as under
// one that only passes each call through.
func TestSessionWithoutObserverIsUnchanged(t *testing.T) {
	plain, _, plainRan := newNativeSession(t)
	require.NoError(t, plain.Exec(t.Context(), everyNativeSource))
	nilObs, _, nilRan := newNativeSession(t, WithCallInterceptor(nil))
	require.NoError(t, nilObs.Exec(t.Context(), everyNativeSource))
	observed, _, observedRan := newNativeSession(t, WithCallInterceptor(&passThrough{}))
	require.NoError(t, observed.Exec(t.Context(), everyNativeSource))

	assert.Equal(t, []string{"ping call", "ping invoke", "ping fiber", "each", "ping callback", "ping builtin"}, *plainRan)
	assert.Equal(t, *plainRan, *nilRan, "a nil observer is no observer")
	assert.Equal(t, *plainRan, *observedRan)
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		assert.Equal(t, plain.Globals()[name].String(), observed.Globals()[name].String(), "global %s", name)
	}
}

type ImportDigestsSuite struct {
	suite.Suite
	dir string
}

func TestImportDigestsSuite(t *testing.T) { suite.Run(t, new(ImportDigestsSuite)) }

func (s *ImportDigestsSuite) SetupTest() {
	s.dir = s.T().TempDir()
	s.write("flat.buzz", `import "probe"; export final fromFlat = probe\ping("flat");`)
	s.write("aliased.buzz", `export final fromAlias = 1;`)
}

func (s *ImportDigestsSuite) write(name, src string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, name), []byte(src), 0o644))
}

func (s *ImportDigestsSuite) sum(name string) (string, string) {
	abs, err := filepath.Abs(filepath.Join(s.dir, name))
	s.Require().NoError(err)
	data, err := os.ReadFile(abs)
	s.Require().NoError(err)
	sum := sha256.Sum256(data)
	return abs, hex.EncodeToString(sum[:])
}

const importingSource = `
import "probe";
import "flat";
import "aliased" as al;
final fromEntry = probe\ping("entry");
`

// A flat import runs its top level while the entry compiles. Its call comes before
// the digests, and the entry's own top level after them.
func (s *ImportDigestsSuite) TestImportDigestsArriveOnceBetweenCompileAndRun() {
	obs := &passThrough{}
	var got []map[string]string
	sess, _, _ := newNativeSession(s.T(), WithCallInterceptor(obs), WithSearchPaths(filepath.Join(s.dir, "?.buzz")),
		WithImportDigests(func(d map[string]string) error {
			got = append(got, d)
			obs.seen = append(obs.seen, "digests")
			return nil
		}))
	s.Require().NoError(sess.Exec(s.T().Context(), importingSource))
	s.Require().NoError(sess.Exec(s.T().Context(), `final again = 1;`))

	flatPath, flatSum := s.sum("flat.buzz")
	aliasPath, aliasSum := s.sum("aliased.buzz")
	s.Equal([]map[string]string{{flatPath: flatSum, aliasPath: aliasSum}}, got, "a flat and an aliased import, once")
	s.Equal([]string{"probe.ping flat", "digests", "probe.ping entry"}, obs.seen)
}

func (s *ImportDigestsSuite) TestAnErrorFromTheDigestsLeavesTheEntryUnrun() {
	refusal := errors.New("import changed")
	sess, _, ran := newNativeSession(s.T(), WithSearchPaths(filepath.Join(s.dir, "?.buzz")),
		WithImportDigests(func(map[string]string) error { return refusal }))
	s.Require().ErrorIs(sess.Exec(s.T().Context(), importingSource), refusal)
	s.Equal([]string{"ping flat"}, *ran, "the import's top level ran during the compile; the entry's did not")
}

func (s *ImportDigestsSuite) TestAScriptWithNoFileImportGetsAnEmptyMap() {
	var got map[string]string
	sess, _, _ := newNativeSession(s.T(), WithImportDigests(func(d map[string]string) error {
		got = d
		return nil
	}))
	s.Require().NoError(sess.Exec(s.T().Context(), `import "probe"; final x = probe\ping("x");`))
	s.NotNil(got, "a native module is no file, and the map still arrives")
	s.Empty(got)
}

// interceptedCalls is how many native calls one run of the loop makes.
const interceptedCalls = 10_000

const callLoop = `
fun loop() > int {
    var sum = 0;
    var i = 0;
    while (i < 10000) {
        sum = sum + nat(i);
        i = i + 1;
    }
    return sum;
}
`

type noopInterceptor struct{}

func (noopInterceptor) InterceptCall(ctx context.Context, _ string, args []vm.Value, call vm.Callable) (vm.Value, error) {
	return call(ctx, args)
}

// benchNativeCalls reports ns per native call over a loop of interceptedCalls. The
// loop is compiled once, so each iteration is calls and the loop's own arithmetic.
func benchNativeCalls(b *testing.B, opts ...Option) {
	ctx := context.Background()
	sess := NewSession(ctx, append([]Option{WithEmbedded()}, opts...)...)
	b.Cleanup(func() { _ = sess.Close() })
	sess.SetGlobal("nat", vm.DirectValue("nat", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		return args[0], nil
	}))
	if err := sess.Exec(ctx, callLoop); err != nil {
		b.Fatal(err)
	}
	loop := sess.GetGlobal("loop")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := sess.CallValue(ctx, loop, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*interceptedCalls), "ns/call")
}

// BenchmarkCallInterceptorNone is the seam with nothing installed: one nil check per
// native call.
func BenchmarkCallInterceptorNone(b *testing.B) { benchNativeCalls(b) }

// BenchmarkCallInterceptorPassThrough is the seam's dispatch cost with an
// interceptor that only runs the call.
func BenchmarkCallInterceptorPassThrough(b *testing.B) {
	benchNativeCalls(b, WithCallInterceptor(noopInterceptor{}))
}

const gaugeDecls = `namespace gauge;
extern fun GaugeRead(scale: int) > int;
export fun read(scale: int) > int { return GaugeRead(scale) + 1; }
`

type privateNativesSuite struct {
	suite.Suite
	sess *Session
}

func TestPrivateNativesSuite(t *testing.T) {
	suite.Run(t, new(privateNativesSuite))
}

func (s *privateNativesSuite) SetupTest() {
	s.sess = NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = s.sess.Close() })
	s.sess.SetModuleDecls("gauge", gaugeDecls)
}

func (s *privateNativesSuite) provide(name string) {
	s.sess.SetPrivateNatives("gauge", map[string]vm.Value{
		name: vm.DirectValue("gauge."+name, func(_ context.Context, args []vm.Value) (vm.Value, error) {
			return vm.IntValue(args[0].AsInt() * 10), nil
		}),
	})
}

func (s *privateNativesSuite) TestAModuleBodyCallsItsPrivateExtern() {
	s.provide("GaugeRead")

	v, err := s.sess.Eval(context.Background(), `import "gauge"; return gauge\read(4);`)

	s.Require().NoError(err)
	s.Equal("41", v.String())
}

func (s *privateNativesSuite) TestTheImporterCannotNameThePrivateExtern() {
	s.provide("GaugeRead")

	_, err := s.sess.Eval(context.Background(), `import "gauge"; return gauge\GaugeRead(4);`)

	s.Require().ErrorContains(err, "GaugeRead")
}

func (s *privateNativesSuite) TestAnExternWithNoNativeFailsTheImport() {
	s.provide("SomethingElse")

	_, err := s.sess.Eval(context.Background(), `import "gauge"; return gauge\read(4);`)

	s.Require().ErrorContains(err, `module gauge: extern "GaugeRead" has no native member`)
}

// sameNameSuite imports two modules that declare the same names, exported and
// private, and read them unqualified. Each must reach its own.
type sameNameSuite struct {
	suite.Suite
}

func TestSameName(t *testing.T) { suite.Run(t, new(sameNameSuite)) }

const (
	sameNameKit    = "export fun note() > str { return \"kit\"; }\nexport fun kitNote() > str { return note(); }\n"
	sameNamePantry = "export fun note() > str { return \"pantry\"; }\nexport fun pantryNote() > str { return note(); }\n"
	sameNameCalls  = `return "{kit\kitNote()} {pantry\pantryNote()} {kit\note()} {pantry\note()}";`
)

func (s *sameNameSuite) files() *Session {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "kit.buzz"), []byte(sameNameKit), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "pantry.buzz"), []byte(sameNamePantry), 0o644))
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetIncludeDirs([]string{dir})
	return sess
}

func (s *sameNameSuite) decls() *Session {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("kit", sameNameKit)
	sess.SetModuleDecls("pantry", sameNamePantry)
	return sess
}

// sameNameModule declares one of each kind of top-level binding under names
// every such module shares, and all() reads each of them unqualified.
func sameNameModule(who string) string {
	return strings.ReplaceAll(`
export fun note() > str { return "WHO"; }
export final label = "WHO-label";
export object Tag { name: str = "WHO-tag" }
export enum<str> Shade { tone = "WHO-tone" }
fun helper() > str { return "WHO-helper"; }
final secret = "WHO-secret";
object Hidden { name: str = "WHO-hidden" }
export fun tag() > Tag { return Tag{}; }
export fun WHOAll() > str {
    final t = Tag{};
    final h = Hidden{};
    return "{note()} {label} {t.name} {Shade.tone.value} {helper()} {secret} {h.name} {t is Tag}";
}
`, "WHO", who)
}

const (
	sameNameAll  = `return "{kit\kitAll()}|{pantry\pantryAll()}|{kit\tag() is kit\Tag}{pantry\tag() is pantry\Tag}{kit\tag() is pantry\Tag}";`
	sameNameWant = "kit kit-label kit-tag kit-tone kit-helper kit-secret kit-hidden true|" +
		"pantry pantry-label pantry-tag pantry-tone pantry-helper pantry-secret pantry-hidden true|truetruefalse"
)

func (s *sameNameSuite) everyKindFiles() *Session {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "kit.buzz"), []byte(sameNameModule("kit")), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "pantry.buzz"), []byte(sameNameModule("pantry")), 0o644))
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetIncludeDirs([]string{dir})
	return sess
}

func (s *sameNameSuite) everyKindDecls() *Session {
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("kit", sameNameModule("kit"))
	sess.SetModuleDecls("pantry", sameNameModule("pantry"))
	return sess
}

func (s *sameNameSuite) TestAFileModuleCallsItsOwnExport() {
	v, err := s.files().Eval(context.Background(), `import "kit"; import "pantry"; `+sameNameCalls)
	s.Require().NoError(err)
	s.Equal("kit pantry kit pantry", v.String())
}

func (s *sameNameSuite) TestAFileModuleCallsItsOwnExportInEitherOrder() {
	v, err := s.files().Eval(context.Background(), `import "pantry"; import "kit"; `+sameNameCalls)
	s.Require().NoError(err)
	s.Equal("kit pantry kit pantry", v.String())
}

func (s *sameNameSuite) TestADeclModuleCallsItsOwnExport() {
	v, err := s.decls().Eval(context.Background(), `import "kit"; import "pantry"; `+sameNameCalls)
	s.Require().NoError(err)
	s.Equal("kit pantry kit pantry", v.String())
}

func (s *sameNameSuite) TestADeclModuleCallsItsOwnExportInEitherOrder() {
	v, err := s.decls().Eval(context.Background(), `import "pantry"; import "kit"; `+sameNameCalls)
	s.Require().NoError(err)
	s.Equal("kit pantry kit pantry", v.String())
}

func (s *sameNameSuite) TestAFileModuleReadsItsOwnDeclarationOfEveryKind() {
	v, err := s.everyKindFiles().Eval(context.Background(), `import "kit"; import "pantry"; `+sameNameAll)
	s.Require().NoError(err)
	s.Equal(sameNameWant, v.String())
}

func (s *sameNameSuite) TestAFileModuleReadsItsOwnDeclarationOfEveryKindInEitherOrder() {
	v, err := s.everyKindFiles().Eval(context.Background(), `import "pantry"; import "kit"; `+sameNameAll)
	s.Require().NoError(err)
	s.Equal(sameNameWant, v.String())
}

func (s *sameNameSuite) TestADeclModuleReadsItsOwnDeclarationOfEveryKind() {
	v, err := s.everyKindDecls().Eval(context.Background(), `import "kit"; import "pantry"; `+sameNameAll)
	s.Require().NoError(err)
	s.Equal(sameNameWant, v.String())
}

func (s *sameNameSuite) TestAnImporterStillReadsAnExportByItsBareName() {
	v, err := s.everyKindFiles().Eval(context.Background(), `import "kit"; final t = Tag{}; return "{note()} {label} {t.name} {Shade.tone.value}";`)
	s.Require().NoError(err)
	s.Equal("kit kit-label kit-tag kit-tone", v.String())
}

func (s *sameNameSuite) TestAnExportedVarStaysOneBindingForModuleAndImporter() {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "tally.buzz"), []byte(`
export var count = 0;
export fun bump() > void { count = count + 1; }
export fun read() > int { return count; }
`), 0o644))
	sess := NewSession(context.Background(), WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetIncludeDirs([]string{dir})

	v, err := sess.Eval(context.Background(), `import "tally"; bump(); count = count + 10; bump(); return "{count} {read()}";`)

	s.Require().NoError(err)
	s.Equal("12 12", v.String())
}

func (s *sameNameSuite) TestAnAliasedFileModuleCallsItsOwnExport() {
	v, err := s.files().Eval(context.Background(), `import "kit" as kit; import "pantry" as pantry; `+sameNameCalls)
	s.Require().NoError(err)
	s.Equal("kit pantry kit pantry", v.String())
}

func (s *sameNameSuite) TestAnAliasedFileModuleCallsItsOwnExportInEitherOrder() {
	v, err := s.files().Eval(context.Background(), `import "pantry" as pantry; import "kit" as kit; `+sameNameCalls)
	s.Require().NoError(err)
	s.Equal("kit pantry kit pantry", v.String())
}

func (s *sameNameSuite) TestAnAliasedDeclModuleCallsItsOwnExport() {
	v, err := s.decls().Eval(context.Background(), `import "kit" as kit; import "pantry" as pantry; `+sameNameCalls)
	s.Require().NoError(err)
	s.Equal("kit pantry kit pantry", v.String())
}

func (s *sameNameSuite) TestAnAliasedDeclModuleCallsItsOwnExportInEitherOrder() {
	v, err := s.decls().Eval(context.Background(), `import "pantry" as pantry; import "kit" as kit; `+sameNameCalls)
	s.Require().NoError(err)
	s.Equal("kit pantry kit pantry", v.String())
}

// echoingFFI binds each signature to a Go closure that returns canned values,
// for platforms the purego backend does not reach.
type echoingFFI struct{ opened string }

func (f *echoingFFI) OpenLibrary(libname string, sigs []vm.CFuncSig) (vm.Value, error) {
	f.opened = libname
	m := vm.NewMap()
	for _, sig := range sigs {
		sig := sig
		m.MapSet(sig.Name, vm.DirectValue(sig.Name, func(_ context.Context, args []vm.Value) (vm.Value, error) {
			// Echo: return the first int arg doubled, or a marker string.
			if len(args) > 0 && args[0].IsInt() {
				return vm.IntValue(args[0].AsInt() * 2), nil
			}
			return vm.StringValue("called:" + sig.Name), nil
		}))
	}
	return m, nil
}

func TestFFIProviderInjection(t *testing.T) {
	// Restore the global provider so other tests keep the default backend.
	prev := vm.GetFFIProvider()
	defer func() { vm.SetFFIProvider(prev) }()
	recorded := &echoingFFI{}
	vm.SetFFIProvider(recorded)

	sess := newSession(context.Background())
	src := `
final lib = zdef("mylib", "int dbl(int x);");
final r = lib.dbl(21);
`
	require.NoError(t, sess.Exec(context.Background(), src), "exec")
	assert.Equal(t, "mylib", recorded.opened, "provider saw lib %q, want mylib", recorded.opened)
	got := sess.GetGlobal("r")
	require.True(t, got.IsInt(), "r = %s, want 42", got.String())
	assert.Equal(t, int64(42), got.AsInt(), "r = %s, want 42", got.String())
}

func TestFFINoProvider(t *testing.T) {
	// With no provider installed, zdef() must return a clear error rather than
	// panic or silently no-op — this is the off-platform path.
	prev := vm.GetFFIProvider()
	defer func() { vm.SetFFIProvider(prev) }()
	vm.SetFFIProvider(nil)

	sess := newSession(context.Background())
	err := sess.Exec(context.Background(), `final lib = zdef("libm", "double sqrt(double x);");`)
	assert.Error(t, err, "expected an error when no FFI provider is registered")
}
