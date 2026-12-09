package bindings

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// A spell bound only for its symbol index, as buzz is, contributes something; a spell with
// no target, declaration or index almost always lost its mgs_listTargets.
func TestContributesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		spell *spells.Spell
		want  bool
	}{
		"nothing":        {spells.NewSpell("empty"), true},
		"targets":        {spells.NewSpell("go", spells.WithTargets("go-build")), false},
		"declarations":   {spells.NewSpell("magusfile", spells.WithDeclarationFiles("magusfile.buzz")), false},
		"a symbol index": {spells.NewSpell("buzz", spells.WithSymbolIndexer(&spells.SymbolIndexer{})), false},
	} {
		assert.Equal(t, tc.want, contributesNothing(tc.spell), name)
	}
}

// applyOptions runs the parsed project options against a fresh root project so tests can
// assert the resulting policy fields.
func applyOptions(t *testing.T, opts vm.Value) *types.Project {
	t.Helper()
	return applyOptionsAt(t, ".", opts)
}

// applyOptionsAt is applyOptions against a project at projectPath. Sources are the one option
// whose stored value depends on where the project sits, because a glob may reach out of
// it; every other case reads the same from the root.
func applyOptionsAt(t *testing.T, projectPath string, opts vm.Value) *types.Project {
	t.Helper()
	got, err := parseBuzzProjectOptions(context.Background(), opts)
	require.NoError(t, err)
	p := &types.Project{Path: projectPath}
	for _, o := range got {
		require.NoError(t, o(p))
	}
	return p
}

// targetsOptions builds a `{"targets": {name: policy}}` options map.
func targetsOptions(name string, policy vm.Value) vm.Value {
	targets := vm.NewMap()
	targets.MapSet(name, policy)
	opts := vm.NewMap()
	opts.MapSet("targets", targets)
	return opts
}

// TestParseBuzzProjectOpts_EveryTargetPolicyKeyAccepted reads the shared table and
// asserts this consumer accepts every key in it. Its twin over the dry-run host is
// TestLoadMagusfile_everyTargetPolicyKeyAccepted; together they are the pin, because a
// key reaching only one side is exactly how memory_mb, cache, drift and drift_reason
// came to pass a real run and fail their own preview.
//
// Driven off types.TargetPolicyKeys() rather than a hand-written list: a list here would
// be a third copy free to drift the same way, and a key added to the table is covered
// the moment it lands, with nothing to add.
//
// A malformed VALUE is fine and expected; only the unknown-key verdict is under test,
// so one bogus string serves every key and no per-key fixture has to be maintained.
func TestParseBuzzProjectOpts_EveryTargetPolicyKeyAccepted(t *testing.T) {
	require.NotEmpty(t, types.TargetPolicyKeys())
	for _, key := range types.TargetPolicyKeys() {
		t.Run(key, func(t *testing.T) {
			pol := vm.NewMap()
			pol.MapSet(key, vm.StringValue("x"))
			_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("lint", pol))
			if err != nil {
				assert.NotContains(t, err.Error(), "unknown option",
					"the engine rejects %q, which types.TargetPolicyKeys declares recognized", key)
			}
		})
	}
}

func TestParseBuzzProjectOpts_TargetSlots(t *testing.T) {
	pol := vm.NewMap()
	pol.MapSet("slots", vm.IntValue(4))
	p := applyOptions(t, targetsOptions("lint", pol))
	assert.Equal(t, 4, p.TargetPolicies["lint"].Slots)
}

func TestParseBuzzProjectOpts_TargetSlotsNonPositiveErrors(t *testing.T) {
	pol := vm.NewMap()
	pol.MapSet("slots", vm.IntValue(0))
	_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("lint", pol))
	assert.ErrorContains(t, err, `targets["lint"].slots must be >= 1`)
}

// A non-int slots value must be a load error, not reinterpreted: AsInt reads a
// float's raw bits as an int, which would otherwise flow a garbage value into
// the policy.
func TestParseBuzzProjectOpts_TargetSlotsNonIntErrors(t *testing.T) {
	pol := vm.NewMap()
	pol.MapSet("slots", vm.FloatValue(2.5))
	_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("lint", pol))
	assert.ErrorContains(t, err, `targets["lint"].slots must be a whole number`)
}

func TestParseBuzzProjectOpts_TargetTimeout(t *testing.T) {
	pol := vm.NewMap()
	pol.MapSet("timeout", vm.StringValue("15m"))
	p := applyOptions(t, targetsOptions("security", pol))
	assert.Equal(t, "15m", p.TargetPolicies["security"].Timeout)
	assert.Equal(t, 15*time.Minute, p.TargetPolicies["security"].TimeoutDuration())
}

// An absent timeout leaves the target unbounded, which is the behavior every target
// had before the key existed. Pinned rather than assumed: the whole design rests on
// declaring nothing changing nothing.
func TestParseBuzzProjectOpts_TargetTimeoutAbsentIsUnbounded(t *testing.T) {
	pol := vm.NewMap()
	pol.MapSet("slots", vm.IntValue(2))
	p := applyOptions(t, targetsOptions("security", pol))
	assert.Empty(t, p.TargetPolicies["security"].Timeout)
	assert.Zero(t, p.TargetPolicies["security"].TimeoutDuration())
}

