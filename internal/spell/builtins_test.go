package spell

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/egladman/magus/internal/interp/bindings/ffi"
	"github.com/egladman/magus/internal/interp/bindings/gen/bridge"
	"github.com/egladman/magus/libs/codec/json"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/result"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestMain(m *testing.M) { testkit.Main(m) }

func TestBuiltins_NonEmpty(t *testing.T) {
	m := Builtins()
	require.NotEmpty(t, m, "Builtins() returned empty map")
	for key, s := range m {
		assert.NotEmptyf(t, s.Name, "Builtins()[%q].Name is empty", key)
		// The registry is keyed by runtime name, so the key is the spell's Name.
		assert.Equalf(t, key, s.Name, "Builtins() key %q != spells.Descriptor.Name %q", key, s.Name)
	}
}

func TestBuiltins_KeyedByName(t *testing.T) {
	m := Builtins()
	// The golang spell renames itself to "go": it must be reachable by name…
	assert.Contains(t, m, "go", `Builtins()["go"] not found`)
	// …and not by its source directory.
	assert.NotContains(t, m, "golang", `Builtins()["golang"] present — registry is keyed by name, not source dir`)
}

// Every top-level shipped spell loads in the built-in session or is refused there for a
// host import; nothing else. A top-level directory with no spell.buzz holds nested
// spells, which never register. The sets are pinned because a built-in that grows a
// host import leaves the registry without an error, and because embedding the nested
// providers must not change the registry, BuiltinsHash, or the cache keys it feeds.
func TestShippedSpellsLoad(t *testing.T) {
	entries, err := fs.ReadDir(spells.Shipped(), ".")
	require.NoError(t, err)
	var sourceOnly, nesting []string
	for _, e := range entries {
		entry, ok := spells.EntryPath(e.Name())
		if !ok {
			nesting = append(nesting, e.Name())
			continue
		}
		src, err := fs.ReadFile(spells.Shipped(), entry)
		require.NoError(t, err)
		local, err := shippedLocalModules(e.Name())
		require.NoError(t, err)
		spec, err := compileBuiltin(t.Context(), string(src), local)
		if errors.As(err, new(hostImportError)) {
			sourceOnly = append(sourceOnly, e.Name())
			continue
		}
		require.NoError(t, err, "spells/%s", e.Name())
		assert.Equal(t, Builtins()[spec.Name], spec, "spells/%s", e.Name())
	}
	assert.ElementsMatch(t, []string{
		"bash", "buf", "buzz", "cosign", "docker", "go", "json", "latex", "markdown", "podman", "python", "rust", "toml", "typescript", "yaml",
	}, slices.Collect(maps.Keys(Builtins())))
	assert.Equal(t, []string{"endoflife-date", "onepassword", "system-keychain"}, sourceOnly)
	assert.Equal(t, []string{"aws", "claude-code", "code", "codex", "cursor", "github", "gitlab", "opencode"}, nesting)
}

// The built-in session offers the spell type modules and nothing else, so its own
// import failure (BZZ2001) is what keeps a host-importing spell out of the registry.
// Any other failure is a broken spell, which must not read as source-only.
func TestBuiltinSessionRefusesHostImports(t *testing.T) {
	const name = "export fun mgs_getName() > str { return \"x\"; }\n"
	for module, src := range map[string]string{
		"proc":        "import \"magus/spell\";\nimport \"proc\";\n" + name,
		"http":        "import \"http\";\n" + name,
		"spells/peer": "import \"spells/peer\";\n" + name,
	} {
		_, err := compileBuiltin(t.Context(), src, nil)
		require.ErrorIs(t, err, buzz.UnresolvedImport, module)
		var hostErr hostImportError
		require.ErrorAs(t, err, &hostErr)
		assert.Equal(t, module, hostErr.module)
	}

	spec, err := compileBuiltin(t.Context(), "import \"magus/spell\";\nimport \"magus/charm\";\nimport \"magus/lint\";\n"+name, nil)
	require.NoError(t, err)
	assert.Equal(t, "x", spec.Name)

	_, err = compileBuiltin(t.Context(), "export fun mgs_getName() > str { return 1; }\n", nil)
	require.Error(t, err)
	assert.False(t, errors.As(err, new(hostImportError)), "a type error is a broken spell: %v", err)
}

// A spell returning Results stays built-in: the module is no host import.
func TestBuiltinSpellSharesTheResultModule(t *testing.T) {
	spec, err := compileBuiltin(t.Context(), `import "magus/spell";
import "result";

fun versionOf(text: str) > result\Result::<str> {
    if (text == "") {
        return result\fail::<str>("no version in the output");
    }
    return result\ok::<str>(text);
}

export fun mgs_getName() > str {
    final version = versionOf("fixture");
    if (version.error -> err) {
        return err.message;
    }
    return version.value!;
}
`, nil)
	require.NoError(t, err)
	assert.Equal(t, "fixture", spec.Name)
}

// A spell names Result with no import of the result module.
func TestSpellSessionsCarryThePrelude(t *testing.T) {
	spec, err := compileBuiltin(t.Context(), `import "magus/spell";

fun versionOf(text: str) > Result::<str> {
    return result\ok::<str>(text);
}

export fun mgs_getName() > str {
    final version = versionOf("fixture");
    return version.value!;
}
`, nil)
	require.NoError(t, err)
	assert.Equal(t, "fixture", spec.Name)
}

// The records run in a child of the session, which must resolve the prelude's import.
func TestMagusRecordsDefineUnderThePrelude(t *testing.T) {
	ctx := t.Context()
	prelude, err := result.Prelude()
	require.NoError(t, err)
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithPrelude(prelude))
	defer sess.Close()
	sess.SetModuleDecls(result.ModulePath, result.Source)
	require.NoError(t, DeclareMagusTypes(sess, func(string) bool { return false }))
}

// A session that declares result after the magus types still defines its records.
func TestMagusRecordsDefineWhenResultIsDeclaredLater(t *testing.T) {
	ctx := t.Context()
	prelude, err := result.Prelude()
	require.NoError(t, err)
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithPrelude(prelude))
	defer sess.Close()
	require.NoError(t, DeclareMagusTypes(sess, func(string) bool { return false }))
	sess.SetModuleDecls(result.ModulePath, result.Source)
}

// BenchmarkLoadShipped is the startup cost every workspace-loading process pays for
// the built-in registry.
func BenchmarkLoadShipped(b *testing.B) {
	for b.Loop() {
		loadShipped()
	}
}

// BenchmarkMagusNamespaces is the declaration parse every host-module
// registration pays; its allocations are the parse of the embedded source, the
// tokens come from the shared cache.
func BenchmarkMagusNamespaces(b *testing.B) {
	decls := MagusDeclSource()
	b.ReportAllocs()
	for b.Loop() {
		_, err := magusNamespaces(decls)
		require.NoError(b, err)
	}
}

func TestShippedDir(t *testing.T) {
	for name, want := range map[string]string{
		"go":             "golang",
		"bash":           "bash",
		"endoflife-date": "endoflife-date", // ships as source only, found by its directory
		"cursor/harness": "cursor/harness", // nested, so source only
		"harness":        "",               // holds spells, is not one
		"golang":         "",               // the go built-in's directory, not a spell name
		"nope":           "",
	} {
		dir, ok := ShippedDir(name)
		assert.Equal(t, want, dir, name)
		assert.Equal(t, want != "", ok, name)
	}
}

// TestBuiltinCommentSyntax pins the decoded syntax.comments declarations
// internal/ci's gate tests mirror as literals; a drift between a spell's
// declaration and those literals fails here, where the declaration decodes.
func TestBuiltinCommentSyntax(t *testing.T) {
	m := Builtins()
	require.NotNil(t, m["go"].Syntax, "the go spell declares its syntax")
	goSyn := m["go"].Syntax.Comments
	require.NotNil(t, goSyn, "the go spell declares its comment syntax")
	assert.Equal(t, []string{".go"}, m["go"].LanguageExtensions, "only .go: the spell's other claims (.s, .c, .h, .txtar) are not Go")
	assert.Equal(t, &spells.CommentSyntax{
		LineComments:  []string{"//"},
		BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
		Quotes: []spells.Quote{
			{Open: "`", Close: "`", IgnoreEscape: true},
			{Open: `"`, Close: `"`},
			{Open: "'", Close: "'"},
		},
		Directives: []string{"go:", "nolint", "export", "line ", "+build", "sys", "extern"},
	}, goSyn)

	require.NotNil(t, m["buzz"].Syntax, "the buzz spell declares its syntax")
	require.NotNil(t, m["buzz"].Syntax.Comments, "the buzz spell declares its comment syntax")
	assert.Equal(t, []string{".buzz"}, m["buzz"].LanguageExtensions)

	require.NotNil(t, m["python"].Syntax, "the python spell declares its syntax")
	pySyn := m["python"].Syntax.Comments
	require.NotNil(t, pySyn, "the python spell declares its comment syntax")
	assert.Equal(t, []string{"type:", "noqa"}, pySyn.Directives)
	require.NotNil(t, m["bash"].Syntax, "the bash spell declares its emit encodings")
	assert.Nil(t, m["bash"].Syntax.Comments, "bash declares no comment syntax on purpose: heredocs defeat the declaration shape")
}

func TestBuiltinsHash_Format(t *testing.T) {
	h := BuiltinsHash()
	assert.Len(t, h, 64, "BuiltinsHash() should be 64 chars (SHA-256 hex)")
	for _, c := range h {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			assert.Failf(t, "non-hex character", "BuiltinsHash() contains non-hex character %q", c)
			break
		}
	}
}

func TestBuiltinsHash_Stable(t *testing.T) {
	h1, h2 := BuiltinsHash(), BuiltinsHash()
	assert.Equal(t, h1, h2, "BuiltinsHash() not stable")
}

func TestGoSpell_TidyTarget(t *testing.T) {
	goSpell := Builtins()["go"]
	tidy, ok := goSpell.Ops["go-mod-tidy"]
	require.Truef(t, ok, "go spell has no go-mod-tidy target; targets: %v", goSpell.OpNames())
	// Default (no write charm): check mode via --diff (non-zero exit if changes
	// are needed — safe for CI gating).
	// update, not rw: tidy re-resolves against the proxy, so its result depends on what
	// upstream serves rather than on this tree. The charm drops --diff (remove /2) so
	// tidy actually applies the changes.
	assert.Equal(t, spells.Op{
		Command: spells.Command{
			Bin:            "go",
			Args:           []string{"mod", "tidy", "--diff"},
			Edits:          []string{"go.mod", "go.sum"},
			PathScope:      []string{"{file}"},
			PathScopeFiles: []string{"**/*", "!**/*"},
			Charms:         map[string]spells.Charm{"update": {Ops: []spells.PatchOp{{Op: "remove", Path: "/2"}}}},
		},
		Doc: tidy.Doc,
	}, tidy)
	_, hasRW := tidy.Charms["rw"]
	assert.False(t, hasRW, "tidy must not carry rw: default_charms: [rw] would re-resolve dependencies on unrelated runs")
}

