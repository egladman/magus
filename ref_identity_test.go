package magus

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/libs/testkit/register"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
)

// newIdentityWorkspace opens a real (cache-backed) single-project workspace bound to a
// spell providing target "build": IdentifyRef needs a live cache (ComputeTargetKey
// returns types.ErrNoCache on an Inspect workspace), unlike the Inspect-only fixtures
// most describe_test.go tests use. defaultCharms, when given, becomes the workspace's
// configured default_charms (m.cfg.DefaultCharms), what IdentifyRef now reads directly
// instead of taking as a parameter.
func newIdentityWorkspace(t *testing.T, defaultCharms ...string) *Magus {
	t.Helper()
	// An op with no Bin computes its argv in the VM, so it reads every charm.
	spellName := register.Spell(t, "zzz-identify-spell", spells.WithTargets("build"),
		spells.Options{Operations: map[string]spells.Op{"build": {}}})

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	opts := []Option{WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling)}
	if len(defaultCharms) > 0 {
		opts = append(opts, workspace.WithLoadedConfig(config.Config{DefaultCharms: defaultCharms}))
	}
	m, err := Open(context.Background(), root, opts...)
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// TestIdentifyRef_RoundTrip is the whole feature: a ref minted from a target's live key
// must resolve straight back to that target.
func TestIdentifyRef_RoundTrip(t *testing.T) {
	m := newIdentityWorkspace(t)
	ctx := context.Background()

	key, _, err := m.ComputeTargetKey(ctx, ".", "build", nil)
	require.NoError(t, err, "ComputeTargetKey")
	ref := cache.PortableRef(key)

	matches, err := m.IdentifyRef(ctx, ref)
	require.NoError(t, err, "IdentifyRef")
	require.Len(t, matches, 1, "IdentifyRef: expected exactly one match")
	assert.Equal(t, types.RefMatch{Project: ".", Target: "build", Charms: nil}, matches[0])
}

// TestIdentifyRef_NoMatch guards the "nothing matched" path: a ref no live target keys
// to must come back as an empty slice, not an error.
func TestIdentifyRef_NoMatch(t *testing.T) {
	m := newIdentityWorkspace(t)
	ctx := context.Background()

	matches, err := m.IdentifyRef(ctx, "outdeadbeef0000")
	require.NoError(t, err, "IdentifyRef")
	assert.Empty(t, matches, "IdentifyRef: expected no matches")
}

// TestIdentifyRef_ShortenedPrefixMatches guards the git-style prefix rule: a truncated
// ref (as a human might paste a shortened one back) must still resolve, mirroring
// resolveRef's prefix semantics in internal/cache/output.go.
func TestIdentifyRef_ShortenedPrefixMatches(t *testing.T) {
	m := newIdentityWorkspace(t)
	ctx := context.Background()

	key, _, err := m.ComputeTargetKey(ctx, ".", "build", nil)
	require.NoError(t, err, "ComputeTargetKey")
	full := cache.PortableRef(key)
	short := full[:len(full)-4]
	require.NotEqual(t, full, short, "test setup: shortened ref should differ from full ref")

	matches, err := m.IdentifyRef(ctx, short)
	require.NoError(t, err, "IdentifyRef")
	require.Len(t, matches, 1, "IdentifyRef: expected exactly one match on shortened ref")
	assert.Equal(t, types.RefMatch{Project: ".", Target: "build", Charms: nil}, matches[0])
}

// TestIdentifyRef_CharmVariants guards the two-charm-set sweep: a ref minted under the
// workspace's configured default charms and a ref minted bare (as CI's
// --no-default-charms run would mint it) must BOTH resolve once the workspace has
// default_charms configured, since a pasted CI ref is exactly the case this method
// exists for. A charm keys only a step that reads it.
// This fixture's build reads every charm.
func TestIdentifyRef_CharmVariants(t *testing.T) {
	defaultCharms := []string{types.CharmCD}
	m := newIdentityWorkspace(t, defaultCharms...)
	ctx := context.Background()

	keyDefault, _, err := m.ComputeTargetKey(ctx, ".", "build", defaultCharms)
	require.NoError(t, err, "ComputeTargetKey (default charms)")
	keyBare, _, err := m.ComputeTargetKey(ctx, ".", "build", nil)
	require.NoError(t, err, "ComputeTargetKey (bare)")
	require.NotEqual(t, keyDefault, keyBare, "test setup: charm variants should key differently")

	matchesDefault, err := m.IdentifyRef(ctx, cache.PortableRef(keyDefault))
	require.NoError(t, err, "IdentifyRef (default-charm ref)")
	require.Len(t, matchesDefault, 1, "IdentifyRef: expected exactly one match for the default-charm ref")
	assert.Equal(t, types.RefMatch{Project: ".", Target: "build", Charms: defaultCharms}, matchesDefault[0])

	matchesBare, err := m.IdentifyRef(ctx, cache.PortableRef(keyBare))
	require.NoError(t, err, "IdentifyRef (bare ref)")
	require.Len(t, matchesBare, 1, "IdentifyRef: expected exactly one match for the bare (CI) ref")
	assert.Equal(t, types.RefMatch{Project: ".", Target: "build", Charms: nil}, matchesBare[0])
}