func TestParseBuzzProjectOpts_TargetTimeoutMalformedErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value vm.Value
		want  string
	}{
		{"not a duration", vm.StringValue("15 minutes"), `targets["security"].timeout: "15 minutes" is not a duration`},
		{"zero", vm.StringValue("0s"), `targets["security"].timeout: "0s" is not positive`},
		{"negative", vm.StringValue("-1m"), `targets["security"].timeout: "-1m" is not positive`},
		{"an integer of unstated unit", vm.IntValue(900), `targets["security"].timeout must be a duration string`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pol := vm.NewMap()
			pol.MapSet("timeout", tc.value)
			_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("security", pol))
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// A target's sandbox policy takes the declaration magus.yaml and a spell make, written
// as a map, and becomes the target layer.
func TestParseBuzzProjectOpts_TargetSandbox(t *testing.T) {
	entry := vm.NewMap()
	entry.MapSet("env", vm.StringValue("FIXTURES"))
	entry.MapSet("base", vm.StringValue("xdgData"))
	entry.MapSet("path", vm.StringValue("fixtures"))
	entry.MapSet("mode", vm.StringValue("rw"))
	envMap := vm.NewMap()
	envMap.MapSet("passthrough", vm.ListValue([]vm.Value{vm.StringValue("FIXTURES")}))
	sb := vm.NewMap()
	sb.MapSet("allow", vm.ListValue([]vm.Value{entry}))
	sb.MapSet("env", envMap)
	pol := vm.NewMap()
	pol.MapSet("sandbox", sb)

	p := applyOptions(t, targetsOptions("test", pol))
	assert.Equal(t, &spells.Sandbox{
		Allow: []spells.SandboxAllow{{Env: "FIXTURES", Base: "xdgData", Path: "fixtures", Mode: spells.SandboxAccessRW}},
		Env:   spells.SandboxEnv{Passthrough: []string{"FIXTURES"}},
	}, p.TargetPolicies["test"].Sandbox)
}

// A malformed target declaration is a load error naming the target, and so is an
// unknown key, which would otherwise leave its entry granting nothing.
func TestParseBuzzProjectOpts_TargetSandboxMalformedErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		key, value string
		want       string
	}{
		"escaping path": {"path", "../x", `must be a relative path that stays under base xdgData`},
		"unknown key":   {"access", "rw", `SandboxAllow has no member "access"`},
		"unknown mode":  {"mode", "RW", `"RW" is not a SandboxAccess case`},
	} {
		t.Run(name, func(t *testing.T) {
			entry := vm.NewMap()
			entry.MapSet("base", vm.StringValue("xdgData"))
			entry.MapSet("path", vm.StringValue("x"))
			entry.MapSet(tc.key, vm.StringValue(tc.value))
			sb := vm.NewMap()
			sb.MapSet("allow", vm.ListValue([]vm.Value{entry}))
			pol := vm.NewMap()
			pol.MapSet("sandbox", sb)
			_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("test", pol))
			require.ErrorIs(t, err, types.AllowlistUnresolved)
			assert.ErrorContains(t, err, `targets["test"].sandbox`)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// A cache is a spell's declaration: its bundle is keyed by the spell's tools, and a
// target has none, so a target that names one is refused rather than left uncarried.
func TestParseBuzzProjectOpts_TargetSandboxRefusesACache(t *testing.T) {
	entry := vm.NewMap()
	entry.MapSet("env", vm.StringValue("FIXTURES"))
	entry.MapSet("mode", vm.StringValue("rw"))
	cache := vm.NewMap()
	cache.MapSet("env", vm.StringValue("FIXTURES"))
	sb := vm.NewMap()
	sb.MapSet("allow", vm.ListValue([]vm.Value{entry}))
	sb.MapSet("caches", vm.ListValue([]vm.Value{cache}))
	pol := vm.NewMap()
	pol.MapSet("sandbox", sb)
	_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("test", pol))
	require.ErrorIs(t, err, types.AllowlistUnresolved)
	assert.ErrorContains(t, err, `targets["test"].sandbox: caches are a spell's declaration`)
}

// TestParseBuzzProjectOpts_Sources pins the CLEANED stored form and, with it, the truth
// the cleaning buys: a magusfile may reach into a sibling tree, and the reach resolves
// against the declaring project, so "../proto/**/*.proto" from docs/ declares
// "proto/**/*.proto" to the cache key and to affected attribution alike. Storing the
// spelling raw roots it to "docs/../proto/**/*.proto", which matches no path any walk
// produces, so the declaration reads as supported and keys nothing.
func TestParseBuzzProjectOpts_Sources(t *testing.T) {
	opts := vm.NewMap()
	opts.MapSet("sources", vm.ListValue([]vm.Value{vm.StringValue("./guides/**"), vm.StringValue("../proto/**/*.proto")}))
	p := applyOptionsAt(t, "docs", opts)
	assert.Equal(t, []types.Glob{{Pattern: "guides/**"}, {Pattern: "../proto/**/*.proto"}}, p.Sources)
	assert.Equal(t, []types.Glob{{Pattern: "docs/guides/**"}, {Pattern: "proto/**/*.proto"}}, p.DeclaredGlobs(),
		"both globs root at the workspace; only the reaching one moves")
}

// TestParseBuzzProjectOpts_SourcesRejectsAWorkspaceEscape pins the one reach that is a
// load error rather than a declaration. Nothing outside the workspace root is ever
// walked, so the glob could only be stored and ignored: the silent shape this whole
// affordance was fixed to stop producing.
func TestParseBuzzProjectOpts_SourcesRejectsAWorkspaceEscape(t *testing.T) {
	opts := vm.NewMap()
	opts.MapSet("sources", vm.ListValue([]vm.Value{vm.StringValue("../../elsewhere/**")}))
	got, err := parseBuzzProjectOptions(context.Background(), opts)
	require.NoError(t, err, "parsing builds the option; the project it anchors against decides")
	require.Len(t, got, 1)

	err = got[0](&types.Project{Path: "docs"})
	assert.ErrorContains(t, err, `source glob "../../elsewhere/**" escapes the workspace root`)
}

// no_language exempts a project from doctor's language-coverage check, so it has to cost a
// sentence. A bool would let the exemption in anonymously, which is the failure mode: the
// next reader finds a silenced check instead of a reason.
func TestParseBuzzProjectOpts_NoLanguage(t *testing.T) {
	t.Run("a reason is recorded", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("no_language", vm.StringValue("polyglot harness; no single pack describes it"))
		p := applyOptions(t, opts)
		assert.Equal(t, "polyglot harness; no single pack describes it", p.NoLanguage)
	})

	for _, tc := range []struct {
		name string
		val  vm.Value
	}{
		{"a bare true is not a reason", vm.BoolValue(true)},
		{"empty is not a reason", vm.StringValue("")},
		{"whitespace is not a reason", vm.StringValue("   ")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := vm.NewMap()
			opts.MapSet("no_language", tc.val)
			_, err := parseBuzzProjectOptions(context.Background(), opts)
			assert.ErrorContains(t, err, `"no_language" needs a reason string`)
		})
	}
}

