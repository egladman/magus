package bindings

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

// noopTargets builds a targets map whose callables are never expected to run, so a
// test that only exercises name-matching/resolution can supply a target set without
// caring about dispatch. A nil callable is a valid registered target: runBuzzDependencies
// treats it as a no-op (see the `fn == nil` branch), which mirrors targets that exist
// in the graph but have no runnable body.
func noopTargets(names ...string) map[string]vm.Callable {
	m := make(map[string]vm.Callable, len(names))
	for _, n := range names {
		m[n] = nil
	}
	return m
}

// noop is a Buzz callable that does nothing; handy for building function VALUES
// (vm.DirectValue) to feed magus.needs in resolution tests.
func noop(context.Context, []vm.Value) (vm.Value, error) { return vm.Null, nil }

// requireDirect asserts that a namespace exposes name as a DirectValue and returns it.
// A missing key or a non-callable entry is a wiring regression. Direct invocation of
// the returned callable is not possible from outside package vm (the *directObj
// accessor is unexported, and Session.CallValue discards a DirectValue's pushed result
// because no frame is created); value-returning builtins are exercised end to end
// through the interpreter instead.
func requireDirect(t *testing.T, obj vm.Value, name string) vm.Value {
	t.Helper()
	fn, ok := obj.MapGet(name)
	require.Truef(t, ok, "namespace missing %q", name)
	require.Truef(t, fn.IsDirect(), "%q is not a DirectValue", name)
	return fn
}

// callVoidDirect invokes a DirectValue whose result is Null (or an error) through a
// Session, the same CallValue path host code uses. It suits side-effecting builtins
// like magus.cache.remote where the return is Null and the error is what matters; a
// DirectValue that yields a non-Null value cannot be read back this way (see
// requireDirect) and is covered end to end instead.
//
// One session per test, not per call: CallValue makes fn and its arguments the
// session's, and a test calls the same DirectValue with the same handle twice.
func callVoidDirect(t *testing.T, fn vm.Value, args ...vm.Value) error {
	t.Helper()
	sess := callSession(t)
	// A test calls one DirectValue or handle twice, and only its Go local names it between calls.
	sess.Pin(fn)
	for _, arg := range args {
		sess.Pin(arg)
	}
	_, err := sess.CallValue(testContext(), fn, args)
	return err
}

var (
	callSessionsMu sync.Mutex
	callSessions   = map[*testing.T]*buzz.Session{}
)

// callSession returns t's session for callVoidDirect, made on first use and closed
// when t ends.
func callSession(t *testing.T) *buzz.Session {
	t.Helper()
	callSessionsMu.Lock()
	defer callSessionsMu.Unlock()
	if sess, ok := callSessions[t]; ok {
		return sess
	}
	sess := buzz.NewSession(context.Background(), buzz.WithEmbedded())
	callSessions[t] = sess
	t.Cleanup(func() {
		callSessionsMu.Lock()
		delete(callSessions, t)
		callSessionsMu.Unlock()
		_ = sess.Close()
	})
	return sess
}

func TestMatchBuzzTargets(t *testing.T) {
	targets := noopTargets("go-build", "go-test", "rust-build", "lint")

	tests := []struct {
		name     string
		patterns []string
		want     []string
	}{
		// Suffix shorthand: "build" is treated as ".*-build", matching the two
		// "-build" targets, sorted, and not the bare "lint".
		{"suffix shorthand", []string{"build"}, []string{"go-build", "rust-build"}},
		// A glob with "*" is anchored and translated: "go-*" matches only the go targets.
		{"glob star prefix", []string{"go-*"}, []string{"go-build", "go-test"}},
		// A target matched by two patterns is returned once (seen-set dedup).
		{"overlapping patterns dedup", []string{"build", "*-build"}, []string{"go-build", "rust-build"}},
		// No match yields nil, not an empty non-nil slice the caller must special-case.
		{"no match", []string{"python-*"}, nil},
		// The full wildcard matches every registered target, sorted.
		{"match all", []string{"*"}, []string{"go-build", "go-test", "lint", "rust-build"}},
		// Negation subtracts from the union of the includes.
		{"negate one name", []string{"*-build", "!go-build"}, []string{"rust-build"}},
		// Order independent: the exclusion is a property of the list, not a step.
		{"negate before include", []string{"!go-build", "*-build"}, []string{"rust-build"}},
		// A negation may be a glob, so a whole sub-family can be dropped.
		{"negate a glob", []string{"*", "!go-*"}, []string{"lint", "rust-build"}},
		// A negation is exact, never suffix shorthand: "!build" must NOT read as
		// "^.*-build$" here, or this would subtract both -build targets.
		{"negate bare name is exact", []string{"*-build", "!build"}, []string{"go-build", "rust-build"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := matchBuzzTargets(targets, tt.patterns)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}

	// Nothing to subtract from is refused, never read as "everything else" or as nothing.
	_, err := matchBuzzTargets(targets, []string{"!go-build"})
	require.EqualError(t, err, `negation "!go-build" has no pattern to narrow`)
}

// TestResolveTargetFun pins how magus.needs maps a passed function value to its
// canonical target key: the declared name is normalized like the run path, existence
// is checked against the target set, and (when an export registry is available) the
// value must BE the exported function, so a local helper sharing a target's name can't
// stand in for it.
func TestResolveTargetFun(t *testing.T) {
	t.Run("named exported target resolves and normalizes", func(t *testing.T) {
		// A camelCase-named handle normalizes to the kebab-registered key, matching
		// the CLI's many-spellings forgiveness.
		fn := vm.DirectValue("goBuild", noop)
		targets := noopTargets("go-build")
		exports := map[string]vm.Value{"go-build": fn}
		got, err := resolveTargetFun(targets, exports, fn)
		require.NoError(t, err)
		assert.Equal(t, "go-build", got)
	})

	t.Run("anonymous function is rejected", func(t *testing.T) {
		for _, name := range []string{"", "<fun>"} {
			_, err := resolveTargetFun(noopTargets("go-build"), nil, vm.DirectValue(name, noop))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "anonymous function is not a target")
		}
	})

	t.Run("a named non-target function is rejected", func(t *testing.T) {
		_, err := resolveTargetFun(noopTargets("go-build"), nil, vm.DirectValue("nope", noop))
		require.Error(t, err)
		assert.Contains(t, err.Error(), `function "nope" does not name an exported target`)
	})

	t.Run("a function matching a target name but not its value is rejected", func(t *testing.T) {
		// The identity guard: a local helper named like a target must not silently
		// stand in for the exported target function.
		exported := vm.DirectValue("go-build", noop)
		impostor := vm.DirectValue("go-build", noop)
		exports := map[string]vm.Value{"go-build": exported}
		_, err := resolveTargetFun(noopTargets("go-build"), exports, impostor)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is not the exported target function")
	})

	t.Run("nil exports skips the identity check (REPL)", func(t *testing.T) {
		// The REPL has no export-discovery pass, so identity can't be verified; a
		// name match against the target set is enough.
		fn := vm.DirectValue("go-build", noop)
		got, err := resolveTargetFun(noopTargets("go-build"), nil, fn)
		require.NoError(t, err)
		assert.Equal(t, "go-build", got)
	})
}

// TestExternalHandles pins the cross-project handle registry: a handle is recovered
// by value identity (via the new vm.Value.Equal), and an unregistered value misses.
func TestExternalHandles(t *testing.T) {
	ext := &externalHandles{}
	handle := vm.DirectValue("../b.build", noop)
	dep := externalTarget{Project: "../b", Target: "build"}
	ext.register(handle, dep)

	got, ok := ext.lookup(handle)
	require.True(t, ok, "the registered handle must be recovered")
	assert.Equal(t, dep, got)

	_, ok = ext.lookup(vm.DirectValue("../b.build", noop))
	assert.False(t, ok, "a distinct value with the same name must not match (identity, not name)")
}

func TestBuildBuzzNeeds(t *testing.T) {
	t.Run("an exported target function resolves and dispatches", func(t *testing.T) {
		var runs atomic.Int32
		record := func(context.Context, []vm.Value) (vm.Value, error) { runs.Add(1); return vm.Null, nil }
		buildFunction := vm.DirectValue("go-build", record)
		targets := map[string]vm.Callable{"go-build": record}
		exports := map[string]vm.Value{"go-build": buildFunction}
		needs := buildBuzzNeeds(targets, exports, &externalHandles{})

		v, err := needs(context.Background(), []vm.Value{buildFunction})
		require.NoError(t, err)
		require.Equal(t, vm.Null, v)
		assert.Equal(t, int32(1), runs.Load())
	})

	t.Run("a string argument is rejected", func(t *testing.T) {
		needs := buildBuzzNeeds(noopTargets("go-build"), nil, &externalHandles{})
		_, err := needs(context.Background(), []vm.Value{vm.StringValue("go-build")})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must be a target function")
		assert.Contains(t, err.Error(), "ctx.glob(...)")
	})

	t.Run("an anonymous function is rejected", func(t *testing.T) {
		needs := buildBuzzNeeds(noopTargets("go-build"), nil, &externalHandles{})
		_, err := needs(context.Background(), []vm.Value{vm.DirectValue("", noop)})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "anonymous function is not a target")
	})

	t.Run("a named non-target function is rejected", func(t *testing.T) {
		needs := buildBuzzNeeds(noopTargets("go-build"), nil, &externalHandles{})
		_, err := needs(context.Background(), []vm.Value{vm.DirectValue("nope", noop)})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not name an exported target")
	})

	t.Run("a cross-project handle is dispatched separately and no-ops without a coordinator", func(t *testing.T) {
		// dispatchBuzzExternal no-ops when there is no CrossDispatch/Source/Workspace
		// in ctx (the describe/parse path), so magus.needs of a cross handle succeeds
		// without touching the same-project target set.
		ext := &externalHandles{}
		handle := vm.DirectValue("../b.build", noop)
		ext.register(handle, externalTarget{Project: "../b", Target: "build"})
		needs := buildBuzzNeeds(noopTargets("go-build"), nil, ext)

		v, err := needs(context.Background(), []vm.Value{handle})
		require.NoError(t, err)
		require.Equal(t, vm.Null, v)
	})
}