// TestBuiltinCharmsUnchanged pins every bundled spell's charm patches after the
// migration from hand-written positional JSON Pointers to magus/charm
// constructors: the resolved RFC 6902 ops must be byte-identical to the originals,
// so the rewrite is provably behavior-preserving (e.g. after(args,"run",["--fix"])
// still lands --fix at /3; set(args,"--check","--write") still replaces /2).
func TestBuiltinCharmsUnchanged(t *testing.T) {
	specs := Builtins()

	charm := func(t *testing.T, spell, op, ch string) []spells.PatchOp {
		t.Helper()
		sp, ok := specs[spell]
		require.Truef(t, ok, "spell %q missing", spell)
		o, ok := sp.Ops[op]
		require.Truef(t, ok, "%s op %q missing", spell, op)
		c, ok := o.Charms[ch]
		require.Truef(t, ok, "%s op %q charm %q missing", spell, op, ch)
		return c.Ops
	}

	cases := []struct {
		spell, op, charm string
		want             []spells.PatchOp
	}{
		// go
		{"go", "go-fmt", "rw", []spells.PatchOp{{Op: "replace", Path: "/0", Value: "-w"}}},
		{"go", "golangci-lint", "debug", []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
		// /1, not /3: golangci-lint runs from PATH now, so the argv lost the leading
		// "tool", "golangci-lint" prefix and --fix inserts right after "run".
		{"go", "golangci-lint", "rw", []spells.PatchOp{{Op: "add", Path: "/1", Value: "--fix"}}},
		{"go", "go-test", "cd", []spells.PatchOp{
			{Op: "add", Path: "/-", Value: "-covermode=atomic"},
			{Op: "add", Path: "/-", Value: "-coverprofile=coverage.out"},
		}},
		{"go", "go-mod-tidy", "update", []spells.PatchOp{{Op: "remove", Path: "/2"}}},
		{"go", "go-test", "integration", []spells.PatchOp{{Op: "add", Path: "/-", Value: "-tags"}, {Op: "add", Path: "/-", Value: "integration"}}},
		{"go", "go-test", "e2e", []spells.PatchOp{{Op: "add", Path: "/-", Value: "-tags"}, {Op: "add", Path: "/-", Value: "e2e"}}},
		// py
		{"python", "pytest", "debug", []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
		// e2e's pair sits after integration's, so e2e, applied first, moves no index integration names.
		{"python", "pytest", "integration", []spells.PatchOp{{Op: "remove", Path: "/3"}, {Op: "remove", Path: "/2"}}},
		{"python", "pytest", "e2e", []spells.PatchOp{{Op: "remove", Path: "/5"}, {Op: "remove", Path: "/4"}}},
		{"python", "ruff-check", "rw", []spells.PatchOp{{Op: "add", Path: "/3", Value: "--fix"}}},
		{"python", "ruff-check", "gha", []spells.PatchOp{{Op: "add", Path: "/3", Value: "--output-format=github"}}},
		{"python", "ruff-format", "rw", []spells.PatchOp{{Op: "remove", Path: "/3"}}},
		// ts
		{"typescript", "prettier", "rw", []spells.PatchOp{{Op: "replace", Path: "/2", Value: "--write"}}},
		{"typescript", "vitest", "gha", []spells.PatchOp{{Op: "add", Path: "/-", Value: "--reporter=github-actions"}}},
		{"typescript", "eslint", "rw", []spells.PatchOp{{Op: "add", Path: "/2", Value: "--fix"}}},
		{"typescript", "eslint", "gha", []spells.PatchOp{{Op: "add", Path: "/2", Value: "--format=unix"}}},
		{"typescript", "biome-check", "rw", []spells.PatchOp{{Op: "add", Path: "/3", Value: "--write"}}},
		{"typescript", "biome-check", "gha", []spells.PatchOp{{Op: "add", Path: "/3", Value: "--reporter=github"}}},
		{"typescript", "biome-format", "rw", []spells.PatchOp{{Op: "add", Path: "/3", Value: "--write"}}},
		// md
		{"markdown", "dprint", "rw", []spells.PatchOp{{Op: "replace", Path: "/0", Value: "fmt"}}},
		// buf
		{"buf", "buf-lint", "gha", []spells.PatchOp{{Op: "add", Path: "/-", Value: "--error-format=github-actions"}}},
		{"buf", "buf-format", "rw", []spells.PatchOp{{Op: "replace", Path: "/1", Value: "-w"}}},
		// rs — compound charm (two drops): the constructor concat must still yield
		// remove /2 then remove /1, in that order.
		{"rust", "cargo-fmt", "rw", []spells.PatchOp{{Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}}},
	}

	for _, c := range cases {
		t.Run(fmt.Sprintf("%s/%s/%s", c.spell, c.op, c.charm), func(t *testing.T) {
			assert.Equal(t, c.want, charm(t, c.spell, c.op, c.charm))
		})
	}
}

// TestTSRequiredGlobsCoverModuleVariants guards D1/D2: mgs_listRequiredGlobs must
// cover every module-variant extension and lockfile format, so editing a
// .mts/.cts/.mjs/.cjs file or bumping a yarn/bun lockfile invalidates the cache
// instead of silently missing it.
func TestTSRequiredGlobsCoverModuleVariants(t *testing.T) {
	ts, ok := Builtins()["typescript"]
	require.True(t, ok, "ts spell missing")

	for _, want := range []string{
		"**/*.mts", "**/*.cts", "**/*.mjs", "**/*.cjs", "yarn.lock", "bun.lockb", "tsconfig*.json",
	} {
		assert.Containsf(t, ts.Needs, want, "ts required globs missing %q", want)
	}
}

// TestBuiltinTargetNamesAreCanonical guards a hole the decode-time normalization
// does not cover. Op keys authored in Buzz are canonicalized by Decode, but
// spells.WithTargets takes whatever a Go caller hands it, and it cannot call
// types.Normalize, because types imports spells and the reverse would cycle.
//
// A non-canonical name here is not a style problem: every request reaching
// dispatchOp has been kebab-normalized by ParseTarget, and dispatch is a map hit,
// so a target registered as "goBuild" is looked up as "go-build", missed, and
// swallowed as a fan-out skip at debug level. Declared, and reachable by nothing.
// Failing here is how that stays impossible rather than merely unlikely.
func TestBuiltinTargetNamesAreCanonical(t *testing.T) {
	for name, d := range Builtins() {
		assert.Equalf(t, types.Normalize(name), name, "spell %q is not canonically named", name)
		for _, op := range d.OpNames() {
			assert.Equalf(t, types.Normalize(op), op,
				"spell %q op %q is not canonical - it would be unreachable by any request", name, op)
		}
	}
}

// TestCharmBuzzParityWithHost keeps the pure-Buzz magus/charm module
// (internal/spell/charm.buzz) in lockstep with the Go charm host module
// (std/charm.go): every constructor magus/charm exports must produce a
// byte-identical RFC 6902 patch record. The Buzz module is hand-written (charm is
// logic, not a struct, so it can't be codegen'd), so this guard is what licenses
// the duplication — diverge the two and this fails.
func TestCharmBuzzParityWithHost(t *testing.T) {
	ctx := context.Background()

	// eval loads the magus/charm source and evaluates a bare constructor call
	// (exports are flat-imported, like magus/spell's Target), returning the
	// marshalled Go value.
	eval := func(t *testing.T, expr string) any {
		t.Helper()
		s := buzz.NewSession(ctx, buzz.WithEmbedded())
		defer s.Close()
		// charm.buzz imports magus/spell for the Charm/PatchOp object types; register
		// the same bundle the runtime does so the import resolves in this bare session.
		s.SetModuleDecls(SpellModulePath, SpellModuleSource)
		require.NoError(t, s.Exec(ctx, CharmModuleSource), "load charm.buzz")
		require.NoError(t, s.Exec(ctx, fmt.Sprintf("final __r = %s;", expr)), "eval %s", expr)
		got, err := ffi.ValueToAny(s.GetGlobal("__r"))
		require.NoError(t, err)
		return got
	}
	// spells.Charm now, not map[string]any: the host constructors return the typed value
	// the Buzz side already mirrored. norm marshals both sides through spells.Charm
	// anyway, so the comparison is unchanged.
	ok := func(v spells.Charm, err error) any {
		t.Helper()
		require.NoError(t, err)
		return v
	}
	// norm collapses both shapes (the host's spells.Charm and the Buzz Charm object's
	// field map) through spells.Charm, so the comparison ignores whether an empty
	// value/fromPtr key is present (the object carries all fields; the host omits
	// empties) and pins only the RFC 6902 content.
	norm := func(v any) spells.Charm {
		t.Helper()
		b, err := json.Marshal(v)
		require.NoError(t, err)
		var c spells.Charm
		require.NoError(t, json.Unmarshal(b, &c))
		return c
	}

	argv := []string{"tool", "golangci-lint", "run", "./..."}

	cases := []struct {
		name string
		expr string
		want any
	}{
		{"append", `append(["-v","-x"])`, ok(std.CharmAppend(ctx, []string{"-v", "-x"}))},
		{"prepend", `prepend(["a","b"])`, ok(std.CharmPrepend(ctx, []string{"a", "b"}))},
		{"after", `after(["tool","golangci-lint","run","./..."], "run", ["--fix"])`, ok(std.CharmAfter(ctx, argv, "run", []string{"--fix"}))},
		{"before", `before(["tool","golangci-lint","run","./..."], "run", ["--fix"])`, ok(std.CharmBefore(ctx, argv, "run", []string{"--fix"}))},
		{"set", `set(["-l","."], "-l", "-w")`, ok(std.CharmSet(ctx, []string{"-l", "."}, "-l", "-w"))},
		{"drop", `drop(["mod","tidy","--diff"], "--diff")`, ok(std.CharmDrop(ctx, []string{"mod", "tidy", "--diff"}, "--diff"))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			require.Equal(t, norm(c.want), norm(eval(t, c.expr)))
		})
	}
}

func TestValidatePatch(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		require.NoError(t, spells.ValidatePatch(nil))
	})
	t.Run("add end", func(t *testing.T) {
		require.NoError(t, spells.ValidatePatch([]spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}))
	})
	t.Run("replace index", func(t *testing.T) {
		require.NoError(t, spells.ValidatePatch([]spells.PatchOp{{Op: "replace", Path: "/0", Value: "-w"}}))
	})
	t.Run("remove index", func(t *testing.T) {
		require.NoError(t, spells.ValidatePatch([]spells.PatchOp{{Op: "remove", Path: "/2"}}))
	})
	t.Run("move", func(t *testing.T) {
		require.NoError(t, spells.ValidatePatch([]spells.PatchOp{{Op: "move", Path: "/0", From: "/1"}}))
	})
	t.Run("copy", func(t *testing.T) {
		require.NoError(t, spells.ValidatePatch([]spells.PatchOp{{Op: "copy", Path: "/0", From: "/1"}}))
	})
	t.Run("test", func(t *testing.T) {
		require.NoError(t, spells.ValidatePatch([]spells.PatchOp{{Op: "test", Path: "/0", Value: "go"}}))
	})
	t.Run("unknown op", func(t *testing.T) {
		assert.Error(t, spells.ValidatePatch([]spells.PatchOp{{Op: "patch", Path: "/0"}}))
	})
	t.Run("root path rejected", func(t *testing.T) {
		assert.Error(t, spells.ValidatePatch([]spells.PatchOp{{Op: "replace", Path: "", Value: "x"}}))
	})
	t.Run("path without slash", func(t *testing.T) {
		assert.Error(t, spells.ValidatePatch([]spells.PatchOp{{Op: "add", Path: "0", Value: "x"}}))
	})
	t.Run("move without from", func(t *testing.T) {
		assert.Error(t, spells.ValidatePatch([]spells.PatchOp{{Op: "move", Path: "/0"}}))
	})
	t.Run("copy bad from", func(t *testing.T) {
		assert.Error(t, spells.ValidatePatch([]spells.PatchOp{{Op: "copy", Path: "/0", From: "1"}}))
	})
}

