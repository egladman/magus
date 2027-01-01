package dry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp/bindings/ffi"
	"github.com/egladman/magus/internal/interp/bindings/gen/bridge"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/spell"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/feedback"
)

// installHost wires a session for magusfile evaluation, layering host modules
// from least to most permissive: the Buzz std library (print captured into
// tr.out), then the pure-compute WASM-compatible host modules (`strings`, `json`,
// ...), then inert IO modules, then the tracing `magus` and `magus/spell/*` modules
// backed by tr. Every module carries the declarations the engine gives it, so the
// check here refuses what the engine refuses. Every host effect is traced, not
// performed.
//
// spells is the set of spells to register as tracing `magus/spell/<name>` modules,
// keyed by import name with its op names. Callers pass the built-in registry (the
// SpellCatalog's BuiltinOps).
func installHost(ctx context.Context, sess *buzz.Session, tr *Tracer, spells map[string][]string) error {
	buzzstd.RegisterWithOutput(sess, &tr.out)
	registerWASMCompatibleMagusModules(ctx, sess)
	// An IO module gets the engine's declarations over a value that performs nothing (os
	// keeps the stdlib's), so a call checks against its real signature and a probed body
	// stops at it. proc is the exception: its exec traces, so doctor can see what a
	// target runs. A wasm registry lists no IO module, so there these imports reach the
	// resolver below.
	for name, reg := range bridge.Modules {
		if reg.Capabilities.Has(ffi.WASM) {
			continue
		}
		mod := vm.NewMap()
		if name == "proc" {
			mod = buildProc(tr)
		}
		installHostModule(sess, name, reg, mod)
	}

	// A native module, not a global: the playground must make you write
	// `import "magus"` exactly as a magusfile does. Bound as a global it resolved
	// without the import, so a snippet that ran here failed the moment it was pasted
	// into a real magusfile; a Run button validating syntax the language rejects
	// teaches worse than no Run button. Every other module beside it (the WASM set
	// above, the spells below) is already registered this way.
	sess.SetNativeModule("magus", buildMagus(sess, tr))
	// The DECLARATIONS beside it, so the playground checks a magus call against the
	// same signatures the real runtime does. Without them this host was untyped: a
	// snippet could read a field no return carries and the dry run would say nothing,
	// which is the opposite of what a dry run is for. The stubs above are shaped to
	// match, and TestMagusAPIMatchesBindings holds the member set in sync.
	if err := spell.DeclareMagusTypes(sess, nil); err != nil {
		return err
	}
	for name, ops := range spells {
		sess.SetNativeModule("magus/spell/"+name, buildSpell(name, ops, tr))
	}

	// The source modules the engine registers beside the host ones. A host-returned
	// type (ExecResult, Commit, ...) is reached through its owning module, as there.
	sess.SetModuleDecls(spell.SpellModulePath, spell.SpellModuleSource)
	sess.SetModuleDecls(spell.CharmModulePath, spell.CharmModuleSource)
	sess.SetModuleDecls(spell.HarnessModulePath, spell.HarnessModuleSource)
	sess.SetModuleDecls(spell.LintModulePath, spell.LintModuleSource)
	for _, sm := range std.AllSource() {
		sess.SetModuleDecls(sm.ImportPath(), sm.Source)
	}

	// A workspace-local `import "spells/foo"` that no caller registered can't be
	// resolved in the sandbox; return a stub instead of failing the whole evaluation
	// with a file-not-found. The declarations above resolve first, so this never
	// shadows them.
	sess.SetModuleResolver(func(importPath string) (vm.Value, bool) {
		m := vm.NewMap()
		m.MapSet("name", vm.StringValue(importPath))
		return m, true
	})
	return nil
}

// function is a small constructor alias matching the std package's helper.
func function(name string, f func(context.Context, []vm.Value) (vm.Value, error)) vm.Value {
	return vm.DirectValue(name, f)
}

// namespace is a module member holding one function, such as magus.cache's remote.
func namespace(member string, fn vm.Value) vm.Value {
	ns := vm.NewMap()
	ns.MapSet(member, fn)
	return ns
}

// noSpellFiles answers magus\spell.file, which reads a registered spell's own files. The
// playground has no spell on disk, so it raises rather than answer empty.
func noSpellFiles(context.Context, []vm.Value) (vm.Value, error) {
	return vm.Null, errors.New(`magus\spell.file: the playground has no spell files to read`)
}