// TestIdentifyRef_UnreadWriteGrantMatchesOnce: under default_charms: [rw] a target that
// never reads rw mints one key with and without it, and that key names the target once.
func TestIdentifyRef_UnreadWriteGrantMatchesOnce(t *testing.T) {
	m := newIdentityWorkspace(t, types.CharmReadWrite)
	key, _, err := m.ComputeTargetKey(t.Context(), ".", "build", nil)
	require.NoError(t, err, "ComputeTargetKey")

	matches, err := m.IdentifyRef(t.Context(), cache.PortableRef(key))
	require.NoError(t, err, "IdentifyRef")
	assert.Len(t, matches, 1)
}

// TestIdentifyRef_InvalidRefShape guards the input-validation path: a string that
// is not even shaped like a ref (no "out" + hex tail) can match nothing by
// construction, so it must short-circuit to an empty slice without sweeping.
func TestIdentifyRef_InvalidRefShape(t *testing.T) {
	m := newIdentityWorkspace(t)
	ctx := context.Background()

	for _, ref := range []string{"", "not-a-ref", "refactor"} {
		matches, err := m.IdentifyRef(ctx, ref)
		require.NoErrorf(t, err, "IdentifyRef(%q)", ref)
		assert.Emptyf(t, matches, "IdentifyRef(%q): expected no matches", ref)
	}
}

// TestIdentifyRef_NoCachePropagatesError guards the one case where a target's
// keying failure must NOT be swallowed by the best-effort sweep: a cache-free
// (Inspect) workspace can mint no keys at all, so ComputeTargetKey's
// types.ErrNoCache must propagate rather than silently resolving to "no matches".
func TestIdentifyRef_NoCachePropagatesError(t *testing.T) {
	spellName := register.Spell(t, "zzz-identify-nocache-spell", spells.WithTargets("build"))

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "inspect")
	require.NoError(t, m.load(context.Background()), "load")

	_, err = m.IdentifyRef(context.Background(), "out123456789012")
	assert.ErrorIs(t, err, types.ErrNoCache, "IdentifyRef on a cache-free workspace")
}

// TestIdentifyRef_SkipsTargetThatFailsToKey guards the sweep's documented
// best-effort contract: "a single target that fails to key is skipped rather
// than aborting the sweep" (IdentifyRef's doc). The workspace has two targets on
// one spell: "build" (no per-target sources) and "broken" (a per-target source
// glob pointing at a file made unreadable). computeTargetKey for "broken" then
// fails deterministically (expandAndHashSources -> hashFiles -> os.Open EACCES),
// while "build" keys fine. The sweep must still find "build"'s match rather than
// returning an error or an empty result: a `continue` turned into a `return`
// here would silently break every missing-ref suggestion in a workspace with one
// bad source path.
func TestIdentifyRef_SkipsTargetThatFailsToKey(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits do not block reads")
	}

	spellName := register.Spell(t, "zzz-identify-skip-spell",
		spells.WithTargets("build", "broken"),
		spells.WithTargetSources(map[string][]string{"broken": {"secret.txt"}}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	secret := filepath.Join(root, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("shh"), 0o644))
	require.NoError(t, os.Chmod(secret, 0o000))
	t.Cleanup(func() { _ = os.Chmod(secret, 0o644) })

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	ctx := context.Background()

	// "broken" must actually fail to key here, or the test proves nothing.
	_, _, err = m.ComputeTargetKey(ctx, ".", "broken", nil)
	require.Error(t, err, "test setup: \"broken\" target must fail to key")

	key, _, err := m.ComputeTargetKey(ctx, ".", "build", nil)
	require.NoError(t, err, "ComputeTargetKey(build)")
	ref := cache.PortableRef(key)

	matches, err := m.IdentifyRef(ctx, ref)
	require.NoError(t, err, "IdentifyRef must not abort the sweep on one target's keying error")
	require.Len(t, matches, 1, "IdentifyRef: expected exactly the \"build\" match")
	assert.Equal(t, types.RefMatch{Project: ".", Target: "build", Charms: nil}, matches[0])
}

