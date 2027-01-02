package bindings

import (
	"context"
	"fmt"
	"github.com/egladman/magus/internal/interactive"
	"log/slog"
	"slices"

	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/interp/bindings/ffi"
	"github.com/egladman/magus/internal/interp/bindings/gen/bridge"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/spell"
	remotespell "github.com/egladman/magus/internal/spell/remote"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

func init() { //nolint:gochecknoinits // internal/interp cannot link the Buzz VM; the host bindings register from the layer that can
	interp.RegisterBuzzHostBindings(registerAllBuzz)
}

// registerAllBuzz installs the magus.* host API into a Buzz session.
//
// These bindings (and the magus-utils bindings-emitted ones in bindings/gen) are written
// directly against the concrete magus/gopherbuzz value system (NewMap, DirectValue,
// StringValue, and friends) rather than behind the generic engine.Value /
// engine.Session abstraction. That is deliberate, not a layering gap:
//
//   - Buzz is the only engine, so there is no second implementation to share with;
//     a buzz-local interface here would be a single-implementation wrapper over
//     hundreds of value-shaped call sites.
//   - magus/gopherbuzz is an intentionally public, standalone interpreter package;
//     binding against its real API exercises that public API directly instead
//     of hiding it behind an internal seam.
//
// The generic engine.Session adapter (engine/buzz) still exists for the REPL/pry
// path; it is not used here.
//
// The namespace builders this calls live alongside, one file per concern:
// project.go (magus.project), target.go (the magus.Context builder and its
// ctx.needs/glob dependency primitives, plus cross-project handles),
// spell_object.go (imported spell handles), modules.go (the host modules),
// imports.go (project/spell import resolution), and pry.go (magus.pry).
func registerAllBuzz(ctx context.Context, sess *buzz.Session, targets map[string]vm.Callable, exports map[string]vm.Value, parseMode bool) error {
	// One host-call observer for this registration, timing every magus.* native
	// callable into magus.buzz.host.call. nil (a pure pass-through) when telemetry
	// is disabled, so the VM's hot native-dispatch arm is untouched on one-shot runs.
	obs := interp.NewHostCallObserver(ctx)
	// Cross-project handle registry for this session: project imports register
	// each handle they bind, ctx.needs matches passed functions against it.
	ext := &externalHandles{}
	// A native module, not a global: `magus` is reached by `import "magus"` like fs,
	// vcs and every other host module, so its declarations attach the way theirs do
	// and a file that never imports it fails to resolve the name.
	sess.SetNativeModule("magus", buildMagus(ctx, sess, obs, parseMode, magusfileMode))

	// A target declares its dependencies and cache footprint through the magus.Context
	// it receives as its first argument (ctx.needs/glob/inputs/outputs), NOT a floating
	// magus.* global: the signature is the contract magus reads statically to build the
	// graph, so the declaration API lives only on the context. The value is stashed
	// under a session-global name execBuzzSrc fetches to prepend at dispatch; it closes
	// over the same targets/exports/ext so ctx.needs dispatches deps through the pool.
	sess.SetGlobal(interp.TargetContextGlobal, buildTargetContext(sess, obs, targets, exports, ext))

	// The host utilities are reached under the same bare names as Buzz's own stdlib:
	// `import "os"`, `import "fs"`, `import "http"`, `import "vcs"`, ... A magusfile
	// selects methods off each module directly (proc.exec, fs.glob, vcs.status).
	// registerMagusModules layers the magus host methods onto Buzz's stdlib modules (a
	// superset of them) and is shared with spell-loading, so a magusfile and a handler
	// op spell see the same modules.
	if err := registerMagusModules(ctx, sess); err != nil {
		return err
	}
	imports := remotespell.ImportsFromContext(ctx)
	RegisterSpellImports(sess, imports)
	// Workspace-local spells are imported by path: `import "spells/hello"` resolves
	// ./spells/hello.buzz on demand and binds its handle under the basename (hello),
	// registering by value when bound via magus.project.
	// Cross-project target imports: `import "project/<path>" as <alias>` binds a
	// module whose members are the other project's targets as callable handles,
	// so `ctx.needs(<alias>.<target>)` declares a target-level dependency across
	// the project boundary (a typo in the target name fails at load, not at run
	// time), and `<alias>.<target>()` dispatches it directly.
	sess.SetModuleResolver(func(importPath string) (vm.Value, bool) {
		if v, ok := resolveProjectImport(ctx, importPath, ext); ok {
			return v, true
		}
		if dir, ok := imports.Override(importPath); ok {
			return resolveOverrideImport(ctx, imports, importPath, dir)
		}
		if spells.IsRemoteImport(importPath) {
			return resolveRemoteSpellImport(ctx, imports, importPath)
		}
		return resolveLocalSpellImport(ctx, imports, importPath)
	})
	return nil
}

// RegisterSpellImports binds every `import "magus/spell/<name>"` a session can
// resolve: each compiled built-in and each host-registered spell, under the
// handle a magusfile load binds. A path imports overrides is skipped, so the
// session's module resolver sees that import instead; nil imports overrides
// nothing. It loads no workspace and runs no op, which is why `magus buzz
// --check` can call it.
func RegisterSpellImports(sess *buzz.Session, imports *remotespell.Imports) {
	builtins := spell.Builtins()
	for name := range builtins {
		if _, overridden := imports.Override(spells.ModulePath(name)); overridden {
			continue
		}
		sess.SetNativeModule(spells.ModulePath(name), buzzSpellObject(name))
	}
	// A host-registered spell is no compiled built-in, so the loop misses it.
	// The handle carries only the name: magus.project resolves the spec.
	for _, sp := range project.DefaultSpellRegistry().All() {
		if _, isBuiltin := builtins[sp.Name()]; isBuiltin {
			continue
		}
		sess.SetNativeModule(spells.ModulePath(sp.Name()), buzzSpellObject(sp.Name()))
	}
}

// magusMode names where the magus.* namespace is installed. A magusfile and a
// `magus buzz` script share every member; only the withhold block differs. The
// MCP client is the script mode with the clientWithheld members dropped.
type magusMode int

const (
	// magusfileMode is a magusfile being loaded or run: every member is live.
	magusfileMode magusMode = iota
	// scriptMode is a standalone `magus buzz` script, snippet, test file, or REPL.
	// There is no workspace being loaded, so the members that DECLARE into one raise
	// MGS1022 instead.
	scriptMode
)

// RegisterMagusNamespace installs the magus.* namespace into a standalone Buzz
// session, so `import "magus"` resolves in a `magus buzz` script the way it does in
// a magusfile and the members that need no magusfile (magus\describe, magus\cmd,
// magus\run, magus\insight, magus\doctor, the log levels) work there.
//
// It is a SEPARATE call from RegisterModules rather than part of it, because
// the magusfile engine installs its own richer namespace (registerAllBuzz) and must
// not have this one layered over it. The two are built by the same buildMagus, so
// they cannot drift.
func RegisterMagusNamespace(ctx context.Context, sess *buzz.Session) {
	sess.SetNativeModule("magus", buildMagus(ctx, sess, interp.NewHostCallObserver(ctx), false, scriptMode))
}

// buildMagus assembles the magus.* namespace object for one mode. The
// magusfile engine and `magus buzz` share it so the two modes stay in lock-step, the
// same reason RegisterModules is shared for the host modules. Both carry
// every member; the MCP client goes through assembleMagus with some withheld.
func buildMagus(ctx context.Context, sess *buzz.Session, obs buzz.DirectObserver, parseMode bool, mode magusMode) vm.Value {
	return assembleMagus(ctx, sess, obs, parseMode, mode)
}

// assembleMagus is buildMagus without the withheld top-level members, which are
// also dropped from what magus\describe.module lists.
func assembleMagus(ctx context.Context, sess *buzz.Session, obs buzz.DirectObserver, parseMode bool, mode magusMode, withheld ...string) vm.Value {
	// The host-declarable subset (magus.cmd/run/insight/doctor,
	// magus.bust_cache) is generated from the std.Magus descriptor like every other
	// module, so the two can't drift and a declared method can't be silently left
	// unbound. The hand-built members below are the VM-infra ones (project/cache/
	// pry/log, plus the magus.Context) that can't share a Go Impl across the
	// boundary; the two sets are disjoint.
	magus := bridge.RegisterMagus(ctx, sess)
	cache := buildCache(ctx, obs)
	ci := buildCI(ctx, obs)
	magus.MapSet("project", buildProject(ctx, obs))
	magus.MapSet("cache", cache)
	magus.MapSet("ci", ci)
	magus.MapSet("secret", buildSecret(ctx, obs))
	magus.MapSet("review", buildReview(ctx, obs))
	lifecycle := buildLifecycle(ctx, obs)
	magus.MapSet("lifecycle", lifecycle)
	magus.MapSet("workspaceProvider", buildWorkspaceProvider(ctx, obs))
	registerModelTiers(ctx, sess, obs, magus)
	var rules *retainedRules
	if parseMode {
		rules = &retainedRules{session: sess}
	}
	registerModelTierMatrix(ctx, rules, obs, magus)
	registerSlotPolicy(ctx, obs, magus, parseMode)
	magus.MapSet("service", buildService(obs))
	guard := buildGuard(ctx, sess, obs, rules)
	guard.MapSet("shape", directVal(obs, "magus.guard.shape", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		return ffi.StringVal(recorder.CommandShape(ffi.String(args, 0))), nil
	}))
	guard.MapSet("shapes", directVal(obs, "magus.guard.shapes", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		return ffi.StringSliceVal(recorder.CommandShapes(ffi.String(args, 0))), nil
	}))
	harness := buildHarness(ctx, obs)
	magus.MapSet("guard", guard)
	magus.MapSet("harness", harness)
	magus.MapSet("spell", buildSpell(obs))
	magus.MapSet("pry", directVal(obs, "magus.pry", buildBuzzPry(sess, parseMode)))

	magus.MapSet("describe", buildDescribe(sess, obs, withheld))

	// magus.normalize(name): the canonical form of any magus entity name (a target, a
	// charm, or a spell op). Exposed because the rule is only knowable by running it:
	// build2 gains a '-' you did not type, and HTTPServer breaks before its last letter.
	// The table published in docs/concepts/targets.md is this function's output.
	//
	// It returns the canonical NAME, never a spell handle. A handle can only come from
	// a literal `import`, because internal/describe reads spell imports statically to
	// build the target graph: anything resolved dynamically would drop the target-uses-spell
	// edge and silently under-report the graph.
	magus.MapSet("canonicalName", directVal(obs, "magus.canonicalName", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsString() {
			return vm.Null, fmt.Errorf("magus.canonicalName: expected a name string")
		}
		return ffi.StringVal(types.Normalize(args[0].AsString())), nil
	}))

	// magus.log.*: the one way to emit a message from a magusfile; there is no
	// separate std log module in a magusfile. Each level writes into the process
	// slog logger via emitMagusLog.
	//
	// Grouped, and grouped by BEHAVIOR: everything here emits and returns. fatal and
	// raise stay on magus itself because they end the run, and a namespace that mixed
	// the two would let `magus\log.fatal(...)` read like one more level.
	logLevels := vm.NewMap()
	logLevels.MapSet("info", directVal(obs, "magus.log.info", buzzLogFunction(slog.LevelInfo)))
	logLevels.MapSet("debug", directVal(obs, "magus.log.debug", buzzLogFunction(slog.LevelDebug)))
	logLevels.MapSet("warn", directVal(obs, "magus.log.warn", buzzLogFunction(slog.LevelWarn)))
	logLevels.MapSet("error", directVal(obs, "magus.log.error", buzzLogFunction(slog.LevelError)))
	// hint(msg): advisory nudge (see emitMagusHint), non-fatal, deduped, honors the
	// hints toggle. Not a level, but it emits and returns, which is the line this
	// nested object is drawn on.
	logLevels.MapSet("hint", directVal(obs, "magus.log.hint", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) > 0 && args[0].IsString() {
			interactive.Hint(ctx, args[0].AsString())
		}
		return vm.Null, nil
	}))
	magus.MapSet("log", logLevels)
	// magus.fatal(msg): log at error level, then abort with exit 1 via a typed
	// ExitError (the CLI/server map it to the exit status).
	magus.MapSet("fatal", directVal(obs, "magus.fatal", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		emitMagusLog(ctx, slog.LevelError, argString(args, 0), nil)
		types.CaptureExit(ctx, 1)
		return vm.Null, types.ExitError{Code: 1}
	}))

	// The members that DECLARE into the workspace magus is loading: each records onto
	// the per-Open registry (or the CI provider selection) that only a magusfile
	// evaluation has. Elsewhere the real member would find no registry and return
	// null (a silent no-op the caller reads as success), so it is replaced by an
	// MGS1022 guard that names the constraint.
	if mode != magusfileMode {
		magus.MapSet("project", magusfileOnly(obs, `magus\project`))
		cache.MapSet("remote", magusfileOnly(obs, `magus\cache.remote`))
		ci.MapSet("provider", magusfileOnly(obs, `magus\ci.provider`))
		lifecycle.MapSet("provider", magusfileOnly(obs, `magus\lifecycle.provider`))
		guard.MapSet("shell", magusfileOnly(obs, `magus\guard.shell`))
		guard.MapSet("spawn", magusfileOnly(obs, `magus\guard.spawn`))
		guard.MapSet("command", magusfileOnly(obs, `magus\guard.command`))
		guard.MapSet("session", magusfileOnly(obs, `magus\guard.session`))
		guard.MapSet("write", magusfileOnly(obs, `magus\guard.write`))
		guard.MapSet("stop", magusfileOnly(obs, `magus\guard.stop`))
		guard.MapSet("step", magusfileOnly(obs, `magus\guard.step`))
		harness.MapSet("provider", magusfileOnly(obs, `magus\harness.provider`))
		magus.MapSet("modelTiers", magusfileOnly(obs, `magus\modelTiers`))
		magus.MapSet("modelTier", magusfileOnly(obs, `magus\modelTier`))
		magus.MapSet("slotPolicy", magusfileOnly(obs, slotPolicyMember))
	}
	if len(withheld) > 0 {
		magus = dropMembers(magus, withheld)
	}
	return magus
}

