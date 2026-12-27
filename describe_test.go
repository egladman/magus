package magus

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/libs/testkit/register"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// TestDeriveCrossProjectDeps verifies that a ctx.needs on a root target folds
// the root into the depending project's DependsOn. MGS1061 refuses declaring
// that edge, so the fold is its only spelling.
func TestDeriveCrossProjectDeps(t *testing.T) {
	w := testkit.NewWorkspace(t)
	files := map[string]string{
		"magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n",
		"web/magusfile.buzz": `import "magus";
import "project/.." as workspace;
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.needs(workspace.build);
}
`,
	}
	w.WriteTree(files)

	ws, err := Inspect(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")
	graph, err := ws.TargetGraph(context.Background())
	require.NoError(t, err, "TargetGraph")
	var web *types.TargetGraphProject
	for i, p := range graph.Projects {
		if p.Path == "web" {
			web = &graph.Projects[i]
			break
		}
	}
	require.NotNil(t, web, "web project missing from graph")
	assert.Contains(t, web.DependsOn, ".",
		"web.DependsOn should contain \".\" (derived from the target-level external dep)")
}

type CrossNeedsSuite struct{ suite.Suite }

func TestCrossNeedsSuite(t *testing.T) { suite.Run(t, new(CrossNeedsSuite)) }

// inspect loads a workspace whose web project needs gopherbuzz's build, with
// webProject as web's magus\project options.
func (s *CrossNeedsSuite) inspect(webProject string) error {
	w := testkit.NewWorkspace(s.T())
	w.WriteTree(map[string]string{
		"gopherbuzz/magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n",
		"web/magusfile.buzz": fmt.Sprintf(`import "magus";
import "project/../gopherbuzz";
%s
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.needs(gopherbuzz.build);
}
`, webProject),
	})
	_, err := Inspect(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	return err
}

func (s *CrossNeedsSuite) TestANeedsWithNoDependsOnRefusesWithMGS1062() {
	err := s.inspect("")
	s.Require().ErrorIs(err, types.CrossNeedsUndeclared)
	s.Contains(err.Error(), `add "../gopherbuzz" to depends_on`)
}

func (s *CrossNeedsSuite) TestANeedsItsDependsOnNamesLoads() {
	s.NoError(s.inspect(`magus\project({"depends_on": ["../gopherbuzz"]});`))
}

// TestAnyProjectDeclaresCI verifies that ci detection extracts target nodes
// statically: `ci` appearing only in a comment or string must NOT count, while a
// real `export fun ci` must. This guards against the old raw-text regex scan, which
// false-positived on `ci` in non-declaration positions.
func TestAnyProjectDeclaresCI(t *testing.T) {
	t.Parallel()

	declares := func(t *testing.T, magusfile string) bool {
		t.Helper()
		w := testkit.NewWorkspace(t)
		w.Magusfile(magusfile)
		ws, err := Inspect(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
		require.NoError(t, err, "Inspect")
		has, scanErr := anyProjectDeclaresCI(ws.All())
		require.NoError(t, scanErr, "anyProjectDeclaresCI scan error")
		return has
	}

	t.Run("comment does not count", func(t *testing.T) {
		t.Parallel()
		src := "import \"magus\";\n// export fun ci composes the gate\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n"
		assert.False(t, declares(t, src), "ci in a comment must not count as declaring ci")
	})

	t.Run("real declaration counts", func(t *testing.T) {
		t.Parallel()
		src := "import \"magus\";\nexport fun ci(ctx: magus\\Context, args: [str]) > void {}\n"
		assert.True(t, declares(t, src), "export fun ci must count as declaring ci")
	})
}

// newWorkspaceCustom creates a single-project workspace at a temp dir and
// returns it after applying opts. The root project has an empty magusfile.buzz.
func newWorkspaceCustom(t *testing.T, opts ...Option) types.WorkspaceRepository { //nolint:ireturn // the workspace backing is chosen at runtime
	t.Helper()
	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	ws, err := Inspect(context.Background(), root, append(opts, WithSpawnRule(tier.Ceiling))...)
	require.NoError(t, err, "Inspect")
	return ws
}

func TestListSpells_ShapeAndOrder(t *testing.T) {
	// Not parallel: mutates global spell registry.
	name := register.Spell(t, "zzz-describe-spells-test", spells.WithTargets("build", "test"))

	out, err := ListSpells(context.Background())
	require.NoError(t, err, "ListSpells")

	require.NotEmpty(t, out, "ListSpells: expected at least the test spell")

	// Entries must be sorted by name.
	for i := 1; i < len(out); i++ {
		assert.LessOrEqualf(t, out[i-1].Name, out[i].Name,
			"ListSpells: Spells not sorted at [%d]=%q, [%d]=%q",
			i-1, out[i-1].Name, i, out[i].Name)
	}

	// The test spell must appear (zzz-* sorts last).
	require.NotEmpty(t, out)
	assert.Equal(t, name, out[len(out)-1].Name,
		"ListSpells: expected test spell as last entry (zzz-prefix sorts last)")
}

func TestListSpells_CarriesTheLanguageRecord(t *testing.T) {
	// Not parallel: mutates global spell registry.
	name := register.Spell(t, "zzz-describe-language-test",
		spells.WithLanguage("demo"),
		spells.WithLanguageExtensions([]string{".demo"}),
		spells.WithSyntax(&spells.Syntax{
			Comments: &spells.CommentSyntax{LineComments: []string{"//"}},
			Stubs:    &spells.StubSyntax{Kinds: []string{"Function"}, BodyStyle: spells.StubBodyBrace, Body: "{ todo }"},
		}),
	)

	inventory, err := ListSpells(context.Background())
	require.NoError(t, err)
	idx := slices.IndexFunc(inventory, func(s types.Spell) bool { return s.Name == name })
	require.GreaterOrEqual(t, idx, 0, "registered spell missing from inventory")

	// The shared encoder `describe spell -o json` prints through, which under jsonv2 keeps a
	// false that an omitempty tag names.
	raw, err := json.Marshal(inventory[idx])
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{
		"name": "%s", "buzz_import": "magus/spell/%s", "built_in": false,
		"opaque": false, "version_probe": false,
		"language": "demo", "extensions": [".demo"],
		"syntax": {
			"comments": {"line_comments": ["//"], "nested": false},
			"stubs": {"kinds": ["Function"], "body_style": "brace", "body": "{ todo }"}
		}
	}`, name, name), string(raw))
}

func TestSpellToolchainsDeriveFromResolvedCommands(t *testing.T) {
	got := spellToolchains(map[string][]string{
		"test":    {"go", "test", "./..."},
		"build":   {"go", "build", "./..."},
		"format":  {"gofmt", "-w", "."},
		"dynamic": nil,
		"broken":  {""},
	})
	assert.Equal(t, []types.SpellToolchain{
		{Command: "go", Operations: []string{"build", "test"}},
		{Command: "gofmt", Operations: []string{"format"}},
	}, got)
	assert.Nil(t, spellToolchains(nil), "no static operations means no toolchain inventory")
}

func TestListSpells_DescribesTypedSpell(t *testing.T) {
	// Not parallel: mutates the global spell registry.
	name := register.Spell(t, "zzz-spell-inventory-test",
		spells.Options{Sources: []string{"**/*.demo"}},
		spells.WithOutputs("out/**"),
		spells.WithTargets("build", "check", "dynamic"),
		spells.WithLanguage("demo"),
		spells.WithOpaque(),
		spells.WithTools(map[string]spells.Tool{"tool": {Probe: spells.Command{Bin: "tool", Args: []string{"--version"}}}}),
		spells.WithVersionProber(func(context.Context, spells.Command, string) (string, error) { return "v1", nil }),
		spells.WithTargetDocs(map[string]string{"build": "Build the demo."}),
		spells.Options{Operations: map[string]spells.Op{
			"build": {Command: spells.Command{Bin: "democ", Args: []string{"build"}}},
			"check": {Command: spells.Command{Bin: "democ", Args: []string{"check"}}},
		}},
	)

	inventory, err := ListSpells(context.Background())
	require.NoError(t, err, "ListSpells")

	var got *types.Spell
	for i := range inventory {
		if inventory[i].Name == name {
			got = &inventory[i]
			break
		}
	}
	require.NotNil(t, got, "registered spell missing from inventory")
	// The dynamic operation must not pretend to have a static argv, and the language record's file
	// extensions and syntax are not something this test sets.
	assert.Equal(t, types.Spell{
		Name:         name,
		BuzzImport:   "magus/spell/" + name,
		Sources:      []string{"**/*.demo"},
		Outputs:      []string{"out/**"},
		Targets:      []string{"build", "check", "dynamic"},
		Opaque:       true,
		Language:     "demo",
		Extensions:   got.Extensions,
		Syntax:       got.Syntax,
		VersionProbe: true,
		TargetDocs:   map[string]string{"build": "Build the demo."},
		OpCommands:   map[string][]string{"build": {"democ", "build"}, "check": {"democ", "check"}},
		Toolchains:   []types.SpellToolchain{{Command: "democ", Operations: []string{"build", "check"}}},
	}, *got)
}

type OpCommandsSuite struct{ suite.Suite }

func TestOpCommandsSuite(t *testing.T) { suite.Run(t, new(OpCommandsSuite)) }

func (s *OpCommandsSuite) TestAnOpWithNoBinaryContributesNoEntry() {
	// Not parallel: mutates the global spell registry.
	name := register.Spell(s.T(), "zzz-describe-nobin-test",
		spells.WithTargets("build", "blank"),
		spells.Options{Operations: map[string]spells.Op{
			"build": {Command: spells.Command{Bin: "democ", Args: []string{"build"}}},
			"blank": {Command: spells.Command{Args: []string{"build"}}},
		}},
	)

	inventory, err := ListSpells(context.Background())
	s.Require().NoError(err)
	idx := slices.IndexFunc(inventory, func(sp types.Spell) bool { return sp.Name == name })
	s.Require().GreaterOrEqual(idx, 0)
	s.Equal(map[string][]string{"build": {"democ", "build"}}, inventory[idx].OpCommands)
}

func TestListTargets_CanonicalCIFirst(t *testing.T) {
	// Not parallel: mutates global spell registry.
	spellName := register.Spell(t, "zzz-targets-spell", spells.WithTargets("zzz-target-a", "zzz-target-b"))

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	ws := newWorkspaceCustom(t, WithWorkspaceRegistry(reg))

	out, err := ws.ListTargets(context.Background())
	require.NoError(t, err, "ListTargets")

	require.NotEmpty(t, out, "ListTargets: no targets")
	assert.Equal(t, types.TargetEntry{Name: "ci", Kind: "canonical", Spells: out[0].Spells, Projects: out[0].Projects},
		out[0], "ListTargets: ci leads, as the canonical target")

	byName := make(map[string]types.TargetEntry, len(out))
	for _, e := range out {
		byName[e.Name] = e
	}
	for _, target := range []string{"zzz-target-a", "zzz-target-b"} {
		e, ok := byName[target]
		require.Truef(t, ok, "ListTargets: expected spell target %q in output", target)
		assert.Equalf(t, "spell", e.Kind, "ListTargets: %q.Kind", target)
		assert.Containsf(t, e.Spells, spellName, "ListTargets: %q.Spells", target)
	}
}

func TestEvaluateTarget_Charms(t *testing.T) {
	spellName := register.Spell(t, "zzz-charm-spell",
		spells.WithTargets("lint"),
		spells.WithTargetCharms(map[string][]string{"lint": {"write", "debug"}}),
	)

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	ws := newWorkspaceCustom(t, WithWorkspaceRegistry(reg))

	out, err := ws.EvaluateTarget(context.Background(), types.Target{Name: "lint"})
	require.NoError(t, err, "EvaluateTarget")
	var got []string
	for _, e := range out {
		if e.Target == "lint" {
			got = e.Charms
		}
	}
	assert.Equal(t, []string{"debug", "write"}, got, "EvaluateTarget(lint).Charms (sorted union across spells)")
}

func TestListCharms_InverseIndex(t *testing.T) {
	// Not parallel: mutates global spell registry.
	spellName := register.Spell(t, "zzz-describe-charms-spell",
		spells.WithTargets("lint"),
		spells.WithTargetCharms(map[string][]string{"lint": {"write", "debug"}}),
	)

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	ws := newWorkspaceCustom(t, WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(config.Config{DefaultCharms: []string{"write"}}))

	charms, err := ws.ListCharms(context.Background())
	require.NoError(t, err, "ListCharms")

	byName := make(map[string]types.CharmEntry, len(charms))
	for _, c := range charms {
		byName[c.Name] = c
	}

	// Reserved built-ins always appear, documented, even where nothing declares them.
	for _, name := range types.ReservedCharms() {
		e, ok := byName[name]
		require.Truef(t, ok, "ListCharms: reserved charm %q missing", name)
		assert.Truef(t, e.Builtin, "ListCharms: %q.Builtin", name)
		assert.NotEmptyf(t, e.Doc, "ListCharms: %q.Doc", name)
	}

	// A spell-declared charm is indexed back to the target that declares it.
	for _, name := range []string{"write", "debug"} {
		e, ok := byName[name]
		require.Truef(t, ok, "ListCharms: declared charm %q missing", name)
		assert.Falsef(t, e.Builtin, "ListCharms: %q.Builtin should be false", name)
		require.Lenf(t, e.Declarations, 1, "ListCharms: %q declarations", name)
		d := e.Declarations[0]
		assert.Equal(t, types.CharmDeclaration{
			Project: ".", Target: "lint", Spell: spellName,
			Before: d.Before, After: d.After, // the argv the charm patches, which this spell does not declare
		}, d, "declaration")
	}

	// The workspace default is flagged; a non-default charm is not.
	assert.True(t, byName["write"].Default, "ListCharms: write should be marked default")
	assert.False(t, byName["debug"].Default, "ListCharms: debug should not be default")

	// Entries are sorted by name.
	for i := 1; i < len(charms); i++ {
		assert.LessOrEqualf(t, charms[i-1].Name, charms[i].Name,
			"ListCharms: not sorted at [%d]=%q,[%d]=%q", i-1, charms[i-1].Name, i, charms[i].Name)
	}
}

// TestListTargets_CustomTargets: a target a Go program names with WithTarget is one it
// declares, so validateTargetPolicies accepts it with no op behind it and ListTargets
// lists it as custom. A magusfile's policy table naming an unknown target is still a
// load error: see TestInspect_TargetPolicyNamingUnknownTarget in
// cmd/magus/project_options_test.go.
func TestListTargets_CustomTargets(t *testing.T) {
	t.Parallel()
	const customTarget = "zzz-custom-target"
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithTarget(customTarget))
	ws := newWorkspaceCustom(t, WithWorkspaceRegistry(reg))

	out, err := ws.ListTargets(context.Background())
	require.NoError(t, err, "ListTargets")

	byName := make(map[string]types.TargetEntry, len(out))
	for _, e := range out {
		byName[e.Name] = e
	}
	e, ok := byName[customTarget]
	require.Truef(t, ok, "ListTargets: custom target %q not found in output", customTarget)
	assert.Equal(t, "custom", e.Kind, "ListTargets: Kind")
	assert.Contains(t, e.Projects, ".", "ListTargets: Projects")
}

func TestListProjects_Inventory(t *testing.T) {
	t.Parallel()
	ws := newWorkspace(t)
	out, err := ws.ListProjects(context.Background())
	require.NoError(t, err, "ListProjects")

	assert.NotEmpty(t, out.Definition, "ListProjects: Definition is empty")
	wantPaths := []string{".", "api", "extensions/drape", "extensions/lattice", "web/studio"}
	assert.Equal(t, types.ProjectsOutput{
		Definition: out.Definition,
		Workspace:  ws.Root(),
		Count:      len(wantPaths),
		Projects:   out.Projects, // each wanted path is checked below
	}, out, "ListProjects: Count and Workspace")
	byPath := make(map[string]types.ProjectEntry, len(out.Projects))
	for _, e := range out.Projects {
		byPath[e.Path] = e
	}
	for _, p := range wantPaths {
		_, ok := byPath[p]
		assert.Truef(t, ok, "ListProjects: project %q missing from output", p)
	}
}

// TestListProjects_Manifests covers projectManifests, the resolution behind
// ProjectEntry.Manifests: a spell's declared candidates (spells.Spell.Manifests)
// are filtered down to the ones that exist in the project's directory, in
// declared order (so the first-existing-file-wins rule holds even when an
// earlier-declared candidate is absent), and a project whose spell's candidates
// are all absent reports no manifest at all.
func TestListProjects_Manifests(t *testing.T) {
	// Not parallel: mutates the global spell registry.
	hasSpell := register.Spell(t, "zzz-manifest-has", spells.WithManifests(
		spells.Manifest{Value: "pyproject.toml"},
		spells.Manifest{Value: "setup.py"},
		spells.Manifest{Value: "setup.cfg"}))
	noneSpell := register.Spell(t, "zzz-manifest-none", spells.WithManifests(spells.Manifest{Value: "Cargo.toml"}))

	w := testkit.NewWorkspace(t)
	root := w.Root()
	for _, rel := range []string{"magusfile.buzz", "has/magusfile.buzz", "none/magusfile.buzz"} {
		w.Write(rel, "")
	}
	// "has" carries setup.py, NOT pyproject.toml (the first-declared candidate).
	// Manifests must report the first EXISTING candidate, not the first declared one.
	w.Write("has/setup.py", "")

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".")
	reg.RegisterProject("has", WithSpell(hasSpell))
	reg.RegisterProject("none", WithSpell(noneSpell))
	ws, err := Inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")

	out, err := ws.ListProjects(context.Background())
	require.NoError(t, err, "ListProjects")
	byPath := make(map[string]types.ProjectEntry, len(out.Projects))
	for _, e := range out.Projects {
		byPath[e.Path] = e
	}
	assert.Equal(t, []string{"setup.py"}, byPath["has"].Manifests, `ListProjects: "has".Manifests`)
	assert.Empty(t, byPath["none"].Manifests, `ListProjects: "none".Manifests`)
}

// TestListProjects_LockfilesHoistedToWorkspaceRoot covers projectLockfiles, and it is
// deliberately built around the layout a sibling-only lookup gets WRONG.
//
// "member" holds a package.json and no lockfile; the pnpm-lock.yaml serving it sits at
// the workspace root, which is how pnpm, npm, yarn and cargo workspaces are laid out.
// An implementation that looked only in the project directory would report nothing here
// and still pass every other test in this file, because magus's own repo happens to keep
// a lockfile beside every package.json, so this fixture, not that one, is what pins the
// walk.
//
// "solo" is the flat case, and it is here to prove the walk stops at the nearest hit
// rather than running to the root: it has its own yarn.lock, which must win over the
// root's pnpm-lock.yaml even though pnpm-lock.yaml is the earlier-declared candidate.
func TestListProjects_LockfilesHoistedToWorkspaceRoot(t *testing.T) {
	// Not parallel: mutates the global spell registry.
	nodeSpell := register.Spell(t, "zzz-lock-node", spells.WithManifests(
		spells.Manifest{Value: "package.json", LockCandidates: []string{"pnpm-lock.yaml", "yarn.lock"}}))

	w := testkit.NewWorkspace(t)
	root := w.Root()
	for _, rel := range []string{
		"magusfile.buzz", "pnpm-lock.yaml",
		"apps/member/magusfile.buzz", "apps/member/package.json",
		"solo/magusfile.buzz", "solo/package.json", "solo/yarn.lock",
	} {
		w.Write(rel, "")
	}

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".")
	reg.RegisterProject("apps/member", WithSpell(nodeSpell))
	reg.RegisterProject("solo", WithSpell(nodeSpell))
	ws, err := Inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")

	out, err := ws.ListProjects(context.Background())
	require.NoError(t, err, "ListProjects")
	byPath := make(map[string]types.ProjectEntry, len(out.Projects))
	for _, e := range out.Projects {
		byPath[e.Path] = e
	}

	// The manifest is still the bare name beside the project, and a hoisted lockfile must be found
	// by walking up, and reported workspace-relative.
	member := byPath["apps/member"]
	assert.Equal(t, types.ProjectEntry{
		Path:      "apps/member",
		Name:      member.Name,
		Origin:    member.Origin,
		Dir:       member.Dir,
		Spell:     member.Spell,
		Spells:    member.Spells,
		Sources:   member.Sources,
		Outputs:   member.Outputs,
		DependsOn: member.DependsOn,
		Manifests: []string{"package.json"},
		Lockfiles: []string{"pnpm-lock.yaml"},
	}, member)
	assert.Equal(t, []string{"solo/yarn.lock"}, byPath["solo"].Lockfiles,
		"the nearest lockfile wins over a root one, whatever the candidate order says")
}

// TestListProjects_LockfilesAbsent pins the empty cases apart from each other: a spell
// declaring no lock candidate at all, and one declaring candidates none of which exist.
// Both report nothing, and neither may report the root's lockfile: a project whose
// ecosystem does not lock must not inherit a lockfile from a neighbour it shares no
// package manager with.
func TestListProjects_LockfilesAbsent(t *testing.T) {
	// Not parallel: mutates the global spell registry.
	noLocks := register.Spell(t, "zzz-lock-none",
		spells.WithManifests(spells.Manifest{Value: "setup.py"}))
	missingLocks := register.Spell(t, "zzz-lock-missing", spells.WithManifests(
		spells.Manifest{Value: "Cargo.toml", LockCandidates: []string{"Cargo.lock"}}))

	w := testkit.NewWorkspace(t)
	root := w.Root()
	for _, rel := range []string{
		"magusfile.buzz", "pnpm-lock.yaml",
		"py/magusfile.buzz", "py/setup.py",
		"rs/magusfile.buzz", "rs/Cargo.toml",
	} {
		w.Write(rel, "")
	}

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".")
	reg.RegisterProject("py", WithSpell(noLocks))
	reg.RegisterProject("rs", WithSpell(missingLocks))
	ws, err := Inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")

	out, err := ws.ListProjects(context.Background())
	require.NoError(t, err, "ListProjects")
	byPath := make(map[string]types.ProjectEntry, len(out.Projects))
	for _, e := range out.Projects {
		byPath[e.Path] = e
	}
	assert.Empty(t, byPath["py"].Lockfiles, "a manifest declaring no lock candidate resolves none")
	assert.Empty(t, byPath["rs"].Lockfiles, "an unwritten Cargo.lock must not fall through to the root's pnpm-lock.yaml")
}

func TestEvaluateTarget_FanOut(t *testing.T) {
	t.Parallel()
	// A bare target ":build" should fan out to every project.
	ws := newWorkspace(t)
	out, err := ws.EvaluateTarget(context.Background(), types.Target{Name: "build"})
	require.NoError(t, err, "EvaluateTarget")
	wantProjects := []string{".", "api", "extensions/drape", "extensions/lattice", "web/studio"}
	assert.Len(t, out, len(wantProjects), "EvaluateTarget: one entry per project")
	byProject := make(map[string]types.EvaluatedTarget, len(out))
	for _, e := range out {
		byProject[e.Project] = e
	}
	for _, p := range wantProjects {
		e, ok := byProject[p]
		require.Truef(t, ok, "EvaluateTarget: project %q missing from output", p)
		assert.Equalf(t, "build", e.Target, "EvaluateTarget: project %q target", p)
		assert.NotEmptyf(t, e.Dir, "EvaluateTarget: project %q Dir is empty", p)
	}
}

func TestEvaluateTarget_SingleProject(t *testing.T) {
	t.Parallel()
	ws := newWorkspace(t)
	out, err := ws.EvaluateTarget(context.Background(), types.Target{Path: "api", Name: "test"})
	require.NoError(t, err, "EvaluateTarget")
	require.Len(t, out, 1, "EvaluateTarget: one entry")
	e := out[0]
	assert.Equal(t, types.EvaluatedTarget{
		Project: "api", Target: "test",
		// What the target resolves to is the fixture's own: only the project and target are the request's.
		Dir: e.Dir, Sources: e.Sources, Outputs: e.Outputs, Chain: e.Chain, BeforeKey: e.BeforeKey,
		DependsOn: e.DependsOn, Charms: e.Charms, Spells: e.Spells, Policy: e.Policy,
	}, e, "EvaluateTarget: Project and Target")
}

func TestEvaluateTarget_UnknownProject(t *testing.T) {
	t.Parallel()
	ws := newWorkspace(t)
	_, err := ws.EvaluateTarget(context.Background(), types.Target{Path: "does-not-exist", Name: "build"})
	assert.Error(t, err, "EvaluateTarget: expected error for unknown project")
}

func TestEvaluateTarget_WithSpellAndPolicy(t *testing.T) {
	// Not parallel: mutates global spell registry.
	spellName := register.Spell(t, "zzz-dt-spell",
		spells.WithTargets("my-target"),
		spells.Options{Sources: []string{"**/*.zzz"}},
	)

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(
		".",
		WithSpell(spellName),
		WithTarget("my-target", RetryOnVolatile("a fixture that races its own teardown")),
	)
	ws := newWorkspaceCustom(t, WithWorkspaceRegistry(reg))

	out, err := ws.EvaluateTarget(context.Background(), types.Target{Name: "my-target"})
	require.NoError(t, err, "EvaluateTarget")
	require.NotEmpty(t, out, "EvaluateTarget: no entries")
	e := out[0]

	// Spell entry must be present.
	require.NotEmpty(t, e.Spells, "EvaluateTarget: Spells is empty, expected at least one entry")
	assert.Equal(t, spellName, e.Spells[0].Name, "EvaluateTarget: Spells[0].Name")

	// Policy must be present with the volatility-retry flag set.
	require.NotNil(t, e.Policy, "EvaluateTarget: Policy is nil, want TrackVolatile=true")
	assert.True(t, e.Policy.RetryOnVolatile, "EvaluateTarget: Policy.RetryOnVolatile = false, want true")
}

func TestEvaluateProjects_Shape(t *testing.T) {
	t.Parallel()
	ws := newWorkspace(t)
	out, err := ws.EvaluateProjects(context.Background())
	require.NoError(t, err, "EvaluateProjects")

	assert.NotEmpty(t, out.Definition, "EvaluateProjects: Definition is empty")
	wantPaths := []string{".", "api", "extensions/drape", "extensions/lattice", "web/studio"}
	assert.Equal(t, types.EvaluatedProjectsOutput{
		Definition: out.Definition,
		Workspace:  ws.Root(),
		Count:      len(wantPaths),
		Projects:   out.Projects, // each wanted path is checked below
	}, out, "EvaluateProjects: Count and Workspace")
	byPath := make(map[string]types.EvaluatedProject, len(out.Projects))
	for _, e := range out.Projects {
		byPath[e.Path] = e
	}
	for _, p := range wantPaths {
		_, ok := byPath[p]
		assert.Truef(t, ok, "EvaluateProjects: project %q missing from output", p)
	}
}

func TestEvaluateProjects_WorkspaceRootedSources(t *testing.T) {
	// Not parallel: mutates global spell registry.
	spellName := register.Spell(t, "zzz-ep-spell", spells.Options{Sources: []string{"**/*.ep"}})

	// Build workspace with root + api project.
	w := testkit.NewWorkspace(t)
	root := w.Root()
	for _, rel := range []string{"magusfile.buzz", "api/magusfile.buzz"} {
		w.Write(rel, "")
	}

	reg := NewWorkspaceRegistry()
	reg.RegisterProject("api", WithSpell(spellName))
	ws, err := Inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")

	out, err := ws.EvaluateProjects(context.Background())
	require.NoError(t, err, "EvaluateProjects")

	var apiEntry *types.EvaluatedProject
	for i := range out.Projects {
		if out.Projects[i].Path == "api" {
			apiEntry = &out.Projects[i]
			break
		}
	}
	require.NotNil(t, apiEntry, "EvaluateProjects: \"api\" project missing from output")

	// Sources must be workspace-rooted ("api/**/*.ep"), not project-relative.
	assert.NotContains(t, apiEntry.Sources, "**/*.ep",
		"EvaluateProjects: Sources contains project-relative glob, want workspace-rooted \"api/**/*.ep\"")
	assert.Contains(t, apiEntry.Sources, "api/**/*.ep",
		"EvaluateProjects: expected \"api/**/*.ep\" in Sources")
}

func TestWorkspace_SingleWorkspace(t *testing.T) {
	t.Parallel()
	ws := newWorkspace(t)
	cfg := types.WorkspaceConfig{CacheDir: "/tmp/cache-test", Concurrency: 4}
	entry, err := ws.Workspace(context.Background(), cfg)
	require.NoError(t, err, "Workspace")

	assert.Equal(t, ws.Root(), entry.Root, "Root")
	assert.Equal(t, cfg.CacheDir, entry.CacheDir, "CacheDir")
	assert.Equal(t, cfg.Concurrency, entry.Concurrency, "Concurrency")
	assert.NotZero(t, entry.ProjectCount, "ProjectCount = 0, want > 0")
}

// TestClassifyFiles_Classification covers the roles end to end: a declared
// output, a declared source, an unclaimed path, and nested-project ownership.
// Globs come from registered spells, the same channel real projects declare
// them through.
func TestClassifyFiles_Classification(t *testing.T) {
	// Not parallel: mutates the global spell registry.
	rootSpell := register.Spell(t, "zzz-df-root", spells.Options{Sources: []string{"docs/**/*.md"}}, spells.WithOutputs("GEN.md", "gen/**"))
	webSpell := register.Spell(t, "zzz-df-web", spells.Options{Sources: []string{"**/*.ts"}}, spells.WithOutputs("dist/**"))

	w := testkit.NewWorkspace(t)
	root := w.Root()
	for _, rel := range []string{"magusfile.buzz", "web/magusfile.buzz", "docs/guide.md", "web/app.ts"} {
		w.Write(rel, "")
	}
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(rootSpell))
	reg.RegisterProject("web", WithSpell(webSpell))
	ws, err := Inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")

	out, err := ws.ClassifyFiles(context.Background(), []string{"GEN.md", "docs/guide.md", "web/dist/app.js", "web/app.ts", "scratch.tmp", "./web/magusfile.buzz", ".gitattributes"})
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, out, 7)
	byPath := map[string]types.FileEntry{}
	for _, f := range out {
		byPath[f.Path] = f
	}

	// The claims, the hint's wording and the rest of an entry's facts are the classifier's own;
	// each entry below states the path, owner, role and the projects that claim it.
	entry := func(path, project, role string, outputOf, sourceOf []string) types.FileEntry {
		got := byPath[path]
		return types.FileEntry{
			Path: path, Project: project, Role: role, OutputOf: outputOf, SourceOf: sourceOf,
			Claims: got.Claims, DependsOn: got.DependsOn, Focus: got.Focus, Hint: got.Hint, Exists: got.Exists,
		}
	}

	gen := byPath["GEN.md"]
	assert.Equal(t, entry("GEN.md", ".", "output", []string{"."}, nil), gen)
	assert.Contains(t, gen.Hint, "generated")

	assert.Equal(t, entry("docs/guide.md", ".", "source", nil, []string{"."}), byPath["docs/guide.md"])

	// Nested project claims ownership and the output role.
	assert.Equal(t, entry("web/dist/app.js", "web", "output", []string{"web"}, nil), byPath["web/dist/app.js"])

	assert.Equal(t, entry("web/app.ts", "web", "source", nil, []string{"web"}), byPath["web/app.ts"])

	unclaimed := byPath["scratch.tmp"]
	assert.Equal(t, entry("scratch.tmp", ".", "unclaimed", nil, nil), unclaimed)
	assert.Contains(t, unclaimed.Hint, "no project declares")

	// magus maintains .gitattributes outside every target's globs, so it matches no
	// declared glob and would otherwise land in unclaimed beside scratch.tmp, with a
	// hint telling you to consider ignoring a file magus wrote and needs tracked. It is
	// not a declared output and it keys nothing.
	maintained := byPath[".gitattributes"]
	assert.Equal(t, entry(".gitattributes", ".", "maintained", nil, nil), maintained)
	assert.Contains(t, maintained.Hint, "expects it committed")
	assert.NotContains(t, maintained.Hint, "ignore rules",
		"the unclaimed hint's ignore-rules advice must not reach a file magus maintains")

	// A ./ prefix normalizes away; magusfiles always count as sources.
	assert.Equal(t, "source", byPath["web/magusfile.buzz"].Role)
}

// classifyExistsWorkspace builds a one-project workspace declaring **/*.go, with
// present.go on disk and absent.go deliberately not. The three tests below all need
// the same fixture and each asks a different question of it.
func classifyExistsWorkspace(t *testing.T) (types.WorkspaceRepository, string) { //nolint:ireturn // the workspace backing is chosen at runtime
	t.Helper()
	// Not parallel: mutates the global spell registry.
	spellName := register.Spell(t, "zzz-df-exists", spells.Options{Sources: []string{"**/*.go"}})

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	w.Write("cmd/present.go", "package cmd\n")

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	ws, err := Inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")
	// ws.Root(), not root: on macOS t.TempDir() hands back a /var path that Inspect
	// resolves to /private/var, and an absolute spelling has to be built from the root
	// the classifier compares against or it names a different tree.
	return ws, ws.Root()
}

// TestClassifyFiles_Exists pins the one fact that separates a real path from an
// invented one. Classification is glob matching, so a path that does not exist is
// still legitimately classified ("where would this file land" is the question),
// and every other field is IDENTICAL between the two entries below. Exists is the
// only thing that can tell them apart, which is why it is reported rather than
// turned into an error.
func TestClassifyFiles_Exists(t *testing.T) {
	ws, _ := classifyExistsWorkspace(t)

	out, err := ws.ClassifyFiles(context.Background(), []string{"cmd/present.go", "cmd/absent.go"})
	require.NoError(t, err, "ClassifyFiles")

	const hint = "declared source: edits invalidate the owning project's cache keys and pull it into the affected set"
	const absentHint = "absent: this path is not on disk and only wildcard globs match it, no declaration names it, so it is no source; check the spelling and the directory (a real file of that name may sit elsewhere), or declare it exactly"
	claims := []types.FileClaim{{Project: ".", Role: "source", Glob: "**/*.go"}}
	assert.Equal(t, []types.FileEntry{
		{Path: "cmd/present.go", Project: ".", Role: "source", SourceOf: []string{"."}, Claims: claims, Hint: hint, Exists: true},
		{Path: "cmd/absent.go", Project: ".", Role: "unclaimed", Claims: claims, Hint: absentHint, Exists: false},
	}, out)
}

// TestClassifyFiles_OutsideWorkspace pins that a path resolving into some OTHER tree
// gets no classification at all. Every glob here is rooted at this workspace and
// "**/*.go" matches an absolute path just as happily as a relative one, so the
// classification loop had reported a fabricated path as owned by "." and declared a
// Go source: confidently, and byte-identically to a real file beside it.
func TestClassifyFiles_OutsideWorkspace(t *testing.T) {
	ws, root := classifyExistsWorkspace(t)

	elsewhere := filepath.Join(t.TempDir(), "elsewhere.go")
	require.NoError(t, os.WriteFile(elsewhere, []byte("package elsewhere\n"), 0o644))
	invented := filepath.Join(string(filepath.Separator), "no", "such", "tree", "invented.go")

	out, err := ws.ClassifyFiles(context.Background(), []string{elsewhere, invented})
	require.NoError(t, err, "ClassifyFiles")

	hint := fmt.Sprintf("resolves outside this workspace (%s): no project here can declare it, so none of magus's answers about this workspace apply to it", root)
	assert.Equal(t, []types.FileEntry{
		// Exists still answered: a real file from another checkout is a different
		// mistake from a path that is nowhere, and the caller can tell which.
		{Path: filepath.ToSlash(elsewhere), Role: "unclaimed", Hint: hint, Exists: true},
		{Path: filepath.ToSlash(invented), Role: "unclaimed", Hint: hint, Exists: false},
	}, out)
}

// TestClassifyFiles_PathShapesAgree pins that describe reads a path shape the way
// `query` and `where` do, by going through the same file.NormalizeWorkspacePath.
// describe had its own partial normalizer, so a Windows-side agent's backslashes and
// an absolute path copied out of a DIFFERENT checkout were read as literal filenames.
func TestClassifyFiles_PathShapesAgree(t *testing.T) {
	ws, root := classifyExistsWorkspace(t)

	spellings := []string{
		"cmd/present.go",
		"./cmd/present.go",
		`cmd\present.go`,
		filepath.Join(root, "cmd", "present.go"),
	}
	out, err := ws.ClassifyFiles(context.Background(), spellings)
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, out, len(spellings))

	for i, spelling := range spellings[1:] {
		assert.Equalf(t, out[0], out[i+1], "%q must classify as %q does", spelling, spellings[0])
	}
}

// TestClassifyFiles_DeclaredBeatsMaintained pins the precedence. maintained refines
// the UNCLAIMED default; it must never mask a project's declaration, or a workspace
// that legitimately declares one of these paths would stop being told it is keyed.
func TestClassifyFiles_DeclaredBeatsMaintained(t *testing.T) {
	// Not parallel: mutates the global spell registry.
	spellName := register.Spell(t, "zzz-df-attrs", spells.Options{Sources: []string{".gitattributes"}})

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	ws, err := Inspect(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")

	out, err := ws.ClassifyFiles(context.Background(), []string{".gitattributes"})
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, out, 1)
	assert.Equal(t, types.FileEntry{
		Path: ".gitattributes", Project: ".", Role: "source", SourceOf: []string{"."},
		Claims: out[0].Claims, DependsOn: out[0].DependsOn, Focus: out[0].Focus, Hint: out[0].Hint, Exists: out[0].Exists,
	}, out[0])
}

// TestClassifyFiles_DeclaredGitattributesByChange pins the other half of the precedence:
// a project that declares .gitattributes still sees a hand edit as a source change, but a
// change confined to the section magus writes is magus's own, so it reads as maintained.
func TestClassifyFiles_DeclaredGitattributesByChange(t *testing.T) {
	// Not parallel: mutates the global spell registry.
	spellName := register.Spell(t, "zzz-df-attrs-change", spells.Options{Sources: []string{".gitattributes"}})

	const user = "*.png binary\n"
	section := func(body string) string {
		return fmt.Sprintf(`# BEGIN magus-generated - do not edit this section manually
%s# END magus-generated
`, body)
	}
	committed := fmt.Sprintf(`%s
%s`, user, section("a.go merge=magus\n"))

	tests := []struct {
		name    string
		working string
		want    string
	}{
		{name: "unchanged", working: committed, want: "source"},
		{name: "section rewritten", working: fmt.Sprintf(`%s
%s`, user, section("a.go merge=magus\nb.go merge=magus\n")), want: "maintained"},
		{name: "hand edit outside the section", working: fmt.Sprintf(`%s*.jpg binary

%s`, user, section("a.go merge=magus\n")), want: "source"},
		{name: "hand edit and section rewritten", working: "*.jpg binary\n\n" + section("b.go merge=magus\n"), want: "source"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := testkit.NewRepository(t, map[string]string{".gitattributes": committed, "magusfile.buzz": ""})
			repo.Write(".gitattributes", tt.working)

			reg := NewWorkspaceRegistry()
			reg.RegisterProject(".", WithSpell(spellName))
			ws, err := Inspect(context.Background(), repo.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
			require.NoError(t, err, "Inspect")

			out, err := ws.ClassifyFiles(context.Background(), []string{".gitattributes"})
			require.NoError(t, err, "ClassifyFiles")
			require.Len(t, out, 1)
			assert.Equal(t, tt.want, out[0].Role)
		})
	}
}

// TestInspectorMethods_HonorCancelledContext pins that a context cancelled BEFORE
// an Inspector method's outer walk begins is REPORTED, not silently swallowed: the
// method returns a non-nil error satisfying errors.Is(err, context.Canceled)
// together with the zero value of its result type. A truncated-but-returned result
// (e.g. Count: 3 out of 50 projects) is indistinguishable from a genuinely small
// workspace, which is the exact bug describeCancelled exists to prevent, so the
// cancelled case here asserts BOTH halves: the error, and that nothing rides along
// with it. Table-driven over all nine methods.
//
// ListCharms and ListTargets build one unconditional entry (the reserved
// charms; the canonical "ci" target) before their per-project walk starts, so their
// cases use a dedicated spell+target fixture: the live control proves the per-project
// walk actually ran (the fixture's charm/target is present), which the cancelled case
// then proves never happens (the whole result, baseline included, is the zero value).
//
// Each case also runs the same call against a live context as a positive control:
// without it, a method broken to unconditionally error would pass the cancelled case
// for the wrong reason.
func TestInspectorMethods_HonorCancelledContext(t *testing.T) {
	// Not parallel: mutates the global spell registry.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	liveCtx := context.Background()

	ws := newWorkspace(t)

	// ListCharms/ListTargets need a project that actually USES a declared
	// spell, or their per-project walk contributes nothing even when it runs to
	// completion, making the live case pass by coincidence rather than because the
	// walk executed.
	const customTarget = "zzz-ctx-cancel-target"
	const customCharm = "zzz-ctx-cancel-charm"
	spellName := register.Spell(t, "zzz-ctx-cancel-spell",
		spells.WithTargets(customTarget),
		spells.WithTargetCharms(map[string][]string{customTarget: {customCharm}}),
	)
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	spellWs := newWorkspaceCustom(t, WithWorkspaceRegistry(reg))

	hasCharm := func(entries []types.CharmEntry, name string) bool {
		for _, e := range entries {
			if e.Name == name {
				return true
			}
		}
		return false
	}
	hasTarget := func(entries []types.TargetEntry, name string) bool {
		for _, e := range entries {
			if e.Name == name {
				return true
			}
		}
		return false
	}

	tests := []struct {
		name      string
		cancelled func(t *testing.T)
		live      func(t *testing.T)
	}{
		{
			name: "ListSpells",
			cancelled: func(t *testing.T) {
				out, err := ListSpells(cancelledCtx)
				require.Error(t, err, "ListSpells")
				assert.ErrorIs(t, err, context.Canceled, "ListSpells error")
				assert.Nil(t, out, "ListSpells entries")
			},
			live: func(t *testing.T) {
				out, err := ListSpells(liveCtx)
				require.NoError(t, err, "ListSpells")
				assert.NotEmpty(t, out)
			},
		},
		{
			name: "ListCharms",
			cancelled: func(t *testing.T) {
				out, err := spellWs.ListCharms(cancelledCtx)
				require.Error(t, err, "ListCharms")
				assert.ErrorIs(t, err, context.Canceled, "ListCharms error")
				assert.Nil(t, out, "ListCharms entries")
			},
			live: func(t *testing.T) {
				out, err := spellWs.ListCharms(liveCtx)
				require.NoError(t, err, "ListCharms")
				assert.True(t, hasCharm(out, customCharm), "declared charm missing from a live walk")
			},
		},
		{
			name: "ListTargets",
			cancelled: func(t *testing.T) {
				out, err := spellWs.ListTargets(cancelledCtx)
				require.Error(t, err, "ListTargets")
				assert.ErrorIs(t, err, context.Canceled, "ListTargets error")
				assert.Nil(t, out, "ListTargets entries")
			},
			live: func(t *testing.T) {
				out, err := spellWs.ListTargets(liveCtx)
				require.NoError(t, err, "ListTargets")
				assert.True(t, hasTarget(out, customTarget), "custom target missing from a live walk")
			},
		},
		{
			name: "ListProjects",
			cancelled: func(t *testing.T) {
				out, err := ws.ListProjects(cancelledCtx)
				require.Error(t, err, "ListProjects")
				assert.ErrorIs(t, err, context.Canceled, "ListProjects error")
				assert.Zero(t, out, "ListProjects result")
			},
			live: func(t *testing.T) {
				out, err := ws.ListProjects(liveCtx)
				require.NoError(t, err, "ListProjects")
				assert.NotEmpty(t, out.Projects, "Projects")
				assert.NotZero(t, out.Count, "Count")
			},
		},
		{
			name: "EvaluateProjects",
			cancelled: func(t *testing.T) {
				out, err := ws.EvaluateProjects(cancelledCtx)
				require.Error(t, err, "EvaluateProjects")
				assert.ErrorIs(t, err, context.Canceled, "EvaluateProjects error")
				assert.Zero(t, out, "EvaluateProjects result")
			},
			live: func(t *testing.T) {
				out, err := ws.EvaluateProjects(liveCtx)
				require.NoError(t, err, "EvaluateProjects")
				assert.NotEmpty(t, out.Projects, "Projects")
				assert.NotZero(t, out.Count, "Count")
			},
		},
		{
			name: "ClassifyFiles",
			cancelled: func(t *testing.T) {
				out, err := ws.ClassifyFiles(cancelledCtx, []string{"magusfile.buzz", "api/magusfile.buzz"})
				require.Error(t, err, "ClassifyFiles")
				assert.ErrorIs(t, err, context.Canceled, "ClassifyFiles error")
				assert.Nil(t, out, "ClassifyFiles entries")
			},
			live: func(t *testing.T) {
				out, err := ws.ClassifyFiles(liveCtx, []string{"magusfile.buzz", "api/magusfile.buzz"})
				require.NoError(t, err, "ClassifyFiles")
				assert.Len(t, out, 2)
			},
		},
		{
			name: "TargetGraph",
			cancelled: func(t *testing.T) {
				out, err := ws.TargetGraph(cancelledCtx)
				require.Error(t, err, "TargetGraph")
				assert.ErrorIs(t, err, context.Canceled, "TargetGraph error")
				assert.Zero(t, out, "TargetGraph result")
			},
			live: func(t *testing.T) {
				out, err := ws.TargetGraph(liveCtx)
				require.NoError(t, err, "TargetGraph")
				assert.NotEmpty(t, out.Projects)
			},
		},
		{
			name: "EvaluateTarget",
			cancelled: func(t *testing.T) {
				out, err := ws.EvaluateTarget(cancelledCtx, types.Target{Name: "build"})
				require.Error(t, err, "EvaluateTarget")
				assert.ErrorIs(t, err, context.Canceled, "EvaluateTarget error")
				assert.Nil(t, out, "EvaluateTarget entries")
			},
			live: func(t *testing.T) {
				out, err := ws.EvaluateTarget(liveCtx, types.Target{Name: "build"})
				require.NoError(t, err, "EvaluateTarget")
				assert.NotEmpty(t, out)
			},
		},
		{
			name: "Workspace",
			cancelled: func(t *testing.T) {
				cfg := types.WorkspaceConfig{CacheDir: "/tmp/cache-test", Concurrency: 4}
				out, err := ws.Workspace(cancelledCtx, cfg)
				require.Error(t, err, "Workspace")
				assert.ErrorIs(t, err, context.Canceled, "Workspace error")
				assert.Zero(t, out, "Workspace entry")
			},
			live: func(t *testing.T) {
				cfg := types.WorkspaceConfig{CacheDir: "/tmp/cache-test", Concurrency: 4}
				out, err := ws.Workspace(liveCtx, cfg)
				require.NoError(t, err, "Workspace")
				assert.NotZero(t, out.ProjectCount)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Run("cancelled", tt.cancelled)
			t.Run("live", tt.live)
		})
	}
}

// TestEvaluateTarget_ReportsPerTargetOutputs pins that a target's description
// carries the target's OWN declared outputs. It read the project-wide globs
// before, so a target whose outputs come from ctx.writesFiles described itself as
// producing nothing: the described plan disagreed with what the cache keys and
// snapshots, which is the one thing this command exists to show.
func TestEvaluateTarget_ReportsPerTargetOutputs(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["GEN.md"]);
}
`
	w.Magusfile(mf)

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	out, err := m.EvaluateTarget(context.Background(), types.Target{Name: "generate"})
	require.NoError(t, err, "EvaluateTarget")
	require.Len(t, out, 1)
	assert.Equal(t, []string{"GEN.md"}, out[0].Outputs,
		"a per-target ctx.writesFiles glob belongs in that target's own description")
}

// TestClassifyFiles_ExcludedOutputIsASource is the gen/ package that mixes generated
// files with a hand-maintained runtime: the generator's declaration carves the runtime
// out, so describe calls it the source another target reads rather than an output to
// regenerate, and names no output claim for it.
func TestClassifyFiles_ExcludedOutputIsASource(t *testing.T) {
	t.Parallel()
	root := writeWorkspace(t, map[string]string{
		"magusfile.buzz": `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/*.go", "!gen/runtime.go"]);
}
export fun test(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles(["gen/*.go"]);
}
`,
		"gen/runtime.go": "package gen\n",
	})
	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	out, err := m.ClassifyFiles(context.Background(), []string{"gen/runtime.go", "gen/fs.go"})
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, out, 2)

	hand, generated := out[0], out[1]
	assert.Equal(t, "source", hand.Role)
	assert.Empty(t, hand.OutputOf)
	assert.Equal(t, []types.FileClaim{{Project: ".", Target: "test", Role: "source", Glob: "gen/*.go"}}, hand.Claims)
	assert.Equal(t, "output", generated.Role)
	assert.Equal(t, []string{"."}, generated.OutputOf)
	assert.Contains(t, generated.Claims, types.FileClaim{Project: ".", Target: "generate", Role: "output", Glob: "gen/*.go"})
}

// TestOpen_RefusesAnExclusionThatNarrowsNothing: a declaration of nothing but exclusions
// would be kept and silently match nothing while its author believes a file is carved
// out, so the load refuses it.
func TestOpen_RefusesAnExclusionThatNarrowsNothing(t *testing.T) {
	t.Parallel()
	root := writeWorkspace(t, map[string]string{
		"magusfile.buzz": `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["!gen/runtime.go"]);
}
`,
	})

	_, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))

	require.ErrorContains(t, err, `target "generate": ctx.writesFiles: exclusion "!gen/runtime.go" has no glob to narrow`)
}

