package workspace

import (
	"context"
	"testing"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type ForeignSourcesSuite struct{ suite.Suite }

func TestForeignSourcesSuite(t *testing.T) { suite.Run(t, new(ForeignSourcesSuite)) }

func (s *ForeignSourcesSuite) apply(path string, globs ...string) error {
	w := newRootedWorkspace("/repo",
		&types.Project{Path: "."}, &types.Project{Path: "docs"},
		&types.Project{Path: "libs/embed"}, &types.Project{Path: "proto"})
	r := NewWorkspaceRegistry()
	r.RegisterProject(path, WithSources(globs...))
	return r.Apply(w)
}

func (s *ForeignSourcesSuite) TestAGlobReachingIntoASiblingRefusesWithMGS1060() {
	err := s.apply("docs", "../proto/magus/**/*.proto")
	s.Require().ErrorIs(err, types.SourceGlobInAnotherProject)
	s.Contains(err.Error(), `reaches into project "proto"; name it in depends_on`)
}

func (s *ForeignSourcesSuite) TestAGlobReachingIntoTheRootsTreeRefusesWithMGS1060() {
	err := s.apply("docs", "../README.md")
	s.Require().ErrorIs(err, types.SourceGlobInAnotherProject)
	s.Contains(err.Error(), "read it with ctx.readsFiles")
}

func (s *ForeignSourcesSuite) TestAGlobNamingANestedProjectsTreeRefusesWithMGS1060() {
	err := s.apply(".", "libs/embed/testdata/*")
	s.Require().ErrorIs(err, types.SourceGlobInAnotherProject)
	s.Contains(err.Error(), `reaches into project "libs/embed"`)
}

func (s *ForeignSourcesSuite) TestABroadGlobOverTheProjectsOwnTreePasses() {
	s.NoError(s.apply(".", "**/*.go", "testdata/*"))
}

func (s *ForeignSourcesSuite) TestAGlobInsideTheProjectPasses() {
	s.NoError(s.apply("docs", "**/*.md", "src/**/*.ts"))
}

func TestNewWorkspaceRegistry(t *testing.T) {
	r := NewWorkspaceRegistry()
	require.NotNil(t, r)
}

// wiringWorkspace is a workspace value a test binds, comparable like the *magus.Magus a
// load binds.
type wiringWorkspace struct {
	types.WorkspaceReader
	name string
}

// unkeyableWorkspace holds a slice, so no sync.Map can key it.
type unkeyableWorkspace struct {
	types.WorkspaceReader
	ids []string
}

// Unknown wiring is an error, never an empty list, and a workspace whose magusfile wired
// nothing reads as wired-but-empty, distinct from it.
func TestWiredHarnessesTellsUnknownFromNone(t *testing.T) {
	unbound := &wiringWorkspace{name: "unbound"}
	_, err := WiredHarnesses(unbound)
	require.ErrorIs(t, err, errNoHarnessWiring)
	_, err = WiredHarnesses(nil)
	require.ErrorIs(t, err, errNoHarnessWiring)
	_, err = WiredHarnesses(unkeyableWorkspace{ids: []string{"x"}})
	require.ErrorIs(t, err, errNoHarnessWiring, "a value no load could have bound is unknown, not a panic")

	none := &wiringWorkspace{name: "none"}
	BindRegistry(none, NewWorkspaceRegistry())
	t.Cleanup(func() { UnbindRegistry(none) })
	ids, err := WiredHarnesses(none)
	require.NoError(t, err)
	assert.Equal(t, []string{}, ids, "wired, and empty")

	wired := &wiringWorkspace{name: "wired"}
	reg := NewWorkspaceRegistry()
	BindRegistry(wired, reg)
	reg.AddHarness("codex")
	reg.AddHarness("claude-code")
	ids, err = WiredHarnesses(wired)
	require.NoError(t, err)
	assert.Equal(t, []string{"codex", "claude-code"}, ids, "read live, in wiring order")

	UnbindRegistry(wired)
	_, err = WiredHarnesses(wired)
	require.ErrorIs(t, err, errNoHarnessWiring, "a closed workspace is unbound")
}

func TestContextWithRegistry_RoundTrip(t *testing.T) {
	r := NewWorkspaceRegistry()
	ctx := ContextWithRegistry(context.Background(), r)
	got := WorkspaceRegistryFromContext(ctx)
	assert.Same(t, r, got)
}

func TestWorkspaceRegistryFromContext_MissingReturnsNil(t *testing.T) {
	got := WorkspaceRegistryFromContext(context.Background())
	assert.Nil(t, got)
}

// A re-run of the same magusfile replaces the rule rather than stacking a second one.
func TestWorkspaceRegistry_SpawnRuleReplaces(t *testing.T) {
	r := NewWorkspaceRegistry()
	assert.Nil(t, r.SpawnRule())

	denying := func(reason string) SpawnRule {
		return func(context.Context, types.SpawnRequest, hint.Gate) (verdict.Verdict, error) {
			return verdict.Verdict{Decision: verdict.Deny, Reason: reason}, nil
		}
	}
	r.SetSpawnRule(denying("first"))
	r.SetSpawnRule(denying("second"))
	got, err := r.SpawnRule()(context.Background(), types.SpawnRequest{}, hint.Gate{})
	require.NoError(t, err)
	assert.Equal(t, verdict.Verdict{Decision: verdict.Deny, Reason: "second"}, got)
}

func TestWorkspaceRegistry_WriteRuleReplaces(t *testing.T) {
	r := NewWorkspaceRegistry()
	assert.Nil(t, r.WriteRule())

	denying := func(reason string) WriteRule {
		return func(context.Context, types.WriteRequest, hint.Gate) (verdict.Verdict, error) {
			return verdict.Verdict{Decision: verdict.Deny, Reason: reason}, nil
		}
	}
	r.SetWriteRule(denying("first"))
	r.SetWriteRule(denying("second"))
	got, err := r.WriteRule()(context.Background(), types.WriteRequest{}, hint.Gate{})
	require.NoError(t, err)
	assert.Equal(t, verdict.Verdict{Decision: verdict.Deny, Reason: "second"}, got)
}

func TestWorkspaceRegistry_StopRuleReplaces(t *testing.T) {
	r := NewWorkspaceRegistry()
	assert.Nil(t, r.StopRule())

	denying := func(reason string) StopRule {
		return func(context.Context, types.StopRequest, hint.Gate) (verdict.Verdict, error) {
			return verdict.Verdict{Decision: verdict.Deny, Reason: reason}, nil
		}
	}
	r.SetStopRule(denying("first"))
	r.SetStopRule(denying("second"))
	got, err := r.StopRule()(context.Background(), types.StopRequest{}, hint.Gate{})
	require.NoError(t, err)
	assert.Equal(t, verdict.Verdict{Decision: verdict.Deny, Reason: "second"}, got)
}

func TestWorkspaceRegistry_CommandRuleReplaces(t *testing.T) {
	r := NewWorkspaceRegistry()
	assert.Nil(t, r.CommandRule())

	denying := func(reason string) CommandRule {
		return func(context.Context, types.CommandRequest, hint.Gate) (verdict.Verdict, error) {
			return verdict.Verdict{Decision: verdict.Advise, Reason: reason}, nil
		}
	}
	r.SetCommandRule(denying("first"))
	r.SetCommandRule(denying("second"))
	got, err := r.CommandRule()(context.Background(), types.CommandRequest{}, hint.Gate{})
	require.NoError(t, err)
	assert.Equal(t, verdict.Verdict{Decision: verdict.Advise, Reason: "second"}, got)
}

func TestWorkspaceRegistry_RegisterProject_ProjectPaths(t *testing.T) {
	r := NewWorkspaceRegistry()
	r.RegisterProject("api")
	r.RegisterProject("web")
	r.RegisterProject("cmd/tool")

	assert.Equal(t, []string{"api", "cmd/tool", "web"}, r.ProjectPaths())
}

func TestWorkspaceRegistry_ProjectPaths_Empty(t *testing.T) {
	r := NewWorkspaceRegistry()
	assert.Empty(t, r.ProjectPaths())
}

func TestWorkspaceRegistry_RegisterProject_AccumulatesOptions(t *testing.T) {
	r := NewWorkspaceRegistry()
	r.RegisterProject("api", WithOutputs("dist/api"))
	r.RegisterProject("api", WithOutputs("dist/api-extra"))

	// Both registrations should be stored (two calls to RegisterProject same path).
	// We verify via ProjectPaths that "api" appears exactly once.
	assert.Equal(t, []string{"api"}, r.ProjectPaths())
}

// rootedWorkspace is a minimal WorkspaceRepository: Apply only reads Root, All,
// and Get, so the embedded interface stays nil and any other method would panic
// (a signal that Apply started calling more methods).
type rootedWorkspace struct {
	types.WorkspaceRepository
	root     string
	projects map[string]*types.Project
}

func newRootedWorkspace(root string, projects ...*types.Project) *rootedWorkspace {
	m := make(map[string]*types.Project, len(projects))
	for _, p := range projects {
		m[p.Path] = p
	}
	return &rootedWorkspace{root: root, projects: m}
}

func (f *rootedWorkspace) Root() string { return f.root }

func (f *rootedWorkspace) Get(path string) *types.Project { return f.projects[path] }

func (f *rootedWorkspace) All() []*types.Project {
	out := make([]*types.Project, 0, len(f.projects))
	for _, p := range f.projects {
		out = append(out, p)
	}
	return out
}

func TestApply_AppliesRegisteredOptions(t *testing.T) {
	p := &types.Project{Path: "api"}
	w := newRootedWorkspace("/repo", p)

	r := NewWorkspaceRegistry()
	r.RegisterProject("api", WithOutputs("dist/**"), WithName("API"))

	require.NoError(t, r.Apply(w))
	assert.Equal(t, &types.Project{Path: "api", Name: "API", Outputs: types.MustParseGlobs("dist/**")}, p)
}

func TestApply_UnknownProjectErrorsWithHint(t *testing.T) {
	w := newRootedWorkspace("/repo",
		&types.Project{Path: "api"},
		&types.Project{Path: "web"},
	)

	r := NewWorkspaceRegistry()
	r.RegisterProject("frontend", WithOutputs("dist/**"))

	err := r.Apply(w)
	require.Error(t, err)
	assert.ErrorIs(t, err, types.ErrUnknownProject)
	// The hint lists the known projects, sorted, so the caller sees the spelling.
	assert.Contains(t, err.Error(), "known projects: api, web")
	assert.Contains(t, err.Error(), "omit the path")
}

func TestApply_PropagatesOptionError(t *testing.T) {
	p := &types.Project{Path: "api"}
	w := newRootedWorkspace("/repo", p)

	r := NewWorkspaceRegistry()
	// An invalid watch-ignore regex makes the option return an error.
	r.RegisterProject("api", WithWatchIgnore(IgnoreRegex("(")))

	err := r.Apply(w)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "WithWatchIgnore")
}