func TestBuildBuzzGlob(t *testing.T) {
	// mkTargets builds a matching targets map plus the parallel exports map of handle
	// values glob returns, both keyed by the same target names.
	mkTargets := func(names ...string) (map[string]vm.Callable, map[string]vm.Value) {
		targets := map[string]vm.Callable{}
		exports := map[string]vm.Value{}
		for _, n := range names {
			targets[n] = noop
			exports[n] = vm.DirectValue(n, noop)
		}
		return targets, exports
	}
	handleNames := func(v vm.Value) []string {
		var out []string
		for _, h := range v.ListItems() {
			out = append(out, h.FunName())
		}
		return out
	}

	t.Run("resolves patterns to the matching target handles", func(t *testing.T) {
		targets, exports := mkTargets("go-build", "go-test", "lint")
		v, err := buildBuzzGlob(targets, exports)(context.Background(), []vm.Value{vm.StringValue("go-*")})
		require.NoError(t, err)
		require.True(t, v.IsList())
		// matchBuzzTargets sorts, so the handles come back in target-name order.
		assert.Equal(t, []string{"go-build", "go-test"}, handleNames(v), "go-* matches go-build and go-test, not lint")
	})

	t.Run("a non-string argument is rejected", func(t *testing.T) {
		targets, exports := mkTargets("go-build")
		_, err := buildBuzzGlob(targets, exports)(context.Background(), []vm.Value{vm.IntValue(7)})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must be a glob pattern string")
	})

	t.Run("zero arguments is an error", func(t *testing.T) {
		targets, exports := mkTargets("go-build")
		_, err := buildBuzzGlob(targets, exports)(context.Background(), nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "at least one glob pattern")
	})

	t.Run("needs flattens a glob list and dispatches each match", func(t *testing.T) {
		var runs atomic.Int32
		record := func(context.Context, []vm.Value) (vm.Value, error) { runs.Add(1); return vm.Null, nil }
		targets := map[string]vm.Callable{"go-build": record, "go-test": record, "lint": record}
		exports := map[string]vm.Value{"go-build": vm.DirectValue("go-build", record), "go-test": vm.DirectValue("go-test", record), "lint": vm.DirectValue("lint", record)}
		globbed, err := buildBuzzGlob(targets, exports)(context.Background(), []vm.Value{vm.StringValue("go-*")})
		require.NoError(t, err)

		needs := buildBuzzNeeds(targets, exports, &externalHandles{})
		v, err := needs(context.Background(), []vm.Value{globbed})
		require.NoError(t, err)
		require.Equal(t, vm.Null, v)
		assert.Equal(t, int32(2), runs.Load(), "needs(glob(go-*)) dispatches go-build and go-test, not lint")
	})
}

// An empty glob used to come back as an empty list, so ctx.needs(ctx.glob(...)) passed
// having run nothing: the shape of a target that wanted a fresh symbol index and never got
// one.
func TestGlobMatchingNothingRaises(t *testing.T) {
	targets := map[string]vm.Callable{"go-build": noop, "scip-only": noop}
	exports := map[string]vm.Value{"go-build": vm.DirectValue("go_build", noop)}
	glob := buildBuzzGlob(targets, exports)

	t.Run("names every pattern", func(t *testing.T) {
		_, err := glob(context.Background(), []vm.Value{vm.StringValue("python-*"), vm.StringValue("*-lint")})
		require.Error(t, err)
		assert.Contains(t, err.Error(), `ctx.glob: "python-*", "*-lint" matches no exported target`)
	})

	t.Run("a match with no exported handle is still nothing", func(t *testing.T) {
		_, err := glob(context.Background(), []vm.Value{vm.StringValue("scip-*")})
		require.Error(t, err, "scip-only is matched by name but carries no handle to need")
		assert.Contains(t, err.Error(), `"scip-*" matches no exported target`)
	})

	t.Run("a bare target name points at passing the function", func(t *testing.T) {
		_, err := glob(context.Background(), []vm.Value{vm.StringValue("go-build")})
		require.Error(t, err)
		assert.Contains(t, err.Error(), `never "go-build" itself`)
		assert.Contains(t, err.Error(), "ctx.needs(go_build)")
	})
}

func TestNeedsNamingNoTargetRaises(t *testing.T) {
	needs := buildBuzzNeeds(noopTargets("go-build"), nil, &externalHandles{})
	for name, args := range map[string][]vm.Value{
		"no argument":   nil,
		"an empty list": {vm.ListValue(nil)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := needs(context.Background(), args)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "ctx.needs: names no target")
		})
	}
}

// A dependency's failure reads the same whether ctx.needs ran it inline or parked the
// body for the driver: the ctx.needs marker is how the reporter tells a dependent
// restating that failure from a target failing on its own.
func TestNeedsMarksADependencyFailureParkedOrInline(t *testing.T) {
	failing := func(context.Context, []vm.Value) (vm.Value, error) { return vm.Null, targetFailure{} }
	targets := map[string]vm.Callable{"types-generate": failing}
	handle := vm.DirectValue("types_generate", failing)
	needs := buildBuzzNeeds(targets, map[string]vm.Value{"types-generate": handle}, &externalHandles{})

	_, inline := needs(context.Background(), []vm.Value{handle})
	require.Error(t, inline)

	ctx := types.WithDependencyWait(context.Background())
	_, suspended := needs(ctx, []vm.Value{handle})
	require.Error(t, suspended, "the body parks")
	did, parked := types.DependencyWaitFromContext(ctx).Do(ctx)
	require.True(t, did)
	require.Error(t, parked)

	assert.True(t, strings.HasPrefix(inline.Error(), "ctx.needs: types-generate: "), inline.Error())
	assert.Equal(t, inline.Error(), parked.Error())
}

