package bindings

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/interp/bindings/gen/decode"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

// magusfileSpellName is the internal driver that dispatches a magusfile's own
// exported targets. It is bound implicitly for every project (see the "spells"
// handling below), so a magusfile's targets run whether or not the author lists
// it, and since listing it therefore changes nothing, listing it is now an
// error rather than a no-op that implies otherwise. See magusfileNotASpellError.
const magusfileSpellName = "magusfile"

// magusfileNotASpellError is the migration diagnostic for a magusfile that still
// declares the magusfile driver as one of its spells, or imports it.
//
// A spell is a library of tool-native ops for ONE TOOLCHAIN: go-build,
// cargo-clippy, eslint (docs/concepts/spells.md, whose built-in table has never
// listed magusfile). The magusfile driver adapts no toolchain and contributes no
// ops; it is what makes the file you are writing runnable at all. Binding it was
// made implicit precisely because "listing it should never have been the author's
// job", which left the import and the list entry doing nothing while still
// teaching every reader that magusfile is a spell. This finishes that change.
func magusfileNotASpellError(what string) error {
	return fmt.Errorf(
		"[%s] magusfile is not a spell, so %s does nothing: magus binds it to every "+
			"project automatically (it is what makes a magusfile's targets runnable, "+
			"not a toolchain adapter), delete the `import \"magus/spell/magusfile\"` "+
			"line and drop `magusfile` from the project's \"spells\" list, a project with "+
			"no toolchain spell needs no list at all, see %s",
		types.MagusfileIsNotASpell, what, types.CodeURL(types.MagusfileIsNotASpell))
}

// knownProjectOptionKeys are the recognized magus.project({...}) top-level keys, from
// the one shared table in types so the engine and the dry-run host cannot drift.
var knownProjectOptionKeys = types.ProjectOptionKeys()

// knownToolBoundKeys are the recognized keys inside one entry of magus.project's
// "tools" map, from the one shared table in types so the engine and the dry-run host
// cannot drift.
var knownToolBoundKeys = types.ToolBoundKeys

// knownTargetPolicyKeys are the recognized per-target policy keys inside
// magus.project's "targets" map, from the one shared table in types so the engine and
// the dry-run host cannot drift.
var knownTargetPolicyKeys = types.TargetPolicyKeys()

// checkUnknownKeys errors on a typo and warns on a key this magus does not recognize at
// all, per hint.CheckKeys. where names the call site; the ignored keys come back so the
// caller can record them on the project.
//
// Applied to every schema map, nested ones included. The split used to be by position,
// on the grounds that a target's policy keys do not grow. They grew twice in three
// merges, and one of them deadlocked a workspace.
func checkUnknownKeys(ctx context.Context, m vm.Value, known []string, where string) ([]string, error) {
	if !m.IsMap() {
		return nil, nil
	}
	ignored, err := hint.CheckKeys(m.MapKeys(), known, types.RemovedOptions, where)
	for _, k := range ignored {
		slog.With(attr.Component("magusfile")).WarnContext(ctx, "ignoring an option this magus does not recognize",
			slog.String("where", where), slog.String("option", k),
			slog.String("advice", hint.IgnoredKeyAdvice()))
	}
	return ignored, err
}

// productExample is a complete product declaration, quoted by each refusal.
const productExample = `{"path": "bin/magus", "target": "go-build-product"}`