func TestApply_ResolvesSpellsAndUnionsDeps(t *testing.T) {
	const spellName = "workspace_apply_test_spell"
	project.DefaultSpellRegistry().RegisterSpell(spells.NewSpell(
		spellName,
		spells.WithDependsOn(func(string) []string { return []string{"shared/lib"} }),
	))
	t.Cleanup(func() { project.DefaultSpellRegistry().UnregisterSpell(spellName) })

	p := &types.Project{Path: "api", Dir: "/repo/api", Spells: []string{spellName}, DependsOn: []string{"other"}}
	w := newRootedWorkspace("/repo", p)

	r := NewWorkspaceRegistry()
	r.RegisterProject("api") // no opts; spell resolution runs over all projects

	require.NoError(t, r.Apply(w))
	require.Len(t, p.ResolvedSpells, 1)
	assert.Equal(t, spellName, p.ResolvedSpells[0].Name())
	// Spell-declared deps are unioned in, sorted, and de-duplicated.
	assert.Equal(t, []string{"other", "shared/lib"}, p.DependsOn)
}

func TestApply_UnknownSpellErrorsAndLeavesResolvedNil(t *testing.T) {
	p := &types.Project{Path: "api", Spells: []string{"no_such_spell"}}
	w := newRootedWorkspace("/repo", p)

	r := NewWorkspaceRegistry()
	r.RegisterProject("api")

	err := r.Apply(w)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `spell "no_such_spell" not registered`)
	// Index-alignment invariant: a missing spell leaves the resolved view absent
	// rather than shorter than Spells.
	assert.Nil(t, p.ResolvedSpells)
}