func TestBuildCache(t *testing.T) {
	t.Run("valid spell handle records the remote backend", func(t *testing.T) {
		parsed, err := parseChoices(t, context.Background(), `magus\cache.remote({"name": "aws-s3"});`)
		require.NoError(t, err)
		assert.Equal(t, "aws-s3", parsed.Choices.RemoteBackend)
	})

	t.Run("no evaluation record in context is refused", func(t *testing.T) {
		cache := buildCache(context.Background(), nil)
		handle := vm.NewMap()
		handle.MapSet("name", vm.StringValue("aws-s3"))
		err := callVoidDirect(t, requireDirect(t, cache, "remote"), handle)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "is a magusfile declaration")
	})

	t.Run("non-map argument is rejected", func(t *testing.T) {
		cache := buildCache(context.Background(), nil)
		err := callVoidDirect(t, requireDirect(t, cache, "remote"), vm.StringValue("aws-s3"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "imported spell handle")
	})

	t.Run("map without a name is rejected", func(t *testing.T) {
		cache := buildCache(context.Background(), nil)
		err := callVoidDirect(t, requireDirect(t, cache, "remote"), vm.NewMap())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no name")
	})
}

func TestRunBuzzDependencies(t *testing.T) {
	t.Run("empty names is a no-op", func(t *testing.T) {
		require.NoError(t, runBuzzDependencies(context.Background(), nil, nil, nil))
	})

	t.Run("inline path runs each named target once, deduped", func(t *testing.T) {
		// With no Source/pool in ctx, runBuzzDependencies takes the inline sequential
		// branch and calls each target's callable directly. A name listed twice must
		// run once (dedupStrings).
		var buildRuns, testRuns atomic.Int32
		targets := map[string]vm.Callable{
			"go-build": func(context.Context, []vm.Value) (vm.Value, error) {
				buildRuns.Add(1)
				return vm.Null, nil
			},
			"go-test": func(context.Context, []vm.Value) (vm.Value, error) {
				testRuns.Add(1)
				return vm.Null, nil
			},
		}
		err := runBuzzDependencies(context.Background(), targets, []string{"go-build", "go-test", "go-build"}, nil)
		require.NoError(t, err)
		assert.Equal(t, int32(1), buildRuns.Load())
		assert.Equal(t, int32(1), testRuns.Load())
	})

	t.Run("nil callable is a registered no-op target", func(t *testing.T) {
		require.NoError(t, runBuzzDependencies(context.Background(), noopTargets("go-build"), []string{"go-build"}, nil))
	})

	t.Run("unknown target is an error", func(t *testing.T) {
		err := runBuzzDependencies(context.Background(), noopTargets("go-build"), []string{"missing"}, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `unknown target "missing"`)
	})

	t.Run("target error is wrapped with its name", func(t *testing.T) {
		targets := map[string]vm.Callable{
			"go-build": func(context.Context, []vm.Value) (vm.Value, error) {
				return vm.Null, targetFailure{}
			},
		}
		err := runBuzzDependencies(context.Background(), targets, []string{"go-build"}, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "go-build: ")
	})
}

// policyWS is a WorkspaceRepository that answers Root() and Get() for one project, so a
// test can put a per-target policy where the dependency runner reads it. Everything else
// is the embedded nil interface, so a reader this double has not thought about panics
// rather than getting a plausible zero value.
//
// Get is keyed by workspace-relative path exactly as types.Workspace.Projects is, so a
// root project answers to "." and nothing else: that key is what the lookup under test
// builds, and a double that answered any path would hide getting it wrong.
type policyWS struct {
	types.WorkspaceRepository
	root string
	proj *types.Project
}

func (w policyWS) Root() string { return w.root }

func (w policyWS) Get(path string) *types.Project {
	if path == w.proj.Path {
		return w.proj
	}
	return nil
}

// An advisory member reports and does not fail the composite that needed it, which is
// the whole point of the policy: the gate stops paying for a verdict it was never going
// to act on. Only ctx.needs reaches this path, so `magus run <target>` still fails.
func TestRunBuzzDependenciesAdvisory(t *testing.T) {
	failing := func(context.Context, []vm.Value) (vm.Value, error) { return vm.Null, targetFailure{} }
	targets := map[string]vm.Callable{"coverage-badge": failing, "lint": failing}
	const reason = "renders from a hand-refreshed per-platform record"

	ctxWith := func(pol map[string]types.Target) context.Context {
		dir := t.TempDir()
		ws := policyWS{root: dir, proj: &types.Project{Path: ".", Dir: dir, TargetPolicies: pol}}
		return interp.WithSource(types.WithWorkspace(context.Background(), ws), &interp.Source{Dir: dir})
	}
	advisory := map[string]types.Target{"coverage-badge": {Advisory: true, AdvisoryReason: reason}}

	t.Run("a failing advisory member does not fail the composite", func(t *testing.T) {
		require.NoError(t, runBuzzDependencies(ctxWith(advisory), targets, []string{"coverage-badge"}, nil))
	})

	t.Run("the failure is reported with its reason", func(t *testing.T) {
		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
		t.Cleanup(func() { slog.SetDefault(prev) })

		require.NoError(t, runBuzzDependencies(ctxWith(advisory), targets, []string{"coverage-badge"}, nil))
		assert.Equal(t, 1, strings.Count(buf.String(), "advisory"),
			"an orchestrator reading the gate must meet the target once")
		assert.Contains(t, buf.String(), "coverage-badge")
		assert.Contains(t, buf.String(), reason)
	})

	t.Run("a gating member beside it still fails the composite", func(t *testing.T) {
		err := runBuzzDependencies(ctxWith(advisory), targets, []string{"coverage-badge", "lint"}, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "lint: ")
	})

	t.Run("without the policy the member gates", func(t *testing.T) {
		err := runBuzzDependencies(ctxWith(nil), targets, []string{"coverage-badge"}, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "coverage-badge: ")
	})
}

// TestDispatchBuzzExternalNoCoordinator asserts the graph-only fall-through: with an
// empty context there is no coordinator, source, or workspace, so a cross-project
// dispatch is a silent no-op (the describe/parse path keeps the handle graph-only).
func TestDispatchBuzzExternalNoCoordinator(t *testing.T) {
	err := dispatchBuzzExternal(context.Background(), externalTarget{Project: "../other", Target: "build"})
	require.NoError(t, err)
}

// targetFailure is a sentinel error used to prove runBuzzDependencies wraps a target failure
// with the target name.
type targetFailure struct{}

func (targetFailure) Error() string { return "boom" }

// callSecret invokes one function on magus\secret through the same
// Session CallValue path host code uses, returning the error.
//
// It discards the value deliberately: a DirectValue's non-Null result cannot be read back
// this way (see callVoidDirect). For read() that costs nothing, because the assertion
// worth making is a SIDE EFFECT (reading registers the value for redaction) which
// Resolver.Redact observes directly.
func callSecret(t *testing.T, secretObj vm.Value, name string, args ...vm.Value) error {
	t.Helper()
	return callVoidDirect(t, requireDirect(t, secretObj, name), args...)
}

func TestSecretProviderRecordsSpellHandle(t *testing.T) {
	p := testkit.NewSecretProvider(map[string]string{"op://vault/token": "op-token-value"})
	r := testkit.EnvResolver(t, secrets.WithOpener(p.Opener()))

	// The same evaluation's read goes through the selected provider.
	parsed, err := parseChoices(t, secrets.WithResolver(context.Background(), r),
		`import "std";
magus\secret.provider({"name": "onepassword"});
try {
    _ = magus\secret.read("op://vault/token");
} catch (e: any) {
    std\print("read failed: {e}");
}`)

	require.NoError(t, err)
	assert.Equal(t, "onepassword", parsed.Choices.SecretProvider, "the selection is returned for the workspace's later runs")
	assert.Empty(t, r.ProviderName(), "the run's resolver is derived from, never changed")
	assert.Equal(t, 1, p.Fetches("op://vault/token"))
	red, err := r.RedactString("tok=op-token-value")
	require.NoError(t, err)
	assert.Equal(t, "tok=***", red)
}

// parseChoices evaluates a magusfile whose top level is body through [interp.Parse], the
// path a workspace load takes, and returns what it chose.
func parseChoices(t *testing.T, ctx context.Context, body string) (interp.Parsed, error) {
	t.Helper()
	dir := t.TempDir()
	writeMagusfile(t, dir, fmt.Sprintf("import \"magus\";\n%s\n", body))
	srcs, err := interp.FindAll(dir)
	require.NoError(t, err)
	return interp.Parse(ctx, srcs[0])
}