// buildMagus builds the tracing `magus` module. It MUST cover the same members
// the real bindings register (internal/interp/bindings: MagusModuleKeys);
// a magusfile referencing a member this host omits would fail to evaluate. The guard
// test TestMagusAPIMatchesBindings enforces that parity. Members the dry run
// doesn't meaningfully act on are stubbed; only structure-declaring members
// (magus.project, and the ctx.needs/ctx.glob a target declares) are modeled into the graph.
func buildMagus(sess *buzz.Session, tr *Tracer) vm.Value {
	m := vm.NewMap()

	m.MapSet("project", function("magus.project", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		path, opts := captureConfigure(args)
		if err := tr.traceProject(ctx, path, opts); err != nil {
			return vm.Null, err
		}
		return vm.Null, nil
	}))

	// Dependency and footprint declarations live only on the magus.Context a target
	// receives (ctx.needs / ctx.glob / ctx.readsFiles / ctx.writesFiles; see buildContext), not on
	// the magus.* global, mirroring the real bindings.

	// magus.cache.<...>: a namespace in the real module (cache.remote, ...); stub as
	// a no-op so cache.remote(github) at magusfile top level doesn't blow up.
	m.MapSet("cache", namespace("remote", function("magus.cache.remote", retNull)))

	// magus.ci.<...>: selects the CI provider spell in the real module.
	// Stubbed no-op for the same reason as cache.remote: a magusfile calls
	// it at top level, and the dry playground evaluates that without a VM
	// able to resolve a spell.
	m.MapSet("ci", namespace("provider", function("magus.ci.provider", retNull)))
	m.MapSet("spell", namespace("file", function("magus.spell.file", noSpellFiles)))

	// magus.guard / magus.harness: additive bash rules and harness-spell selection
	// at magusfile top level. Stubbed no-ops like cache.remote.
	guard := vm.NewMap()
	guard.MapSet("shell", function("magus.guard.shell", retNull))
	guard.MapSet("spawn", function("magus.guard.spawn", retNull))
	guard.MapSet("command", function("magus.guard.command", retNull))
	guard.MapSet("session", function("magus.guard.session", retNull))
	guard.MapSet("write", function("magus.guard.write", retNull))
	m.MapSet("guard", guard)
	harness := vm.NewMap()
	harness.MapSet("provider", function("magus.harness.provider", retNull))
	m.MapSet("harness", harness)

	// magus.review.<...>: selects the spell that connects this workspace to wherever its
	// changes are discussed. Stubbed for the same reason as the two above: a magusfile calls
	// it at top level, and the playground has no VM able to resolve a spell handle.
	review := vm.NewMap()
	review.MapSet("provider", function("magus.review.provider", retNull))
	m.MapSet("review", review)

	// magus.lifecycle.<...>: selects the spell that answers when release cycles end.
	// Stubbed for the same reason as review: a top-level selection with no VM here to
	// resolve the handle.
	lifecycle := vm.NewMap()
	lifecycle.MapSet("provider", function("magus.lifecycle.provider", retNull))
	m.MapSet("lifecycle", lifecycle)

	// magus.secret.<...>: selects the secret provider spell and reads a credential
	// through it in the real module. provider() stubs to a no-op like the two above.
	//
	// read() returns a PLACEHOLDER rather than null or the real value. A dry run must
	// not resolve credentials at all: it would shell out to a vault, prompt for an
	// unlock, or fail the trace on a laptop that simply has no token exported, none of
	// which a structure-only pass has any business doing. But a magusfile commonly
	// feeds the result straight into a string, so null would make the trace die on a
	// concat rather than on anything real. The placeholder is deliberately not
	// credential-shaped, so a dry run that leaks it into output leaks nothing.
	secret := vm.NewMap()
	// Argument validation MATCHES the real nested object, unlike the cache/ci stubs above.
	// A dry run exists to catch structural mistakes before they cost a build, so a stub
	// that accepts what the real call rejects inverts its whole point: `read()` with no
	// reference, or `provider("onepassword")` passing a string where a spell handle
	// belongs, would pass the dry run and fail the real one.
	secret.MapSet("provider", function("magus.secret.provider", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsMap() {
			return vm.Null, fmt.Errorf(`magus\secret.provider: expected an imported spell handle`)
		}
		if nv, ok := args[0].MapGet("name"); !ok || !nv.IsString() || nv.AsString() == "" {
			return vm.Null, fmt.Errorf(`magus\secret.provider: argument is not a spell handle (no name)`)
		}
		return vm.Null, nil
	}))
	secret.MapSet("read", function("magus.secret.read", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsString() || args[0].AsString() == "" {
			return vm.Null, fmt.Errorf(`magus\secret.read: expected a non-empty reference string`)
		}
		return vm.StringValue("<secret>"), nil
	}))
	// grant() and endpoint() validate exactly like the real namespace and then do
	// nothing. A grant registers a rule rather than resolving anything, so there is no
	// credential work for a dry run to avoid here: only the validation, which is the
	// part a structure-only pass most wants to run.
	//
	// endpoint() returns a SYNTACTICALLY REAL but unroutable loopback URL. Null would
	// make a trace die on the string concat a magusfile does with it (ctx.with_env),
	// and a real listener has no business existing in a dry run; port 0 cannot be
	// connected to, so a trace that leaks this into a command leaks nothing that works.
	secret.MapSet("endpoint", function("magus.secret.endpoint", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if err := secretGrantStubArg("endpoint", args); err != nil {
			return vm.Null, err
		}
		return vm.StringValue("http://127.0.0.1:0"), nil
	}))
	m.MapSet("secret", secret)

	// magus.workspaceProvider(<...>): wires a workspace-provider spell in the real module.
	// Stubbed no-op for the same reason as the two above; the playground has no
	// workspace to fold provided projects into, and no VM to run the provider.
	m.MapSet("workspaceProvider", function("magus.workspaceProvider", retNull))

	// has_charm(name) reports whether name is in the active charm set (tr.charms), so
	// a `run t:charm` dry-run takes charm-gated branches. The same closure backs
	// ctx.has_charm (see buildContext).
	m.MapSet("hasCharm", function("magus.hasCharm", traceHasCharm(tr)))

	// magus.log.*: the emitting members, grouped as they are in the real bindings.
	// hint rides along here rather than with the runtime-only stubs below because it
	// emits, and a dry run should show it in target order like any other message.
	logLevels := vm.NewMap()
	for _, level := range []string{"info", "warn", "error", "debug", "hint"} {
		logLevels.MapSet(level, function("magus.log."+level, func(_ context.Context, args []vm.Value) (vm.Value, error) {
			// Traced as a per-target op (attributed to tr.cur) so a dry-run shows
			// each target's logs in order; writing to the shared output buffer would
			// mix every probed target's logs together.
			tr.addOp("log", level, stringArg(args, 0))
			return vm.Null, nil
		}))
	}
	m.MapSet("log", logLevels)

	// magus.raise(code, message, cause?, url?) fails with a coded diagnostic. A dry run
	// must not actually fail, so it traces the code and message and returns; the point
	// of the probe is which branch a target would take, not that it aborts there.
	m.MapSet("raise", function("magus.raise", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		code := ""
		if len(args) > 0 {
			if v, ok := args[0].MapGet("code"); ok && v.IsString() {
				code = v.AsString()
			}
		}
		tr.addOp("raise", code, stringArg(args, 1))
		return vm.Null, nil
	}))

	// magus.diagnosticCode(text) mints the object raise takes. A dry run reads no
	// magus.yaml, so it checks no prefix and hands the text back as a workspace code.
	m.MapSet("diagnosticCode", function("magus.diagnosticCode", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		code := vm.NewMap()
		code.MapSet("code", vm.StringValue(stringArg(args, 0)))
		code.MapSet("origin", vm.StringValue("workspace"))
		return code, nil
	}))

	// magus.run(argv, opts?) recursively invokes `magus run <argv>`. The dry run
	// can't re-enter the runner, so it traces the invocation (the target and any
	// :charm suffix from argv[0]) as an op, the one imperative alternative to a
	// ctx.needs() DAG edge.
	m.MapSet("run", function("magus.run", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if ref := firstListString(args); ref != "" {
			target, charms := splitTargetRef(ref)
			display := target
			if len(charms) > 0 {
				display = fmt.Sprintf("%s:%s", target, strings.Join(charms, ","))
			}
			tr.addOp("run", display, "")
		}
		return emptyExecResult(), nil
	}))

	// magus.cmd returns a captured-command result on the real module; stub it as an
	// empty success so `magus.cmd(...).stdout` and the like don't blow up in a dry run.
	m.MapSet("cmd", function("magus.cmd", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return emptyExecResult(), nil
	}))
	m.MapSet("cmdAll", function("magus.cmdAll", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		var results []vm.Value
		if len(args) > 0 && args[0].IsList() {
			for range args[0].ListItems() {
				results = append(results, emptyExecResult())
			}
		}
		return vm.ListValue(results), nil
	}))

	// The read-only verbs return workspace data on the real module. A dry run has no
	// workspace, so each is stubbed with its result SHAPE (an empty but correctly-keyed
	// record), so field access (magus\describe.project().projects, .affected) still
	// resolves instead of blowing up on null.
	m.MapSet("describe", dryDescribe())
	m.MapSet("magus__Change__affected", function("magus.affected", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("base", vm.StringValue(""))
		res.MapSet("changed", vm.ListValue(nil))
		res.MapSet("seed", vm.ListValue(nil))
		res.MapSet("filesBySeed", vm.NewMap())
		res.MapSet("affected", vm.ListValue(nil))
		return res, nil
	}))
	// The reports magus returns as domain types (doctor, impact, history metrics) fork a
	// real magus in the live host. Same rule as
	// ls/affected: stub each with its result shape so `magus.doctor().summary.fail`
	// and friends resolve. Field names track the Buzz mirrors in
	// internal/spell/gen/types.
	m.MapSet("clean", function("magus.clean", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("removed", vm.ListValue(nil))
		res.MapSet("tracked", vm.ListValue(nil))
		res.MapSet("dryRun", vm.BoolValue(false))
		return res, nil
	}))
	m.MapSet("doctor", function("magus.doctor", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("workspace", vm.StringValue(""))
		res.MapSet("checks", vm.ListValue(nil))
		summary := vm.NewMap()
		summary.MapSet("ok", vm.IntValue(0))
		summary.MapSet("fail", vm.IntValue(0))
		summary.MapSet("advice", vm.IntValue(0))
		res.MapSet("summary", summary)
		return res, nil
	}))
	m.MapSet("magus__Workspace__attention", function("magus.attention", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("requests", vm.ListValue(nil))
		res.MapSet("store", vm.StringValue(""))
		return res, nil
	}))
	m.MapSet("magus__Change__diff", function("magus.diff", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("base", vm.StringValue(""))
		res.MapSet("files", vm.ListValue(nil))
		res.MapSet("seedProjects", vm.ListValue(nil))
		res.MapSet("affectedProjects", vm.ListValue(nil))
		res.MapSet("notes", vm.ListValue(nil))
		return res, nil
	}))
	m.MapSet("magus__Change__impact", function("magus.impact", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("base", vm.StringValue(""))
		res.MapSet("changedFileCount", vm.IntValue(0))
		res.MapSet("changedFiles", vm.ListValue(nil))
		res.MapSet("seedProjects", vm.ListValue(nil))
		res.MapSet("affectedProjects", vm.ListValue(nil))
		res.MapSet("changedSymbols", vm.ListValue(nil))
		res.MapSet("changedFileCoverage", vm.ListValue(nil))
		res.MapSet("notes", vm.ListValue(nil))
		return res, nil
	}))
	// A dry run performs no VCS probe, so nothing has drifted by construction. The
	// shape still has to match the real verdict, so a magusfile reading .files or
	// .drifted behaves the same under --dry-run as it does for real.
	m.MapSet("magus__ChangeRiskFunction__charged", function("magus.ChangeRiskFunction.charged", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.BoolValue(false), nil
	}))
	m.MapSet("magus__FunctionGap__decided", function("magus.FunctionGap.decided", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.BoolValue(false), nil
	}))
	m.MapSet("magus__Workspace__diagnoseDrift", function("magus.diagnoseDrift", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("drifted", vm.BoolValue(false))
		res.MapSet("code", vm.StringValue(""))
		res.MapSet("message", vm.StringValue(""))
		res.MapSet("url", vm.StringValue(""))
		res.MapSet("files", vm.ListValue(nil))
		return res, nil
	}))
	// History metrics are one shaped record each: a null would break
	// `.ownership.projects` / `.volatility.targets` where an empty list does not.
	m.MapSet("magus__History__hotspots", function("magus.hotspots", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return historyMetric("nodes", "files"), nil
	}))
	m.MapSet("magus__History__affinity", function("magus.affinity", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return historyMetric("pairs"), nil
	}))
	m.MapSet("magus__History__ownership", function("magus.ownership", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return historyMetric("projects"), nil
	}))
	m.MapSet("magus__History__trend", function("magus.trend", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return historyMetric("projects"), nil
	}))
	m.MapSet("magus__Workspace__volatility", function("magus.volatility", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("definition", vm.StringValue(""))
		res.MapSet("threshold", vm.FloatValue(0))
		res.MapSet("targets", vm.ListValue(nil))
		return res, nil
	}))
	m.MapSet("magus__Graph__unreferenced", function("magus.unreferenced", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return knowledgeMetric("symbols"), nil
	}))
	m.MapSet("magus__Graph__duplication", function("magus.duplication", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return knowledgeMetric("groups"), nil
	}))
	m.MapSet("modelTiers", function("magus.modelTiers", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("definition", vm.StringValue(""))
		res.MapSet("models", vm.ListValue(nil))
		return res, nil
	}))
	m.MapSet("slotPolicy", function("magus.slotPolicy", retNull))
	m.MapSet("magus__Workspace__grouping", function("magus.grouping", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("definition", vm.StringValue(""))
		res.MapSet("shapes", vm.ListValue(nil))
		return res, nil
	}))
	m.MapSet("where", function("magus.where", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.StringValue(""), nil
	}))
	m.MapSet("magus__Graph__projectGraph", function("magus.projectGraph", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("nodes", vm.ListValue(nil))
		res.MapSet("dependsOn", vm.NewMap())
		res.MapSet("blastRadius", vm.NewMap())
		return res, nil
	}))
	// magus.job.<...>: a namespace in the real module. A dry run neither reads nor
	// writes the real job store file, so list() reports it empty and put() echoes a
	// shaped-but-zero row rather than the one a script asked to record, the same "no
	// real effect" rule diagnoseDrift documents above.

	m.MapSet("magus__Workspace__jobs", function("magus.job.list", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("jobs", vm.ListValue(nil))
		res.MapSet("overlaps", vm.ListValue(nil))
		return res, nil
	}))
	m.MapSet("magus__Workspace__putJob", function("magus.Workspace.putJob", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectJob(types.Job{}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("magus__Workspace__clearJobs", function("magus.job.clear", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.IntValue(0), nil
	}))

	// A dry run starts no service: acquire answers with an unowned lease, release does nothing.
	service := vm.NewMap()
	service.MapSet("acquire", function("magus.service.acquire", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("key", vm.StringValue(""))
		res.MapSet("owned", vm.BoolValue(false))
		res.MapSet("brokered", vm.BoolValue(false))
		res.MapSet("idle", vm.StringValue(""))
		return res, nil
	}))
	service.MapSet("release", function("magus.service.release", retNull))
	m.MapSet("service", service)

	// The knowledge-graph reads, output and vcs.checkpoint read real state the
	// dry run never opens, so each answers with its snake_case record shaped and empty.
	shaped := func(name string, fields map[string]vm.Value) vm.Value {
		return function(name, func(_ context.Context, _ []vm.Value) (vm.Value, error) {
			res := vm.NewMap()
			for k, v := range fields {
				res.MapSet(k, v)
			}
			return res, nil
		})
	}
	empty := vm.ListValue(nil)
	m.MapSet("magus__Graph__query", shaped("magus.query", map[string]vm.Value{
		"definition": vm.StringValue(""), "query": vm.StringValue(""), "match_count": vm.IntValue(0),
		"matches": empty, "nodes": empty, "links": empty, "answer": vm.NewMap(),
	}))
	m.MapSet("magus__Graph__explain", shaped("magus.explain", map[string]vm.Value{
		"definition": vm.StringValue(""), "node": vm.NewMap(), "blast_radius": vm.NewMap(), "out": empty, "in": empty,
	}))
	m.MapSet("magus__Graph__path", shaped("magus.path", map[string]vm.Value{
		"definition": vm.StringValue(""), "from": vm.StringValue(""), "to": vm.StringValue(""), "found": vm.BoolValue(false), "steps": empty,
	}))
	m.MapSet("magus__Graph__refs", shaped("magus.refs", map[string]vm.Value{
		"definition": vm.StringValue(""), "symbol": vm.StringValue(""), "file_count": vm.IntValue(0),
		"ref_count": vm.IntValue(0), "defs": empty, "refs": empty, "answer": vm.NewMap(),
	}))
	m.MapSet("magus__Graph__related", function("magus.magus__Graph__related", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectKnowledgeRelated(types.KnowledgeRelated{}), nil
	}))
	m.MapSet("magus__Graph__routing", function("magus.magus__Graph__routing", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectKnowledgeRouting(types.KnowledgeRouting{APIVersion: types.KnowledgeAPIVersion}), nil
	}))
	m.MapSet("magus__Graph__stats", shaped("magus.stats", map[string]vm.Value{
		"definition": vm.StringValue(""), "node_count": vm.IntValue(0), "edge_count": vm.IntValue(0),
		"gods": empty, "orphans": empty, "coverage": empty,
	}))
	// indexed stays false: the dry run read no index, and a drift check has to refuse on that.
	m.MapSet("magus__Graph__imports", shaped("magus.importGraph", map[string]vm.Value{
		"indexed": vm.BoolValue(false), "packages": vm.NewMap(),
	}))
	// No index was read, so there are no indexes to vouch for the rows and no rows: a gate
	// reading this refuses on the missing index rather than passing on an empty list.
	m.MapSet("magus__Graph__precedents", shaped("magus.precedents", map[string]vm.Value{
		"precedents": empty, "indexes": empty,
	}))
	// Empty for the reason precedents is.
	m.MapSet("magus__Graph__symbols", shaped("magus.symbols", map[string]vm.Value{
		"symbols": empty, "indexes": empty,
	}))
	// Empty for the reason precedents is.
	m.MapSet("magus__Change__conformance", shaped("magus.conformance", map[string]vm.Value{
		"definition": vm.StringValue(""), "distributions": empty, "stale": empty, "excluded": vm.IntValue(0), "answer": vm.NewMap(), "indexes": empty,
	}))
	// A preview exports and indexes no base, so it names no commit and touches nothing.
	m.MapSet("magus__Change__conformanceBase", shaped("magus.conformanceBase", map[string]vm.Value{"commit": vm.StringValue(""), "distributions": empty, "packages": empty, "touched": empty, "unmeasured": empty}))
	m.MapSet("magus__Change__mergeBase", function("magus.conformanceBase", func(context.Context, []vm.Value) (vm.Value, error) {
		return vm.StringValue(""), nil
	}))
	// A preview freshens no coverage profile, so nothing is scored.
	risk := map[string]vm.Value{
		"definition": vm.StringValue(""), "base": vm.StringValue(""), "functions": empty, "gaps": empty,
	}
	m.MapSet("magus__Change__risk", shaped("magus.risk", risk))
	m.MapSet("magus__Workspace__risk", shaped("magus.risk", risk))
	// The typed records come from the generated encoders, so a dry run exposes exactly the
	// fields a diagram reads. Nothing is raised: the preview has no graph to hold a path or
	// a layer against, so importsIndexed stays false and a neighborhood's verdict unknown.
	firstStr := func(args []vm.Value) string {
		if len(args) > 0 && args[0].IsString() {
			return args[0].AsString()
		}
		return ""
	}
	m.MapSet("magus__Graph__dir", recordMethod("magus.dir", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		p := firstStr(args)
		return bridge.ObjectDir(types.Dir{Path: p, ID: fmt.Sprintf("%s:%s", types.KindDir, p)}), nil
	}))
	m.MapSet("magus__Graph__dirs", function("magus.dirs", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.ListValue(nil), nil
	}))
	m.MapSet("magus__Graph__layer", recordMethod("magus.layer", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		return bridge.ObjectLayer(types.Layer{Name: firstStr(args)}), nil
	}))
	m.MapSet("magus__Graph__neighborhood", recordMethod("magus.neighborhood", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		return bridge.ObjectKnowledgeNeighborhoodOutput(types.KnowledgeNeighborhoodOutput{
			Definition: types.KnowledgeNeighborhoodDefinition,
			Focus:      firstStr(args),
			Answer:     types.KnowledgeAnswer{Verdict: types.VerdictUnknown, Reason: types.ReasonCoverageUnknown},
		}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("output", shaped("magus.output", map[string]vm.Value{
		"ref": vm.StringValue(""), "project": vm.StringValue(""), "target": vm.StringValue(""),
		"failed": vm.BoolValue(false), "duration_ms": vm.IntValue(0), "output": vm.StringValue(""),
	}))

	// The real shape parser pulls vcs and os/user into the WASM playground,
	// so shape answers as an unreadable line.
	guard.MapSet("shape", function("magus.guard.shape", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.StringValue(""), nil
	}))
	guard.MapSet("shapes", function("magus.guard.shapes", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.ListValue(nil), nil
	}))
	addSessionMembers(m, sess)

	// A tier is proven from a checkout's diff and go list, neither of which the sandbox has,
	// so assess raises rather than answer a tier nothing measured.
	m.MapSet("magus__Change__tier", function("magus.risk.assess", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.Null, errors.New(`magus\change().tier: the playground has no checkout to measure a change in`)
	}))

	m.MapSet("workspace", function("magus.workspace", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		return bridge.ObjectMagusWorkspace(types.MagusWorkspace{Dir: firstStr(args)}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("graph", function("magus.graph", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectSymbolIndexDigest(types.SymbolIndexDigest{}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("change", function("magus.change", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		return bridge.ObjectChange(types.Change{Base: firstStr(args)}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("history", function("magus.history", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectHistory(types.History{}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("job", function("magus.job", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		return bridge.ObjectJob(types.Job{Job: job.Job{ID: firstStr(args)}}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("session", function("magus.session", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectSession(types.Session{}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("modelTier", function("magus.modelTier", retNull))
	m.MapSet("magus__Workspace__forkObservations", function("magus.Workspace.forkObservations", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectJobForkObservations(job.ForkObservations{}), nil
	}))
	m.MapSet("magus__Workspace__unmerged", function("magus.Workspace.unmerged", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectJobUnmergedReport(job.UnmergedReport{}), nil
	}))
	m.MapSet("magus__Workspace__unverified", function("magus.Workspace.unverified", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectUnverifiedReport(types.UnverifiedReport{Unknown: "a dry run reads no recorded runs"}), nil
	}))
	m.MapSet("magus__Workspace__tierOutcomes", function("magus.Workspace.tierOutcomes", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return historyMetric("models"), nil
	}))
	m.MapSet("magus__Job__exit", function("magus.Job.exit", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectJob(types.Job{}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	m.MapSet("magus__Job__wait", function("magus.Job.wait", retNull))
	m.MapSet("magus__Job__register", function("magus.Job.register", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectJobRegistration(types.JobRegistration{}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))

	addPureMagus(m)

	// The skill catalog is internal/agent's, which the sandbox does not link either.
	m.MapSet("magus__Workspace__skills", function("magus.skills", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.ListValue(nil), nil
	}))

	m.MapSet("magus__Workspace__diskReclaim", shaped("magus.diskReclaim", map[string]vm.Value{
		"caches": empty, "listCommand": vm.StringValue(""),
	}))

	// Runtime-only members (a debugger, hints, fatal-abort, cache busting) have no
	// dry-run effect; stub them as no-ops so a reference resolves. They're here to
	// satisfy the API parity guard, not because the dry run acts on them.
	for _, name := range []string{"fatal", "pry", "magus__Workspace__bustCache", "magus__Workspace__fileDiskAttention"} {
		m.MapSet(name, function("magus."+name, retNull))
	}

	return m
}

// addSessionMembers stubs the Session object's methods. mark echoes a zero row, as job.put
// does. raise and withdraw emit nothing, so the id they answer is empty.
func addSessionMembers(m vm.Value, sess *buzz.Session) {
	m.MapSet("magus__Session__trail", function("magus.Session.trail", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectFeedbackReport(feedback.Report{}), nil
	}))
	m.MapSet("magus__Session__marks", function("magus.Session.marks", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.ListValue(nil), nil
	}))
	m.MapSet("magus__Session__mark", function("magus.Session.mark", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectFeedbackMark(feedback.Mark{}, ffi.SessionEnums(ctx, sess, "magus")), nil
	}))
	emitted := func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return bridge.ObjectAttentionEmitted(types.AttentionEmitted{}), nil
	}
	m.MapSet("magus__Session__raise", function("magus.Session.raise", emitted))
	m.MapSet("magus__Session__withdraw", function("magus.Session.withdraw", emitted))
}

// recordMethod removes the receiver before a tracing stub reads user arguments.
func recordMethod(name string, f func(context.Context, []vm.Value) (vm.Value, error)) vm.Value {
	return function(name, func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		return f(ctx, args[1:])
	})
}

func retNull(context.Context, []vm.Value) (vm.Value, error) { return vm.Null, nil }

// historyMetric shapes one VCS-backed history metric. All four share a
// definition/commits/since header and differ only in which lists they carry.
func historyMetric(listKeys ...string) vm.Value {
	v := vm.NewMap()
	v.MapSet("definition", vm.StringValue(""))
	v.MapSet("commits", vm.IntValue(0))
	v.MapSet("since", vm.StringValue(""))
	for _, k := range listKeys {
		v.MapSet(k, vm.ListValue(nil))
	}
	return v
}

// knowledgeMetric shapes unreferenced/duplication: definition + list + answer.
func knowledgeMetric(listKey string) vm.Value {
	answer := vm.NewMap()
	answer.MapSet("verdict", vm.StringValue(""))
	answer.MapSet("reason", vm.StringValue(""))
	answer.MapSet("uncovered", vm.ListValue(nil))
	v := vm.NewMap()
	v.MapSet("definition", vm.StringValue(""))
	v.MapSet(listKey, vm.ListValue(nil))
	v.MapSet("answer", answer)
	return v
}

// traceNeeds backs ctx.needs: it traces a same-project edge per target
// function argument, keyed by the function's declared name (FunName) run through the
// same normalizer as the real binding's resolveTargetFun; a glob(...) list arg is
// flattened to its handles. Cross-project handles aren't modeled in the single-file dry
// run (there's no sibling project in the sandbox), so a non-function argument is
// skipped, best-effort. Like the real binding, a call naming no target (no argument, or
// only empty lists) raises.
func traceNeeds(tr *Tracer) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(_ context.Context, args []vm.Value) (vm.Value, error) {
		named := 0
		var trace func(a vm.Value)
		trace = func(a vm.Value) {
			if a.IsList() {
				for _, el := range a.ListItems() {
					trace(el)
				}
				return
			}
			// Counted before the skip below: an unmodeled cross-project handle still names
			// a target.
			named++
			if a.IsFun() {
				if name := a.FunName(); name != "" {
					tr.addEdge(normalizeTarget(name))
				}
			}
		}
		for _, a := range args {
			trace(a)
		}
		if named == 0 {
			return vm.Null, errors.New("ctx.needs: names no target, pass a target function, a project import member, or a ctx.glob(...) that matches one")
		}
		return vm.Null, nil
	}
}

// traceGlob backs ctx.glob: it expands each pattern against the
// discovered target set (tr.targetKeys) and RETURNS the matches as target handles, so
// needs(glob("...")) traces an edge per match. Mirrors the real binding's buildBuzzGlob:
// a pattern resolves to handles, keeping needs monomorphic.
func traceGlob(tr *Tracer) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(_ context.Context, args []vm.Value) (vm.Value, error) {
		// Every pattern is collected BEFORE matching: "!" negation subtracts from the
		// union, so it is a property of the whole list, not of one pattern in isolation.
		var patterns []string
		for _, a := range args {
			if !a.IsString() {
				continue
			}
			patterns = append(patterns, a.AsString())
		}
		matched, err := types.MatchTargetPatterns(tr.targetKeys, patterns)
		if err != nil {
			return vm.Null, fmt.Errorf("ctx.glob: %w", err)
		}
		// The real binding raises here too: an empty list let a needs pass having run nothing.
		if len(matched) == 0 && len(patterns) > 0 {
			quoted := make([]string, len(patterns))
			for i, p := range patterns {
				quoted[i] = strconv.Quote(p)
			}
			return vm.Null, fmt.Errorf("ctx.glob: %s matches no exported target of this project", strings.Join(quoted, ", "))
		}
		handles := make([]vm.Value, 0, len(matched))
		for _, name := range matched {
			handles = append(handles, function(name, retNull))
		}
		return vm.ListValue(handles), nil
	}
}

// traceHasCharm backs magus.has_charm and ctx.has_charm: it reports whether name is in
// the active charm set (tr.charms), so a `run t:charm` dry-run takes charm-gated
// branches. For a plain graph/ls load the set is empty, so every branch reads un-charmed.
func traceHasCharm(tr *Tracer) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(_ context.Context, args []vm.Value) (vm.Value, error) {
		// Normalize the query the way types.HasCharm does on the real path: the
		// stored set is canonical, so a raw compare here answers differently than
		// the run being traced.
		name := types.Normalize(stringArg(args, 0))
		for _, c := range tr.charms {
			if c == name {
				return vm.BoolValue(true), nil
			}
		}
		return vm.BoolValue(false), nil
	}
}

// buildContext builds the magus.Context value a target receives as its first argument in a
// dry run. Its methods mirror the tracing magus.* members (needs/glob trace and expand
// graph edges, has_charm reads the active charm set), so a ctx-form body traces exactly
// as the old global form did. File declarations are inert: the dry graph reads the footprint
// statically (describe.Extract), never by tracing the body.
func buildContext(tr *Tracer) vm.Value {
	c := vm.NewMap()
	c.MapSet("needs", function("ctx.needs", traceNeeds(tr)))
	c.MapSet("glob", function("ctx.glob", traceGlob(tr)))
	c.MapSet("hasCharm", function("ctx.hasCharm", traceHasCharm(tr)))
	// A dry run narrows nothing, so it traces the whole-suite arm.
	c.MapSet("narrowed", function("ctx.narrowed", func(context.Context, []vm.Value) (vm.Value, error) { return vm.BoolValue(false), nil }))
	// A dry run seats nothing, so a body sized by ctx.slots() traces at one slot.
	c.MapSet("slots", function("ctx.slots", func(context.Context, []vm.Value) (vm.Value, error) { return vm.IntValue(1), nil }))
	c.MapSet("readsFiles", function("ctx.readsFiles", retNull))
	c.MapSet("writesFiles", function("ctx.writesFiles", retNull))
	c.MapSet("observes", function("ctx.observes", retNull))
	c.MapSet("permitted", function("ctx.permitted", retNull))
	// Inert, like the file declarations above: a dry run holds nothing, and driving
	// the resource fiber would run its acquire and release halves for real, which is
	// exactly what a dry run promises not to do.
	//
	// TODO: a ctx.needs(...) written INSIDE a ctx.uses body is not traced from here.
	// Whether that matters depends on describe.Extract, which reads declarations
	// statically and walks both arms of a branch; if it does not descend into a
	// closure argument, a region would hide graph edges. Settle before ctx.uses is
	// used anywhere real. Sitting next to needs makes it MORE acute, not less: the
	// pairing invites exactly the composition that goes untraced.
	c.MapSet("uses", function("ctx.uses", retNull))
	return c
}

// captureConfigure reads a magus.project call into the project path plus
// its options map. It mirrors the real binding: configure({...}) customizes this
// project (path defaults to "."), configure(path, {...}) an explicit one. Returns a
// null opts value (no-op) for a malformed call.
func captureConfigure(args []vm.Value) (string, vm.Value) {
	path := "."
	var opts = vm.Null
	if len(args) >= 1 && args[0].IsString() {
		path = args[0].AsString()
		if len(args) >= 2 {
			opts = args[1]
		}
	} else if len(args) >= 1 {
		opts = args[0]
	}
	if !opts.IsMap() {
		return path, vm.Null
	}
	return path, opts
}

// dryKnownProjectOptionKeys / dryKnownTargetPolicyKeys / dryKnownToolBoundKeys are the
// SAME tables the real binding (internal/interp/bindings/project.go) rejects
// against, so the playground/dry path rejects the same typos the real engine does
// instead of silently dropping them.
//
// Not mirrors: the first two were hand-maintained slices claiming to mirror the
// engine's and each had drifted, and there was no third one at all.
var (
	dryKnownProjectOptionKeys = types.ProjectOptionKeys()
	dryKnownTargetPolicyKeys  = types.TargetPolicyKeys()
	dryKnownToolBoundKeys     = types.ToolBoundKeys
)

// checkUnknownKeys is the engine's checkUnknownKeys over the same shared decision. This
// host's copy of the key VOCABULARY had already drifted once, accepting a preview a real
// run rejected; a second copy of the RULE would fail the same way.
func checkUnknownKeys(ctx context.Context, m vm.Value, known []string, where string) error {
	if !m.IsMap() {
		return nil
	}
	ignored, err := hint.CheckKeys(m.MapKeys(), known, types.RemovedOptions, where)
	for _, k := range ignored {
		slog.With(attr.Component("magusfile")).WarnContext(ctx, "ignoring an option this magus does not recognize",
			slog.String("where", where), slog.String("option", k),
			slog.String("advice", hint.IgnoredKeyAdvice()))
	}
	return err
}

// traceProject flattens the path and emitted options of a magus.project
// call into the graph model. It mirrors parseBuzzProjectOptions in the real binding,
// including its unknown-key and bad-slots-value validation.
func (r *Tracer) traceProject(ctx context.Context, path string, opts vm.Value) error {
	p := Project{Path: path}
	if opts.IsMap() {
		if err := checkUnknownKeys(ctx, opts, dryKnownProjectOptionKeys, "magus.project"); err != nil {
			return err
		}
		if v, ok := opts.MapGet("depends_on"); ok {
			p.DependsOn = valToStrings(v)
		}
		if v, ok := opts.MapGet("outputs"); ok {
			p.Outputs = valToStrings(v)
		}
		if v, ok := opts.MapGet("sources"); ok {
			p.Sources = valToStrings(v)
		}
		// Shape only: the preview has no tree to hold a directory's existence against.
		if v, ok := opts.MapGet("layers"); ok {
			if !v.IsMap() || len(v.MapKeys()) == 0 {
				return types.DiagnosticErrorf(types.LayerDeclarationInvalid,
					`magus.project: "layers" takes a map of workspace-relative directory or glob to layer name, e.g. {"internal/handler/**": "handler"}`)
			}
			for _, dir := range v.MapKeys() {
				nv, _ := v.MapGet(dir)
				if !nv.IsString() {
					return types.DiagnosticErrorf(types.LayerDeclarationInvalid,
						`magus.project: "layers"[%q]: the layer name must be a string, got a %s`, dir, nv.Kind())
				}
				if err := types.CheckLayer(dir, nv.AsString()); err != nil {
					return err
				}
			}
		}
		// Shape only: the preview loads no policy module.
		if v, ok := opts.MapGet("slotPolicy"); ok && !v.IsFun() {
			return fmt.Errorf(`magus.project: "slotPolicy" takes a fun(m: SlotMeasures) > SlotClaim, got a %s`, v.Kind())
		}
		if v, ok := opts.MapGet("spells"); ok && v.IsList() {
			for _, item := range v.ListItems() {
				if item.IsMap() {
					if nv, ok := item.MapGet("name"); ok && nv.IsString() {
						p.Spells = append(p.Spells, nv.AsString())
					}
				}
			}
		}
		// tools is bin -> {min, below}, the same nesting the real binding walks. Only
		// the bound keys are checked here: the preview reports no version window, so
		// decoding the values would store something nothing reads.
		if v, ok := opts.MapGet("tools"); ok && v.IsMap() {
			for _, bin := range v.MapKeys() {
				bv, ok := v.MapGet(bin)
				if !ok || !bv.IsMap() {
					continue
				}
				// Strict, matching the engine: min/below cannot grow, so an unknown key
				// there is a typo rather than one this binary predates.
				if err := hint.RejectUnknownKeys(bv.MapKeys(), dryKnownToolBoundKeys,
					fmt.Sprintf("magus.project: tools[%q]", bin)); err != nil {
					return err
				}
			}
		}
		if v, ok := opts.MapGet("targets"); ok && v.IsMap() {
			for _, rawName := range v.MapKeys() {
				pv, ok := v.MapGet(rawName)
				if !ok || !pv.IsMap() {
					continue
				}
				if err := checkUnknownKeys(ctx, pv, dryKnownTargetPolicyKeys,
					fmt.Sprintf("magus.project: targets[%q]", rawName)); err != nil {
					return err
				}
				name := types.Normalize(rawName)
				// Per-target policy mirrors the real binding (project.go):
				// skip_cache opts the target out of the cache; exclusive runs it
				// alone against the batch.
				//
				// skip_cache is a REASON, not a flag, and this path must reject the
				// bare `true` for the same reason the real binding does. A Buzz string
				// is truthy, so the old `sv.Bool()` accepted both forms, which meant
				// the Playground and the editor's diagnostics stayed green on a
				// magusfile that `magus run` refuses to load.
				if sv, ok := pv.MapGet("skip_cache"); ok {
					var reason string
					if sv.IsString() {
						reason = strings.TrimSpace(sv.AsString())
					}
					if reason == "" {
						return fmt.Errorf(
							"magus.project: targets[%q].skip_cache needs a reason string saying why REPLAYING this target would be wrong, such as \"signs a fresh artifact per invocation\", "+
								"for a fresh run use `--no-cache` instead, and a target that simply produces no files caches correctly with no policy at all", rawName)
					}
					p.NoCache = append(p.NoCache, name)
				}
				if hv, ok := pv.MapGet("needs_approval"); ok {
					var reason string
					if hv.IsString() {
						reason = strings.TrimSpace(hv.AsString())
					}
					if reason == "" {
						return fmt.Errorf(
							"magus.project: targets[%q].needs_approval needs a reason string saying what running this target costs, e.g. \"launches paid model sessions, up to $4 each\", "+
								"the guard quotes it to the agent it stops and in the approval it asks for", rawName)
					}
				}
				if sv, ok := pv.MapGet("slots"); ok {
					if !sv.IsInt() {
						return fmt.Errorf(
							"magus.project: targets[%q].slots must be a whole number, got a %s",
							rawName, sv.Kind())
					}
					n := sv.AsInt()
					if n < 1 {
						return fmt.Errorf(
							"magus.project: targets[%q].slots must be >= 1, got %d", rawName, n)
					}
					p.Slots = append(p.Slots, fmt.Sprintf("%s=%d", name, n))
				}
			}
		}
	}
	r.projects = append(r.projects, p)
	return nil
}

// buildSpell builds the object bound by `import "magus/spell/<name>"`: each op is
// a tracing callable reachable as spell["<name>-<verb>"](), plus listTargets()
// and the handle metadata fields the real spell handle exposes.
func buildSpell(name string, ops []string, tr *Tracer) vm.Value {
	h := vm.NewMap()
	h.MapSet("name", vm.StringValue(name))
	for _, op := range ops {
		h.MapSet(op, function("spell."+op, func(_ context.Context, args []vm.Value) (vm.Value, error) {
			tr.addOp("spell", op, spellArgsDetail(args))
			return vm.Null, nil
		}))
	}
	opsCopy := append([]string(nil), ops...)
	h.MapSet("listTargets", function("spell.listTargets", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return stringsToList(opsCopy), nil
	}))
	return h
}

// buildProc stubs the proc module: exec traces its argv and reports an empty
// success, so a probed body runs past it; shell returns the {bin, args} the real one
// would, with /bin/sh as the default shell on every platform.
func buildProc(tr *Tracer) vm.Value {
	m := vm.NewMap()
	m.MapSet("exec", function("proc.exec", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if bin := stringArg(args, 0); bin != "" {
			var rest []string
			if len(args) > 1 {
				rest = valToStrings(args[1])
			}
			tr.addExec(append([]string{bin}, rest...))
		}
		return bridge.ObjectExecResult(types.ExecResult{OK: true}), nil
	}))
	m.MapSet("shell", function("proc.shell", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		shell := cmp.Or(stringArg(args, 1), "/bin/sh")
		return bridge.ObjectShellCommand(types.ShellCommand{Bin: shell, Args: []string{"-c", stringArg(args, 0)}}), nil
	}))
	return m
}

func stringsToList(ss []string) vm.Value {
	items := make([]vm.Value, len(ss))
	for i, s := range ss {
		items[i] = vm.StringValue(s)
	}
	return vm.ListValue(items)
}

// valToStrings reads a Buzz str or [str] into a Go slice.
func valToStrings(v vm.Value) []string {
	if v.IsString() {
		return []string{v.AsString()}
	}
	if v.IsList() {
		var out []string
		for _, item := range v.ListItems() {
			if item.IsString() {
				out = append(out, item.AsString())
			}
		}
		return out
	}
	return nil
}

// stringArg returns args[i] as a string, or fallback if it is absent or not a str.
func stringArg(args []vm.Value, i int) string {
	if i < len(args) && args[i].IsString() {
		return args[i].AsString()
	}
	return ""
}

func spellArgsDetail(args []vm.Value) string {
	if len(args) == 0 || !args[0].IsMap() {
		return ""
	}
	if av, ok := args[0].MapGet("args"); ok {
		return strings.Join(valToStrings(av), " ")
	}
	return ""
}

// emptyExecResult is the {stdout, stderr, code, success} trace the captured-command
// magus.* members return; a dry-run stub reports an empty success.
func emptyExecResult() vm.Value {
	res := vm.NewMap()
	res.MapSet("stdout", vm.StringValue(""))
	res.MapSet("stderr", vm.StringValue(""))
	res.MapSet("code", vm.IntValue(0))
	res.MapSet("success", vm.BoolValue(true))
	return res
}

// dryDescribe is magus\describe with every method stubbed by its result shape: a
// collection method returns an empty list (the real one returns a collection whether
// or not a name selects), and a report method returns its empty-but-keyed record, so
// `magus\describe.tool().lifecycle.state` resolves. The module registry and the
// skill catalog are not linked into the sandbox, so module is empty too.
func dryDescribe() vm.Value {
	d := vm.NewMap()
	emptyList := func(_ context.Context, _ []vm.Value) (vm.Value, error) { return vm.ListValue(nil), nil }
	for _, name := range []string{"module", "spell", "charm", "target", "evaluatedTarget", "evaluatedProject", "workspace", "rule", "harness", "mcpTool"} {
		d.MapSet(name, function("magus.describe."+name, emptyList))
	}
	d.MapSet("file", function("magus.describe.file", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("definition", vm.StringValue(""))
		res.MapSet("count", vm.IntValue(0))
		res.MapSet("files", vm.ListValue(nil))
		res.MapSet("overlaps", vm.ListValue(nil))
		return res, nil
	}))
	d.MapSet("project", function("magus.describe.project", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("workspace", vm.StringValue(""))
		res.MapSet("count", vm.IntValue(0))
		res.MapSet("projects", vm.ListValue(nil))
		return res, nil
	}))
	d.MapSet("graph", function("magus.describe.graph", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		res := vm.NewMap()
		res.MapSet("projects", vm.ListValue(nil))
		return res, nil
	}))
	d.MapSet("graphMarkdown", function("magus.describe.graphMarkdown", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.StringValue(""), nil
	}))
	// tool probes and fetches in the live host; here it is the empty report with its
	// lifecycle unwired.
	d.MapSet("tool", function("magus.describe.tool", func(_ context.Context, _ []vm.Value) (vm.Value, error) {
		lifecycle := vm.NewMap()
		lifecycle.MapSet("provider", vm.StringValue(""))
		lifecycle.MapSet("state", vm.StringValue(types.LifecycleUnwired))
		lifecycle.MapSet("sources", vm.ListValue(nil))
		lifecycle.MapSet("asOf", vm.StringValue(""))
		lifecycle.MapSet("fetchedAt", vm.StringValue(""))
		lifecycle.MapSet("detail", vm.StringValue(""))
		res := vm.NewMap()
		res.MapSet("workspace", vm.StringValue(""))
		res.MapSet("count", vm.IntValue(0))
		res.MapSet("lifecycle", lifecycle)
		res.MapSet("tools", vm.ListValue(nil))
		return res, nil
	}))
	return d
}

// firstListString returns the first string element of the first argument when it is a
// list (magus.run's argv), else "".
func firstListString(args []vm.Value) string {
	if len(args) == 0 || !args[0].IsList() {
		return ""
	}
	items := args[0].ListItems()
	if len(items) == 0 || !items[0].IsString() {
		return ""
	}
	return items[0].AsString()
}

// splitTargetRef splits a "target:charm,charm" reference into the normalized target
// key and its charms, mirroring the CLI's `magus run target:charm` suffix.
func splitTargetRef(ref string) (target string, charms []string) {
	i := strings.IndexByte(ref, ':')
	if i < 0 {
		return normalizeTarget(ref), nil
	}
	target = normalizeTarget(ref[:i])
	for _, c := range strings.Split(ref[i+1:], ",") {
		// Charms canonicalize exactly as the target does. ParseTarget normalizes
		// both halves on the real run path; normalizing only the target here made
		// the tracer disagree with the run it exists to predict: `--dry-run
		// lint:no_cache` took the un-charmed branch while the real `lint:no_cache`
		// took the charmed one.
		if c = strings.TrimSpace(c); c != "" {
			charms = append(charms, types.Normalize(c))
		}
	}
	return target, charms
}

// normalizeTarget maps an export name, a depends_on argument, or a name typed at
// the console to its canonical kebab-case target key (regen_pgo -> regen-pgo,
// goBuild -> go-build, HTTPServer -> http-server). It delegates to the real magus
// normalizer so the sandbox resolves names exactly like `magus run` does: any
// casing or separator lands on the same target.
func normalizeTarget(name string) string {
	return types.Normalize(name)
}

// addPureMagus installs the magus.* members that are pure computation (no
// workspace, no registry, no IO), so they answer honestly wherever they appear.
//
// Shared by both playground hosts on purpose. The tracer (buildMagus) needs them
// because a magusfile example may call them; PLAIN Eval needs them because that is
// the mode with a Run button, where a snippet's trailing value is what the reader
// sees. Stubbing a pure function in either would turn a live doc into a decorative
// one; docs/concepts/targets.md teaches normalization by running it.
//
// Everything else in the magus module depends on a workspace and stays stubbed in
// the tracer / absent in plain mode, which is why this is a small explicit list
// rather than a share of the whole module.
func addPureMagus(m vm.Value) {
	// The one canonicalizer for every entity name: target, charm, spell op.
	m.MapSet("canonicalName", function("magus.canonicalName", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsString() {
			return vm.Null, fmt.Errorf("magus.canonicalName: expected a name string")
		}
		return vm.StringValue(types.Normalize(args[0].AsString())), nil
	}))
}