// targetProduct reads targets[name].product beside policy's relinks. The
// path keeps the relinked binary's file name, so the guard reads a line
// running it as that binary's under every lease rule.
func targetProduct(ctx context.Context, name string, v, policy vm.Value) (product, target string, err error) {
	where := fmt.Sprintf("magus.project: targets[%q].product", name)
	if !v.IsMap() {
		return "", "", fmt.Errorf("%s needs the path a leased worker builds the relinked binary at and the target that writes it, e.g. %s", where, productExample)
	}
	if _, err := checkUnknownKeys(ctx, v, []string{"path", "target"}, where); err != nil {
		return "", "", err
	}
	field := func(m vm.Value, key string) string {
		f, ok := m.MapGet(key)
		if !ok || !f.IsString() {
			return ""
		}
		return strings.TrimSpace(f.AsString())
	}
	product, target, relinks := field(v, "path"), field(v, "target"), field(policy, "relinks")
	clean := filepath.Clean(filepath.FromSlash(product))
	switch {
	case product == "" || target == "":
		return "", "", fmt.Errorf("%s needs both path and target, e.g. %s", where, productExample)
	case relinks == "":
		return "", "", fmt.Errorf("%s needs relinks on the same target: a product is a worker's build of the binary it relinks", where)
	case !filepath.IsLocal(clean):
		return "", "", fmt.Errorf("%s.path %q must be workspace-relative and inside the workspace", where, product)
	case clean == filepath.Clean(filepath.FromSlash(relinks)):
		return "", "", fmt.Errorf("%s.path %q is the binary the target relinks, so name a path no hook runs", where, product)
	case filepath.Base(clean) != filepath.Base(filepath.FromSlash(relinks)):
		return "", "", fmt.Errorf("%s.path %q must keep the file name of the binary it relinks, %q, so the guard judges a line running it as that binary's",
			where, product, filepath.Base(filepath.FromSlash(relinks)))
	case target == name:
		return "", "", fmt.Errorf("%s.target is %q itself, so name the sibling target that writes the product, not the one that relinks", where, name)
	}
	return filepath.ToSlash(clean), target, nil
}

// buildProject returns magus.project, the callable that customizes the calling
// project's options. It is OPTIONAL: a magusfile's mere presence registers its
// directory as a project that runs on defaults — magus.project only layers on
// deps, spells, watch_ignore, and per-target policies. Two forms:
//
//	magus.project({...})        — customizes THIS project; its path comes from
//	                              context (the magusfile's own project).
//	magus.project(path, {...})  — customizes the discovered project at a workspace
//	                              path (the rare central/monorepo form, e.g. one
//	                              magusfile declaring options for several projects).
func buildProject(ctx context.Context, obs buzz.DirectObserver) vm.Value {
	return directVal(obs, "magus.project", func(callCtx context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 {
			return vm.Null, nil
		}
		var path string
		var optsVal vm.Value
		if args[0].IsString() {
			path = args[0].AsString()
			if len(args) >= 2 {
				optsVal = args[1]
			}
		} else {
			optsVal = args[0]
			path, _ = interp.ProjectPathFromContext(ctx)
		}
		if !optsVal.IsMap() {
			return vm.Null, fmt.Errorf(
				"magus.project expects an options map `magus.project({...})`%s",
				configureFunctionHint(args[0]))
		}

		opts, err := parseBuzzProjectOptions(callCtx, optsVal)
		if err != nil {
			return vm.Null, err
		}
		if reg := workspace.WorkspaceRegistryFromContext(ctx); reg != nil {
			reg.RegisterProject(path, opts...)
		}
		return vm.Null, nil
	})
}

// configureFunctionHint nudges a caller still passing the old configurator function
// toward the direct options map; empty for any other bad argument.
func configureFunctionHint(arg vm.Value) string {
	if arg.IsFun() {
		return "; pass the options map directly: magus.project({...})"
	}
	return ""
}

// lowRiskGlobs reads a low-risk glob list option. An empty list is legal; a value that is
// not a list fails with wants, which says what key takes.
func lowRiskGlobs(key string, v vm.Value, wants string) ([]string, error) {
	if !v.IsList() {
		return nil, fmt.Errorf(`magus.project: %q %s`, key, wants)
	}
	var globs []string
	for _, item := range v.ListItems() {
		if !item.IsString() || strings.TrimSpace(item.AsString()) == "" {
			return nil, fmt.Errorf(`magus.project: %q entries must be non-empty glob strings`, key)
		}
		globs = append(globs, strings.TrimSpace(item.AsString()))
	}
	return globs, nil
}