// TestClassifyFiles_ExclusionsStayWithTheirCall pins the order-free, per-call meaning: a
// later call's exclusion carves nothing out of an earlier call, so a/x.go stays declared.
func TestClassifyFiles_ExclusionsStayWithTheirCall(t *testing.T) {
	t.Parallel()
	root := writeWorkspace(t, map[string]string{
		"magusfile.buzz": `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["a/x.go"]);
    ctx.writesFiles(["!a/x.go", "a/*.go"]);
}
`,
	})
	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	out, err := m.ClassifyFiles(context.Background(), []string{"a/x.go"})
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, out, 1)
	assert.Equal(t, "output", out[0].Role, "the first call declares a/x.go whatever the second excludes")
	assert.Equal(t, []types.FileClaim{{Project: ".", Target: "generate", Role: "output", Glob: "a/x.go"}}, out[0].Claims)
}

// TestOpen_ValidatesACrossProjectExclusionAgainstItsOwnProject: an exclusion narrows only
// the globs its call declares against the same project, so one into another project with
// no glob there is refused even when the call declares globs of its own.
func TestOpen_ValidatesACrossProjectExclusionAgainstItsOwnProject(t *testing.T) {
	t.Parallel()
	root := writeWorkspace(t, map[string]string{
		"magusfile.buzz": `import "magus";
import "project/site";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/**", site.file("!gen/x")]);
}
`,
		"site/magusfile.buzz": `import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {}
`,
	})

	_, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))

	require.ErrorContains(t, err, `exclusion "!gen/x" has no glob to narrow`)
}