func TestSecretProviderRejectsNonHandles(t *testing.T) {
	ctx := testkit.WithEnvResolver(context.Background())

	// Typed as any, so the value reaches the binding rather than the type checker.
	_, err := parseChoices(t, ctx, `final handle: any = "onepassword";
magus\secret.provider(handle);`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected an imported spell handle")

	// A map with no name is a map, not a spell handle: catching it here beats a lookup
	// failure later with nothing to point at.
	parsed, err := parseChoices(t, ctx, `import "std";
try {
    magus\secret.provider({});
} catch (e: any) {
    std\print("refused: {e}");
}`)
	require.NoError(t, err)
	assert.Empty(t, parsed.Choices.SecretProvider, "a rejected handle must not be recorded")
	_, err = parseChoices(t, ctx, `magus\secret.provider({});`)
	require.ErrorContains(t, err, "not a spell handle")
}

func TestSecretProviderOutsideAnEvaluationIsRefused(t *testing.T) {
	secretObj := buildSecret(testkit.WithEnvResolver(context.Background()), nil)
	handle := vm.NewMap()
	handle.MapSet("name", vm.StringValue("onepassword"))
	err := callSecret(t, secretObj, "provider", handle)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a magusfile declaration")
}

func TestSecretReadResolvesThroughTheBuiltinEnvProvider(t *testing.T) {
	r := testkit.EnvResolver(t)
	t.Setenv("MAGUS_TEST_NS_TOKEN", "ns-token-value")
	secretObj := buildSecret(secrets.WithResolver(context.Background(), r), nil)

	require.NoError(t, callSecret(t, secretObj, "read", vm.StringValue("MAGUS_TEST_NS_TOKEN")))

	// Reading through the namespace is what registers the value, so redaction is live
	// from this point on. That the read happened at all is what this masking proves.
	red, err := r.RedactString("tok=ns-token-value")
	require.NoError(t, err)
	assert.Equal(t, "tok=***", red)
}

func TestSecretReadRejectsEmptyReference(t *testing.T) {
	secretObj := buildSecret(testkit.WithEnvResolver(context.Background()), nil)

	require.ErrorContains(t, callSecret(t, secretObj, "read"), "non-empty reference string")
	require.ErrorContains(t, callSecret(t, secretObj, "read", vm.StringValue("")), "non-empty reference string")
}

func TestSecretReadSurfacesAnUnsetVariableByName(t *testing.T) {
	secretObj := buildSecret(testkit.WithEnvResolver(context.Background()), nil)

	err := callSecret(t, secretObj, "read", vm.StringValue("MAGUS_TEST_NS_ABSENT"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "MAGUS_TEST_NS_ABSENT",
		"the error must name the variable, so the fix is obvious without reading the magusfile")
}

// eventRecorder captures the journal records emitted during a test.
type eventRecorder struct {
	mu      sync.Mutex
	records []journal.Record
}

func (h *eventRecorder) Handle(_ context.Context, r journal.Record) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r)
}

// TestSecretReadIsAudited pins that reading a credential lands in the
// invocation journal. A secret read is the moment a build reaches for
// something privileged, which is the question an audit answers. The record
// carries the reference and the provider, never the value; Emit redacts as a
// backstop, so this asserts the value is absent on both counts.
func TestSecretReadIsAudited(t *testing.T) {
	rec := &eventRecorder{}
	t.Setenv("MAGUS_TEST_AUDIT_TOKEN", "ghp_audit_me_never")

	ctx := testkit.WithEnvResolver(context.Background())
	ctx = recorder.WithSinks(ctx, rec.Handle)
	ctx = recorder.WithStep(ctx, "demo", "publish")

	secretObj := buildSecret(ctx, nil)
	// Called with the run ctx rather than through callSecret, which uses
	// context.Background(): the audit event needs the step and the journal logger, and
	// in production both ride the ctx the VM hands a host call (the same ctx spawn.Exec
	// reads its step from).
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	defer sess.Close()
	_, err := sess.CallValue(ctx, requireDirect(t, secretObj, "read"), []vm.Value{vm.StringValue("MAGUS_TEST_AUDIT_TOKEN")})
	require.NoError(t, err)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	var found *journal.Secret
	for _, r := range rec.records {
		if b, ok := r.Secret(); ok {
			found = &b
		}
	}
	require.NotNil(t, found, "a secret read must be recorded in the journal")
	// Emit stamps the clock and the invocation, and the text is checked by substring below.
	assert.Equal(t, journal.Secret{Project: "demo", Target: "publish", Text: found.Text}, *found)
	assert.Contains(t, found.Text, "MAGUS_TEST_AUDIT_TOKEN", "the reference is the auditable fact")
	assert.Contains(t, found.Text, "built-in environment provider", "so is which backend served it")
	assert.NotContains(t, found.Text, "ghp_audit_me_never", "the VALUE must never be recorded")
}

// TestSecretGrantArgRejectsNoArguments pins the argument-count guard. Building the
// map view before checking len(args) panicked with index out of range on a
// no-argument call, so the friendly error below was unreachable for the one caller
// shape most likely to hit it.
func TestSecretGrantArgRejectsNoArguments(t *testing.T) {
	for _, method := range []string{"grant", "endpoint"} {
		t.Run(method, func(t *testing.T) {
			require.NotPanics(t, func() {
				_, err := secretGrantArg(method, nil)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "expected an object")
			})
		})
	}
}

// SecretGrantSuite pins MGS1027 onto a refused grant: a grant decides where a credential
// may go, so a malformed one gets a code a magusfile can branch on, not a bare string.
type SecretGrantSuite struct{ suite.Suite }

func TestSecretGrantSuite(t *testing.T) { suite.Run(t, new(SecretGrantSuite)) }

func (s *SecretGrantSuite) TestARefusedGrantCarriesMGS1027() {
	grant := vm.NewMap()
	grant.MapSet("ref", vm.StringValue("TOKEN"))
	grant.MapSet("host", vm.StringValue("*.example.com"))
	grant.MapSet("header", vm.StringValue("Authorization"))

	_, err := secretGrantArg("endpoint", []vm.Value{grant})
	var d *types.DiagnosticError
	s.Require().ErrorAs(err, &d)
	s.Equal(types.SecretGrantInvalid, d.Code)
	s.Contains(err.Error(), "wildcard", "the module's reason survives the mapping")
	var ge *secrets.GrantError
	s.Require().ErrorAs(err, &ge, "the module's typed error stays in the chain")
}

func (s *SecretGrantSuite) TestAnEndpointOutsideARunIsRefusedByName() {
	grant := vm.NewMap()
	grant.MapSet("ref", vm.StringValue("TOKEN"))
	grant.MapSet("host", vm.StringValue("api.example.com"))
	grant.MapSet("header", vm.StringValue("Authorization"))
	secretObj := buildSecret(testkit.WithEnvResolver(context.Background()), nil)

	err := callVoidDirect(s.T(), requireDirect(s.T(), secretObj, "endpoint"), grant)
	s.Require().ErrorContains(err, "belongs to a run")
}

// magus\review.provider is the fourth provider namespace, wired exactly as the other three:
// a magusfile names WHERE its changes are discussed, and everything a review actually does is
// a reserved name on the spell rather than a member here.
func TestReviewProviderTakesASpellHandle(t *testing.T) {
	t.Cleanup(func() { SetReviewProvider("") })
	review := buildReview(t.Context(), nil)

	handle := vm.NewMap()
	handle.MapSet("name", vm.StringValue("github"))
	require.NoError(t, callVoidDirect(t, requireDirect(t, review, "provider"), handle))
	assert.Equal(t, "github", ReviewProvider())

	// A bare string is the mistake worth naming: it looks like it should work, and accepting
	// it would select a provider that never resolves to a spell.
	assert.Error(t, callVoidDirect(t, requireDirect(t, review, "provider"), vm.StringValue("github")))
	// A map that is not a spell handle carries no name to select by.
	assert.Error(t, callVoidDirect(t, requireDirect(t, review, "provider"), vm.NewMap()))
}