func parseBuzzProjectOptions(ctx context.Context, v vm.Value) ([]workspace.ProjectOption, error) {
	if !v.IsMap() {
		return nil, nil
	}
	ignored, err := checkUnknownKeys(ctx, v, knownProjectOptionKeys, "magus.project")
	if err != nil {
		return nil, err
	}
	var opts []workspace.ProjectOption
	if len(ignored) > 0 {
		opts = append(opts, workspace.WithIgnoredOptions(ignored...))
	}

	if dv, ok := v.MapGet("depends_on"); ok {
		if paths := buzzValToStringSlice(dv); len(paths) > 0 {
			opts = append(opts, workspace.WithDependsOn(paths...))
		}
	}
	if ov, ok := v.MapGet("outputs"); ok {
		if paths := buzzValToStringSlice(ov); len(paths) > 0 {
			opts = append(opts, workspace.WithOutputs(paths...))
		}
	}
	if sv, ok := v.MapGet("sources"); ok {
		if paths := buzzValToStringSlice(sv); len(paths) > 0 {
			opts = append(opts, workspace.WithSources(paths...))
		}
	}
	if nv, ok := v.MapGet("name"); ok && nv.IsString() {
		if name := strings.TrimSpace(nv.AsString()); name != "" {
			opts = append(opts, workspace.WithName(name))
		}
	}
	// A reason, not a flag. `"no_language": true` would silence doctor's language-coverage
	// check anonymously; requiring prose means the next reader learns why this project has
	// no toolchain spell instead of finding a switch someone flipped.
	if nv, ok := v.MapGet("no_language"); ok {
		var reason string
		if nv.IsString() {
			reason = strings.TrimSpace(nv.AsString())
		}
		if reason == "" {
			return nil, fmt.Errorf(`magus.project: "no_language" needs a reason string explaining why this project binds no toolchain spell, e.g. "polyglot harness; no single language pack describes it"`)
		}
		opts = append(opts, workspace.WithNoLanguage(reason))
	}
	// Globs, not a bool. Declaring WHERE reading matters is what keeps the report quiet
	// everywhere else; a project-wide switch would make every changed file a finding, which
	// is the shape people learn to skip.
	if rv, ok := v.MapGet("review_required"); ok && rv.IsList() {
		var globs []string
		for _, item := range rv.ListItems() {
			if item.IsString() && strings.TrimSpace(item.AsString()) != "" {
				globs = append(globs, strings.TrimSpace(item.AsString()))
			}
		}
		if len(globs) == 0 {
			return nil, fmt.Errorf(`magus.project: "review_required" needs at least one glob naming where an unread change matters, e.g. ["internal/cache/**", "internal/secret/**"]`)
		}
		opts = append(opts, workspace.WithReviewRequired(globs...))
	}
	// An EMPTY list is legal here, unlike review_required: [] is the spelling that
	// turns the prose class of the gate redundancy check off, and any declaration
	// replaces the built-in markdown defaults rather than adding to them.
	if gv, ok := v.MapGet("gate_low_risk"); ok {
		globs, err := lowRiskGlobs("gate_low_risk", gv, `takes a list of globs the ci-gate redundancy check classifies as prose, e.g. ["**/*.md", "notes/**"], [] disables the prose class`)
		if err != nil {
			return nil, err
		}
		opts = append(opts, workspace.WithGateLowRisk(globs...))
	}
	if mv, ok := v.MapGet("merge_low_risk"); ok {
		globs, err := lowRiskGlobs("merge_low_risk", mv, `takes a list of code globs a merge may settle without a person, e.g. ["gen_test.go", "fixtures/**"]`)
		if err != nil {
			return nil, err
		}
		opts = append(opts, workspace.WithMergeLowRisk(globs...))
	}
	if lv, ok := v.MapGet("layers"); ok {
		layers, err := parseLayers(lv)
		if err != nil {
			return nil, err
		}
		opts = append(opts, withLayers(layers))
	}
	if pv, ok := v.MapGet("slotPolicy"); ok {
		opt, err := withSlotPolicy(ctx, pv)
		if err != nil {
			return nil, err
		}
		opts = append(opts, opt)
	}
	// Only false declares anything: true is the default, and accepting it keeps a
	// workspace that spells the default out from failing to load.
	if iv, ok := v.MapGet("gate_inherit"); ok {
		if !iv.IsBool() {
			return nil, fmt.Errorf(`magus.project: "gate_inherit" takes a bool, false turns CI verdict inheritance off workspace-wide`)
		}
		if !iv.AsBool() {
			opts = append(opts, workspace.WithGateInheritOff())
		}
	}
	if sv, ok := v.MapGet("spells"); ok && sv.IsList() {
		// Each item is a spell handle. A local spell (.load) is registered by value
		// here, at bind time, from the resolved spec its handle carries; built-ins
		// and host spells are already registered, so they only need binding by name.
		for _, item := range sv.ListItems() {
			if !item.IsMap() {
				continue
			}
			nv, ok := item.MapGet("name")
			if !ok || !nv.IsString() || nv.AsString() == "" {
				continue
			}
			name := nv.AsString()
			if _, exists := project.DefaultSpellRegistry().Lookup(name); !exists {
				return nil, fmt.Errorf("magus.project: spell %q is not registered, and importing a spell registers it", name)
			}
			// A tool spell bound to contribute targets that exposes none almost always
			// means its mgs_listTargets was omitted or misnamed: the spell loads and
			// binds cleanly, then silently adds nothing to run. Warn (not error). A pure
			// in-VM cache backend is bound through magus.cache.remote, not here.
			if sp, ok := project.DefaultSpellRegistry().Lookup(name); ok && contributesNothing(sp) {
				slog.WarnContext(ctx, "magus.project: bound spell exposes no targets; did its `mgs_listTargets` get omitted or misnamed?", slog.String("spell", name), attr.Unchecked())
			}
			if name == magusfileSpellName {
				return nil, magusfileNotASpellError("listing it in \"spells\"")
			}
			opts = append(opts, workspace.WithRegisteredSpell(name))
		}
		// The magusfile spell is bound whether or not it was listed. It is not a
		// language adapter you opt into like go or buf: it is what makes the file
		// you are writing runnable at all, so listing it should never have been the
		// author's job. Before this, declaring ANY spell replaced the default set and
		// dropped it, and the project's own targets stopped dispatching: the run
		// resolved each name against the bound spells, found no op, treated the miss
		// as a fan-out skip, and reported [pass] having executed nothing. This repo's
		// own proto project (spells: [buf]) had three no-op targets that way,
		// including the ci anchor that `magus affected ci` gates on.
		//
		// Unconditional: declaring it is now an error (see magusfileNotASpellError), so
		// there is no author-listed case left to avoid double-binding against. Order
		// no longer matters for the primary slot either: an internal registration
		// never claims it (spells.WithInternal).
		opts = append(opts, workspace.WithRegisteredSpell(magusfileSpellName))
	}
	if wv, ok := v.MapGet("watch_ignore"); ok && wv.IsMap() {
		var patterns []types.IgnorePattern
		if gv, ok := wv.MapGet("glob"); ok {
			for _, s := range buzzValToStringSlice(gv) {
				patterns = append(patterns, workspace.IgnoreGlob(s))
			}
		}
		if rv, ok := wv.MapGet("regex"); ok {
			for _, s := range buzzValToStringSlice(rv) {
				patterns = append(patterns, workspace.IgnoreRegex(s))
			}
		}
		if lv, ok := wv.MapGet("literal"); ok {
			for _, s := range buzzValToStringSlice(lv) {
				patterns = append(patterns, workspace.IgnoreLiteral(s))
			}
		}
		if len(patterns) > 0 {
			opts = append(opts, workspace.WithWatchIgnore(patterns...))
		}
	}
	// tools maps a bin name to the version window this project requires of it:
	// {"node": {"min": "22", "below": "25"}}. A plain nested map rather than a
	// VersionBounds literal, matching watch_ignore above: a magusfile does not import
	// magus/spell, so the spell-side type is not nameable here.
	//
	// Inherited only by explicit import: a project writes `import "project/.." as root`
	// and passes root's exported map. Nothing is inherited by position in the tree.
	if tv, ok := v.MapGet("tools"); ok && tv.IsMap() {
		bounds := map[string]spells.VersionBounds{}
		for _, bin := range tv.MapKeys() {
			bv, ok := tv.MapGet(bin)
			if !ok || !bv.IsMap() {
				continue
			}
			// Strict, unlike the two maps above: min/below has never gained a member, so
			// an unknown key here is a typo and tolerating it would only turn a declared
			// version window into no window at all. See hint.RejectUnknownKeys.
			if err := hint.RejectUnknownKeys(bv.MapKeys(), knownToolBoundKeys,
				fmt.Sprintf("magus.project: tools[%q]", bin)); err != nil {
				return nil, err
			}
			var b spells.VersionBounds
			if mv, ok := bv.MapGet("min"); ok {
				if !mv.IsString() {
					return nil, fmt.Errorf("magus.project: tools[%q].min must be a string version, e.g. \"22\"", bin)
				}
				b.Min = mv.AsString()
			}
			if lv, ok := bv.MapGet("below"); ok {
				if !lv.IsString() {
					return nil, fmt.Errorf("magus.project: tools[%q].below must be a string version, e.g. \"25\"", bin)
				}
				b.Below = lv.AsString()
			}
			if !b.IsZero() {
				bounds[bin] = b
			}
		}
		if len(bounds) > 0 {
			opts = append(opts, workspace.WithToolBounds(bounds))
		}
	}
	// targets maps a target name to a per-target policy table: skip_cache=true opts
	// the target out of the cache; slots=N holds N concurrency slots while it runs.
	if tv, ok := v.MapGet("targets"); ok && tv.IsMap() {
		for _, name := range tv.MapKeys() {
			pv, ok := tv.MapGet(name)
			if !ok || !pv.IsMap() {
				continue
			}
			dropped, err := checkUnknownKeys(ctx, pv, knownTargetPolicyKeys,
				fmt.Sprintf("magus.project: targets[%q]", name))
			if err != nil {
				return nil, err
			}
			if len(dropped) > 0 {
				opts = append(opts, workspace.WithIgnoredOptions(dropped...))
			}
			// name is normalized by workspace.WithTarget, so a policy declared
			// under any spelling matches a target invoked under any other.
			// A reason, not a flag. Opting out claims that REPLAYING this target
			// would be wrong; wanting a fresh run is `--no-cache`. A bare `true`
			// could not tell those apart, and six of these turned out to be
			// workarounds for a snapshot error the engine no longer raises.
			if sv, ok := pv.MapGet("skip_cache"); ok {
				var reason string
				if sv.IsString() {
					reason = strings.TrimSpace(sv.AsString())
				}
				if reason == "" {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].skip_cache needs a reason string saying why REPLAYING this target would be wrong, e.g. \"signs a fresh artifact per invocation\", "+
							"if you only want a fresh run, use `--no-cache` instead, if the target simply produces no files, it caches correctly with no policy at all", name)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.SkipCache(reason)))
			}
			// Same bar skip_cache sets, one step further out: this one asks magus to
			// rerun a red target until it goes green, so the claim is that the target
			// fails without the code being wrong. A bare `true` cannot tell a suite
			// whose volatility somebody measured from a bug they stopped chasing, and
			// the second reads green in CI either way.
			if rv, ok := pv.MapGet("retry_on_volatile"); ok {
				var reason string
				if rv.IsString() {
					reason = strings.TrimSpace(rv.AsString())
				}
				if reason == "" {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].retry_on_volatile needs a reason string saying why this target fails without the code being wrong, e.g. \"integration suite talks to a shared broker that drops a connection under load\", "+
							"if a failure means the code IS wrong, leave the policy off so the run reports it", name)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.RetryOnVolatile(reason)))
			}
			// The same bar again, aimed at the gate rather than at the cache: this one
			// claims a failure here does not mean the change is wrong, so a composite
			// reports it and carries on. A bare `true` cannot tell that from a gate
			// somebody switched off after a bad week.
			if av, ok := pv.MapGet("advisory"); ok {
				var reason string
				if av.IsString() {
					reason = strings.TrimSpace(av.AsString())
				}
				if reason == "" {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].advisory needs a reason string saying why a failure here does not mean the change is wrong, e.g. \"renders from a hand-refreshed record, so a branch is stale by design\", "+
							"if a failure should stop the gate, leave the policy off, running this target by name fails either way", name)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.Advisory(reason)))
			}
			// The guard quotes this reason to the agent it stops and to the person asked
			// to approve the run, so a bare `true` would leave both asking why.
			if hv, ok := pv.MapGet("needs_approval"); ok {
				var reason string
				if hv.IsString() {
					reason = strings.TrimSpace(hv.AsString())
				}
				if reason == "" {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].needs_approval needs a reason string saying what running this target costs, e.g. \"launches paid model sessions, up to $4 each\", "+
							"the guard quotes it to the agent it stops and in the approval it asks for", name)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.NeedsApproval(reason)))
			}
			// The guard reads these declarations instead of a target's name, so a
			// workspace's own `build` never inherits what magus's go-build declares.
			if rv, ok := pv.MapGet("relinks"); ok {
				binary := ""
				if rv.IsString() {
					binary = strings.TrimSpace(rv.AsString())
				}
				if binary == "" {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].relinks needs the path of the binary a run replaces, workspace-relative, e.g. \"./magus\"", name)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.Relinks(binary)))
			}
			if prv, ok := pv.MapGet("product"); ok {
				product, target, err := targetProduct(ctx, name, prv, pv)
				if err != nil {
					return nil, err
				}
				opts = append(opts, workspace.WithTarget(name, workspace.Product(product, target)))
			}
			if iv, ok := pv.MapGet("integrates"); ok {
				reason := ""
				if iv.IsString() {
					reason = strings.TrimSpace(iv.AsString())
				}
				if reason == "" {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].integrates needs a reason string saying why an integrator runs this target, e.g. \"regenerates the bindings\"", name)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.Integrates(reason)))
			}
			if nv, ok := pv.MapGet("needs_ready"); ok {
				var tools []string
				if nv.IsList() {
					for _, item := range nv.ListItems() {
						if item.IsString() && strings.TrimSpace(item.AsString()) != "" {
							tools = append(tools, strings.TrimSpace(item.AsString()))
						}
					}
				}
				if !nv.IsList() || len(tools) == 0 || len(tools) != len(nv.ListItems()) {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].needs_ready takes a non-empty list of tool names a bound spell probes for readiness, e.g. [\"docker\"]", name)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.NeedsReady(tools...)))
			}
			// drift says what happens when this target's declared output moves under a
			// read-only run. Absent means the default, which already gates a target that
			// declares output, so this key exists to downgrade or switch off, not to
			// switch on.
			//
			// An unknown value is a load error rather than the default: "of" or "warm"
			// would silently gate or silently not, and the author would learn which from
			// a merge rather than from the load.
			if dv, ok := pv.MapGet("drift"); ok {
				policy := types.DriftPolicy(strings.TrimSpace(dv.AsString()))
				if !types.ValidDriftPolicy(policy) {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].drift is %q, it takes \"fail\" (the default for a target that declares output), \"warn\" to report without failing, or \"off\"",
						name, dv.AsString())
				}
				var reason string
				if rv, ok := pv.MapGet("drift_reason"); ok && rv.IsString() {
					reason = strings.TrimSpace(rv.AsString())
				}
				// Same bar skip_cache sets: switching a check off is a claim about this
				// target, and the next reader cannot tell a considered exemption from an
				// abandoned workaround unless the claim is written down.
				if policy == types.DriftOff && reason == "" {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].drift is \"off\" but drift_reason is empty, say why this target's output cannot be checked, e.g. \"writes a timestamped artifact no two runs can match\"", name)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.Drift(policy, reason)))
			}
			// Nested to mirror magus.yaml's cache.include.*.enabled exactly, so the
			// same decision reads the same way wherever it is written:
			//
			//	"image": { "cache": { "include": { "arch": { "enabled": false } } } }
			//
			// An unrecognized shape is a load error rather than a silent skip: a
			// misspelled nesting level would leave the target inheriting the
			// workspace answer, which looks identical to a cache that works.
			if cv, ok := pv.MapGet("cache"); ok {
				inc, ok := cv.MapGet("include")
				if !ok {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].cache has no `include`, the only cache key a target may set is cache.include.os/arch.enabled", name)
				}
				for _, axis := range []string{"os", "arch"} {
					av, ok := inc.MapGet(axis)
					if !ok {
						continue
					}
					ev, ok := av.MapGet("enabled")
					if !ok {
						return nil, fmt.Errorf(
							"magus.project: targets[%q].cache.include.%s needs an `enabled` bool", name, axis)
					}
					on := ev.Bool()
					if axis == "os" {
						opts = append(opts, workspace.WithTarget(name, workspace.IncludeOS(on)))
					} else {
						opts = append(opts, workspace.WithTarget(name, workspace.IncludeArch(on)))
					}
				}
			}
			// A present-but-malformed slots value (non-int, or < 1) is a load
			// error, not a silent skip: AsInt reinterprets a float's bits as an
			// int, so slots=2.5 would otherwise yield garbage rather than
			// vanishing quietly.
			if sv, ok := pv.MapGet("slots"); ok {
				if !sv.IsInt() {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].slots must be a whole number, got a %s",
						name, sv.Kind())
				}
				n := int(sv.AsInt())
				if n < 1 {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].slots must be >= 1, got %d", name, n)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.Slots(n)))
			}
			// memory_mb declares a memory budget and is validated like slots above.
			// magus converts it to slots per host; see types.Target.MemoryMB.
			if mv, ok := pv.MapGet("memory_mb"); ok {
				if !mv.IsInt() {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].memory_mb must be a whole number of megabytes, got a %s",
						name, mv.Kind())
				}
				n := int(mv.AsInt())
				if n < 1 {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].memory_mb must be >= 1, got %d", name, n)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.MemoryMB(n)))
			}
			// timeout is a DURATION STRING, not memory_mb's integer: magus.yaml already
			// spells the workspace-wide ceiling that way (target_timeout: 30m), and one
			// quantity written two ways teaches a reader to check both. Malformed is a
			// load error for the same reason slots is: a ceiling that silently decoded
			// to "unbounded" would look exactly like the guard working.
			if tv, ok := pv.MapGet("timeout"); ok {
				if !tv.IsString() {
					return nil, fmt.Errorf(
						"magus.project: targets[%q].timeout must be a duration string such as \"15m\", got a %s",
						name, tv.Kind())
				}
				raw := strings.TrimSpace(tv.AsString())
				if _, err := types.ParseTimeout(raw); err != nil {
					return nil, fmt.Errorf("magus.project: targets[%q].timeout: %w", name, err)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.Timeout(raw)))
			}
			// The same declaration magus.yaml's sandbox and a spell's mgs_getSandbox make,
			// through the spell decoder, so every layer accepts the same shape.
			if sv, ok := pv.MapGet("sandbox"); ok {
				sb, err := decodeTargetSandbox(sv)
				if err != nil {
					return nil, types.DiagnosticErrorf(types.AllowlistUnresolved, "magus.project: targets[%q].sandbox: %v", name, err)
				}
				opts = append(opts, workspace.WithTarget(name, workspace.Sandbox(sb)))
			}
		}
	}
	return opts, nil
}

