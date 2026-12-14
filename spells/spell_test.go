package spells

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSpellVersionProbe covers the per-tool version accessor: a spell with no tools
// reports false and returns ("", nil); a declared tool surfaces its probe result and
// error verbatim, and one the spell never declared is simply absent.
func TestSpellVersionProbe(t *testing.T) {
	none := NewSpell("none")
	assert.False(t, none.HasVersionProbe(), "a spell with no tools declares no probe")
	v, err := none.ProbeVersion(context.Background(), "go", "/dir")
	require.NoError(t, err)
	assert.Empty(t, v)

	probed := NewSpell("go",
		WithTools(map[string]Tool{"go": {Probe: Command{Bin: "go", Args: []string{"version"}}}}),
		WithVersionProber(func(_ context.Context, c Command, dir string) (string, error) {
			return fmt.Sprintf("%s@%s", c.Bin, dir), nil
		}))
	assert.True(t, probed.HasVersionProbe())
	v, err = probed.ProbeVersion(context.Background(), "go", "/d")
	require.NoError(t, err)
	assert.Equal(t, "go@/d", v)

	// A tool the spell never declared spawns nothing rather than erroring.
	v, err = probed.ProbeVersion(context.Background(), "rustc", "/d")
	require.NoError(t, err)
	assert.Empty(t, v)

	boom := errors.New("boom")
	failing := NewSpell("rs",
		WithTools(map[string]Tool{"rustc": {Probe: Command{Bin: "rustc", Args: []string{"--version"}}}}),
		WithVersionProber(func(context.Context, Command, string) (string, error) { return "", boom }))
	_, err = failing.ProbeVersion(context.Background(), "rustc", "/d")
	assert.ErrorIs(t, err, boom, "a prober's error must propagate, not be swallowed")
}

func TestNewSpellAccessors(t *testing.T) {
	s := NewSpell(
		"go",
		WithSources("**/*.go"),
		WithOutputs("bin/**"),
		WithIgnoreDirs("vendor", "node_modules"),
		WithTargets("build", "test"),
		WithOpaque(),
	)
	assert.Equal(t, "go", s.Name())
	assert.Equal(t, []string{"build", "test"}, s.Targets())
	assert.Equal(t, []string{"vendor", "node_modules"}, s.IgnoreDirs())
	assert.True(t, s.Opaque())
}

// WithTargetSources must defensively clone its input so a caller mutating the
// original map after construction cannot corrupt the spell's internal state.
func TestWithTargetSourcesClonesInput(t *testing.T) {
	src := map[string][]string{"test": {"testdata/**"}}
	s := NewSpell("go", WithTargetSources(src))

	// Mutate the caller's map after construction.
	src["test"] = []string{"hacked"}
	src["lint"] = []string{"added"}

	assert.Equal(t, []string{"testdata/**"}, s.TargetSources()["test"], "input map must be cloned")
	assert.Nil(t, s.TargetSources()["lint"], "keys added after construction must not leak in")
}

func TestSpellNilInvokerIsNoop(t *testing.T) {
	// A spell with no invoke function is a graceful no-op, not a panic.
	s := NewSpell("noop")
	resp, err := s.Invoke(t.Context(), InvokeRequest{Target: "build"})
	require.NoError(t, err)
	assert.Equal(t, InvokeResponse{}, resp)
}

func TestSpellImplementsDriver(t *testing.T) {
	require.Implements(t, (*Driver)(nil), NewSpell("x"))
}

// TestSpellMetadataAccessors covers the plain metadata accessors that read back
// what the option setters stored.
func TestSpellMetadataAccessors(t *testing.T) {
	s := NewSpell("go",
		WithLanguage("go"),
		WithTargetCharms(map[string][]string{"lint": {"rw", "gha"}}),
		WithTargetDocs(map[string]string{"build": "compile the binary"}),
		WithDocRequiredTargets("build", "test"),
		WithDeclarationFiles("go.mod"),
		WithDeclarationDirGlobs("cmd/**"),
	)
	assert.Equal(t, "go", s.Language())
	assert.Equal(t, []string{"rw", "gha"}, s.Charms("lint"))
	assert.Nil(t, s.Charms("missing"))
	assert.Equal(t, "compile the binary", s.TargetDoc("build"))
	assert.Empty(t, s.TargetDoc("undocumented"))
	assert.Equal(t, []string{"build", "test"}, s.DocRequiredTargets())
	assert.Equal(t, []string{"go.mod"}, s.DeclarationFiles())
	assert.Equal(t, []string{"cmd/**"}, s.DeclarationDirGlobs())
}