func TestDescriptor_TargetNames(t *testing.T) {
	m := spells.Descriptor{
		Name: "test",
		Ops: map[string]spells.Op{
			"vet":   {},
			"build": {},
			"test":  {},
		},
	}
	assert.Equal(t, []string{"build", "test", "vet"}, m.OpNames())
}

func TestDescriptor_TargetNamesEmpty(t *testing.T) {
	m := spells.Descriptor{Name: "empty"}
	assert.Empty(t, m.OpNames(), "OpNames() on empty Ops should be empty")
}

// The docker spell drives two binaries and only one of them talks to a daemon. That
// asymmetry is the whole reason readiness is keyed by TOOL rather than by spell:
// a spell-scoped probe would make a Dockerfile lint wait on a service it never uses.
func TestDockerReadinessIsScopedToTheDaemonBackedTool(t *testing.T) {
	d, ok := Builtins()["docker"]
	require.True(t, ok, "docker spell not registered")

	tool, ok := d.Tools["docker"]
	probe := tool.Ready
	require.True(t, ok, "docker spell declares no docker tool")
	require.NotEmpty(t, probe.Bin, "docker declares no readiness probe")
	assert.Equal(t, spells.Command{Bin: "docker", Args: []string{"info"}}, probe,
		"`docker --version` is client-only and cannot detect a stopped daemon")

	gated := d.Tools["hadolint"].Ready.Bin != ""
	assert.False(t, gated, "linting a Dockerfile must not wait on the docker daemon")
}

// Every op resolves its probe through the bin it already declares, so no op restates
// which tool it uses.
func TestReadinessResolvesThroughOpBin(t *testing.T) {
	d := Builtins()["docker"]
	for name, op := range d.Ops {
		gated := d.Tools[op.Command.Bin].Ready.Bin != ""
		if op.Bin == "docker" {
			assert.True(t, gated, "op %q runs docker and should be gated", name)
		}
	}
}

// A spell that declares nothing behaves exactly as before.
func TestSpellsWithoutReadinessAreUngated(t *testing.T) {
	for _, name := range []string{"go", "rust", "typescript"} {
		s, ok := Builtins()[name]
		require.True(t, ok, name)
		for tool, tl := range s.Tools {
			assert.Empty(t, tl.Ready.Bin,
				"%s: %s is self-contained and needs no readiness probe", name, tool)
		}
	}
}

// The end-to-end check the enum was adopted for: a built-in spell writes
// `VersionKey{upTo = VersionComponent.patch}` in Buzz, and it must arrive in Go as
// VersionPatch. An enum case is a heap object rather than a string, so before the
// adapter unwrapped it this decoded as absent, silently, which is exactly the failure
// a bare string invited and the enum was meant to end.
func TestBuiltinSpellsDecodeVersionKeyFromEnum(t *testing.T) {
	reg := Builtins()

	goSpell, ok := reg["go"]
	require.True(t, ok, "go spell not registered")
	assert.Equal(t, spells.VersionPatch, goSpell.Tools["go"].Key.UpTo,
		"`go version` prints the host platform; patch extraction is what sheds it")
	// Only the golangci-lint op reads the linter, so its version keys that op's targets
	// and leaves go-test's key alone.
	golangci := goSpell.Tools["golangci-lint"]
	assert.False(t, golangci.HasProbe(), "a version probe keys every target in the project")
	assert.True(t, golangci.HasObservationProbe(), "golangci-lint must key the targets that drive it")

	// govulncheck declares nothing on purpose: its verdict comes from the vulnerability
	// database, whose date is in the probe output and would not survive extraction.
	assert.True(t, goSpell.Tools["govulncheck"].Key.IsZero(),
		"govulncheck must key on its whole output")

	for _, name := range []string{"docker", "rust"} {
		s, ok := reg[name]
		require.True(t, ok, "%s spell not registered", name)
		assert.Equal(t, spells.VersionPatch, s.Tools[map[string]string{"docker": "docker", "rust": "rustc"}[name]].Key.UpTo, "%s", name)
	}

	// A spell that declares nothing keeps the whole-output default.
	if bash, ok := reg["bash"]; ok {
		assert.Empty(t, bash.Tools)
	}
}

// TestBuiltinToolsNeverKeyAnObservationAsAVersion checks MGS1037's invariant over the shipped registry.
// The doctor check sees only spells a magusfile imports, not built-ins such as
// rust, python, aws/s3/cache and onepassword.
func TestBuiltinToolsNeverKeyAnObservationAsAVersion(t *testing.T) {
	for name, d := range Builtins() {
		for tool, tl := range d.Tools {
			if tl.Probe.Bin == "" || tl.Observe.Bin == "" {
				continue
			}
			if tl.Probe.Bin != tl.Observe.Bin || !slices.Equal(tl.Probe.Args, tl.Observe.Args) {
				continue
			}
			assert.Falsef(t, tl.Key.IsZero(),
				"%s: %s declares `%s %s` as both probe and observe with no key, so the feed's clock keys every "+
					"target in every project binding the spell (MGS1037)",
				name, tool, tl.Probe.Bin, strings.Join(tl.Probe.Args, " "))
		}
	}
}

func TestGoFuzzOp(t *testing.T) {
	op, ok := Builtins()["go"].Ops["go-fuzz"]
	require.True(t, ok, "the go spell declares go-fuzz")

	assert.Equal(t, spells.Command{
		Bin:      "go",
		Args:     []string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-run", "^$"},
		EnvKeys:  []string{"GOOS", "GOARCH", "GOARM", "GOAMD64", "GOFLAGS", "GOEXPERIMENT", "CGO_ENABLED", "GOWORK"},
		SlotsEnv: []string{"GOMAXPROCS"},
		// A randomized run is never replayable; go-fuzz asks its target for skip_cache.
		External: spells.ExternalReads,
		Hints:    op.Hints,
	}, op.Command)
	assert.NotEmpty(t, op.Hints, "go-fuzz shares go-test's module failure advice")

	// The package, target name and fuzztime ride in as call-site args, so a bare run
	// carries no default package pattern that go would refuse beside -fuzz.
	assert.Empty(t, op.DefaultArgs)
	assert.Empty(t, op.TrailingArgs)
}

func TestGoFuzzMatchesGoTestPolicy(t *testing.T) {
	ops := Builtins()["go"].Ops
	fuzz, test := ops["go-fuzz"], ops["go-test"]

	// The policy fields: the same platform env keys the cache key already carries, and
	// the same failure advice, under the same binary.
	policy := func(op spells.Op) spells.Command {
		return spells.Command{Bin: op.Bin, EnvKeys: op.EnvKeys, Hints: op.Hints}
	}
	assert.Equal(t, policy(test), policy(fuzz))
}

// The records run on their own; a failure here means the generated declarations name a
// type they do not declare, or are stale.
func TestMagusDeclarationsRun(t *testing.T) {
	records, err := magusRecords()
	require.NoError(t, err, "regenerate with `magus run spells-generate`")
	var names []string
	for _, r := range records {
		names = append(names, r.name)
	}
	assert.Subset(t, names, []string{"DirsOptions", "NeighborhoodOptions", "PathOptions", "DiagnosticOrigin", "TargetRun", "Run"})
	assert.NotContains(t, names, "Context", "the target context is the host's to build")
}

// Every magus declaration names only types the declarations define, the hand-written
// Context and Exec included, which run nowhere and so reach no other check.
func TestMagusDeclSourceNamesDeclaredTypes(t *testing.T) {
	sess := buzz.NewSession(t.Context(), buzz.WithEmbedded())
	t.Cleanup(func() { _ = sess.Close() })
	sess.SetNativeModule("magus", privateMembersModule(t))
	require.NoError(t, DeclareMagusTypes(sess, nil))
	require.NoError(t, sess.Exec(t.Context(), `import "magus";
fun f(ctx: magus\Context, run: magus\Run) > magus\Exec { return ctx.withEnv({"k": run.trigger}); }`))
}

func TestDeclareMagusTypesDropsUnimplementedExterns(t *testing.T) {
	sess := buzz.NewSession(t.Context(), buzz.WithEmbedded())
	t.Cleanup(func() { _ = sess.Close() })
	sess.SetNativeModule("magus", privateMembersModule(t))
	require.NoError(t, DeclareMagusTypes(sess, func(member string) bool { return member != "change" }))
	require.NoError(t, sess.Exec(t.Context(), `import "magus";
fun kept(opts: magus\DirsOptions) > str { return opts.language; }`))
	err := sess.Exec(t.Context(), `fun dropped() > any !> any { return magus\change().affected(); }`)
	assert.ErrorContains(t, err, `module magus has no member "change"`)
}

// A built-in may import a host module only when it computes over its arguments alone.
func (s *discoveredSuite) TestBuiltinParseModulesArePure() {
	for importPath, name := range builtinParseModules {
		reg, ok := bridge.Modules[name]
		s.Require().Truef(ok, "%s is a host module", name)
		s.Truef(reg.Capabilities.Has(ffi.WASM), "%s computes over its arguments alone", name)
		s.Equal(importPath, cmp.Or(reg.Path, name))
	}
}