// TestEvaluateTarget_ReportsTheChainInOrder walks the composition the whole way: the
// magusfile's ctx.needs arguments, through resolution onto the project, out as the
// evaluated target's chain. The hop that matters is the last one (the extractor has
// always had the order and the described plan has always dropped it), and the
// cross-project step must arrive resolved to a workspace path, not the raw import.
func TestEvaluateTarget_ReportsTheChainInOrder(t *testing.T) {
	t.Parallel()
	root := writeWorkspace(t, map[string]string{
		"magusfile.buzz": `import "magus";
import "project/api";
magus\project({"depends_on": ["api"]});
export fun generate(ctx: magus\Context, args: [str]) > void {}
export fun build(ctx: magus\Context, args: [str]) > void {}
export fun ci(ctx: magus\Context, args: [str]) > void {
    ctx.needs(generate);
    ctx.needs(api.build, build);
}
`,
		"api/magusfile.buzz": `import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {}
`,
	})

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	out, err := m.EvaluateTarget(context.Background(), types.Target{Path: ".", Name: "ci"})
	require.NoError(t, err, "EvaluateTarget")
	require.Len(t, out, 1)
	assert.Equal(t, []types.ChainStep{
		{Target: "generate"},
		{Project: "api", Target: "build", CallIndex: 1},
		{Target: "build", CallIndex: 1},
	}, out[0].Chain, "invocation order across both ctx.needs calls, cross step resolved, the second call indexed")

	leaf, err := m.EvaluateTarget(context.Background(), types.Target{Path: ".", Name: "generate"})
	require.NoError(t, err, "EvaluateTarget")
	require.Len(t, leaf, 1)
	assert.Empty(t, leaf[0].Chain, "a target that composes nothing carries no chain")
}