// TestSpellManifests covers WithManifests/Manifests: absent on a spell that
// declares none, and returned in declared order (the first-existing-file-wins
// contract lives in the caller that checks the filesystem, not here) for one
// that does: Python's genuine multi-candidate case, ordered.
func TestSpellManifests(t *testing.T) {
	assert.Nil(t, NewSpell("docker").Manifests(), "a spell with no manifest declares nil")

	s := NewSpell("python", WithManifests(
		Manifest{Value: "pyproject.toml", LockCandidates: []string{"uv.lock"}},
		Manifest{Value: "setup.py"},
		Manifest{Value: "setup.cfg"},
	))
	assert.Equal(t, []Manifest{
		{Value: "pyproject.toml", LockCandidates: []string{"uv.lock"}},
		{Value: "setup.py"},
		{Value: "setup.cfg"},
	}, s.Manifests())
}

func TestSpellScriptRunners(t *testing.T) {
	assert.Nil(t, NewSpell("golang").ScriptRunners(), "a spell that declares no runner contributes none")

	s := NewSpell("python", WithScriptRunners(Command{Bin: "poe"}), WithScriptRunners(Command{Bin: "pdm", Args: []string{"run"}}))
	assert.Equal(t, []Command{{Bin: "poe"}, {Bin: "pdm", Args: []string{"run"}}}, s.ScriptRunners())
}

// TestSpellDependsOn covers the in-workspace dependency probe: nil probe returns
// nil, a set probe is called with the project dir and its result surfaced.
func TestSpellDependsOn(t *testing.T) {
	assert.Nil(t, NewSpell("none").DependsOn("/dir"), "a spell with no probe returns nil")

	s := NewSpell("go", WithDependsOn(func(dir string) []string {
		return []string{dir + "/dep"}
	}))
	assert.Equal(t, []string{"/proj/dep"}, s.DependsOn("/proj"))
}

// TestSpellCommandPreview covers the static preview accessors (render/explain/
// conflicts/service view): each returns ok=false when its func is unset, and
// forwards verbatim when set.
func TestSpellCommandPreview(t *testing.T) {
	// Unset: every preview accessor is a graceful (zero, false, nil).
	bare := NewSpell("bare")
	cmd, args, ok, err := bare.RenderCommand("build", nil)
	assert.Empty(t, cmd)
	assert.Nil(t, args)
	assert.False(t, ok)
	require.NoError(t, err)

	steps, ok, err := bare.ExplainCommand("build", nil)
	assert.Nil(t, steps)
	assert.False(t, ok)
	require.NoError(t, err)

	conflicts, ok, err := bare.ConflictingCharms("build", nil)
	assert.Nil(t, conflicts)
	assert.False(t, ok)
	require.NoError(t, err)

	view, ok := bare.ServiceView("serve")
	assert.Nil(t, view)
	assert.False(t, ok)

	// Set: each accessor forwards target/charms and returns the func's result.
	wantSteps := []CharmTraceStep{{Command: []string{"go", "build"}}}
	wantConflicts := []CharmConflict{{Name: "a", OverriddenBy: "b"}}
	wantView := &ServiceView{Readiness: []string{"curl", "localhost"}, Idle: "30m"}
	s := NewSpell("go",
		WithCommandRenderer(func(target string, charms []string) (string, []string, bool, error) {
			return "go", append([]string{target}, charms...), true, nil
		}),
		WithCommandExplainer(func(string, []string) ([]CharmTraceStep, bool, error) {
			return wantSteps, true, nil
		}),
		WithCommandConflicts(func(string, []string) ([]CharmConflict, bool, error) {
			return wantConflicts, true, nil
		}),
		WithServiceView(func(string) (*ServiceView, bool) {
			return wantView, true
		}),
	)

	cmd, args, ok, err = s.RenderCommand("build", []string{"rw"})
	assert.Equal(t, "go", cmd)
	assert.Equal(t, []string{"build", "rw"}, args)
	assert.True(t, ok)
	require.NoError(t, err)

	steps, ok, err = s.ExplainCommand("build", nil)
	assert.Equal(t, wantSteps, steps)
	assert.True(t, ok)
	require.NoError(t, err)

	conflicts, ok, err = s.ConflictingCharms("build", nil)
	assert.Equal(t, wantConflicts, conflicts)
	assert.True(t, ok)
	require.NoError(t, err)

	view, ok = s.ServiceView("serve")
	assert.Equal(t, wantView, view)
	assert.True(t, ok)
}