// A shipped spell that stops compiling as a built-in fails here by name, rather than
// leaving every magusfile that imports it to report an unknown spell.
func (s *discoveredSuite) TestSourceOnlyShippedSpellsAreTheOnesThatImportAHostModule() {
	s.Equal([]string{"endoflife-date", "onepassword", "system-keychain"}, slices.Sorted(maps.Keys(maps.Clone(shipped().sourceOnly))))
	s.Contains(maps.Clone(shipped().sourceOnly)["endoflife-date"], `imports "http"`)
}

func (s *discoveredSuite) TestDiscoverySpellsAreBuiltins() {
	for _, name := range []string{"buf", "go", "python", "rust", "typescript"} {
		_, ok := Builtins()[name]
		s.Truef(ok, "%s is a built-in", name)
	}
}

func TestCompileRecordsNamesTheRecordThatCannotRun(t *testing.T) {
	_, err := compileRecords("export object Fine { n: int = 0, }\nexport object Broken { e: missing\\Thing? = null, }\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "magus record Broken cannot be defined")
	assert.Contains(t, err.Error(), "BZZ")
}

// A record source importing result runs, and a failing record after the
// import is still the one named.
func TestCompileRecordsDeclaresTheResultModule(t *testing.T) {
	_, err := compileRecords("import \"result\";\n\nexport object Fine { n: int = 0, }\n")
	require.NoError(t, err)

	_, err = compileRecords("import \"result\";\n\nexport object Fine { n: int = 0, }\nexport object Broken { e: missing\\Thing? = null, }\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "magus record Broken cannot be defined")
}

// First names a type declared below it, which is no error. Run alone, it
// would fail on that type and take the blame for Twice.
func TestCompileRecordsBlamesTheRecordTheErrorIsIn(t *testing.T) {
	_, err := compileRecords(`export object First {
    n: int = 0,

    fun later(opts: Later? = null) > int {
        return this.n;
    }
}

export object Twice {
    base: str = "",

    fun base() > str {
        return "";
    }
}

export object Later {
    n: int = 0,
}
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "magus record Twice cannot be defined")
	assert.Contains(t, err.Error(), `a member with that name already exists: "base"`)
	assert.NotContains(t, err.Error(), "magus record First")
}

func TestMagusRecordsDefine(t *testing.T) {
	_, err := magusRecords()
	require.NoError(t, err)
}

// privateMembersModule is a magus module whose every private extern answers
// with its own name.
func privateMembersModule(t *testing.T) vm.Value {
	t.Helper()
	records, err := magusRecords()
	require.NoError(t, err)
	mod := vm.NewMap()
	for _, r := range records {
		if !r.extern {
			continue
		}
		name := r.name
		mod.MapSet(name, vm.DirectValue(name, func(context.Context, []vm.Value) (vm.Value, error) {
			return vm.StringValue(name), nil
		}))
	}
	return mod
}

type magusRecordMethodsSuite struct {
	suite.Suite
}

func TestMagusRecordMethods(t *testing.T) { suite.Run(t, new(magusRecordMethodsSuite)) }

func (s *magusRecordMethodsSuite) session(mod vm.Value) (*buzz.Session, error) {
	sess := buzz.NewSession(s.T().Context(), buzz.WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetNativeModule("magus", mod)
	return sess, DeclareMagusTypes(sess, nil)
}

func (s *magusRecordMethodsSuite) TestARecordHoldingAMethodObjectDefines() {
	records, err := magusRecords()
	s.Require().NoError(err)
	var names []string
	for _, r := range records {
		names = append(names, r.name)
	}
	s.Subset(names, []string{"Job", "JobList", "Change"})
}

func (s *magusRecordMethodsSuite) TestAMethodCallsTheSessionsModule() {
	sess, err := s.session(privateMembersModule(s.T()))
	s.Require().NoError(err)
	s.Require().NoError(sess.Exec(s.T().Context(), `import "magus";
export fun base() > str !> any { return magus\Change{}.mergeBase(); }`))

	got, err := sess.CallValue(s.T().Context(), sess.Exports()["base"], nil)

	s.Require().NoError(err)
	s.Contains(got.AsString(), "mergeBase")
}

func (s *magusRecordMethodsSuite) TestANestedNamespaceDefaultFillsItsFields() {
	sess, err := s.session(privateMembersModule(s.T()))
	s.Require().NoError(err)
	s.Require().NoError(sess.Exec(s.T().Context(), `import "magus";
export fun revision() > str { return magus\Change{}.at.revision; }`))

	got, err := sess.CallValue(s.T().Context(), sess.Exports()["revision"], nil)

	s.Require().NoError(err)
	s.Empty(got.AsString())
}

func (s *magusRecordMethodsSuite) TestAModuleWithoutAPrivateMemberIsRefusedAtTheCall() {
	sess, err := s.session(vm.NewMap())
	s.Require().NoError(err)
	s.Require().NoError(sess.Exec(s.T().Context(), `import "magus";
export fun base() > str !> any { return magus\Change{}.mergeBase(); }`))

	_, err = sess.CallValue(s.T().Context(), sess.Exports()["base"], nil)

	s.ErrorContains(err, "the magus module has no member")
}

// The golden uses runtime names and shared failure advice to catch drift in compiled spells.
var (
	goldenGoModHints = []spells.Hint{
		{Contains: "missing go.sum entry", Advise: "go.sum is out of date with go.mod; run the covering target with the update charm (`magus run <target>:update`; `magus describe targets` lists them) or `go mod tidy`, and commit the result"},
		{Contains: "updates to go.mod needed", Advise: "go.mod does not cover the imports in the tree; run the covering target with the update charm (`magus run <target>:update`; `magus describe targets` lists them) or `go mod tidy`, and commit the result"},
	}
	// goldenGoPlatformEnv mirrors GO_PLATFORM_ENV in spells/golang/spell.buzz: the ops
	// whose result depends on the target platform (build, vet, test, golangci-lint's
	// go compile) key on it.
	goldenGoPlatformEnv = []string{"GOOS", "GOARCH", "GOARM", "GOAMD64", "GOFLAGS", "GOEXPERIMENT", "CGO_ENABLED", "GOWORK"}

	goldenDevServerCommand = spells.Command{Bin: "pnpm", Args: []string{"exec"},
		NeedsArgs: `dev-server runs the command you name; pass it as args: typescript["dev-server"](ctx, {"args": ["vite"]})`}

	goldenBiomeEdits = []string{"**/*.{js,jsx,mjs,cjs,ts,tsx,mts,cts,json,jsonc,css,graphql}", "!**/node_modules/**"}

	goldenPackageManagerHints = []spells.Hint{
		{Contains: "ERR_PNPM_OUTDATED_LOCKFILE", Advise: "pnpm-lock.yaml disagrees with package.json - usually a merge that changed one of them; run `pnpm install` and commit the lockfile"},
		{Contains: "ERR_PNPM_NO_SCRIPT", Advise: "package.json declares no such script; check the name, or the target may be pointed at the wrong project"},
		{Contains: "can only install packages when your package.json and package-lock.json", Advise: "package-lock.json disagrees with package.json - usually a merge that changed one of them; run `npm install` and commit the lockfile"},
		{Contains: "Missing script:", Advise: "package.json declares no such script; check the name, or the target may be pointed at the wrong project"},
		{Contains: "Your lockfile needs to be updated", Advise: "yarn.lock disagrees with package.json; run `yarn install` and commit the lockfile"},
		{Contains: "The lockfile would have been modified by this install", Advise: "yarn.lock disagrees with package.json; run `yarn install` and commit the lockfile"},
		{Contains: "lockfile had changes, but lockfile is frozen", Advise: "the bun lockfile disagrees with package.json; run `bun install` and commit the lockfile"},
		{Contains: "Cannot find module", Advise: "a dependency is missing from node_modules, usually a stale install; run your package manager's install"},
		{Contains: "command not found", Advise: "the tool is not in node_modules/.bin, usually a stale or missing install; run your package manager's install"},
	}
	goldenBuildxHints = []spells.Hint{
		{Contains: "denied: requested access to the resource is denied", Advise: "the registry accepted you but not this repository; check the image name and that the token may push to it"},
		{Contains: "authentication required", Advise: "not authenticated to the registry; run `docker login <registry>` and re-run (everything before the push replays from cache)"},
		{Contains: "unauthorized", Advise: "the registry rejected these credentials; run `docker login <registry>` and re-run, or check the token's scopes (a push needs write)"},
		{Contains: "Cannot connect to the Docker daemon", Advise: "the docker daemon is not running; start Docker Desktop or `systemctl start docker`"},
		{Contains: "Cannot connect to Podman", Advise: "the podman service is not running; `podman machine start` on macOS or Windows, or start the podman.socket unit on Linux"},
		{Contains: "authenticating creds for", Advise: "podman could not authenticate to the registry; run `podman login <registry>` and re-run"},
	}
	goldenRustupHints = []spells.Hint{
		{Contains: "no such command", Advise: "cargo subcommands like clippy and rustfmt are rustup components; install with `rustup component add clippy` (or rustfmt)"},
	}
	goldenPodmanHints = []spells.Hint{
		{Contains: "denied: requested access to the resource is denied", Advise: "the registry accepted you but not this repository; check the image name and that the token may push to it"},
		{Contains: "authenticating creds for", Advise: "podman could not authenticate to the registry; run `podman login <registry>` and re-run"},
		{Contains: "authentication required", Advise: "not authenticated to the registry; run `podman login <registry>` and re-run (everything before the push replays from cache)"},
		{Contains: "unauthorized", Advise: "the registry rejected these credentials; run `podman login <registry>` and re-run, or check the token's scopes (a push needs write)"},
		{Contains: "Cannot connect to Podman", Advise: "the podman service is not running; `podman machine start` on macOS or Windows, or start the podman.socket unit on Linux"},
		{Contains: "short-name resolution enforced but cannot prompt", Advise: "podman refuses ambiguous short names in non-interactive use; write the fully qualified image (docker.io/library/alpine, not alpine)"},
	}
)

var goldenBuiltins = map[string]spells.Descriptor{
	"bash": {
		Name:               "bash",
		Needs:              []string{"**/*.sh", "**/*.bash", ".shellcheckrc"},
		Language:           "shell",
		LanguageExtensions: []string{".sh", ".bash"},
		IgnoreDirs:         []string{"node_modules", "worktrees"},
		Ops: map[string]spells.Op{
			"shellcheck": {Command: spells.Command{Bin: "shellcheck", Sources: []string{"**/*.sh", "**/*.bash"}}},
			// The in-process shell indexer runs no command, so its synthesized op carries none.
			"shell-index": {Kind: spells.OpKindSymbolIndex, Command: spells.Command{Capture: true, Quiet: true}},
		},
		SymbolIndexer: &spells.SymbolIndexer{Format: spells.SymbolFormatShellScript, Op: "shell-index"},
	},
	"buf": {
		Name:               "buf",
		Needs:              []string{"**/*.proto", "buf.yaml", "buf.gen.yaml", "buf.work.yaml", "buf.lock"},
		Language:           "protobuf",
		LanguageExtensions: []string{".proto"},
		Syntax: &spells.Syntax{Comments: &spells.CommentSyntax{
			LineComments:  []string{"//"},
			BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
			Quotes:        []spells.Quote{{Open: `"`, Close: `"`}, {Open: "'", Close: "'"}},
		}},
		Tools: map[string]spells.Tool{"buf": {Probe: spells.Command{Bin: "buf", Args: []string{"--version"}}}},
		Ops: map[string]spells.Op{
			"buf-build":    {Command: spells.Command{Bin: "buf", Args: []string{"build"}, SlotsEnv: []string{"GOMAXPROCS"}}},
			"buf-generate": {Command: spells.Command{Bin: "buf", Args: []string{"generate"}, SlotsEnv: []string{"GOMAXPROCS"}}},
			"buf-lint": {Command: spells.Command{Bin: "buf", Args: []string{"lint"}, SlotsEnv: []string{"GOMAXPROCS"}, Charms: map[string]spells.Charm{
				"gha": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "--error-format=github-actions"}}},
			}}},
			"buf-format": {Command: spells.Command{Bin: "buf", Args: []string{"format", "--exit-code"}, Edits: []string{"**/*.proto"}, SlotsEnv: []string{"GOMAXPROCS"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/1", Value: "-w"}}},
			}}},
			"buf-breaking": {Command: spells.Command{Bin: "buf", Args: []string{"breaking"}, Capture: true, SlotsEnv: []string{"GOMAXPROCS"}}},
		},
	},
	"buzz": {
		Name:               "buzz",
		Needs:              []string{"**/*.buzz"},
		Language:           "buzz",
		LanguageExtensions: []string{".buzz"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments:  []string{"//"},
				BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
				Quotes: []spells.Quote{
					{Open: "`", Close: "`", IgnoreEscape: true},
					{Open: `"`, Close: `"`},
				},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: spells.StubBodyBrace,
				Body: "{\n    std\\panic(\"unimplemented: {{&Name}} lands in {{&Branch}}\");\n}",
			},
			Operators: []string{"==", "!=", "<=", ">=", "??", "->", "!>", "=>", "...", "+=", "-="},
			Decisions: &spells.DecisionSyntax{
				Keywords:  []string{"if", "while", "for", "foreach", "and", "or", "catch"},
				Operators: []string{"??", "->"},
			},
		},
		// The indexer sits beside a project's Go index under its own scip-buzz.
		Ops: map[string]spells.Op{
			"scip-buzz": {Kind: spells.OpKindSymbolIndex, Command: spells.Command{Capture: true, Quiet: true}},
			"magus-buzz-test": {Command: spells.Command{Bin: "$MAGUS", Args: []string{"buzz", "-t", "--embedded"},
				TestScope: []string{"{file}", "{dir}/{stem}_test.buzz"}}},
		},
		SymbolIndexer: &spells.SymbolIndexer{Format: spells.SymbolFormatBuzzModule, Op: "scip-buzz"},
		Coverage:      &spells.Coverage{Format: spells.CoverageFormatLCOV, Profile: "coverage/buzz/lcov.info"},
	},
	"cosign": {
		Name:  "cosign",
		Tools: map[string]spells.Tool{"cosign": {Probe: spells.Command{Bin: "cosign", Args: []string{"version"}}}},
		Ops: map[string]spells.Op{
			"cosign-sign":   {Command: spells.Command{Bin: "cosign", Args: []string{"sign", "--yes"}, External: spells.ExternalMutates}},
			"cosign-verify": {Command: spells.Command{Bin: "cosign", Args: []string{"verify"}, External: spells.ExternalReads}},
			"cosign-attest": {Command: spells.Command{Bin: "cosign", Args: []string{"attest", "--yes"}, External: spells.ExternalMutates}},
		},
	},
	"docker": {
		Name:  "docker",
		Needs: []string{"Dockerfile", ".dockerignore", "**/*"},
		Tools: map[string]spells.Tool{
			// `docker --version` is client-only; `docker info` detects a stopped daemon.
			"docker": {
				Probe: spells.Command{Bin: "docker", Args: []string{"--version"}},
				Key:   spells.VersionKey{UpTo: spells.VersionPatch},
				Ready: spells.Command{Bin: "docker", Args: []string{"info"}},
			},
			// A hadolint upgrade changes lint results without changing a manifest. Its version belongs in the cache key.
			"hadolint": {
				Probe: spells.Command{Bin: "hadolint", Args: []string{"--version"}},
			},
			// The scanner and its vulnerability database update independently.
			"trivy": {
				Probe:   spells.Command{Bin: "trivy", Args: []string{"version"}},
				Key:     spells.VersionKey{UpTo: spells.VersionPatch},
				Observe: spells.Command{Bin: "trivy", Args: []string{"version", "--format", "json"}},
			},
		},
		Ops: map[string]spells.Op{
			"docker-build": {Command: spells.Command{Bin: "docker", Args: []string{"build"}}},
			"trivy-image": {Command: spells.Command{Bin: "trivy", Args: []string{"image", "--skip-db-update"}, External: spells.ExternalReads, SlotsEnv: []string{"GOMAXPROCS"}, Charms: map[string]spells.Charm{
				"update": {Ops: []spells.PatchOp{{Op: "remove", Path: "/1"}}},
			}}},
			"docker-run":         {Command: spells.Command{Bin: "docker", Args: []string{"run", "--rm"}}},
			"docker-buildx":      {Command: spells.Command{Bin: "docker", Args: []string{"buildx", "build"}, Hints: goldenBuildxHints}},
			"docker-build-check": {Command: spells.Command{Bin: "docker", Args: []string{"build", "--check"}}},
			"docker-load":        {Command: spells.Command{Bin: "docker", Args: []string{"load"}}},
			"hadolint":           {Command: spells.Command{Bin: "hadolint", Args: []string{"-f", "gnu", "Dockerfile"}}},
		},
	},
	"go": {
		Name:        "go",
		Needs:       []string{"**/*.go", "**/*.txtar", "**/*.s", "**/*.S", "**/*.c", "**/*.h", "go.mod", "go.sum", "go.work", "go.work.sum"},
		SuppliedEnv: map[string]spells.Command{"GOROOT": {Bin: "go", Args: []string{"env", "GOROOT"}}, "GOWORK": {Bin: "go", Args: []string{"list", "-find", "-f", "off", "unsafe"}}},
		Tools: map[string]spells.Tool{
			"go": {Probe: spells.Command{Bin: "go", Args: []string{"version"}}, Key: spells.VersionKey{UpTo: spells.VersionPatch},
				Supported: spells.VersionBounds{Min: "1.26"}, Lifecycle: "go"},
			// Observe only. A project-wide version probe would invalidate targets that never run the tool.
			"golangci-lint": {Observe: spells.Command{Bin: "golangci-lint", Args: []string{"version", "--debug"}}},
			"govulncheck":   {Observe: spells.Command{Bin: "govulncheck", Args: []string{"-version"}}},
		},
		Language:           "go",
		LanguageExtensions: []string{".go"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments:  []string{"//"},
				BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
				Quotes: []spells.Quote{
					{Open: "`", Close: "`", IgnoreEscape: true},
					{Open: `"`, Close: `"`},
					{Open: "'", Close: "'"},
				},
				Directives: []string{"go:", "nolint", "export", "line ", "+build", "sys", "extern"},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: "brace",
				Body: "{\n\tpanic(\"unimplemented: {{&Name}} lands in {{&Branch}}\")\n}",
			},
			Operators: []string{"==", "!=", "<=", ">=", "&&", "||", "++", "--", "<-", ":=", "...", "<<", ">>", "&^", "+=", "-=", "*=", "/=", "%="},
			Decisions: &spells.DecisionSyntax{
				Keywords:  []string{"if", "for", "case"},
				Operators: []string{"&&", "||"},
			},
		},
		IgnoreDirs: []string{"vendor"},
		Manifests:  goldenGoManifests,
		Ops: map[string]spells.Op{
			"go-mod-download": installOp("go", goldenGoInstallManifests, goldenGoInstall),
			"go-build":        {Command: spells.Command{Bin: "go", Args: []string{"build", "-trimpath", "-p=$MAGUS_SLOTS"}, Hints: goldenGoModHints, EnvKeys: goldenGoPlatformEnv, SlotsEnv: []string{"GOMAXPROCS"}}},
			"go-clean":        {Command: spells.Command{Bin: "go", Args: []string{"clean"}, TrailingArgs: []string{"./..."}}},
			"go-generate":     {Command: spells.Command{Bin: "go", Args: []string{"generate", "./..."}}},
			"go-mod-edit": {Command: spells.Command{Bin: "go", Args: []string{"mod", "edit", "-print"}, Capture: true, Edits: []string{"go.mod"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "remove", Path: "/2"}}},
			}}},
			"go-mod-json": {Command: spells.Command{Bin: "go", Args: []string{"mod", "edit", "-json"}, Capture: true, Quiet: true}},
			"go-run":      {Command: spells.Command{Bin: "go", Args: []string{"run"}, Hints: goldenGoModHints}},
			"go-fmt": {Command: spells.Command{Bin: "gofmt", Args: []string{"-d"}, Sources: []string{"**/*.go", "!**/.*/**"}, Edits: []string{"**/*.go", "!**/.*/**"},
				PathScope: []string{"{file}"}, PathScopeFiles: []string{"**/*.go", "!**/.*/**"}, Charms: map[string]spells.Charm{
					"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "-w"}}},
				}}},
			// The module does not declare golangci-lint as a Go tool. Invoking it directly puts the insertion point at /1.
			"golangci-lint": {Command: spells.Command{Bin: "golangci-lint", Args: []string{"run", "--concurrency=$MAGUS_SLOTS", "./..."}, EnvKeys: []string{"GOOS", "GOARCH", "GOARM", "GOAMD64", "GOFLAGS", "GOEXPERIMENT", "CGO_ENABLED", "GOWORK", "GOTOOLCHAIN"}, Edits: []string{"**/*.go"}, Charms: map[string]spells.Charm{
				"debug": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
				"rw":    {Ops: []spells.PatchOp{{Op: "add", Path: "/1", Value: "--fix"}}},
			}}},
			"go-fuzz": {Command: spells.Command{Bin: "go", Args: []string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-run", "^$"}, Hints: goldenGoModHints, EnvKeys: goldenGoPlatformEnv, SlotsEnv: []string{"GOMAXPROCS"}, External: spells.ExternalReads}},
			"go-test": {Command: spells.Command{TestSelection: "go", TestScope: []string{"./{dir}"}, Bin: "go", Args: []string{"test", "-trimpath", "-p=$MAGUS_SLOTS"}, DefaultArgs: []string{"./..."}, Hints: goldenGoModHints, EnvKeys: goldenGoPlatformEnv, SlotsEnv: []string{"GOMAXPROCS"}, Joins: map[string]string{"-tags": ","}, Charms: map[string]spells.Charm{
				"debug":       {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
				"integration": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-tags"}, {Op: "add", Path: "/-", Value: "integration"}}},
				"e2e":         {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-tags"}, {Op: "add", Path: "/-", Value: "e2e"}}},
				"cd": {Ops: []spells.PatchOp{
					{Op: "add", Path: "/-", Value: "-covermode=atomic"},
					{Op: "add", Path: "/-", Value: "-coverprofile=coverage.out"},
				}},
			}}},
			// tidy checks by default (--diff exits non-zero if go.mod/go.sum need
			// changes — safe for CI gating); update applies the changes. update rather
			// than rw because tidy re-resolves against the proxy.
			"go-mod-tidy": {Command: spells.Command{Bin: "go", Args: []string{"mod", "tidy", "--diff"}, Edits: []string{"go.mod", "go.sum"},
				PathScope: []string{"{file}"}, PathScopeFiles: []string{"**/*", "!**/*"}, Charms: map[string]spells.Charm{
					"update": {Ops: []spells.PatchOp{{Op: "remove", Path: "/2"}}},
				}}},
			"go-vet": {Command: spells.Command{Bin: "go", Args: []string{"vet", "-trimpath", "-p=$MAGUS_SLOTS"}, TrailingArgs: []string{"./..."}, EnvKeys: goldenGoPlatformEnv, SlotsEnv: []string{"GOMAXPROCS"},
				PathScope:      []string{"./{dir}"},
				PathScopeFiles: []string{"**/*.go", "!**/testdata/**", "!**/vendor/**", "!**/_*/**", "!**/.*/**", "!**/_*", "!**/.*"}}},
			"govulncheck": {Command: spells.Command{Bin: "govulncheck", DefaultArgs: []string{"./..."}, Capture: true, External: spells.ExternalReads}},
			// Synthesized from mgs_getSymbolIndexer, not authored in mgs_listTargets, which
			// is why it carries a kind no spell can write.
			"scip": {Kind: spells.OpKindSymbolIndex, Command: spells.Command{Bin: "go", Args: []string{"./..."}, Capture: true, Quiet: true}},
		},
		SymbolIndexer: &spells.SymbolIndexer{Format: spells.SymbolFormatGoPackages,
			Command: spells.Command{Bin: "go", Args: []string{"./..."}}, Uses: []string{"go"},
			Envs: []map[string]string{{"GOOS": "linux"}, {"GOOS": "darwin"}, {"GOOS": "windows"}, {"GOOS": "js", "GOARCH": "wasm"}}},
		Coverage: &spells.Coverage{Format: spells.CoverageFormatGoProfile, Profile: ".magus/coverage.out"},
	},
	"json": {
		Name:               "json",
		Language:           "json",
		LanguageExtensions: []string{".json"},
	},
	"latex": {
		Name: "latex",
		Needs: []string{"**/*.tex", "**/*.sty", "**/*.cls", "**/*.bib", "**/Tectonic.toml", ".chktexrc",
			"latexindent.yaml", ".latexindent.yaml", "localSettings.yaml", ".localSettings.yaml"},
		Provides:           []string{"build/**"},
		IgnoreDirs:         []string{"build", "node_modules", "worktrees"},
		Language:           "latex",
		LanguageExtensions: []string{".tex", ".sty", ".cls"},
		Syntax:             &spells.Syntax{Comments: &spells.CommentSyntax{LineComments: []string{"%"}}},
		Tools: map[string]spells.Tool{
			"tectonic":    {Probe: spells.Command{Bin: "tectonic", Args: []string{"--version"}}},
			"chktex":      {Probe: spells.Command{Bin: "chktex", Args: []string{"--version"}}},
			"latexindent": {Probe: spells.Command{Bin: "latexindent", Args: []string{"--version"}}},
		},
		Ops: map[string]spells.Op{
			"tectonic": {Command: spells.Command{Bin: "tectonic", Args: []string{"-X", "build"}}},
			"chktex":   {Command: spells.Command{Bin: "chktex", Args: []string{"-q"}, Sources: []string{"**/*.tex"}}},
			"latexindent": {Command: spells.Command{Bin: "latexindent", Args: []string{"-k", "-s", "-g=/dev/null", "-c=build/latexindent"},
				Sources: []string{"**/*.tex", "**/*.sty", "**/*.cls"}, SourcesEach: true, Edits: []string{"**/*.tex", "**/*.sty", "**/*.cls"}, Charms: map[string]spells.Charm{
					"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "-wd"}}},
				}}},
		},
	},
	"markdown": {
		Name:               "markdown",
		Language:           "markdown",
		LanguageExtensions: []string{".md", ".markdown"},
		Syntax:             &spells.Syntax{Comments: &spells.CommentSyntax{BlockComments: []spells.CommentBlock{{Open: "<!--", Close: "-->"}}}},
		Needs:              []string{"**/*.md", "**/*.MD", "**/*.markdown", ".markdownlint.json", ".markdownlint.yaml", "dprint.json"},
		Ops: map[string]spells.Op{
			"dprint": {Command: spells.Command{Bin: "dprint", Args: []string{"check", "--config-discovery=ignore-descendants"}, SlotsEnv: []string{"DPRINT_MAX_THREADS"}, Edits: []string{"**/*.md", "**/*.MD", "**/*.markdown", "**/*.mdx"},
				PathScope: []string{"{file}"}, PathScopeFiles: []string{"**/*", "!**/*"}, Charms: map[string]spells.Charm{
					"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "fmt"}}},
				}}},
			"markdownlint": {Command: spells.Command{Bin: "markdownlint", Args: []string{"**/*.md", "**/*.mdx"}}},
			// "fix", not "rw": this op takes no paths, so under the workspace default
			// charm every caller rewrote its whole tree. See the spell source.
			"typos": {Command: spells.Command{Bin: "typos", Args: []string{"--format", "brief", "--threads", "$MAGUS_SLOTS"}, Edits: []string{"**/*"}, Charms: map[string]spells.Charm{
				"fix": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-w"}}},
			}}},
		},
	},
	"podman": {
		Name:  "podman",
		Needs: []string{"Containerfile", "Dockerfile", ".containerignore", ".dockerignore", "**/*"},
		Tools: map[string]spells.Tool{
			// Daemonless on Linux but VM-backed on macOS/Windows, so --version answers
			// whether the CLI exists and `info` whether it can do anything.
			"podman": {
				Probe: spells.Command{Bin: "podman", Args: []string{"--version"}},
				Key:   spells.VersionKey{UpTo: spells.VersionPatch},
				Ready: spells.Command{Bin: "podman", Args: []string{"info"}},
			},
		},
		Ops: map[string]spells.Op{
			"podman-build":    {Command: spells.Command{Bin: "podman", Args: []string{"build"}, Hints: goldenPodmanHints}},
			"podman-push":     {Command: spells.Command{Bin: "podman", Args: []string{"push"}, External: spells.ExternalMutates, Hints: goldenPodmanHints}},
			"podman-manifest": {Command: spells.Command{Bin: "podman", Args: []string{"manifest"}, Hints: goldenPodmanHints}},
			"podman-run":      {Command: spells.Command{Bin: "podman", Args: []string{"run", "--rm"}, Capture: true, Hints: goldenPodmanHints}},
			"machine": {Kind: "service", Command: spells.Command{Bin: "podman", Args: []string{"machine", "start"}}, Service: &spells.Service{
				Start:     spells.Command{Bin: "podman", Args: []string{"machine", "start"}},
				Readiness: spells.Command{Bin: "podman", Args: []string{"info"}},
				Stop:      spells.Command{Bin: "podman", Args: []string{"machine", "stop"}},
				Idle:      "30m",
			}},
		},
	},
	"python": {
		Name:  "python",
		Needs: []string{"**/*.py", "pyproject.toml", "requirements.txt", "requirements-*.txt", "Pipfile", "Pipfile.lock", "setup.py", "setup.cfg", "uv.lock", "poetry.lock"},
		Tools: map[string]spells.Tool{
			"python3":     {Probe: spells.Command{Bin: "python3", Args: []string{"--version"}}, Lifecycle: "python"},
			"scip-python": {Observe: spells.Command{Bin: "scip-python", Args: []string{"--version"}}},
		},
		SymbolIndexer:      &spells.SymbolIndexer{Format: spells.SymbolFormatSCIP, Command: goldenScipPython},
		Language:           "python",
		LanguageExtensions: []string{".py"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments: []string{"#"},
				Quotes: []spells.Quote{
					{Open: `"""`, Close: `"""`},
					{Open: "'''", Close: "'''"},
					{Open: `"`, Close: `"`},
					{Open: "'", Close: "'"},
				},
				Directives: []string{"type:", "noqa"},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: "indent",
				Body: "raise NotImplementedError(\"{{&Name}} lands in {{&Branch}}\")",
			},
			Operators: []string{"==", "!=", "<=", ">=", "**", "//", "->", ":=", "+=", "-="},
			Decisions: &spells.DecisionSyntax{
				Keywords: []string{"if", "elif", "for", "while", "except", "and", "or", "case"},
			},
		},
		IgnoreDirs: []string{"__pycache__"},
		Manifests:  goldenPythonManifests,
		Ops: map[string]spells.Op{
			"uv-sync":  installOp("python", goldenPythonInstallManifests, goldenUVSync),
			"uv-build": {Command: spells.Command{Bin: "uv", Args: []string{"build"}}},
			"uv-clean": {Command: spells.Command{Bin: "uv", Args: []string{"clean"}}},
			"pytest": {Command: spells.Command{Bin: "uv", Args: []string{"run", "pytest", "-m", "not integration", "-m", "not e2e"},
				Joins: map[string]string{"-m": " and "}, Groups: []string{"-m"}, Charms: map[string]spells.Charm{
					"debug":       {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
					"integration": {Ops: []spells.PatchOp{{Op: "remove", Path: "/3"}, {Op: "remove", Path: "/2"}}},
					"e2e":         {Ops: []spells.PatchOp{{Op: "remove", Path: "/5"}, {Op: "remove", Path: "/4"}}},
				}}},
			"ruff-check": {Command: spells.Command{Bin: "uv", Args: []string{"run", "ruff", "check", "."}, Edits: []string{"**/*.py", "**/*.pyi"}, SlotsEnv: []string{"RAYON_NUM_THREADS"}, Charms: map[string]spells.Charm{
				"debug": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "-v"}}},
				"rw":    {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--fix"}}},
				"gha":   {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--output-format=github"}}},
			}}},
			"ruff-format": {Command: spells.Command{Bin: "uv", Args: []string{"run", "ruff", "format", "--check", "."}, Edits: []string{"**/*.py", "**/*.pyi"}, SlotsEnv: []string{"RAYON_NUM_THREADS"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "remove", Path: "/3"}}},
			}}},
			"scip": {Kind: spells.OpKindSymbolIndex, Command: quiet(goldenScipPython)},
		},
		Coverage: &spells.Coverage{Format: spells.CoverageFormatLCOV, Profile: "coverage.lcov"},
		ScriptRunners: []spells.Command{
			{Bin: "poe"},
			{Bin: "hatch", Args: []string{"run"}},
			{Bin: "pdm", Args: []string{"run"}},
			{Bin: "pipenv", Args: []string{"run"}},
		},
	},
	"rust": {
		Name:  "rust",
		Needs: []string{"**/*.rs", "Cargo.toml", "Cargo.lock"},
		Tools: map[string]spells.Tool{
			"rustc":         {Probe: spells.Command{Bin: "rustc", Args: []string{"--version"}}, Key: spells.VersionKey{UpTo: spells.VersionPatch}, Lifecycle: "rust"},
			"rust-analyzer": {Observe: spells.Command{Bin: "rust-analyzer", Args: []string{"--version"}}},
		},
		SymbolIndexer:      &spells.SymbolIndexer{Format: spells.SymbolFormatSCIP, Command: goldenRustAnalyzer},
		Coverage:           &spells.Coverage{Format: spells.CoverageFormatLCOV, Profile: "lcov.info"},
		Language:           "rust",
		LanguageExtensions: []string{".rs"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments:  []string{"//"},
				BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
				Nested:        true,
				Quotes: []spells.Quote{
					{Open: `r#"`, Close: `"#`, IgnoreEscape: true},
					{Open: `r"`, Close: `"`, IgnoreEscape: true},
					{Open: `"`, Close: `"`},
				},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: "brace",
				Body: "{\n    todo!(\"{{&Name}} lands in {{&Branch}}\")\n}",
			},
			Operators: []string{"==", "!=", "<=", ">=", "&&", "||", "=>", "->", "::", "..", "..=", "+=", "-=", "<<=", ">>="},
			Decisions: &spells.DecisionSyntax{
				Keywords:  []string{"if", "while", "for"},
				Operators: []string{"&&", "||", "=>"},
			},
		},
		IgnoreDirs: []string{"target"},
		Manifests:  goldenRustManifests,
		Ops: map[string]spells.Op{
			"cargo-fetch":  installOp("rust", goldenRustManifests, goldenCargoFetch),
			"cargo-build":  {Command: spells.Command{Bin: "cargo", Args: []string{"build", "--release", "--jobs", "$MAGUS_SLOTS"}}},
			"cargo-clean":  {Command: spells.Command{Bin: "cargo", Args: []string{"clean"}}},
			"cargo-clippy": {Command: spells.Command{Bin: "cargo", Args: []string{"clippy", "--jobs", "$MAGUS_SLOTS", "--", "-D", "warnings"}, Hints: goldenRustupHints}},
			"cargo-fmt": {Command: spells.Command{Bin: "cargo", Args: []string{"fmt", "--", "--check"}, Edits: []string{"**/*.rs"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}}},
			}}},
			"cargo-test": {Command: spells.Command{Bin: "cargo", Args: []string{"test", "--jobs", "$MAGUS_SLOTS", "--", "--test-threads", "$MAGUS_SLOTS"}}},
			"scip":       {Kind: spells.OpKindSymbolIndex, Command: quiet(goldenRustAnalyzer)},
		},
	},
	"toml": {
		Name:               "toml",
		Language:           "toml",
		LanguageExtensions: []string{".toml"},
	},
	"yaml": {
		Name:               "yaml",
		Language:           "yaml",
		LanguageExtensions: []string{".yaml", ".yml"},
	},
	"typescript": {
		Name:  "typescript",
		Needs: []string{"**/*.ts", "**/*.tsx", "**/*.mts", "**/*.cts", "**/*.js", "**/*.jsx", "**/*.mjs", "**/*.cjs", "**/*.json", "tsconfig*.json", "package.json", ".npmrc", "pnpm-workspace.yaml", "pnpm-lock.yaml", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "bun.lockb"},
		// No Provides: tsc's output location is the project's tsconfig outDir, which the spell
		// cannot read, so it claims nothing rather than guessing "dist/**" (see MGS1018).
		Opaque: true,
		Tools: map[string]spells.Tool{
			"node": {Probe: spells.Command{Bin: "node", Args: []string{"--version"}}, Lifecycle: "nodejs"},
			"pnpm": {Probe: spells.Command{Bin: "pnpm", Args: []string{"--version"}},
				Key: spells.VersionKey{UpTo: spells.VersionPatch}},
			"tsc": {Probe: spells.Command{Bin: "pnpm", Args: []string{"exec", "tsc", "--version"}},
				Key: spells.VersionKey{UpTo: spells.VersionPatch}},
			"scip-typescript": {Observe: spells.Command{Bin: "scip-typescript", Args: []string{"--version"}}},
		},
		SymbolIndexer:      &spells.SymbolIndexer{Format: spells.SymbolFormatSCIP, Command: goldenScipTypescript},
		Language:           "typescript",
		LanguageExtensions: []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"},
		Syntax: &spells.Syntax{
			Comments: &spells.CommentSyntax{
				LineComments:  []string{"//"},
				BlockComments: []spells.CommentBlock{{Open: "/*", Close: "*/"}},
				Quotes: []spells.Quote{
					{Open: "`", Close: "`"},
					{Open: `"`, Close: `"`},
					{Open: "'", Close: "'"},
				},
				Directives: []string{"@ts-", "eslint-", "<reference"},
			},
			Stubs: &spells.StubSyntax{
				Kinds: []string{"Function", "Method"}, BodyStyle: "brace",
				Body: "{\n\tthrow new Error(\"unimplemented: {{&Name}} lands in {{&Branch}}\");\n}",
			},
			Operators: []string{"===", "!==", "==", "!=", "<=", ">=", "&&", "||", "??", "??=", "?.", "=>", "++", "--", "**", "...", "+=", "-="},
			Decisions: &spells.DecisionSyntax{
				Keywords:  []string{"if", "for", "while", "case", "catch"},
				Operators: []string{"&&", "||", "??", "??=", "?"},
			},
		},
		IgnoreDirs: []string{"node_modules", ".testcache", ".turbo", ".pnpm-store"},
		Manifests:  goldenTypescriptManifests,
		Ops: map[string]spells.Op{
			"pnpm-install": installOp("typescript", goldenPnpmInstallManifests, goldenPnpmInstall),
			"npm-ci":       installOp("typescript", goldenNpmCiManifests, goldenNpmInstall),
			"biome-check": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "biome", "check", "."}, Hints: goldenPackageManagerHints, Edits: goldenBiomeEdits, Charms: map[string]spells.Charm{
				"rw":  {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--write"}}},
				"gha": {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--reporter=github"}}},
			}}},
			"biome-format": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "biome", "format", "."}, Hints: goldenPackageManagerHints, Edits: goldenBiomeEdits, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "add", Path: "/3", Value: "--write"}}},
			}}},
			"eslint": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "eslint", "."}, Hints: goldenPackageManagerHints, Edits: []string{"**/*.{js,jsx,mjs,cjs,ts,tsx,mts,cts}", "!**/node_modules/**"}, Charms: map[string]spells.Charm{
				"rw":  {Ops: []spells.PatchOp{{Op: "add", Path: "/2", Value: "--fix"}}},
				"gha": {Ops: []spells.PatchOp{{Op: "add", Path: "/2", Value: "--format=unix"}}},
			}}},
			"prettier": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "prettier", "--check", "."}, Hints: goldenPackageManagerHints, Edits: []string{"**/*.{js,jsx,mjs,cjs,ts,tsx,mts,cts,json,jsonc,json5,css,scss,less,html,vue,graphql,md,mdx,yaml,yml}", "!**/node_modules/**"}, Charms: map[string]spells.Charm{
				"rw": {Ops: []spells.PatchOp{{Op: "replace", Path: "/2", Value: "--write"}}},
			}}},
			"tsc":       {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "tsc"}, Hints: goldenPackageManagerHints}},
			"tsc-build": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "tsc", "--build"}}},
			"tsc-clean": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "tsc", "--build", "--clean"}}},
			"vitest": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "vitest", "run", "--maxWorkers=$MAGUS_SLOTS"}, Charms: map[string]spells.Charm{
				"gha": {Ops: []spells.PatchOp{{Op: "add", Path: "/-", Value: "--reporter=github-actions"}}},
			}}},
			"esbuild": {Command: spells.Command{Bin: "pnpm", Args: []string{"exec", "esbuild"}, Hints: goldenPackageManagerHints, SlotsEnv: []string{"GOMAXPROCS"}}},
			"node-test": {Command: spells.Command{Bin: "node",
				Args: []string{"--test-concurrency=$MAGUS_SLOTS", "--enable-source-maps", "--experimental-test-coverage",
					"--test-reporter=spec", "--test-reporter-destination=stdout",
					"--test-reporter=lcov", "--test"},
				DefaultArgs: []string{"--test-reporter-destination=coverage.lcov"},
				Hints:       goldenPackageManagerHints},
				ModeArgs: []string{"--test"}},
			"dev-server": {Kind: "service", Command: goldenDevServerCommand, Service: &spells.Service{
				Command: goldenDevServerCommand,
			}},
			"scip": {Kind: spells.OpKindSymbolIndex, Command: quiet(goldenScipTypescript)},
		},
		Coverage: &spells.Coverage{Format: spells.CoverageFormatLCOV, Profile: "coverage.lcov"},
		ScriptRunners: []spells.Command{
			{Bin: "npm", Args: []string{"run"}}, {Bin: "npm", Args: []string{"run-script"}},
			{Bin: "npm", Args: []string{"test"}}, {Bin: "npm", Args: []string{"t"}},
			{Bin: "npm", Args: []string{"start"}},
			{Bin: "pnpm", Args: []string{"run"}}, {Bin: "pnpm", Args: []string{"test"}},
			{Bin: "pnpm", Args: []string{"start"}},
			{Bin: "yarn", Args: []string{"run"}}, {Bin: "yarn", Args: []string{"test"}},
			{Bin: "yarn", Args: []string{"start"}},
			{Bin: "bun", Args: []string{"run"}},
		},
	},
}