// TestRefMatchCommand covers the renderings cmd/magus/query.go's ref-lookup
// suggestion and internal/handler/mcp's magus\output not-found fallback both rely
// on: root-project omission, a charm suffix on a match that required explicit
// charms, and --no-default-charms on a bare match in a workspace with configured
// defaults, read from m.cfg.DefaultCharms rather than passed in.
func TestRefMatchCommand(t *testing.T) {
	cases := []struct {
		name          string
		mt            types.RefMatch
		defaultCharms []string
		want          string
	}{
		{
			name: "root project omitted",
			mt:   types.RefMatch{Project: ".", Target: "build"},
			want: "magus run build",
		},
		{
			name: "non-root project named",
			mt:   types.RefMatch{Project: "pkg/a", Target: "build"},
			want: "magus run build pkg/a",
		},
		{
			name: "explicit charms suffix, no --no-default-charms",
			mt:   types.RefMatch{Project: ".", Target: "build", Charms: []string{"rw"}},
			want: "magus run build:rw",
		},
		{
			name:          "bare match with configured defaults gets --no-default-charms",
			mt:            types.RefMatch{Project: ".", Target: "build"},
			defaultCharms: []string{"rw"},
			want:          "magus run build --no-default-charms",
		},
		{
			name: "bare match with no configured defaults",
			mt:   types.RefMatch{Project: ".", Target: "build"},
			want: "magus run build",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newIdentityWorkspace(t, c.defaultCharms...)
			if got := m.RefMatchCommand(c.mt); got != c.want {
				t.Errorf("RefMatchCommand(%+v) = %q, want %q", c.mt, got, c.want)
			}
		})
	}
}

// newIdentitySweepWorkspace builds a cache-backed workspace sized to reproduce the
// shape measured on this repo: nProjects projects, each with targetsPerProject
// targets from one spell (all sharing the SAME step.Sources baseline, as buildStep
// gives every target absent a TargetInputs override; see run.go:334) and
// filesPerProject source files on disk. At nProjects=9, targetsPerProject=11,
// filesPerProject=340 this lands at ~99 targets and ~3060 files, matching the
// ~94-target, ~3000-file, 36.7s-sweep measurement behind this benchmark. defaultCharms
// becomes the workspace's configured default_charms (m.cfg.DefaultCharms), what
// IdentifyRef now reads directly instead of taking as a parameter.
func newIdentitySweepWorkspace(b *testing.B, nProjects, targetsPerProject, filesPerProject int, defaultCharms []string) *Magus {
	b.Helper()
	w := testkit.NewWorkspace(b)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	for i := 0; i < nProjects; i++ {
		projPath := fmt.Sprintf("svc%02d", i)

		targets := make([]string, targetsPerProject)
		for t := range targets {
			targets[t] = fmt.Sprintf("target%02d", t)
		}
		// Unprefixed glob: baseStep joins it with the project path, mirroring how a
		// real spell declares sources relative to the project it binds to.
		spellName := register.Spell(b, fmt.Sprintf("zzz-bench-identity-spell-%02d", i),
			spells.WithTargets(targets...),
			spells.Options{Sources: []string{"**/*.go"}},
		)

		projDir := filepath.Join(root, projPath)
		w.Write(projPath+"/magusfile.buzz", "")
		for f := 0; f < filesPerProject; f++ {
			body := fmt.Sprintf("package p\n\nvar V%d = %d\n", f, f)
			require.NoError(b, os.WriteFile(filepath.Join(projDir, fmt.Sprintf("f%04d.go", f)), []byte(body), 0o644))
		}

		reg.RegisterProject(projPath, WithSpell(spellName))
	}

	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(config.Config{DefaultCharms: defaultCharms}), WithSpawnRule(tier.Ceiling))
	require.NoError(b, err, "Open")
	b.Cleanup(func() { _ = m.Close() })
	return m
}

// BenchmarkIdentifyRefSweep measures a full no-match sweep: the shape `magus query
// output <ref-not-found>` hits on the error path IdentifyRef exists for. "outdeadbeef" is
// ref-shaped (so LooksLikeRef doesn't short-circuit it) but matches no live key, so every
// candidate target/charm combination is tried and none returns early.
func BenchmarkIdentifyRefSweep(b *testing.B) {
	m := newIdentitySweepWorkspace(b, 9, 11, 340, []string{"rw"})
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		matches, err := m.IdentifyRef(ctx, "outdeadbeef0000")
		if err != nil {
			b.Fatal(err)
		}
		if len(matches) != 0 {
			b.Fatalf("expected no matches, got %d", len(matches))
		}
	}
}