// dropMembers returns mod without the named top-level keys.
func dropMembers(mod vm.Value, names []string) vm.Value {
	out := vm.NewMap()
	for _, key := range mod.MapKeys() {
		if slices.Contains(names, key) {
			continue
		}
		if v, ok := mod.MapGet(key); ok {
			out.MapSet(key, v)
		}
	}
	return out
}

// dropMagusMethods removes the named methods from a describe.module("magus")
// listing. The registry still declares them; a client that withholds them does
// not offer them.
func dropMagusMethods(entries []types.ModuleEntry, names []string) []types.ModuleEntry {
	if len(names) == 0 {
		return entries
	}
	for i := range entries {
		if entries[i].Name != "magus" {
			continue
		}
		entries[i].Methods = slices.DeleteFunc(slices.Clone(entries[i].Methods), func(m types.ModuleMethodEntry) bool {
			return slices.Contains(names, m.Name)
		})
	}
	return entries
}

// magusfileOnly returns a stand-in for a magus.* member that only a magusfile can
// call, raising MGS1022 with the member's name.
func magusfileOnly(obs buzz.DirectObserver, member string) vm.Value {
	return directVal(obs, member, func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.Null, magusfileOnlyError(member)
	})
}

// magusfileOnlyError is MGS1022 for member, called where no magusfile is loading.
func magusfileOnlyError(member string) error {
	return types.DiagnosticErrorf(types.MagusfileOnlyMember,
		"%s: only callable from a magusfile, not from a spell or a `magus buzz` script - it declares into the workspace magus is loading, and neither has one", member)
}

// directVal builds a magus.* host callable timed under name via obs (from
// interp.NewHostCallObserver). When obs is nil buzz.WrapDirect returns fn
// unchanged, so an unobserved run pays nothing and the VM's hot native-dispatch
// arm is untouched.
func directVal(obs buzz.DirectObserver, name string, fn vm.Callable) vm.Value {
	return vm.DirectValue(name, buzz.WrapDirect(name, fn, obs))
}