// The opt-in external SCIP indexers, each as its spell declares it and as the op magus
// synthesizes from it.
var (
	goldenScipPython     = spells.Command{Bin: "scip-python", Args: []string{"index", ".", "--output", "$MAGUS_SYMBOL_INDEX"}}
	goldenRustAnalyzer   = spells.Command{Bin: "rust-analyzer", Args: []string{"scip", ".", "--output", "$MAGUS_SYMBOL_INDEX"}}
	goldenScipTypescript = spells.Command{Bin: "scip-typescript", Args: []string{"index", "--infer-tsconfig", "--output", "$MAGUS_SYMBOL_INDEX"}}
)

func quiet(c spells.Command) spells.Command {
	c.Capture, c.Quiet = true, true
	return c
}

// Decode takes the first install command and keeps every manifest for lockfile selection.
func installOp(spell string, manifests []spells.Manifest, first spells.Install) spells.Op {
	return spells.Op{Kind: spells.OpKindInstall, Command: first.Command,
		Install: &spells.InstallSpec{Spell: spell, Manifests: manifests}}
}

var (
	goldenGoInstall = spells.Install{Name: "go-mod-download", Command: spells.Command{Bin: "go", Args: []string{"mod", "download"}, Charms: map[string]spells.Charm{
		"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "get"}, {Op: "replace", Path: "/1", Value: "-u"}, {Op: "add", Path: "/2", Value: "./..."}}},
	}}}
	goldenGoManifests = []spells.Manifest{{Value: "go.mod", LockCandidates: []string{"go.sum"},
		Installs: map[string]spells.Install{"go.sum": goldenGoInstall}}}
	// goldenGoInstallManifests is the op-scoped manifest synthesizeInstall builds: just
	// the one Name's own lock candidate, not every candidate the spell declares.
	goldenGoInstallManifests = []spells.Manifest{{Value: "go.mod", LockCandidates: []string{"go.sum"},
		Installs: map[string]spells.Install{"go.sum": goldenGoInstall}}}

	goldenUVSync = spells.Install{Name: "uv-sync", Command: spells.Command{Bin: "uv", Args: []string{"sync", "--locked"}, Charms: map[string]spells.Charm{
		"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/1", Value: "--upgrade"}}},
	}}, Dir: ".venv"}
	goldenPythonManifests = []spells.Manifest{
		{Value: "pyproject.toml", LockCandidates: []string{"uv.lock", "poetry.lock", "pdm.lock", "Pipfile.lock"},
			Installs: map[string]spells.Install{"uv.lock": goldenUVSync}},
		{Value: "setup.py"},
		{Value: "setup.cfg"},
	}
	goldenPythonInstallManifests = []spells.Manifest{{Value: "pyproject.toml", LockCandidates: []string{"uv.lock"},
		Installs: map[string]spells.Install{"uv.lock": goldenUVSync}}}

	goldenCargoFetch = spells.Install{Name: "cargo-fetch", Command: spells.Command{Bin: "cargo", Args: []string{"fetch", "--locked"}, Charms: map[string]spells.Charm{
		"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "update"}, {Op: "remove", Path: "/1"}}},
	}}}
	goldenRustManifests = []spells.Manifest{{Value: "Cargo.toml", LockCandidates: []string{"Cargo.lock"},
		Installs: map[string]spells.Install{"Cargo.lock": goldenCargoFetch}}}

	goldenPnpmInstall = spells.Install{
		Name: "pnpm-install",
		Command: spells.Command{Bin: "pnpm", Args: []string{"install", "--frozen-lockfile", "--prefer-offline"}, Hints: goldenPackageManagerHints, Charms: map[string]spells.Charm{
			"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "update"}, {Op: "remove", Path: "/2"}, {Op: "remove", Path: "/1"}}},
		}},
		Dir:         "node_modules",
		Relocatable: true,
		Stamps:      []string{"node_modules/.pnpm/lock.yaml", "node_modules/.modules.yaml"},
		Inputs:      []string{".npmrc", "pnpm-workspace.yaml"},
		Tools:       []string{"node", "pnpm"},
	}
	goldenNpmInstall = spells.Install{
		Name: "npm-ci",
		Command: spells.Command{Bin: "npm", Args: []string{"ci", "--prefer-offline"}, Hints: goldenPackageManagerHints, Charms: map[string]spells.Charm{
			"update": {Ops: []spells.PatchOp{{Op: "replace", Path: "/0", Value: "update"}, {Op: "remove", Path: "/1"}}},
		}},
		Dir:    "node_modules",
		Stamps: []string{"node_modules/.package-lock.json"},
		Inputs: []string{".npmrc"},
		Tools:  []string{"node"},
	}
	goldenTypescriptManifests = []spells.Manifest{{
		Value:          "package.json",
		LockCandidates: []string{"pnpm-lock.yaml", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "bun.lockb"},
		Installs: map[string]spells.Install{
			"pnpm-lock.yaml":      goldenPnpmInstall,
			"package-lock.json":   goldenNpmInstall,
			"npm-shrinkwrap.json": goldenNpmInstall,
		},
	}}
	// Each install op sees only its own lockfile candidates.
	goldenPnpmInstallManifests = []spells.Manifest{{Value: "package.json", LockCandidates: []string{"pnpm-lock.yaml"},
		Installs: map[string]spells.Install{"pnpm-lock.yaml": goldenPnpmInstall}}}
	goldenNpmCiManifests = []spells.Manifest{{Value: "package.json", LockCandidates: []string{"package-lock.json", "npm-shrinkwrap.json"},
		Installs: map[string]spells.Install{"package-lock.json": goldenNpmInstall, "npm-shrinkwrap.json": goldenNpmInstall}}}
)