// TestObservesReachesTheCacheKey walks ctx.observes the whole way: a magusfile
// declaration, through resolution onto the project, into the step buildStep hands the
// cache, out as a key input line. Each hop is covered by a unit test of its own; what
// this pins is that they are actually connected, which is the failure mode a
// declaration like this has: it reads as declared, resolves to nothing, and the
// target caches as though the external fact were not there.
func TestObservesReachesTheCacheKey(t *testing.T) {
	t.Parallel()
	root := writeWorkspace(t, map[string]string{
		"magusfile.buzz": `import "magus";
export fun scan(ctx: magus\Context, args: [str]) > void {
    ctx.observes("trivy-db", "2026-08-15");
}
`,
	})

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	p := m.Get(".")
	require.NotNil(t, p)
	assert.Equal(t, map[string][]string{"scan": {"trivy-db=2026-08-15"}}, p.TargetObservations,
		"the declaration must resolve onto the project")

	_, lines, err := m.ComputeTargetKey(context.Background(), ".", "scan", nil)
	require.NoError(t, err, "ComputeTargetKey")
	assert.Contains(t, lines, "obs:trivy-db=2026-08-15",
		"the observation must reach the key a run would mint, not stop at the project")
}

// TestObservesRejectsAComputedValue pins the load error. A probe cannot reach the key
// (the key is minted before the body runs), so accepting one would key the step as
// though nothing were observed and replay the staleness the declaration exists to
// prevent. Loud at load beats quiet at run.
func TestObservesRejectsAComputedValue(t *testing.T) {
	t.Parallel()
	root := writeWorkspace(t, map[string]string{
		"magusfile.buzz": `import "magus";
export fun scan(ctx: magus\Context, args: [str]) > void {
    ctx.observes("trivy-db", probe());
}
fun probe() > str { return "x"; }
`,
	})

	_, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.Error(t, err, "a computed observation value must not load")
	assert.Contains(t, err.Error(), "observes", "the error names the declaration that failed")
}