// decodeTargetSandbox reads a target's sandbox policy with the decoder and the checks a
// spell's mgs_getSandbox goes through, so both layers accept one declaration.
func decodeTargetSandbox(v vm.Value) (spells.Sandbox, error) {
	sb, err := decode.DecodeSandbox(v)
	if err != nil {
		return sb, err
	}
	if err := sandbox.CheckDeclaration(sb); err != nil {
		return sb, err
	}
	if len(sb.Caches) > 0 {
		return sb, errors.New("caches are a spell's declaration, keyed by its tools, a target declares none")
	}
	return sb, nil
}

// contributesNothing reports whether binding sp adds nothing to a project. A declaration
// spell (the built-in magusfile spell registers magusfile.buzz) and an indexing spell (buzz
// is bound for its symbol index alone) legitimately have no targets.
func contributesNothing(sp *spells.Spell) bool {
	return len(sp.Targets()) == 0 && len(sp.DeclarationFiles()) == 0 &&
		len(sp.DeclarationDirGlobs()) == 0 && sp.SymbolIndexOp() == ""
}

// parseLayers decodes magus.project's "layers" map, directory or glob to layer name,
// checking each entry's shape. An empty map is refused: it declares nothing while
// reading as a layering.
func parseLayers(v vm.Value) (map[string]string, error) {
	if !v.IsMap() || len(v.MapKeys()) == 0 {
		return nil, types.DiagnosticErrorf(types.LayerDeclarationInvalid,
			`magus.project: "layers" takes a map of workspace-relative directory or glob to layer name, e.g. {"internal/handler/**": "handler"}`)
	}
	keys := slices.Sorted(slices.Values(v.MapKeys()))
	layers := make(map[string]string, len(keys))
	for _, dir := range keys {
		nv, _ := v.MapGet(dir)
		if !nv.IsString() {
			return nil, types.DiagnosticErrorf(types.LayerDeclarationInvalid,
				`magus.project: "layers"[%q]: the layer name must be a string, got a %s`, dir, nv.Kind())
		}
		if err := types.CheckLayer(dir, nv.AsString()); err != nil {
			return nil, err
		}
		layers[dir] = nv.AsString()
	}
	return layers, nil
}