// No provider is the ORDINARY state, not a failure: a workspace that never wires one reviews
// locally and publishes nowhere. Callers branch on this, so it must be distinguishable from a
// provider that was selected and then failed.
func TestNoReviewProviderIsEmptyRatherThanAnError(t *testing.T) {
	t.Cleanup(func() { SetReviewProvider("") })
	SetReviewProvider("")
	assert.Equal(t, "", ReviewProvider())
}

// TestMagusExternsAreBound holds the two halves of an Extern member together.
//
// An Extern is DECLARED in std/magus.go and BOUND here, by buildMagus. Nothing
// else connects them: the declaration generates no trampoline, so the compiler
// cannot notice when one side moves. Both directions are failures, and they fail
// differently:
//
//   - Declared but not bound: the checker says the member exists, so a call to it
//     type-checks and then finds null at run time, `buzz: null is not callable`,
//     the exact class of bug the declarations were added to prevent, reintroduced
//     from the other side.
//   - Bound but not declared: the member is invisible to the checker, so a typo
//     near it reads as an unknown member (BZZ1007) while the real member gets no
//     signature at all.
//
// MagusModuleKeys reports what the bindings actually register, so it is the
// authority here rather than a list repeated in this file.
func TestMagusExternsAreBound(t *testing.T) {
	keys, err := MagusModuleKeys()
	require.NoError(t, err)
	bound := map[string]bool{}
	for _, k := range keys {
		bound[k] = true
	}

	declared := map[string]bool{}
	for _, m := range std.All() {
		if m.Name != "magus" {
			continue
		}
		for _, meth := range m.Methods {
			if meth.Extern == nil {
				continue
			}
			key := std.CamelCase(meth.Name)
			if meth.BuzzName != "" {
				key = meth.BuzzName
			}
			declared[key] = true
			assert.Truef(t, bound[key],
				"magus\\%s is declared Extern in std/magus.go but nothing binds it in buildMagus;\n"+
					"a call to it type-checks and then fails at run time with 'null is not callable'", key)
		}
	}
	assert.NotEmpty(t, declared, "no Extern members found; this test would pass vacuously")
}

// TestMagusNamespacesAreBound is the same contract one level down, for the provider
// namespaces std declares as objects with static extern methods.
//
// Both halves matter. A declared member nothing binds type-checks and then finds null
// at run time; a bound member nothing declares is invisible, so a typo beside it
// cannot be distinguished from a member that does not exist, which is the whole
// reason these stopped being hand-wired-and-undeclared.
func TestMagusNamespacesAreBound(t *testing.T) {
	keys, err := MagusModuleKeys()
	require.NoError(t, err)
	top := map[string]bool{}
	for _, k := range keys {
		top[k] = true
	}

	var checked int
	for _, m := range std.All() {
		if m.Name != "magus" {
			continue
		}
		for _, namespace := range m.Namespaces {
			if !assert.Truef(t, top[namespace.Name], "magus\\%s is declared as a Namespace but nothing binds it", namespace.Name) {
				continue
			}
			bound := map[string]bool{}
			nested, err := MagusNamespaceKeys(namespace.Name)
			require.NoError(t, err)
			for _, k := range nested {
				bound[k] = true
			}
			for _, meth := range namespace.Methods {
				key := std.CamelCase(meth.Name)
				if meth.BuzzName != "" {
					key = meth.BuzzName
				}
				assert.Truef(t, bound[key],
					"magus\\%s.%s is declared but not bound; a call to it type-checks and then\n"+
						"fails at run time with 'null is not callable'", namespace.Name, key)
				checked++
			}
		}
	}
	assert.NotZero(t, checked, "no namespace methods checked; this test would pass vacuously")
}

// usesMagusfile is a magusfile whose target defines its OWN scoped resource as a
// fiber and runs a body inside it. trace.txt records the order the three halves ran
// in, which is the only thing these tests read.
//
// The resource is author-written Buzz, not a magus binding: that openness is the
// reason ctx.uses takes a fiber instead of a name.
//
// `_ = yield 1` rather than a bare `yield`: yield is an EXPRESSION in Buzz, so the
// suspension point carries a value and the fiber is annotated `*> int` for it.
const usesMagusfile = `import "magus";
import "fs";

fun note(what: str) > void !> any {
    var seen = "";
    if (fs\exists("trace.txt")) { seen = fs\readFile("trace.txt"); }
    fs\writeFile("trace.txt", seen + what + " ");
}

fun guarded() > void *> int !> any {
    note("acquire");
    _ = yield 1;
    note("release");
}

export fun build(ctx: magus\Context, args: [str]) > void !> any {
    ctx.uses(&guarded(), fun() > void !> any {
        note("body");
    });
}

export fun failing(ctx: magus\Context, args: [str]) > void !> any {
    ctx.uses(&guarded(), fun() > void !> any {
        note("body");
        throw "the body failed";
    });
}
`

func runUsesTarget(t *testing.T, target string) (trace string, err error) {
	t.Helper()
	w := testkit.NewWorkspace(t)
	dir := w.Root()
	t.Chdir(dir)
	w.Magusfile(usesMagusfile)

	_, err = interp.RunDir(testContext(), dir, target, nil)
	raw, readError := os.ReadFile(filepath.Join(dir, "trace.txt"))
	if readError != nil {
		return "", err
	}
	return string(raw), err
}

// The ordinary path: acquire, body, release, in that order.
func TestCtxUsesRunsTheBodyInsideTheResource(t *testing.T) {
	trace, err := runUsesTarget(t, "build")
	require.NoError(t, err)
	assert.Equal(t, "acquire body release ", trace)
}

// The path Buzz cannot express on its own. A throwing body must still run the
// resource's release half, and the body's own error must survive it: a finalizer
// that swallowed the failure would turn a red target green.
func TestCtxUsesReleasesTheResourceWhenTheBodyThrows(t *testing.T) {
	trace, err := runUsesTarget(t, "failing")
	require.Error(t, err, "the body's failure must reach the caller")
	assert.Contains(t, err.Error(), "the body failed")
	assert.Equal(t, "acquire body release ", trace, "the release half did not run on the throw path")
}