// TestSpellInvokerForwards covers WithInvoker: the invoker's Data and error are
// carried out through InvokeResponse verbatim.
func TestSpellInvokerForwards(t *testing.T) {
	s := NewSpell("go", WithInvoker(func(_ context.Context, req InvokeRequest) (any, error) {
		return "ran:" + req.Target, nil
	}))
	resp, err := s.Invoke(context.Background(), InvokeRequest{Target: "build"})
	require.NoError(t, err)
	assert.Equal(t, InvokeResponse{Data: "ran:build"}, resp)
}

// A provider op runs the spell's Buzz source, so a spell built without one has none to run.
func TestSpellFuncSource(t *testing.T) {
	assert.Equal(t, "export fun enabled() {}", NewSpell("cache", WithFuncSource("export fun enabled() {}")).FuncSource())
	assert.Empty(t, NewSpell("go").FuncSource())
}

func TestSpellServiceTargets(t *testing.T) {
	s := NewSpell("node", WithTargets("build", "serve"), WithServiceTargets("serve"))
	assert.True(t, s.IsServiceTarget("serve"), "serve is a service op")
	assert.False(t, s.IsServiceTarget("build"), "build is a command op")
	assert.False(t, s.IsServiceTarget("missing"), "unknown target is not a service")

	// A spell with no service targets never reports one.
	assert.False(t, NewSpell("go", WithTargets("build")).IsServiceTarget("build"))

	// An empty WithServiceTargets is a no-op: it leaves the map nil.
	assert.False(t, NewSpell("go", WithServiceTargets()).IsServiceTarget("build"))
}

func TestCheckSuppliedEnvRefusesTwoSuppliersOfOneName(t *testing.T) {
	root := func(name string) *Spell {
		return NewSpell(name, WithSuppliedEnv(map[string]Command{"GOROOT": {Bin: name}}))
	}
	require.NoError(t, CheckSuppliedEnv([]*Spell{root("go"), NewSpell("rust"), root("go")}))
	assert.EqualError(t, CheckSuppliedEnv([]*Spell{root("go"), root("tinygo")}),
		`spells "go" and "tinygo" both supply GOROOT, bind only one`)
}

func TestIsRemoteImport(t *testing.T) {
	for path, want := range map[string]bool{
		"ghcr.io/egladman/magus/spells/go": true,
		"localhost:5000/team/spells/lint":  true,
		"127.0.0.1:5000/team/lint":         true,
		"spells/harness/cursor":            false,
		"magus/spell/go":                   false,
		"./hack/drift":                     false,
		"../shared/lint":                   false,
		"ghcr.io":                          false, // a host alone names no repository
		"ghcr.io/":                         false,
		"https://example.com/x":            false,
		"localhost:/x":                     false,
		"buzz:os":                          false,
	} {
		assert.Equal(t, want, IsRemoteImport(path), path)
	}
}

func TestIsRemoteImportTakesADotDirectoryAsLocal(t *testing.T) {
	assert.False(t, IsRemoteImport(".magus/workspaces/magus/spells/golang/golangci"))
}

func TestIsEmbeddedImport(t *testing.T) {
	assert.True(t, IsEmbeddedImport("magus/spell/go"))
	assert.False(t, IsEmbeddedImport("magus"))
	assert.False(t, IsEmbeddedImport("spells/go"))
	assert.False(t, IsEmbeddedImport("ghcr.io/egladman/magus/spells/go"))
}