// skip_cache claims that REPLAYING a target would be wrong, which is a different and much
// stronger statement than --no-cache's "not this run". A bare true could not tell the two
// apart, and six uses in this repo turned out to be workarounds for a snapshot error the
// engine no longer raises, so the reason is what keeps the opt-out honest.
func TestParseBuzzProjectOpts_SkipCacheReason(t *testing.T) {
	t.Run("a reason is recorded", func(t *testing.T) {
		pol := vm.NewMap()
		pol.MapSet("skip_cache", vm.StringValue("signs a fresh artifact per invocation"))
		p := applyOptions(t, targetsOptions("release-sign", pol))
		got := p.TargetPolicies["release-sign"]
		assert.True(t, got.SkipCache)
		assert.Equal(t, "signs a fresh artifact per invocation", got.SkipCacheReason)
	})

	for _, tc := range []struct {
		name string
		val  vm.Value
	}{
		{"a bare true is not a reason", vm.BoolValue(true)},
		{"empty is not a reason", vm.StringValue("")},
		{"whitespace is not a reason", vm.StringValue("  ")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pol := vm.NewMap()
			pol.MapSet("skip_cache", tc.val)
			_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("lint", pol))
			assert.ErrorContains(t, err, "needs a reason string")
			assert.ErrorContains(t, err, "--no-cache", "the error must point at the weaker control")
		})
	}
}

// retry_on_volatile asks magus to rerun a red target until it goes green, so it sets the
// same bar skip_cache does one step further out: the claim is that this target fails
// without the code being wrong. A bare true cannot tell a suite somebody measured from a
// bug they stopped chasing, and both read green in CI.
func TestParseBuzzProjectOpts_RetryOnVolatileReason(t *testing.T) {
	t.Run("a reason is recorded", func(t *testing.T) {
		pol := vm.NewMap()
		pol.MapSet("retry_on_volatile", vm.StringValue("talks to a shared broker that drops a connection under load"))
		p := applyOptions(t, targetsOptions("integration", pol))
		got := p.TargetPolicies["integration"]
		assert.True(t, got.RetryOnVolatile)
		assert.Equal(t, "talks to a shared broker that drops a connection under load", got.RetryOnVolatileReason)
	})

	t.Run("an undeclared target is not retryable", func(t *testing.T) {
		pol := vm.NewMap()
		pol.MapSet("slots", vm.IntValue(4))
		p := applyOptions(t, targetsOptions("lint", pol))
		assert.False(t, p.TargetPolicies["lint"].RetryOnVolatile)
	})

	for _, tc := range []struct {
		name string
		val  vm.Value
	}{
		{"a bare true is not a reason", vm.BoolValue(true)},
		{"empty is not a reason", vm.StringValue("")},
		{"whitespace is not a reason", vm.StringValue("  ")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pol := vm.NewMap()
			pol.MapSet("retry_on_volatile", tc.val)
			_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("test", pol))
			assert.ErrorContains(t, err, "needs a reason string")
			assert.ErrorContains(t, err, "leave the policy off",
				"the error must say what to do when a failure means the code IS wrong")
		})
	}
}