// A plain call is not a resource: without a fiber there is no suspended half to
// resume after the body, so magus refuses rather than silently running nothing.
func TestCtxUsesRefusesANonFiberResource(t *testing.T) {
	w := testkit.NewWorkspace(t)
	dir := w.Root()
	t.Chdir(dir)
	src := `import "magus";
fun plain() > void {}
export fun build(ctx: magus\Context, args: [str]) > void !> any {
    ctx.uses(plain, fun() > void {});
}
`
	w.Magusfile(src)
	_, err := interp.RunDir(testContext(), dir, "build", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be a fiber")
}

// conditionalNeedsMagusfile declares a dependency inside a branch, which is the shape
// that justifies parking a body rather than pre-resolving its dependencies from the
// static graph.
//
// describe.Extract reads BOTH arms of the branch, so the declared graph names
// container-only AND host-only: correct for `affected` and `explain`, which must
// over-approximate, and wrong to execute. Only the running body knows which arm it
// took, because it is the one that evaluated hasCharm.
const conditionalNeedsMagusfile = `import "magus";
import "fs";

fun note(what: str) > void !> any {
    var seen = "";
    if (fs\exists("ran.txt")) { seen = fs\readFile("ran.txt"); }
    fs\writeFile("ran.txt", seen + what + " ");
}

export fun always_runs(ctx: magus\Context, args: [str]) > void !> any { note("always"); }
export fun container_only(ctx: magus\Context, args: [str]) > void !> any { note("container"); }
export fun host_only(ctx: magus\Context, args: [str]) > void !> any { note("host"); }

export fun build(ctx: magus\Context, args: [str]) > void !> any {
    ctx.needs(always_runs);
    if (ctx.hasCharm("container")) {
        ctx.needs(container_only);
    } else {
        ctx.needs(host_only);
    }
    note("body");
}
`

// TestConditionalNeedsDispatchesOnlyTheTakenBranch is the claim the fiber driver earns
// its keep on: a parked ctx.needs reports the dependencies the body ACTUALLY asked for,
// so the untaken arm of a branch never runs.
//
// Pre-resolving from the declared graph cannot do this. It would run both arms, which
// for the root `build` target means building a container image on a host build.
func TestConditionalNeedsDispatchesOnlyTheTakenBranch(t *testing.T) {
	w := testkit.NewWorkspace(t)
	dir := w.Root()
	t.Chdir(dir)
	w.Magusfile(conditionalNeedsMagusfile)

	_, err := interp.RunDir(testContext(), dir, "build", nil)
	require.NoError(t, err)

	raw, err := os.ReadFile(filepath.Join(dir, "ran.txt"))
	require.NoError(t, err)
	ran := string(raw)

	assert.Contains(t, ran, "always", "the unconditional dependency must run")
	assert.Contains(t, ran, "host", "the taken arm must run")
	assert.NotContains(t, ran, "container",
		"the UNTAKEN arm must not run; pre-resolving the declared graph would have run it")
	assert.Contains(t, ran, "body", "the body must continue after its dependencies")
}

// TestCtxNarrowedReportsTheRunsNarrowing: ctx.narrowed() is true exactly when the run
// carries an op narrowing, which is what lets a whole-suite check stand down.
func TestCtxNarrowedReportsTheRunsNarrowing(t *testing.T) {
	const mf = `import "magus";
import "fs";

export fun test(ctx: magus\Context, args: [str]) > void !> any {
    fs\writeFile("narrowed.txt", "{ctx.narrowed()}");
}
`
	for name, tc := range map[string]struct {
		narrowing *project.OpNarrowing
		want      string
	}{
		"a whole run": {nil, "false"},
		"a narrowed run": {&project.OpNarrowing{Op: "go-test", Bin: "go",
			Rewrite: func(_ context.Context, _ string, _ map[string]string, args []string) []string { return args }}, "true"},
	} {
		t.Run(name, func(t *testing.T) {
			w := testkit.NewWorkspace(t)
			dir := w.Root()
			t.Chdir(dir)
			w.Magusfile(mf)
			ctx := testContext()
			if tc.narrowing != nil {
				ctx = project.WithOpNarrowing(ctx, *tc.narrowing)
			}
			_, err := interp.RunDir(ctx, dir, "test", nil)
			require.NoError(t, err)
			got, err := os.ReadFile(filepath.Join(dir, "narrowed.txt"))
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(got))
		})
	}
}

// TestTargetContextSlots: ctx.slots() reads the seat's width, the value $MAGUS_SLOTS
// expands to, and raises outside a seat rather than answer a width nobody granted.
func TestTargetContextSlots(t *testing.T) {
	const mf = `import "magus";
import "fs";

export fun test(ctx: magus\Context, args: [str]) > void !> any {
    fs\writeFile("slots.txt", "{ctx.slots()}");
}
`
	t.Run("a seated step", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		dir := w.Root()
		t.Chdir(dir)
		w.Magusfile(mf)
		_, err := interp.RunDir(budget.WithSlotsHeld(testContext(), 3), dir, "test", nil)
		require.NoError(t, err)
		got, err := os.ReadFile(filepath.Join(dir, "slots.txt"))
		require.NoError(t, err)
		assert.Equal(t, "3", string(got))
	})
	t.Run("no seat", func(t *testing.T) {
		w := testkit.NewWorkspace(t)
		dir := w.Root()
		t.Chdir(dir)
		w.Magusfile(mf)
		_, err := interp.RunDir(testContext(), dir, "test", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ctx.slots")
		assert.NoFileExists(t, filepath.Join(dir, "slots.txt"))
	})
}

// TestNeedsNonTargetFunctionFails verifies a needs on a function that is not an
// exported target (a non-exported helper, or a typo that resolves to some other
// in-scope function) fails fast rather than silently no-op'ing. (A name that
// resolves to nothing at all is a Buzz undefined-variable error even earlier; this
// guards the reachable footgun of passing a real function value that names no target.)
func TestNeedsNonTargetFunctionFails(t *testing.T) {
	dir := t.TempDir()
	writeMagusfile(t, dir, `
import "magus";
fun helper(args: [str]) > void {}
export fun top(ctx: magus\Context, args: [str]) > void {
    ctx.needs(helper);
}
`)
	err := runTargetIn(t, dir, "top")
	require.Error(t, err, "expected an error for a needs on a non-target function")
	assert.Contains(t, err.Error(), "does not name an exported target")
}

// TestNeedsForwardReference verifies a magus.needs on an exported target declared
// LATER in the file resolves: target bodies run post-load, so the forward reference
// to the later export is already bound by the time top runs.
func TestNeedsForwardReference(t *testing.T) {
	dir := t.TempDir()
	writeMagusfile(t, dir, `
import "magus";
import "fs";
export fun top(ctx: magus\Context, _a: [str]) > void !> any {
    ctx.needs(dep);
    fs\writeFile("ran", "top");
}
export fun dep(ctx: magus\Context, _a: [str]) > void !> any { fs\writeFile("dep-ran", "dep"); }
`)
	require.NoError(t, runTargetIn(t, dir, "top"))
	_, err := os.Stat(filepath.Join(dir, "dep-ran"))
	require.NoError(t, err, "forward-referenced dependency did not run")
}

// TestNeedsStringArgumentFails verifies magus.needs rejects a bare string (the
// classic footgun) and points the author at magus.glob for patterns.
func TestNeedsStringArgumentFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magusfile.buzz")
	require.NoError(t, os.WriteFile(path, []byte(`
import "magus";
export fun dep(ctx: magus\Context, _a: [str]) > void {}
export fun top(ctx: magus\Context, _a: [str]) > void { ctx.needs("dep"); }
`), 0o644))
	err := runTargetIn(t, dir, "top")
	require.Error(t, err, "expected an error for a string argument to magus.needs")
	assert.Contains(t, err.Error(), "must be a target function")
}

// TestNeedsAnonymousFunctionFails verifies magus.needs rejects an anonymous function
// literal: it names no target, so it cannot declare a dependency.
func TestNeedsAnonymousFunctionFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magusfile.buzz")
	require.NoError(t, os.WriteFile(path, []byte(`
import "magus";
export fun top(ctx: magus\Context, _a: [str]) > void { ctx.needs(fun (_a: [str]) > void {}); }
`), 0o644))
	err := runTargetIn(t, dir, "top")
	require.Error(t, err, "expected an error for an anonymous function argument to magus.needs")
	assert.Contains(t, err.Error(), "anonymous function is not a target")
}

// TestNeedsDedup verifies magus.needs runs a duplicated target once — the footgun
// where the same exported target is listed more than once in one needs call.
func TestNeedsDedup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magusfile.buzz")
	require.NoError(t, os.WriteFile(path, []byte(`
import "magus";
import "os";
import "proc";

export fun dep(ctx: magus\Context, _a: [str]) > void !> any { final c = proc\shell("printf x >> mark"); proc\exec(c.bin, c.args, "", null); }
export fun top(ctx: magus\Context, _a: [str]) > void { ctx.needs(dep, dep); }
`), 0o644))
	require.NoError(t, runTargetIn(t, dir, "top"))
	got, err := os.ReadFile(filepath.Join(dir, "mark"))
	require.NoError(t, err, "dep did not run")
	assert.Equal(t, "x", string(got), "dep should run once")
}

// TestNeedsCycleThroughEntryTargetErrors covers the cycle that comes back around to
// the target the USER named. The entry target is invoked directly (runBuzz calls its
// callable), so it entered neither the run entries nor the ancestor stack: a dependency that
// needed it back re-executed its body, and with two dependencies in flight the second
// one parked on the first's run entry while the re-executed entry parked on the
// second — a hang, not a diagnostic. The timeout is the assertion; a cycle must
// always surface as an error.
func TestNeedsCycleThroughEntryTargetErrors(t *testing.T) {
	dir := t.TempDir()
	writeMagusfile(t, dir, `
import "magus";
export fun ci(ctx: magus\Context, _a: [str]) > void { ctx.needs(lint, docs); }
export fun lint(ctx: magus\Context, _a: [str]) > void { ctx.needs(ci); }
export fun docs(ctx: magus\Context, _a: [str]) > void { ctx.needs(ci); }
`)
	done := make(chan error, 1)
	go func() { done <- runPooledTargetIn(t, dir, "ci") }()
	select {
	case err := <-done:
		require.Error(t, err, "a cycle back to the entry target must be an error")
		assert.Contains(t, err.Error(), "cycle detected")
	case <-time.After(20 * time.Second):
		t.Fatal("run hung on a cycle back to the entry target instead of erroring")
	}
}