func TestBuiltinsMatchGolden(t *testing.T) {
	got := Builtins()
	require.Len(t, got, len(goldenBuiltins), "registry/golden size mismatch")
	for name, want := range goldenBuiltins {
		g, ok := got[name]
		if !assert.Truef(t, ok, "registry missing built-in %q", name) {
			continue
		}
		// Compiler versions preserve different docs. Strip them from a copy so the shared registry stays intact and nil maps remain nil.
		g.DocOps = nil
		// Sandbox is out of BuiltinsHash too, and the grants are pinned by behavior in
		// TestGoSpellDeclaresTheToolchainsGrants rather than copied here.
		g.Sandbox = nil
		// Scopes is out of BuiltinsHash as well; spells/golang/spell_test.buzz
		// pins the go spell's.
		g.Scopes = nil
		// SlotPolicy is out of BuiltinsHash; TestEveryBuiltinPolicyLoads and each
		// spell_test.buzz pin the policies.
		g.SlotPolicy = nil
		// Encodings each spell's spell_test.buzz pins; a Syntax holding only them compares as none.
		if g.Syntax != nil {
			syn := *g.Syntax
			syn.Encodings = nil
			g.Syntax = &syn
			if syn.Comments == nil && syn.Stubs == nil && syn.Operators == nil && syn.Decisions == nil {
				g.Syntax = nil
			}
		}
		if len(g.Ops) > 0 {
			ops := make(map[string]spells.Op, len(g.Ops))
			for opName, op := range g.Ops {
				op.Doc = ""
				ops[opName] = op
			}
			g.Ops = ops
		}
		assert.Equalf(t, want, g, "built-in %q", name)
	}
}