// advisory excuses a target from the gate it is composed into, which is a claim that a
// failure there does not mean the change is wrong. A bare true cannot tell that from a
// gate somebody switched off, so the reason is what keeps the exemption auditable.
func TestParseBuzzProjectOpts_AdvisoryReason(t *testing.T) {
	t.Run("a reason is recorded", func(t *testing.T) {
		pol := vm.NewMap()
		pol.MapSet("advisory", vm.StringValue("renders from a hand-refreshed record"))
		p := applyOptions(t, targetsOptions("coverage-badge", pol))
		got := p.TargetPolicies["coverage-badge"]
		assert.True(t, got.Advisory)
		assert.Equal(t, "renders from a hand-refreshed record", got.AdvisoryReason)
	})

	t.Run("an undeclared target gates", func(t *testing.T) {
		pol := vm.NewMap()
		pol.MapSet("slots", vm.IntValue(4))
		p := applyOptions(t, targetsOptions("lint", pol))
		assert.False(t, p.TargetPolicies["lint"].Advisory)
	})

	for _, tc := range []struct {
		name string
		val  vm.Value
	}{
		{"a bare true is not a reason", vm.BoolValue(true)},
		{"empty is not a reason", vm.StringValue("")},
		{"whitespace is not a reason", vm.StringValue("  ")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pol := vm.NewMap()
			pol.MapSet("advisory", tc.val)
			_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("coverage-badge", pol))
			assert.ErrorContains(t, err, "needs a reason string")
			assert.ErrorContains(t, err, "leave the policy off",
				"the error must say what to do when a failure should stop the gate")
		})
	}
}

// needs_approval's reason is what the guard quotes to the agent it stops and in the
// approval it asks for. A run nobody can explain is refused at load, not at the prompt.
func TestParseBuzzProjectOpts_NeedsApprovalReason(t *testing.T) {
	t.Run("a reason is recorded", func(t *testing.T) {
		pol := vm.NewMap()
		pol.MapSet("needs_approval", vm.StringValue("  launches paid model sessions  "))
		p := applyOptions(t, targetsOptions("agent-bench-run", pol))
		got := p.TargetPolicies["agent-bench-run"]
		assert.True(t, got.NeedsApproval)
		assert.Equal(t, "launches paid model sessions", got.NeedsApprovalReason)
	})

	t.Run("an undeclared target is not needs-approval", func(t *testing.T) {
		pol := vm.NewMap()
		pol.MapSet("slots", vm.IntValue(4))
		p := applyOptions(t, targetsOptions("lint", pol))
		assert.False(t, p.TargetPolicies["lint"].NeedsApproval)
	})

	for _, tc := range []struct {
		name string
		val  vm.Value
	}{
		{"a bare true is not a reason", vm.BoolValue(true)},
		{"empty is not a reason", vm.StringValue("")},
		{"whitespace is not a reason", vm.StringValue("  ")},
		{"a number is not a reason", vm.IntValue(4)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pol := vm.NewMap()
			pol.MapSet("needs_approval", tc.val)
			_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("agent-bench-run", pol))
			assert.ErrorContains(t, err, `targets["agent-bench-run"].needs_approval needs a reason string saying what running this target costs`)
		})
	}
}

func TestParseBuzzProjectOpts_UnknownTopLevelKeyErrors(t *testing.T) {
	opts := vm.NewMap()
	opts.MapSet("depend_on", vm.ListValue([]vm.Value{vm.StringValue("api")}))
	_, err := parseBuzzProjectOptions(context.Background(), opts)
	assert.ErrorContains(t, err, `unknown option "depend_on"`)
	assert.ErrorContains(t, err, `did you mean "depends_on"`)
}

// The old camelCase spelling (pre-A6) is now itself an unknown-key error, with
// a did-you-mean pointing at the canonical snake_case name.
func TestParseBuzzProjectOpts_UnknownTargetPolicyKeyErrors(t *testing.T) {
	pol := vm.NewMap()
	pol.MapSet("skipCache", vm.BoolValue(true))
	_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("lint", pol))
	assert.ErrorContains(t, err, `unknown option "skipCache"`)
	assert.ErrorContains(t, err, `did you mean "skip_cache"`)
}