// TestNeedsGlobHandle covers ctx.needs(ctx.glob(...)) feeding a meta-target: the matched
// targets run (sorted) before the body, and non-matching targets are skipped. With
// no pool in ctx the deps run sequentially in the current VM, so the order is
// deterministic.
func TestNeedsGlobHandle(t *testing.T) {
	dir := t.TempDir()
	writeMagusfile(t, dir, `
import "magus";
import "os";
import "proc";
fun note(s: str) > void !> any {
   final c = proc\shell("printf '%s\n' " + s + " >> ran");
   proc\exec(c.bin, c.args, "", null);
}
export fun go_build(ctx: magus\Context, _a: [str]) > void !> any { note("go-build"); }
export fun image_build(ctx: magus\Context, _a: [str]) > void !> any { note("image-build"); }
export fun go_test(ctx: magus\Context, _a: [str]) > void !> any { note("go-test"); }
export fun build(ctx: magus\Context, _a: [str]) > void !> any {
   ctx.needs(ctx.glob("*-build"));
   note("build-body");
}
`)
	require.NoError(t, runTargetIn(t, dir, "build"))
	got, err := os.ReadFile(sentinel(dir))
	require.NoError(t, err, "sentinel not created")
	// Deps (sorted) run before the body; go-test does not match "*-build".
	want := "go-build\nimage-build\nbuild-body\n"
	assert.Equal(t, want, string(got))
	assert.NotContains(t, string(got), "go-test", "go-test ran but does not match *-build")
}

// TestNeedsGlobMatchingNothingRaises runs the shape that hid a stale symbol index: a
// target needing a glob that matches nothing must fail before its body continues, not
// pass having needed nothing.
func TestNeedsGlobMatchingNothingRaises(t *testing.T) {
	dir := t.TempDir()
	writeMagusfile(t, dir, `
import "magus";
import "fs";
export fun lint(ctx: magus\Context, _a: [str]) > void !> any {
   ctx.needs(ctx.glob("scip"));
   fs\writeFile("body-ran", "1");
}
`)
	err := runTargetIn(t, dir, "lint")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `ctx.glob: "scip" matches no exported target`)
	assert.NoFileExists(t, filepath.Join(dir, "body-ran"), "the body must not run past an empty dependency")
}

// TestInlineMemberClaimsItsOwnSeatWhileTheComposerLends pins both sides of
// ADR 0031. With no interceptor a member under a lent claim holds nothing.
// Through cache.RunInline it holds a claim of its own, under its composer.
func TestInlineMemberClaimsItsOwnSeatWhileTheComposerLends(t *testing.T) {
	t.Setenv("MAGUS_LEVEL", "")
	dir := t.TempDir()
	writeMagusfile(t, dir, `
import "magus";
export fun conventions(ctx: magus\Context, _a: [str]) > void {}
export fun lint(ctx: magus\Context, _a: [str]) > void { ctx.needs(conventions); }
`)
	run := func(t *testing.T, intercept bool) *claimLog {
		claims := &claimLog{}
		c, err := cache.Open(t.Context(), t.TempDir(), cache.WithMachineAdmission(claims, 0))
		require.NoError(t, err)
		lim := cache.WithLimiter(cache.NewLimiter(4))
		reg := buzz.NewPoolRegistry(nil, 4)
		t.Cleanup(func() { _ = reg.Close() })
		composer := cache.Step{ProjectPath: ".", Target: "lint", MemoryMB: 5000, NoCache: true}
		_, err = c.RunAside(t.Context(), composer, func(ctx context.Context) error {
			ctx = buzz.WithTargetRuns(buzz.WithPoolRegistry(ctx, reg), buzz.NewTargetRuns())
			if intercept {
				ctx = buzz.WithTargetInterceptor(ctx, inlineInterceptor{c: c, lim: lim})
			}
			_, err := interp.RunDir(ctx, dir, "lint", nil)
			return err
		}, lim)
		require.NoError(t, err)
		return claims
	}

	assert.Equal(t, []string{"lint", "lint"}, run(t, false).claimed(),
		"the composer lends and retakes; its member runs holding nothing")

	claims := run(t, true)
	assert.Equal(t, []string{"lint", "conventions under .:lint", "lint"}, claims.claimed())
	assert.Contains(t, claims.released, "conventions", "the member gives its seat back")
}

// inlineInterceptor runs each member through cache.RunInline, as the run's
// own interceptor does for a cacheable composer.
type inlineInterceptor struct {
	c   *cache.Cache
	lim cache.RunOption
}

func (i inlineInterceptor) InterceptTarget(ctx context.Context, name string, invoke func(context.Context) error) error {
	return i.c.RunInline(ctx, cache.Step{ProjectPath: ".", Target: name, MemoryMB: 300, Under: ".:lint"}, invoke, i.lim)
}

// claimLog is a machine admitter that seats every claim and records it.
type claimLog struct {
	mu       sync.Mutex
	claims   []budget.Claim
	released []string
}

func (l *claimLog) claimed() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, c := range l.claims {
		name := c.Target
		if c.Under != "" {
			name += " under " + c.Under
		}
		out = append(out, name)
	}
	return out
}

func (l *claimLog) Claim(_ context.Context, c budget.Claim, _ func(budget.Verdict)) (budget.Verdict, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.claims = append(l.claims, c)
	return budget.Verdict{Granted: true, Fits: true, ID: c.Target}, nil
}

func (l *claimLog) Request(ctx context.Context, c budget.Claim) (budget.Verdict, error) {
	return l.Claim(ctx, c, nil)
}

func (l *claimLog) Release(_ context.Context, id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released = append(l.released, id)
}

func (*claimLog) Overrun(context.Context, string) {}

func (*claimLog) HoldGroup(context.Context, string, int, string) (string, error) { return "", nil }

func (*claimLog) ReleaseHold(context.Context, string) error { return nil }

// NeedsRunsEveryMemberSuite pins that one ctx.needs call runs every member it
// names, local and cross-project, and reports each one that failed.
type NeedsRunsEveryMemberSuite struct {
	suite.Suite
	remote  *remoteRecorder
	run     func() context.Context
	targets map[string]vm.Callable
	exports map[string]vm.Value
	ext     *externalHandles
	ran     *ranLog
}

func TestNeedsRunsEveryMemberSuite(t *testing.T) { suite.Run(t, new(NeedsRunsEveryMemberSuite)) }

func (s *NeedsRunsEveryMemberSuite) SetupTest() {
	root := s.T().TempDir()
	caller := &types.Project{Path: "a", Dir: filepath.Join(root, "a"), TargetPolicies: map[string]types.Target{
		"coverage-badge": {Advisory: true, AdvisoryReason: "renders from a hand-refreshed record"},
	}}
	ws := twoProjectWS{root: root, projects: map[string]*types.Project{
		"a": caller,
		"b": {Path: "b", Dir: filepath.Join(root, "b")},
	}}
	s.remote = &remoteRecorder{fail: map[string]bool{"build": true}, panics: map[string]bool{}}
	cd := interp.NewCrossDispatch(cache.NewTargetRuns())
	cd.InlineWith(func(*types.Project) buzz.TargetInterceptor { return s.remote })
	s.run = func() context.Context {
		ctx := types.WithWorkspace(context.Background(), ws)
		ctx = interp.WithSource(ctx, &interp.Source{Dir: caller.Dir})
		return interp.WithCrossDispatch(ctx, cd)
	}

	s.ran = &ranLog{}
	s.targets = map[string]vm.Callable{}
	s.exports = map[string]vm.Value{}
	for name, fails := range map[string]bool{"lint": true, "format": false, "coverage-badge": false} {
		fn := func(context.Context, []vm.Value) (vm.Value, error) {
			s.ran.add(name)
			if fails {
				return vm.Null, targetFailure{}
			}
			return vm.Null, nil
		}
		s.targets[name] = fn
		s.exports[name] = vm.DirectValue(name, fn)
	}
	s.ext = &externalHandles{}
	for _, target := range []string{"build", "test"} {
		h := vm.DirectValue("b."+target, noop)
		s.ext.register(h, externalTarget{Project: "../b", Target: target})
		s.exports["b."+target] = h
	}
}