// pureMagus is the plain-playground `magus` global: only the members that work
// without a workspace. Plain Eval is the language playground, so a member that
// would need one is better absent than present-and-lying.
func pureMagus() vm.Value {
	m := vm.NewMap()
	addPureMagus(m)
	return m
}

// secretGrantStubArg is the dry-run counterpart to bindings.secretGrantArg: read a
// secret-grant object, reject what the real namespace would reject.
//
// Returns only an error: the dry run has no use for the grant itself, and both
// callers were discarding it.
//
// The field READ is duplicated (a dozen lines, and the packages cannot share a helper
// without internal/dry depending on the bindings layer it exists to stand in for); the
// RULES are not: both call secrets.Grant.Normalize, which is where every
// judgment about a malformed grant lives. Duplicating the extraction is safe because
// it has no rules in it; duplicating the validation would not be. The message must
// stay in step with the real one, including its example: the dry run is the pass most
// likely to surface this error, so giving the user less to work with than the real
// namespace does inverts the point.
func secretGrantStubArg(method string, args []vm.Value) error {
	// MapView, not IsMap; see bindings.secretGrantArg. An object INSTANCE is tagObject,
	// not tagMap, so the documented spelling was rejected here too.
	// Length first: indexing args[0] to build the view before checking it exists
	// panics on a no-argument call instead of reporting the error below.
	if len(args) == 0 {
		return fmt.Errorf(`magus\secret.%s: expected an object with ref/host/header/prefix fields, such as SecretGrant{ ref = "...", host = "api.example.com", header = "Authorization", prefix = "Bearer " } declared in your magusfile`, method)
	}
	fields, viewOK := args[0].MapView()
	if !viewOK {
		return fmt.Errorf(`magus\secret.%s: expected an object with ref/host/header/prefix fields, such as SecretGrant{ ref = "...", host = "api.example.com", header = "Authorization", prefix = "Bearer " } declared in your magusfile`, method)
	}
	var bad error
	field := func(name string) string {
		v, ok := fields.MapGet(name)
		if !ok {
			return ""
		}
		if !v.IsString() {
			if bad == nil {
				bad = fmt.Errorf(`magus\secret.%s: field %q must be a str`, method, name)
			}
			return ""
		}
		return v.AsString()
	}
	g := secrets.Grant{
		Ref:    field("ref"),
		Host:   field("host"),
		Header: field("header"),
		Prefix: field("prefix"),
	}
	if bad != nil {
		return bad
	}
	if _, err := g.Normalize(); err != nil {
		// Normalize refuses only with a *secrets.GrantError; magus gives every one MGS1027.
		return fmt.Errorf(`magus\secret.%s: %w`, method, types.WrapDiagnostic(types.SecretGrantInvalid, err, "%s", err.Error()))
	}
	return nil
}