// TestParseBuzzProjectOpts_KeysFromTheFutureLoad is the deadlock regression, at both
// depths where a magusfile can carry a key this binary predates.
//
// A rejection here aborts workspace load, which takes out every magus command at once,
// `magus run go-build` included, so the workspace cannot even build the binary that
// would understand the key. Ignoring it costs one policy not applying.
func TestParseBuzzProjectOpts_KeysFromTheFutureLoad(t *testing.T) {
	t.Run("top level", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("quantum_flux", vm.BoolValue(true))
		_, err := parseBuzzProjectOptions(context.Background(), opts)
		require.NoError(t, err)
	})

	t.Run("per-target policy", func(t *testing.T) {
		pol := vm.NewMap()
		pol.MapSet("quantum_flux", vm.StringValue("9m"))
		_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("lint", pol))
		require.NoError(t, err)
	})

	// Tool bounds are deliberately NOT in this list. The tolerance answers a vocabulary
	// that grows, and min/below has never gained a member, so an unknown key there is a
	// typo; see the tools subtest below.
	t.Run("tool bounds stay strict", func(t *testing.T) {
		bound := vm.NewMap()
		bound.MapSet("quantum_flux", vm.StringValue("1"))
		tools := vm.NewMap()
		tools.MapSet("go", bound)
		opts := vm.NewMap()
		opts.MapSet("tools", tools)
		_, err := parseBuzzProjectOptions(context.Background(), opts)
		assert.ErrorContains(t, err, `tools["go"]: unknown option "quantum_flux"`)
	})
}

// A recognized key still applies when an unrecognized one shares the map: tolerating the
// second must not cost the first, which is the failure mode of dropping a whole map on
// one bad member.
func TestParseBuzzProjectOpts_AFutureKeyDoesNotDiscardItsNeighbors(t *testing.T) {
	pol := vm.NewMap()
	pol.MapSet("quantum_flux", vm.StringValue("9m"))
	pol.MapSet("slots", vm.IntValue(2))
	opts, err := parseBuzzProjectOptions(context.Background(), targetsOptions("lint", pol))
	require.NoError(t, err)
	assert.NotEmpty(t, opts, "the slots policy beside the unknown key still lands")
}

// includePolicy builds `{"cache": {"include": {axis: {"enabled": on}}}}`.
func includePolicy(axis string, on bool) vm.Value {
	flag := vm.NewMap()
	flag.MapSet("enabled", vm.BoolValue(on))
	include := vm.NewMap()
	include.MapSet(axis, flag)
	cache := vm.NewMap()
	cache.MapSet("include", include)
	pol := vm.NewMap()
	pol.MapSet("cache", cache)
	return pol
}

// The nested form mirrors magus.yaml's cache.include.*.enabled, so one decision reads
// the same way wherever it is written.
func TestTargetCacheIncludeOverride(t *testing.T) {
	p := applyOptions(t, targetsOptions("image", includePolicy("arch", false)))
	pol := p.TargetPolicies["image"]

	require.NotNil(t, pol.IncludeArch, "arch override not decoded")
	assert.False(t, *pol.IncludeArch)
	assert.Nil(t, pol.IncludeOS, "an unmentioned axis must inherit, not default")
}

// A misspelled nesting level would leave the target inheriting the workspace answer,
// which looks identical to a cache that works, so it is a load error.
func TestTargetCacheIncludeRejectsWrongShape(t *testing.T) {
	bad := vm.NewMap()
	cache := vm.NewMap()
	cache.MapSet("includes", vm.NewMap()) // plural typo
	bad.MapSet("cache", cache)
	_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("image", bad))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "include")

	noEnabled := vm.NewMap()
	c2 := vm.NewMap()
	inc := vm.NewMap()
	inc.MapSet("os", vm.NewMap()) // present but empty
	c2.MapSet("include", inc)
	noEnabled.MapSet("cache", c2)
	_, err = parseBuzzProjectOptions(context.Background(), targetsOptions("image", noEnabled))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "enabled")
}

// toolsOptions builds a `{"tools": {bin: {min, below}}}` options map.
func toolsOptions(bin string, kv map[string]string) vm.Value {
	bounds := vm.NewMap()
	for k, v := range kv {
		bounds.MapSet(k, vm.StringValue(v))
	}
	tools := vm.NewMap()
	tools.MapSet(bin, bounds)
	opts := vm.NewMap()
	opts.MapSet("tools", tools)
	return opts
}

// TestParseBuzzProjectOpts_EveryToolBoundKeyAccepted reads types.ToolBoundKeys and
// asserts this consumer accepts every key in it, the shape
// TestParseBuzzProjectOpts_EveryTargetPolicyKeyAccepted uses and for the same reason.
// Its twin over the dry-run host is TestLoadMagusfile_everyToolBoundKeyAccepted.
func TestParseBuzzProjectOpts_EveryToolBoundKeyAccepted(t *testing.T) {
	require.NotEmpty(t, types.ToolBoundKeys)
	for _, key := range types.ToolBoundKeys {
		t.Run(key, func(t *testing.T) {
			_, err := parseBuzzProjectOptions(context.Background(), toolsOptions("node", map[string]string{key: "22"}))
			require.NoError(t, err, "the engine rejects %q, which types.ToolBoundKeys declares recognized", key)
		})
	}
}