func (s *NeedsRunsEveryMemberSuite) needs(ctx context.Context, members ...string) error {
	args := make([]vm.Value, len(members))
	for i, m := range members {
		args[i] = s.exports[m]
	}
	_, err := buildBuzzNeeds(s.targets, s.exports, s.ext)(ctx, args)
	return err
}

func (s *NeedsRunsEveryMemberSuite) TestAFailingCrossProjectMemberAndAFailingLocalMemberBothReport() {
	err := s.needs(s.run(), "b.build", "b.test", "lint", "format")
	s.Require().Error(err)
	s.Contains(err.Error(), "b:build broke")
	s.Contains(err.Error(), "lint: boom")
	s.ElementsMatch([]string{"build", "test"}, s.remote.names(), "the member after the failing one still runs")
	s.ElementsMatch([]string{"lint", "format"}, s.ran.names())
}

func (s *NeedsRunsEveryMemberSuite) TestAParkedCallRunsTheCrossProjectMembersInTheRequest() {
	ctx := types.WithDependencyWait(s.run())
	s.Require().Error(s.needs(ctx, "b.build", "lint"), "the body parks")
	s.Empty(s.remote.names(), "nothing runs under the body's deadline")

	did, err := types.DependencyWaitFromContext(ctx).Do(ctx)
	s.Require().True(did)
	s.Require().Error(err)
	s.Contains(err.Error(), "b:build broke")
	s.Contains(err.Error(), "lint: boom")
}

func (s *NeedsRunsEveryMemberSuite) TestAGatingFailureStillRunsTheAdvisoryMember() {
	err := s.needs(s.run(), "lint", "coverage-badge")
	s.Require().Error(err)
	s.Contains(s.ran.names(), "coverage-badge")
	s.NotContains(err.Error(), "coverage-badge", "an advisory member never fails the composite")
}

func (s *NeedsRunsEveryMemberSuite) TestAPanickingCrossProjectMemberFailsTheCallAndTheRestRun() {
	s.remote.panics["test"] = true
	ctx := buzz.WithPoolRegistry(s.run(), buzz.NewPoolRegistry(nil, 2))
	err := s.needs(ctx, "b.test", "b.build")
	s.Require().Error(err)
	s.Contains(err.Error(), "../b:test panicked: b:test blew up")
	s.Contains(err.Error(), "b:build broke")
}

// TestMembersUnderALimiterYieldTheCallersSlotOnce holds the only slot of a
// pooled run across a gating and an advisory member. A slot both members
// yield is released twice, and the call never comes back.
func (s *NeedsRunsEveryMemberSuite) TestMembersUnderALimiterYieldTheCallersSlotOnce() {
	dir := s.T().TempDir()
	writeMagusfile(s.T(), dir, `
import "magus";
export fun lint(ctx: magus\Context, _a: [str]) > void {}
export fun badge(ctx: magus\Context, _a: [str]) > void {}
export fun ci(ctx: magus\Context, _a: [str]) > void { ctx.needs(lint, badge); }
`)
	ws := twoProjectWS{root: dir, projects: map[string]*types.Project{".": {Path: ".", Dir: dir, TargetPolicies: map[string]types.Target{
		"badge": {Advisory: true, AdvisoryReason: "renders from a hand-refreshed record"},
	}}}}
	lim := cache.NewLimiter(1)
	reg := buzz.NewPoolRegistry(func(context.Context) buzz.Semaphore { return limiterSlots{lim} }, 1)
	s.T().Cleanup(func() { _ = reg.Close() })
	ctx := cache.ContextWithLimiter(types.WithWorkspace(s.T().Context(), ws), lim)
	ctx = buzz.WithTargetRuns(buzz.WithPoolRegistry(ctx, reg), buzz.NewTargetRuns())
	ctx, release, err := lim.Admit(ctx, "ci")
	s.Require().NoError(err)

	done := make(chan error, 1)
	go func() {
		_, err := interp.RunDir(ctx, dir, "ci", nil)
		done <- err
	}()
	select {
	case err := <-done:
		s.Require().NoError(err)
	case <-time.After(10 * time.Second):
		s.FailNow("ctx.needs did not return holding the slot it yielded")
	}
	release()

	free, cancel := context.WithTimeout(s.T().Context(), time.Second)
	defer cancel()
	_, again, err := lim.Admit(free, "next")
	s.Require().NoError(err, "the slot is free once the composer gives it back")
	again()
}

// limiterSlots copies the run's poolSlots (magus.go), which this package
// cannot import: the pool's view of one limiter.
type limiterSlots struct{ lim *budget.Limiter }

func (l limiterSlots) Acquire(ctx context.Context, name string) (context.Context, func(), error) {
	return l.lim.Admit(ctx, name)
}

func (l limiterSlots) Yield(ctx context.Context, fn func(context.Context) error) error {
	if !budget.SlotHeld(ctx) {
		return fn(ctx)
	}
	return l.lim.Yield(ctx, func() error { return fn(budget.WithoutSlotHeld(ctx)) })
}

// remoteRecorder stands in for the remote project's run: it records each target,
// fails those named in fail and panics in those named in panics.
type remoteRecorder struct {
	fail   map[string]bool
	panics map[string]bool
	ranLog
}

func (r *remoteRecorder) InterceptTarget(_ context.Context, name string, _ func(context.Context) error) error {
	r.add(name)
	if r.panics[name] {
		panic(fmt.Sprintf("b:%s blew up", name))
	}
	if r.fail[name] {
		return fmt.Errorf("b:%s broke", name)
	}
	return nil
}

type ranLog struct {
	mu  sync.Mutex
	ran []string
}

func (l *ranLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ran = append(l.ran, name)
}

func (l *ranLog) names() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.ran...)
}

// twoProjectWS answers Root, Get and All for a fixed set of projects; any other
// reader panics on the nil embedded interface.
type twoProjectWS struct {
	types.WorkspaceRepository
	root     string
	projects map[string]*types.Project
}

func (w twoProjectWS) Root() string { return w.root }

func (w twoProjectWS) All() []*types.Project {
	all := make([]*types.Project, 0, len(w.projects))
	for _, p := range w.projects {
		all = append(all, p)
	}
	return all
}

func (w twoProjectWS) Get(path string) *types.Project { return w.projects[path] }

// A target run with no pool is one call on a session of its own, however long it runs.
func TestATargetFreesItsValuesWhileItRuns(t *testing.T) {
	w := testkit.NewWorkspace(t)
	dir := w.Root()
	t.Chdir(dir)
	w.Magusfile(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    var total = 0;
    for (var i = 0; i < 100000; i = i + 1) {
        final row = [i, i + 1];
        total = total + row.len();
    }
}
`)
	vm.ResetHeapStats()

	_, err := interp.RunDir(testContext(), dir, "build", nil)

	require.NoError(t, err)
	assert.Less(t, vm.ReadHeapStats().Peak, 50000, "the target held every list it made")
}

// Only the closure names the environment once the magus\Exec it came from is dropped.
func TestASavedExecDerivationKeepsItsOverrides(t *testing.T) {
	w := testkit.NewWorkspace(t)
	dir := w.Root()
	t.Chdir(dir)
	w.Magusfile(`import "magus";
fun saved(ctx: magus\Context, name: str) > fun (dir: str) > magus\Exec {
    return ctx.withEnv({"NAME": "value of {name}"}).withCwd;
}
export fun build(ctx: magus\Context, args: [str]) > void !> any {
    final withCwd = saved(ctx, name: "x");
    for (var i = 0; i < 20000; i = i + 1) {
        final row = [i, i + 1];
        _ = row.len();
    }
    final env = withCwd("sub").env ?? {<str: str>};
    if (env["NAME"] != "value of x") { throw "the override changed"; }
}
`)

	_, err := interp.RunDir(testContext(), dir, "build", nil)

	require.NoError(t, err)
}