// TestClassifyFiles_PerTargetOutputs pins the classification against the whole
// declared set, not the project-wide globs alone. A file declared only by a
// per-target ctx.writesFiles is generated by every other consumer's reckoning (clean
// removes it, the merge driver regenerates it), so reporting it as a source told
// an agent it was safe to hand-edit the one file it must never hand-edit. This
// repo's own root MAGUS.md is declared exactly this way.
func TestClassifyFiles_PerTargetOutputs(t *testing.T) {
	t.Parallel()
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["GEN.md"]);
}
`
	w.Magusfile(mf)

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	out, err := m.ClassifyFiles(context.Background(), []string{"GEN.md"})
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, out, 1)
	assert.Equal(t, types.FileEntry{
		Path:     "GEN.md",
		Project:  ".",
		Role:     "output",
		OutputOf: []string{"."},
		Claims:   []types.FileClaim{{Project: ".", Target: "generate", Role: "output", Glob: "GEN.md"}},
		Hint:     out[0].Hint,
	}, out[0])
	assert.Contains(t, out[0].Hint, "generated")
}

// TestDescribeFileSeesCrossProjectReads pins that a file a target declares via a
// cross-project ctx.readsFiles reports the READING project in source_of, not just the
// project whose directory contains it.
//
// The regression it guards is not cosmetic. `magus vcs ls-files` decides whether a drifted
// output is explained by asking, per PROJECT, whether that project has a dirty declared
// source (types.SplitExplainedOutputs). describeFile built source_of from the project-wide
// baseline only, while the output side already folded in per-target ctx.writesFiles via
// AllOutputs, so a cross-project read was invisible, and regenerating an output from a
// source in another project was reported as MGS4005 environmental drift with "not your
// change, do not commit".
//
// magusfile.buzz's own generate gate declines magus.diagnoseDrift citing this exact
// symptom, which is how long it went unfixed.
func TestDescribeFileSeesCrossProjectReads(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	files := map[string]string{
		"skills/note.md":        "# a source another project renders\n",
		"skills/magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n",
		"site/magusfile.buzz": `import "magus";