func TestApply_TwoSpellsSupplyingOneVariableIsRefused(t *testing.T) {
	names := []string{"supplies_root_one", "supplies_root_two"}
	for _, name := range names {
		project.DefaultSpellRegistry().RegisterSpell(spells.NewSpell(name,
			spells.WithSuppliedEnv(map[string]spells.Command{"TOOL_ROOT": {Bin: "true"}})))
		t.Cleanup(func() { project.DefaultSpellRegistry().UnregisterSpell(name) })
	}
	r := NewWorkspaceRegistry()
	r.RegisterProject("api")

	err := r.Apply(newRootedWorkspace("/repo", &types.Project{Path: "api", Spells: names}))
	require.EqualError(t, err, `registering project "api": spells "supplies_root_one" and "supplies_root_two" both supply TOOL_ROOT, bind only one`)
}

func TestApply_EmptyRegistryIsNoop(t *testing.T) {
	p := &types.Project{Path: "api"}
	w := newRootedWorkspace("/repo", p)
	require.NoError(t, NewWorkspaceRegistry().Apply(w))
	assert.Empty(t, p.Outputs)
	assert.Nil(t, p.ResolvedSpells)
}

func TestRegistryProfile(t *testing.T) {
	r := NewWorkspaceRegistry()
	assert.Empty(t, r.Profile(), "nothing declared is unset, which the guard reads as light")
	r.SetProfile(types.GuardProfileStrict)
	assert.Equal(t, types.GuardProfileStrict, r.Profile())
}