// withLayers records layers on the project once each entry is known to name a directory
// in the tree. It runs at apply time because only then does the project know where the
// workspace root is.
func withLayers(layers map[string]string) workspace.ProjectOption {
	return func(p *types.Project) error {
		root := p.Dir
		if p.Path != "." {
			for range strings.Split(p.Path, "/") {
				root = filepath.Dir(root)
			}
		}
		for _, dir := range slices.Sorted(maps.Keys(layers)) {
			ok, err := layerCoversADir(root, dir)
			if err != nil {
				return types.WrapDiagnostic(types.LayerDeclarationInvalid, err,
					`magus.project: "layers"[%q]: %v`, dir, err)
			}
			if !ok {
				return types.DiagnosticErrorf(types.LayerDeclarationInvalid,
					`magus.project: "layers"[%q]: no directory under the workspace root matches it; paths are workspace-relative, not project-relative`, dir)
			}
			if prev, dup := p.Layers[dir]; dup && prev != layers[dir] {
				return types.DiagnosticErrorf(types.LayerDeclarationInvalid,
					`magus.project: "layers"[%q]: declared as both %q and %q`, dir, prev, layers[dir])
			}
		}
		if p.Layers == nil {
			p.Layers = make(map[string]string, len(layers))
		}
		maps.Copy(p.Layers, layers)
		return nil
	}
}

var errLayerDirFound = errors.New("layer directory found")

// layerCoversADir reports whether pattern names at least one directory under root.
func layerCoversADir(root, pattern string) (bool, error) {
	if types.IsLiteralGlob(pattern) {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(pattern)))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return info.IsDir(), nil
	}
	err := doublestar.GlobWalk(os.DirFS(root), pattern, func(_ string, d fs.DirEntry) error {
		if d.IsDir() {
			return errLayerDirFound
		}
		return nil
	})
	if errors.Is(err, errLayerDirFound) {
		return true, nil
	}
	return false, err
}