import "project/../skills";
export fun render(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles([skills.file("note.md")]);
    ctx.writesFiles(["gen/*.html"]);
}
`,
	}
	w.WriteTree(files)

	ws, err := Inspect(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")
	m, ok := ws.(*Magus)
	require.True(t, ok, "Inspect returns *Magus")
	entries, err := m.ClassifyFiles(context.Background(), []string{"skills/note.md"})
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, entries, 1)

	assert.Contains(t, entries[0].SourceOf, "site",
		"site declares skills/note.md via a cross-project ctx.readsFiles, so it must appear in source_of; "+
			"without it magus vcs ls-files calls site's regenerated output MGS4005 and tells the author not to commit it")
}

// TestClassifyFiles_Claims pins the per-declaration facts, which are what a caller
// handing paths to concurrent authors needs and what output_of/source_of cannot
// say: WHICH target declared each path, the glob it matched, and, for a
// cross-project write, the project that DECLARED it rather than the tree it lands
// in. It also pins the two dependency edges a cross-project ref creates, in
// opposite directions.
func TestClassifyFiles_Claims(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	// Three projects, because a target may not both read from and write into one
	// other project (MGS1012): site reads skills and writes dist.
	files := map[string]string{
		"skills/note.md":        "# a source another project renders\n",
		"skills/magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n",
		"dist/magusfile.buzz":   "import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n",
		"site/magusfile.buzz": `import "magus";