// testKindSuite assembles a built-in test op's argv in the runner's order: charm
// patches, the defaults unless the caller passes args, the caller's args, then joins.
type testKindSuite struct{ suite.Suite }

func TestTestKinds(t *testing.T) { suite.Run(t, new(testKindSuite)) }

func (s *testKindSuite) argv(spell, op string, charms []string, callerArgs ...string) []string {
	o, ok := Builtins()[spell].Ops[op]
	s.Require().Truef(ok, "%s declares %s", spell, op)
	args, err := spells.ApplyCharms(o.Args, o.Charms, charms)
	s.Require().NoError(err)
	if len(callerArgs) == 0 {
		args = append(args, o.DefaultArgs...)
	}
	return spells.JoinFlags(append(args, callerArgs...), o.Joins, o.Groups)
}

func (s *testKindSuite) TestGoWithNeitherKindIsUnchanged() {
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "./..."}, s.argv("go", "go-test", nil))
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-v", "./..."}, s.argv("go", "go-test", []string{"debug"}))
}

func (s *testKindSuite) TestGoOneKind() {
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags", "integration", "./..."}, s.argv("go", "go-test", []string{"integration"}))
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags", "e2e", "./..."}, s.argv("go", "go-test", []string{"e2e"}))
}

func (s *testKindSuite) TestGoBothKindsGiveOneTagsList() {
	want := []string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags", "e2e,integration", "./..."}
	s.Equal(want, s.argv("go", "go-test", []string{"integration", "e2e"}))
	s.Equal(want, s.argv("go", "go-test", []string{"e2e", "integration"}), "activation order does not matter")
}