func TestParseBuzzProjectOpts_Tools(t *testing.T) {
	t.Run("both bounds decode", func(t *testing.T) {
		p := applyOptions(t, toolsOptions("node", map[string]string{"min": "22", "below": "25"}))
		assert.Equal(t, spells.VersionBounds{Min: "22", Below: "25"}, p.ToolBounds["node"])
	})

	t.Run("a ceiling alone is enough", func(t *testing.T) {
		p := applyOptions(t, toolsOptions("node", map[string]string{"below": "25"}))
		assert.Equal(t, spells.VersionBounds{Below: "25"}, p.ToolBounds["node"])
	})

	// A bound that is not a version must fail at LOAD. Letting it through would make
	// VersionBounds.Check return unknown, which never fails a build, so a typo would
	// silently widen the window to everything, the exact opposite of declaring one.
	t.Run("a non-version bound is a load error", func(t *testing.T) {
		got, err := parseBuzzProjectOptions(context.Background(), toolsOptions("node", map[string]string{"min": "latest"}))
		require.NoError(t, err, "decode succeeds; the option itself rejects")
		p := &types.Project{Path: "."}
		var applyErr error
		for _, o := range got {
			if e := o(p); e != nil {
				applyErr = e
			}
		}
		assert.ErrorContains(t, applyErr, `tools["node"].min "latest" is not a valid version`)
	})

	// A misspelling the suggester can reach is still a load error naming the two valid
	// keys.
	t.Run("a near-miss bound key is a load error", func(t *testing.T) {
		_, err := parseBuzzProjectOptions(context.Background(), toolsOptions("node", map[string]string{"minn": "22"}))
		assert.ErrorContains(t, err, `tools["node"]: unknown option "minn"`)
		assert.ErrorContains(t, err, `did you mean "min"`)
		assert.ErrorContains(t, err, "known options: below, min")
	})

	// "minimum" is 4 edits from "min" against a threshold of 2, so nothing distinguishes
	// it from a key added after this binary shipped, and it is warned about rather than
	// refused. That is the accepted cost: this WAS a load error, on the reasoning that
	// min/below is closed so a stray key there is always a typo. Closedness turned out
	// to be the wrong discriminator, because the "closed" per-target policy vocabulary
	// grew twice in three merges and rejecting its new key deadlocked a workspace.
	// "minimum" is 4 edits from "min" against a threshold of 2, so no suggester reaches
	// it. It is still a load error, because min/below has never gained a member: there is
	// no key from the future to tolerate here, and tolerating one turned a declared
	// version window into no window at all, silently.
	t.Run("a bound key too far to suggest is still refused", func(t *testing.T) {
		_, err := parseBuzzProjectOptions(context.Background(), toolsOptions("node", map[string]string{"minimum": "22"}))
		assert.ErrorContains(t, err, `tools["node"]: unknown option "minimum"`)
		assert.ErrorContains(t, err, "known options: below, min")
	})

	// An empty entry contributes nothing, so a project that writes one is not treated as
	// having declared a window (which would make the run-start check compare nothing).
	t.Run("an empty entry is dropped", func(t *testing.T) {
		p := applyOptions(t, toolsOptions("node", map[string]string{}))
		assert.Empty(t, p.ToolBounds)
	})

	// A non-string min/below (e.g. an unquoted number: `tools = {go = {min = 22}}`)
	// must be a load error naming the offending field, not a crash: AsString() on a
	// non-string Value is an unchecked cast in the nanbox/unsafe representations.
	t.Run("a non-string min is a load error, not a crash", func(t *testing.T) {
		bounds := vm.NewMap()
		bounds.MapSet("min", vm.IntValue(22))
		tools := vm.NewMap()
		tools.MapSet("go", bounds)
		opts := vm.NewMap()
		opts.MapSet("tools", tools)
		_, err := parseBuzzProjectOptions(context.Background(), opts)
		assert.ErrorContains(t, err, `tools["go"].min must be a string version`)
	})

	t.Run("a non-string below is a load error, not a crash", func(t *testing.T) {
		bounds := vm.NewMap()
		bounds.MapSet("below", vm.IntValue(25))
		tools := vm.NewMap()
		tools.MapSet("go", bounds)
		opts := vm.NewMap()
		opts.MapSet("tools", tools)
		_, err := parseBuzzProjectOptions(context.Background(), opts)
		assert.ErrorContains(t, err, `tools["go"].below must be a string version`)
	})
}

// review_required names where an unread change actually costs something, so `magus diff
// --impact` can single those paths out and stay quiet everywhere else.
//
// This pins the PARSER, which is the half that had no test: the matcher and the report both
// had coverage while nothing asserted that declaring the key in a magusfile reaches
// Project.ReviewRequired at all. A persona run declared it and reported no effect, and
// though that run turned out to be against a tree without the feature, the gap it pointed
// at was real.
func TestParseBuzzProjectOpts_ReviewRequired(t *testing.T) {
	t.Run("globs are recorded in order", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("review_required", vm.ListValue([]vm.Value{
			vm.StringValue("internal/secret/**"), vm.StringValue("internal/cache/key.go"),
		}))

		p := applyOptions(t, opts)
		assert.Equal(t, []string{"internal/secret/**", "internal/cache/key.go"}, p.ReviewRequired)
	})

	t.Run("undeclared leaves it empty", func(t *testing.T) {
		assert.Empty(t, applyOptions(t, vm.NewMap()).ReviewRequired)
	})

	// An empty list is a declaration that says nothing, and accepting it would leave the
	// author believing they had marked paths that magus will never single out.
	for _, tc := range []struct {
		name string
		vals []string
	}{
		{"an empty list names nothing", nil},
		{"a list of blanks names nothing", []string{"", "   "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := make([]vm.Value, 0, len(tc.vals))
			for _, v := range tc.vals {
				items = append(items, vm.StringValue(v))
			}
			opts := vm.NewMap()
			opts.MapSet("review_required", vm.ListValue(items))

			_, err := parseBuzzProjectOptions(context.Background(), opts)
			assert.ErrorContains(t, err, `"review_required" needs at least one glob`)
		})
	}
}