import "project/../skills";
import "project/../dist";
export fun render(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles([skills.file("note.md")]);
    ctx.writesFiles(["gen/*.html"]);
}
export fun publish(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles([dist.file("index.html")]);
}
export fun stamp(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["README.md"], editsExistingSource: true);
}
`,
	}
	w.WriteTree(files)

	ws, err := Inspect(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")
	paths := []string{"skills/note.md", "dist/index.html", "skills/magusfile.buzz", "site/gen/a.html", "site/gen/b.html", "site/README.md"}
	entries, err := ws.ClassifyFiles(context.Background(), paths)
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, entries, len(paths))
	byPath := map[string]types.FileEntry{}
	for _, f := range entries {
		byPath[f.Path] = f
	}

	for _, tc := range []struct {
		name      string
		path      string
		role      string
		claims    []types.FileClaim
		dependsOn []string
		hint      string // substring, when the hint is part of what the case pins
	}{
		{
			// No depends_on: a cross-project READ gives the edge to the reader, so it
			// shows up on site's files below, not here.
			name:   "cross-project read is a source claim of the READING target",
			path:   "skills/note.md",
			role:   "source",
			claims: []types.FileClaim{{Project: "site", Target: "render", Role: "source", Glob: "skills/note.md"}},
		},
		{
			// The file lands in dist, so output_of says dist; only site's magusfile
			// can regenerate it, so the claim says site.
			name:      "cross-project write is claimed by the WRITER, not the owner",
			path:      "dist/index.html",
			role:      "output",
			claims:    []types.FileClaim{{Project: "site", Target: "publish", Role: "output", Glob: "dist/index.html"}},
			dependsOn: []string{"site"},
		},
		{
			name:   "a project-wide glob carries no target",
			path:   "skills/magusfile.buzz",
			role:   "source",
			claims: []types.FileClaim{{Project: "skills", Role: "source", Glob: "skills/magusfile.buzz"}},
		},
		{
			name:      "a per-target write glob names its target",
			path:      "site/gen/a.html",
			role:      "output",
			claims:    []types.FileClaim{{Project: "site", Target: "render", Role: "output", Glob: "site/gen/*.html"}},
			dependsOn: []string{"skills"},
		},
		{
			// An in-place edit is neither an output nor a project-wide source, so the
			// role stays unclaimed, but without the claim the only write set that
			// names the file would be invisible, and the default hint would tell the
			// reader nothing declares it.
			name:      "an in-place edit is claimed, and the hint stops calling it undeclared",
			path:      "site/README.md",
			role:      "unclaimed",
			claims:    []types.FileClaim{{Project: "site", Target: "stamp", Role: "update", Glob: "site/README.md"}},
			dependsOn: []string{"skills"},
			hint:      "edits it in place",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := byPath[tc.path]
			if tc.hint != "" {
				assert.Contains(t, got.Hint, tc.hint, "hint")
			}
			// The owner, the project-level summaries and the file's presence are not what a case pins.
			assert.Equal(t, types.FileEntry{
				Path: tc.path, Project: got.Project, Role: tc.role, OutputOf: got.OutputOf, SourceOf: got.SourceOf,
				Claims: tc.claims, DependsOn: tc.dependsOn, Focus: got.Focus, Hint: got.Hint, Exists: got.Exists,
			}, got, "claims, depends_on and role")
		})
	}

	assert.Equal(t, []types.FileClaim{{
		Project: "site", Target: "render", Role: "output", Glob: "site/gen/*.html",
		Paths: []string{"site/gen/a.html", "site/gen/b.html"},
	}}, types.NewFileReport(entries).Overlaps,
		"one ctx.writesFiles glob covers both html paths, and that is the collision fact - "+
			"the same declaration regenerates them, so two authors editing one each are editing one write set")

	assert.Equal(t, []string{"dist"}, byPath["dist/index.html"].OutputOf,
		"output_of stays the tree the file lands in, whatever the claim says about who writes it")
}

// TestGitRoot walks to the nearest ancestor holding a .git entry. The entry is a
// directory in a normal clone and a FILE in a worktree or submodule, so both shapes
// have to resolve.
func TestGitRoot(t *testing.T) {
	t.Run("a .git directory", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o755))
		deep := filepath.Join(root, "a", "b")
		require.NoError(t, os.MkdirAll(deep, 0o755))

		assert.Equal(t, root, gitRoot(deep))
		assert.Equal(t, root, gitRoot(root), "the walk is inclusive of dir itself")
	})

	t.Run("a .git file, as a worktree writes one", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
		deep := filepath.Join(root, "a")
		require.NoError(t, os.MkdirAll(deep, 0o755))

		assert.Equal(t, root, gitRoot(deep))
	})

	t.Run("no repository above the directory", func(t *testing.T) {
		// t.TempDir is under the system temp root, which carries no .git; the walk
		// terminates at the filesystem root rather than looping.
		assert.Empty(t, gitRoot(filepath.Join(string(filepath.Separator), "nonexistent-magus-cov-path")))
	})
}

// TestFindNearestLock: proximity outranks declared order. The candidate list is an
// alternation over package managers, not a preference between them, so a project
// holding its own yarn.lock beats a pnpm-lock.yaml hoisted to the workspace root.
func TestFindNearestLock(t *testing.T) {
	root := t.TempDir()
	member := filepath.Join(root, "packages", "app")
	require.NoError(t, os.MkdirAll(member, 0o755))

	candidates := []string{"pnpm-lock.yaml", "yarn.lock"}

	t.Run("no candidates", func(t *testing.T) {
		_, ok := findNearestLock(nil, member, root)
		assert.False(t, ok)
	})

	t.Run("nothing on the walk", func(t *testing.T) {
		_, ok := findNearestLock(candidates, member, root)
		assert.False(t, ok)
	})

	t.Run("hoisted to the workspace root", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(root, "pnpm-lock.yaml"), nil, 0o644))
		got, ok := findNearestLock(candidates, member, root)
		require.True(t, ok)
		assert.Equal(t, "pnpm-lock.yaml", got, "the result is root-relative and slash-separated")
	})

	t.Run("a nearer lock wins over the declared order", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(member, "yarn.lock"), nil, 0o644))
		got, ok := findNearestLock(candidates, member, root)
		require.True(t, ok)
		assert.Equal(t, "packages/app/yarn.lock", got)
	})

	t.Run("a directory outside root yields no hit", func(t *testing.T) {
		_, ok := findNearestLock(candidates, t.TempDir(), root)
		assert.False(t, ok, "the walk must stop at root rather than reaching the filesystem root")
	})
}

// TestProjectLockfiles deduplicates across manifests: a workspace whose root lock
// serves several manifests reports that lock once.
func TestProjectLockfiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "web")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "pnpm-lock.yaml"), nil, 0o644))

	manifests := []spells.Manifest{
		{Value: "package.json", LockCandidates: []string{"pnpm-lock.yaml", "package-lock.json"}},
		{Value: "tsconfig.json", LockCandidates: []string{"pnpm-lock.yaml"}},
		{Value: "Cargo.toml", LockCandidates: []string{"Cargo.lock"}},
	}

	assert.Equal(t, []string{"pnpm-lock.yaml"}, projectLockfiles(manifests, dir, root),
		"one hoisted lock serving two manifests is reported once, and an unresolved manifest contributes nothing")

	assert.Nil(t, projectLockfiles(manifests, "", root), "no project dir, nothing to walk from")
	assert.Nil(t, projectLockfiles(manifests, dir, ""), "no workspace root, nothing to stop the walk")
	assert.Nil(t, projectLockfiles(nil, dir, root))
}

func TestManifestNames(t *testing.T) {
	assert.Nil(t, manifestNames(nil))
	assert.Equal(t, []string{"package.json", "Cargo.toml"}, manifestNames([]spells.Manifest{
		{Value: "package.json"}, {Value: "Cargo.toml"},
	}), "the bare filenames, in declared order")
}

func TestAppendUniq(t *testing.T) {
	assert.Equal(t, []string{"a"}, appendUniq(nil, "a"))
	assert.Equal(t, []string{"a", "b"}, appendUniq([]string{"a"}, "b"))
	assert.Equal(t, []string{"a", "b"}, appendUniq([]string{"a", "b"}, "a"))
}

// TestResolveChain: a step's import path is dot-relative to the importing
// magusfile. An unresolvable one KEEPS its raw path rather than being dropped:
// the chain is the target's shape, and a silently shortened one misreports it.
func TestResolveChain(t *testing.T) {
	got := resolveChain([]types.ChainStep{
		{Target: "build"},
		{Project: "../lib", Target: "build"},
		{Project: "../../outside", Target: "x"},
	}, "web")

	assert.Equal(t, []types.ChainStep{
		{Target: "build"},
		{Project: "lib", Target: "build"},
		{Project: "../../outside", Target: "x"},
	}, got)

	assert.Empty(t, resolveChain(nil, "web"))
}

// TestResolveNodeRefs rewrites cross-project references into the workspace-relative
// form the graph keys projects by. Unlike a chain step, an unresolvable dependency
// or input is DROPPED: an edge to a project that does not resolve is not an edge.
func TestResolveNodeRefs(t *testing.T) {
	nodes := []types.TargetGraphNode{{
		Name: "build",
		CrossDependencies: []types.CrossTargetRef{
			{Project: "../lib", Target: "build"},
			{Project: "../../outside", Target: "x"},
		},
		Chain: []types.ChainStep{{Project: "../lib", Target: "build"}},
		ReadsFiles: []types.InputRef{
			{Glob: "src/**"},
			{Project: "../lib", Glob: "gen/**"},
			{Project: "../../outside", Glob: "x"},
		},
	}}

	resolveNodeRefs(nodes, "web")

	assert.Equal(t, []types.TargetGraphNode{{
		Name:              "build",
		CrossDependencies: []types.CrossTargetRef{{Project: "lib", Target: "build"}},
		Chain:             []types.ChainStep{{Project: "lib", Target: "build"}},
		// A same-project input takes the declaring project's path so a consumer can join Project
		// and Glob.
		ReadsFiles: []types.InputRef{
			{Project: "web", Glob: "src/**"},
			{Project: "lib", Glob: "gen/**"},
		},
	}}, nodes)
}

func TestResolveNodeRefsLeavesAnEmptyNodeAlone(t *testing.T) {
	nodes := []types.TargetGraphNode{{Name: "build"}}
	resolveNodeRefs(nodes, "web")
	assert.Equal(t, []types.TargetGraphNode{{Name: "build"}}, nodes)
}

// TestExistingWriter covers all three ways a cross-project output path can already
// be claimed. The writer re-declaring its OWN glob is idempotent and must not
// report a collision with itself.
func TestExistingWriter(t *testing.T) {
	co := crossOutput{owner: "site", writer: "p1", glob: types.Glob{Pattern: "shared.txt"}}

	t.Run("another writer holds the same inbound path", func(t *testing.T) {
		owner := &types.Project{Path: "site", InboundOutputs: map[string][]types.Glob{
			"p2": types.MustParseGlobs("shared.txt"),
			"p3": types.MustParseGlobs("other.txt"),
		}}
		assert.Equal(t, "p2", existingWriter(owner, co))
	})

	t.Run("the writer re-declaring its own glob is idempotent", func(t *testing.T) {
		owner := &types.Project{Path: "site", InboundOutputs: map[string][]types.Glob{"p1": types.MustParseGlobs("shared.txt")}}
		assert.Empty(t, existingWriter(owner, co))
	})

	t.Run("two writers excluding the same file do not overlap", func(t *testing.T) {
		carving := crossOutput{owner: "site", writer: "p1", glob: types.Glob{Pattern: "gen/*.go", Except: []string{"gen/x.go"}}}
		owner := &types.Project{Path: "site", InboundOutputs: map[string][]types.Glob{
			"p2": {{Pattern: "gen/*.ts", Except: []string{"gen/x.go"}}},
		}}
		assert.Empty(t, existingWriter(owner, carving))
	})

	t.Run("the owner declares it project-wide", func(t *testing.T) {
		owner := &types.Project{Path: "site", Outputs: types.MustParseGlobs("shared.txt")}
		assert.Equal(t, "site", existingWriter(owner, co))
	})

	t.Run("the owner declares it from one of its own targets", func(t *testing.T) {
		owner := &types.Project{Path: "site", TargetOutputs: map[string][]types.OutputRef{
			"build": {{Glob: "shared.txt"}},
		}}
		assert.Equal(t, "site", existingWriter(owner, co))

		owner.TargetOutputs["build"] = []types.OutputRef{{Project: "site", Glob: "shared.txt"}}
		assert.Equal(t, "site", existingWriter(owner, co),
			"an explicit self-reference is the same claim as a bare one")
	})

	t.Run("the owner writes the glob into a third project", func(t *testing.T) {
		owner := &types.Project{Path: "site", TargetOutputs: map[string][]types.OutputRef{
			"build": {{Project: "elsewhere", Glob: "shared.txt"}},
		}}
		assert.Empty(t, existingWriter(owner, co),
			"a glob relative to a third tree is not a claim on this one")
	})

	t.Run("nothing claims it", func(t *testing.T) {
		assert.Empty(t, existingWriter(&types.Project{Path: "site"}, co))
	})
}

// TestMatchedClaims reports each declaration that names a path individually, with
// the target that made it. It deliberately does NOT read InboundOutputs: the caller
// walks every project, so reading it here would report one declaration twice.
func TestMatchedClaims(t *testing.T) {
	p := &types.Project{
		Path:    "web",
		Outputs: types.MustParseGlobs("dist/**"),
		TargetOutputs: map[string][]types.OutputRef{
			"generate": {{Glob: "gen/**"}, {Project: "site", Glob: "index.html"}},
		},
		TargetInputs: map[string][]types.InputRef{
			"build": {{Glob: "src/**"}},
		},
		TargetUpdates: map[string][]types.UpdateRef{
			"generate": {{Glob: "README.md"}},
		},
		InboundOutputs: map[string][]types.Glob{"p2": types.MustParseGlobs("vendor/**")},
	}

	assert.Equal(t, []types.FileClaim{{Project: "web", Target: "", Role: "output", Glob: "web/dist/**"}},
		matchedClaims(rootDecls(p, nil), "web/dist/app.js"))

	assert.Equal(t, []types.FileClaim{{Project: "web", Target: "generate", Role: "output", Glob: "web/gen/**"}},
		matchedClaims(rootDecls(p, nil), "web/gen/types.go"))

	assert.Equal(t, []types.FileClaim{{Project: "web", Target: "generate", Role: "output", Glob: "site/index.html"}},
		matchedClaims(rootDecls(p, nil), "site/index.html"),
		"a cross-project ref is rooted at the tree its glob is relative to")

	assert.Equal(t, []types.FileClaim{
		{Project: "web", Target: "", Role: "source", Glob: "web/src/**"},
		{Project: "web", Target: "build", Role: "source", Glob: "web/src/**"},
	}, matchedClaims(rootDecls(p, types.MustParseGlobs("web/src/**")), "web/src/main.go"),
		"the project-wide source and the per-target one are distinct declarations")

	assert.Equal(t, []types.FileClaim{{Project: "web", Target: "generate", Role: "update", Glob: "web/README.md"}},
		matchedClaims(rootDecls(p, nil), "web/README.md"))

	assert.Empty(t, matchedClaims(rootDecls(p, nil), "p2/vendor/lib.js"),
		"an inbound glob belongs to the writer's own walk, not the owner's")
	assert.Empty(t, matchedClaims(rootDecls(p, nil), "other/file.txt"))

	every := &types.Project{
		Path:    "web",
		Outputs: types.MustParseGlobs("*.go", "a.*"),
		TargetOutputs: map[string][]types.OutputRef{
			"zed":   {{Glob: "a.go"}},
			"alpha": {{Glob: "a.go"}},
		},
		TargetInputs: map[string][]types.InputRef{
			"zed":   {{Glob: "a.go"}},
			"alpha": {{Glob: "a.go"}},
		},
		TargetUpdates: map[string][]types.UpdateRef{
			"zed":   {{Glob: "a.go"}},
			"alpha": {{Glob: "a.go"}},
		},
	}
	assert.Equal(t, []types.FileClaim{
		{Project: "web", Role: "output", Glob: "web/*.go"},
		{Project: "web", Role: "output", Glob: "web/a.*"},
		{Project: "web", Target: "alpha", Role: "output", Glob: "web/a.go"},
		{Project: "web", Target: "zed", Role: "output", Glob: "web/a.go"},
		{Project: "web", Role: "source", Glob: "web/a.go"},
		{Project: "web", Target: "alpha", Role: "source", Glob: "web/a.go"},
		{Project: "web", Target: "zed", Role: "source", Glob: "web/a.go"},
		{Project: "web", Target: "alpha", Role: "update", Glob: "web/a.go"},
		{Project: "web", Target: "zed", Role: "update", Glob: "web/a.go"},
	}, matchedClaims(rootDecls(every, types.MustParseGlobs("web/b.go", "web/a.go")), "web/a.go"),
		"outputs, then sources, then updates, per-target ones by target name")
}

// TestMatchedClaims_Duplicates pins that a declaration repeated under one target, role
// and pattern is reported once, at the first copy whose exclusions leave the path in.
func TestMatchedClaims_Duplicates(t *testing.T) {
	p := &types.Project{
		Path: "web",
		TargetInputs: map[string][]types.InputRef{
			"build": {
				{Glob: "src/*.go", Except: []string{"src/main.go"}},
				{Glob: "src/*.go"},
				{Glob: "src/main.*"},
				{Glob: "src/*.go", Except: []string{"src/other.go"}},
			},
		},
	}
	sources := types.MustParseGlobs("web/src/**", "web/**/*.go", "web/src/**")

	assert.Equal(t, []types.FileClaim{
		{Project: "web", Role: "source", Glob: "web/src/**"},
		{Project: "web", Role: "source", Glob: "web/**/*.go"},
		{Project: "web", Target: "build", Role: "source", Glob: "web/src/*.go"},
		{Project: "web", Target: "build", Role: "source", Glob: "web/src/main.*"},
	}, matchedClaims(rootDecls(p, sources), "web/src/main.go"))

	assert.Equal(t, []types.FileClaim{
		{Project: "web", Role: "source", Glob: "web/src/**"},
		{Project: "web", Role: "source", Glob: "web/**/*.go"},
		{Project: "web", Target: "build", Role: "source", Glob: "web/src/*.go"},
	}, matchedClaims(rootDecls(p, sources), "web/src/other.go"))
}

// TestClassifyFiles_ClaimsFollowProjectOrder pins that claims from several projects
// come in the workspace's project order, and that matching a path leaves the next
// match of it unchanged.
func TestClassifyFiles_ClaimsFollowProjectOrder(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.WriteTree(map[string]string{
		"a/magusfile.buzz": "import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void { ctx.writesFiles([\"gen/*\"]); }\n",
		"b/magusfile.buzz": `import "magus";