func (s *testKindSuite) TestGoKeepsTheCallersTags() {
	got := s.argv("go", "go-test", []string{"integration"}, "-race", "-tags", "liblzma,libzstd", "./internal/compress/")
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags", "integration,liblzma,libzstd", "-race", "./internal/compress/"}, got)
	got = s.argv("go", "go-test", nil, "-tags=liblzma", "./x/")
	s.Equal([]string{"test", "-trimpath", "-p=$MAGUS_SLOTS", "-tags=liblzma", "./x/"}, got, "a caller's tags alone pass as given")
}

func (s *testKindSuite) TestPytestDeselectsBothKindsByDefault() {
	s.Equal([]string{"run", "pytest", "-m", "(not integration) and (not e2e)"}, s.argv("python", "pytest", nil))
}

func (s *testKindSuite) TestPytestIncludesEachActiveKind() {
	s.Equal([]string{"run", "pytest", "-m", "not e2e"}, s.argv("python", "pytest", []string{"integration"}))
	s.Equal([]string{"run", "pytest", "-m", "not integration"}, s.argv("python", "pytest", []string{"e2e"}))
	s.Equal([]string{"run", "pytest"}, s.argv("python", "pytest", []string{"integration", "e2e"}))
	s.Equal([]string{"run", "pytest", "-v"}, s.argv("python", "pytest", []string{"debug", "e2e", "integration"}))
}

func (s *testKindSuite) TestPytestKeepsACallersExpression() {
	s.Equal([]string{"run", "pytest", "-m", "(not integration) and (not e2e) and (a or b)"},
		s.argv("python", "pytest", nil, "-m", "a or b"))
	s.Equal([]string{"run", "pytest", "-m", "(not e2e) and (a or b)"},
		s.argv("python", "pytest", []string{"integration"}, "-m", "a or b"))
}

func (s *testKindSuite) TestKindsRaiseNoConflict() {
	for _, op := range []struct{ spell, name string }{{"go", "go-test"}, {"python", "pytest"}} {
		o := Builtins()[op.spell].Ops[op.name]
		got, err := spells.CharmConflicts(o.Args, o.Charms, []string{"debug", "integration", "e2e"})
		s.Require().NoError(err)
		s.Emptyf(got, "%s", op.name)
	}
}