// gate_low_risk feeds the ci-gate redundancy check's prose class. Unlike
// review_required an EMPTY list is a legal declaration (it is the spelling
// that turns the prose class off), so this pins that [] parses and sets the
// declared flag, while a non-list or a blank entry stays a load error.
func TestParseBuzzProjectOpts_GateLowRisk(t *testing.T) {
	t.Run("globs are recorded and the declaration is marked", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("gate_low_risk", vm.ListValue([]vm.Value{
			vm.StringValue("**/*.md"), vm.StringValue("notes/**"),
		}))

		p := applyOptions(t, opts)
		assert.Equal(t, []string{"**/*.md", "notes/**"}, p.GateLowRisk)
		assert.True(t, p.GateLowRiskDeclared)
	})

	t.Run("an empty list declares the prose class off", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("gate_low_risk", vm.ListValue(nil))

		p := applyOptions(t, opts)
		assert.Empty(t, p.GateLowRisk)
		assert.True(t, p.GateLowRiskDeclared)
	})

	t.Run("undeclared leaves the built-in defaults in force", func(t *testing.T) {
		p := applyOptions(t, vm.NewMap())
		assert.Empty(t, p.GateLowRisk)
		assert.False(t, p.GateLowRiskDeclared)
	})

	t.Run("a non-list is a load error", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("gate_low_risk", vm.StringValue("**/*.md"))
		_, err := parseBuzzProjectOptions(context.Background(), opts)
		assert.ErrorContains(t, err, `"gate_low_risk" takes a list of globs`)
	})

	t.Run("a blank entry is a load error", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("gate_low_risk", vm.ListValue([]vm.Value{vm.StringValue("  ")}))
		_, err := parseBuzzProjectOptions(context.Background(), opts)
		assert.ErrorContains(t, err, `"gate_low_risk" entries must be non-empty glob strings`)
	})
}

// gate_inherit is the CI verdict-inheritance off-switch, and only false
// declares anything: true restates the default, which a workspace may spell
// out without failing to load.
func TestParseBuzzProjectOpts_GateInherit(t *testing.T) {
	t.Run("false turns inheritance off", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("gate_inherit", vm.False)
		assert.True(t, applyOptions(t, opts).GateInheritOff)
	})

	t.Run("true is the default spelled out", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("gate_inherit", vm.True)
		assert.False(t, applyOptions(t, opts).GateInheritOff)
	})

	t.Run("undeclared leaves inheritance on", func(t *testing.T) {
		assert.False(t, applyOptions(t, vm.NewMap()).GateInheritOff)
	})

	t.Run("a non-bool is a load error", func(t *testing.T) {
		opts := vm.NewMap()
		opts.MapSet("gate_inherit", vm.StringValue("false"))
		_, err := parseBuzzProjectOptions(context.Background(), opts)
		assert.ErrorContains(t, err, `"gate_inherit" takes a bool`)
	})
}

func layersOptions(kv map[string]vm.Value) vm.Value {
	layers := vm.NewMap()
	for k, v := range kv {
		layers.MapSet(k, v)
	}
	opts := vm.NewMap()
	opts.MapSet("layers", layers)
	return opts
}