import "project/../a";
export fun read(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles([a.file("gen/x.txt")]);
}
`,
	})
	ws, err := Inspect(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Inspect")

	entries, err := ws.ClassifyFiles(context.Background(), []string{"a/gen/x.txt", "a/gen/x.txt"})
	require.NoError(t, err, "ClassifyFiles")
	require.Len(t, entries, 2)

	assert.Equal(t, []types.FileClaim{
		{Project: "a", Target: "build", Role: "output", Glob: "a/gen/*"},
		{Project: "b", Target: "read", Role: "source", Glob: "a/gen/x.txt"},
	}, entries[0].Claims)
	assert.Equal(t, entries[0], entries[1])
}

type FoldedEdgeSuite struct{ suite.Suite }

func TestFoldedEdgeSuite(t *testing.T) { suite.Run(t, new(FoldedEdgeSuite)) }

const buildAndGen = `import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {}
export fun gen(ctx: magus\Context, args: [str]) > void {}
`

func (s *FoldedEdgeSuite) open(webProject string) *Magus {
	w := testkit.NewWorkspace(s.T())
	w.WriteTree(map[string]string{
		"magusfile.buzz":     buildAndGen,
		"lib/magusfile.buzz": buildAndGen,
		"web/magusfile.buzz": fmt.Sprintf(`import "magus";
import "project/.." as workspace;
import "project/../lib";
%s
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.needs(workspace.gen, lib.gen);
}
`, webProject),
	})
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	return m
}

func (s *FoldedEdgeSuite) TestANeedsOnARootTargetOrdersNoSameNameTarget() {
	m := s.open(`magus\project({"depends_on": ["../lib"]});`)
	web := m.Get("web")
	s.Contains(web.DependsOn, ".", "the fold still seeds affected")
	s.NotContains(m.buildStep(web, "build").DependsOn, ".")
}

func (s *FoldedEdgeSuite) TestADeclaredDependsOnOrdersTheSameNameTarget() {
	m := s.open(`magus\project({"depends_on": ["../lib"]});`)
	s.Contains(m.buildStep(m.Get("web"), "build").DependsOn, "lib")
}