// A layer is a declared fact a check will hold code to, so one naming no directory in
// the tree is a load error, never a layer that silently covers nothing.
func TestParseBuzzProjectOpts_Layers(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"internal/handler/mcp", "cmd/magus", "docs"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "internal", "file.go"), nil, 0o644))

	apply := func(projectPath string, opts vm.Value) (*types.Project, error) {
		got, err := parseBuzzProjectOptions(context.Background(), opts)
		if err != nil {
			return nil, err
		}
		p := &types.Project{Path: projectPath, Dir: filepath.Join(root, filepath.FromSlash(projectPath))}
		for _, o := range got {
			if err := o(p); err != nil {
				return p, err
			}
		}
		return p, nil
	}

	t.Run("existing directories and globs are recorded", func(t *testing.T) {
		p, err := apply(".", layersOptions(map[string]vm.Value{
			"internal/handler": vm.StringValue("transport"),
			"cmd/*":            vm.StringValue("cli"),
		}))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"internal/handler": "transport", "cmd/*": "cli"}, p.Layers)
	})

	t.Run("paths are workspace-relative from a nested project", func(t *testing.T) {
		p, err := apply("docs", layersOptions(map[string]vm.Value{"internal/handler/**": vm.StringValue("handler")}))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"internal/handler/**": "handler"}, p.Layers)
	})

	for _, tc := range []struct {
		name string
		opts vm.Value
		want string
	}{
		{"a missing directory", layersOptions(map[string]vm.Value{"internal/nope": vm.StringValue("x")}), "no directory under the workspace root matches it"},
		{"a file, not a directory", layersOptions(map[string]vm.Value{"internal/file.go": vm.StringValue("x")}), "no directory under the workspace root matches it"},
		{"a glob matching no directory", layersOptions(map[string]vm.Value{"cmd/*/deep": vm.StringValue("x")}), "no directory under the workspace root matches it"},
		{"a non-string name", layersOptions(map[string]vm.Value{"cmd": vm.IntValue(1)}), "must be a string"},
		{"an empty map", layersOptions(nil), `"layers" takes a map`},
		{"a malformed name", layersOptions(map[string]vm.Value{"cmd": vm.StringValue("CLI")}), "lowercase slug"},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			_, err := apply(".", tc.opts)
			require.Error(t, err)
			assert.ErrorContains(t, err, tc.want)
			assert.ErrorIs(t, err, types.LayerDeclarationInvalid)
		})
	}

	t.Run("one directory declared under two names is refused", func(t *testing.T) {
		got, err := parseBuzzProjectOptions(context.Background(), layersOptions(map[string]vm.Value{"cmd": vm.StringValue("cli")}))
		require.NoError(t, err)
		again, err := parseBuzzProjectOptions(context.Background(), layersOptions(map[string]vm.Value{"cmd": vm.StringValue("tool")}))
		require.NoError(t, err)
		p := &types.Project{Path: ".", Dir: root}
		require.NoError(t, got[0](p))
		assert.ErrorContains(t, again[0](p), `declared as both "cli" and "tool"`)
	})
}

// productSuite pins how targets[name].product is read beside relinks.
type productSuite struct {
	suite.Suite
}

func TestProductSuite(t *testing.T) {
	suite.Run(t, new(productSuite))
}

// policy relinks ./magus and declares product.
func (s *productSuite) policy(product vm.Value) vm.Value {
	pol := vm.NewMap()
	pol.MapSet("relinks", vm.StringValue("./magus"))
	pol.MapSet("product", product)
	return pol
}

func (s *productSuite) product(path, target string) vm.Value {
	m := vm.NewMap()
	m.MapSet("path", vm.StringValue(path))
	m.MapSet("target", vm.StringValue(target))
	return m
}

func (s *productSuite) refusal(pol vm.Value) string {
	_, err := parseBuzzProjectOptions(context.Background(), targetsOptions("go-build", pol))
	s.Require().Error(err)
	return err.Error()
}

func (s *productSuite) TestTheDeclarationReachesThePolicy() {
	pol := s.policy(s.product("./bin/magus", "go-build-product"))
	p := applyOptions(s.T(), targetsOptions("go-build", pol))
	want := types.Target{Relinks: "./magus", Product: "bin/magus", ProductTarget: "go-build-product"}
	s.Equal(want, p.TargetPolicies["go-build"])
}

func (s *productSuite) TestABarePathIsRefused() {
	got := s.refusal(s.policy(vm.StringValue("bin/magus")))
	s.Contains(got, `"target": "go-build-product"`)
}

func (s *productSuite) TestAMissingTargetIsRefused() {
	m := vm.NewMap()
	m.MapSet("path", vm.StringValue("bin/magus"))
	s.Contains(s.refusal(s.policy(m)), "needs both path and target")
}

func (s *productSuite) TestAMistypedKeyIsRefused() {
	m := s.product("bin/magus", "go-build-product")
	m.MapSet("targt", vm.StringValue("x"))
	s.Contains(s.refusal(s.policy(m)), `targets["go-build"].product`)
}

func (s *productSuite) TestAProductWithoutRelinksIsRefused() {
	pol := vm.NewMap()
	pol.MapSet("product", s.product("bin/magus", "go-build-product"))
	s.Contains(s.refusal(pol), "needs relinks on the same target")
}

func (s *productSuite) TestAPathOutsideTheWorkspaceIsRefused() {
	got := s.refusal(s.policy(s.product("../magus", "go-build-product")))
	s.Contains(got, "inside the workspace")
}

func (s *productSuite) TestTheRelinkedBinaryIsRefusedAsItsOwnProduct() {
	got := s.refusal(s.policy(s.product("magus", "go-build-product")))
	s.Contains(got, "is the binary the target relinks")
}

func (s *productSuite) TestAProductWithAnotherFileNameIsRefused() {
	got := s.refusal(s.policy(s.product("bin/magus-dev", "go-build-product")))
	s.Contains(got, `keep the file name of the binary it relinks, "magus"`)
}

func (s *productSuite) TestTheRelinkingTargetIsRefusedAsItsProductTarget() {
	got := s.refusal(s.policy(s.product("bin/magus", "go-build")))
	s.Contains(got, "name the sibling target")
}
