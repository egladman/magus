package magus

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/cache"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
)

// TestADispatchOnlyInstallTargetSchedulesAsItsInstalls pins the conventional `install`
// target, whose body only calls the spell's install op, to the step a spell install
// gets: never replayed, keyed on no source or tool, and not ordered after the installs
// of the projects it depends on. A target that does anything else keeps its own step.
func TestADispatchOnlyInstallTargetSchedulesAsItsInstalls(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root, write := w.Root(), w.Write
	write("magusfile.buzz", "")
	for _, p := range []string{"lib", "web"} {
		write(p+"/package.json", "{}\n")
		write(p+"/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
		write(p+"/magusfile.buzz", `import "magus";
import "magus/spell/typescript";
export fun install(ctx: magus\Context, args: [str]) > void !> any { typescript["pnpm-install"](ctx); }
export fun lint(ctx: magus\Context, args: [str]) > void !> any { typescript["pnpm-install"](ctx); ctx.needs(install); }
`)
	}
	reg := NewWorkspaceRegistry()
	reg.RegisterProject("web", WithDependsOn("../lib"))

	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	web := m.Get("web")
	require.NotNil(t, web)
	// This package links no spell registry, so the resolved typescript spell is stood in
	// by one carrying just the install op the magusfile calls.
	web.ResolvedSpells = []*spells.Spell{spells.New("typescript",
		spells.Options{Operations: map[string]spells.Op{"pnpm-install": {Kind: spells.OpKindInstall}}})}

	assert.Equal(t, []string{"install"}, web.DispatchOnlyTargets)
	ops := findInstallOps(web, "install")
	require.Len(t, ops, 1)
	assert.Equal(t, "pnpm-install", ops[0].name)
	assert.Equal(t, "typescript", ops[0].spell.Name())
	assert.False(t, keysTools(web, "install"))

	install := m.buildStep(web, "install")
	assert.True(t, install.NoCache)
	assert.Empty(t, install.Sources)
	assert.Empty(t, install.DependsOn, "an install reads its dependencies' manifests, never their installed trees")

	assert.Nil(t, findInstallOps(web, "lint"), "a body doing anything else is not an install")
	assert.Equal(t, []string{"lib"}, m.buildStep(web, "lint").DependsOn)
	assert.True(t, keysTools(web, "lint"))
}

// TestInstallStepKeysOnlyWhatDecidesTheInstall pins the install's key: the manifest,
// the live lock (hoisted above the project here), the settings files, the tools the
// install names and the platform. A source edit, a tool that runs from the tree (tsc),
// and a charm the command does not declare all stay out, or an unchanged install forks.
func TestInstallStepKeysOnlyWhatDecidesTheInstall(t *testing.T) {
	m, _ := openTempWorkspace(t, "web", nil)
	root := m.Root()
	p := m.Get("web")
	require.NotNil(t, p)
	choice := spells.InstallChoice{
		Manifest: filepath.Join(root, "web", "package.json"),
		Lock:     filepath.Join(root, "pnpm-lock.yaml"),
		Install: spells.Install{
			Command: spells.Command{Bin: "pnpm", Charms: map[string]spells.Charm{types.CharmUpdate: {}}},
			Stamps:  []string{"node_modules/.pnpm/lock.yaml"},
			Inputs:  []string{".npmrc"},
			Tools:   []string{"node", "pnpm"},
		},
	}
	tools := []string{"typescript:node:v24.19.0", "typescript:pnpm:10.33.0", "typescript:tsc:UNPROBED", "go:go:1.26"}

	step := m.installStep(p, "typescript", "pnpm-install", choice, tools, []string{"rw"})
	base := m.baseStep(p)
	want := cache.Step{
		ProjectPath:     p.Path,
		Sources:         types.MustParseGlobs("web/package.json", "pnpm-lock.yaml", "web/.npmrc"),
		IgnoreDirs:      base.IgnoreDirs,
		WorkspaceRoot:   root,
		Target:          "pnpm-install",
		Spell:           "typescript",
		SpellDefVersion: base.SpellDefVersion,
		ToolVersions:    []string{"typescript:node:v24.19.0", "typescript:pnpm:10.33.0"},
		IncludeOS:       true,
		IncludeArch:     true,
		Stamps:          []string{"web/node_modules/.pnpm/lock.yaml"},
		Label:           base.Label,
	}
	assert.Equal(t, want, step)

	update := m.installStep(p, "typescript", "pnpm-install", choice, tools, []string{"rw", types.CharmUpdate})
	// A replayed update is an update that never happened.
	want.Charms = []string{types.CharmUpdate}
	want.NoCache = true
	want.Updates = types.MustParseGlobs("web/package.json", "pnpm-lock.yaml")
	assert.Equal(t, want, update)

	choice.Install.Stamps = nil
	assert.True(t, m.installStep(p, "typescript", "pnpm-install", choice, tools, nil).NoCache,
		"with no stamp nothing could notice a deleted tree, so the install always runs")
}

// TestInstallReachedThroughNeedsRunsAtWidthOne pins `textsearch\test` needing
// `install` at --concurrency 1: the Buzz pool takes the only slot for the needed
// target, and the install inside it runs as its own step that wants one too. The body
// has to see the slot the pool took for it and yield it, or the step queues behind its
// own caller. The deadline turns that hang into a failure.
func TestInstallReachedThroughNeedsRunsAtWidthOne(t *testing.T) {
	m, _ := openTempWorkspace(t, "web", nil)
	web := m.Get("web")
	require.NotNil(t, web)
	lim := cache.NewLimiter(1)
	runner := m.installRunner(installKeying{prober: m.newToolProber(), opts: []cache.RunOption{cache.WithLimiter(lim)}})
	choice := spells.InstallChoice{
		Manifest: filepath.Join(web.Dir, "package.json"),
		Lock:     filepath.Join(web.Dir, "pnpm-lock.yaml"),
	}
	require.NoError(t, os.WriteFile(choice.Manifest, []byte("{}\n"), 0o644))
	require.NoError(t, os.WriteFile(choice.Lock, []byte("lockfileVersion: '9.0'\n"), 0o644))

	var installed atomic.Bool
	pool := m.buzzPoolRegistry().Get(t.Name(), func(ctx context.Context) (*buzz.WorkerSession, error) {
		return &buzz.WorkerSession{Session: buzz.NewSession(ctx), Targets: map[string]vm.Callable{
			"install": func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
				return vm.Null, runner(ctx, web.Dir, "typescript", "install", choice, func(context.Context) error {
					installed.Store(true)
					return nil
				})
			},
		}}, nil
	})

	ctx, cancel := context.WithTimeout(cache.ContextWithLimiter(t.Context(), lim), 20*time.Second)
	defer cancel()
	require.NoError(t, pool.Dispatch(ctx, []string{"install"}, nil))
	assert.True(t, installed.Load())
	assert.Equal(t, budget.LimiterSnapshot{Capacity: 1}, lim.Snapshot(), "every slot taken was given back")
}

// TestAnInstallGapNamesTheCommandUntilItsTreeAndStampsExist pins the refusal a symbol
// index outside a typed run gets for a project whose install is not in place: it names the
// missing directory or stamp and `magus run <op> <project>`, and nothing once both exist.
func TestAnInstallGapNamesTheCommandUntilItsTreeAndStampsExist(t *testing.T) {
	m, root := openTempWorkspace(t, "web", nil)
	dir := filepath.Join(root, "web")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pnpm-lock.yaml"), []byte("lockfileVersion: '9.0'\n"), 0o644))
	p := m.Get("web")
	require.NotNil(t, p)
	pnpm := spells.Install{Name: "pnpm-install", Dir: "node_modules", Stamps: []string{"node_modules/.modules.yaml"}}
	p.ResolvedSpells = []*spells.Spell{spells.New("typescript", spells.WithTargets("pnpm-install"), spells.Options{Operations: map[string]spells.Op{"pnpm-install": {
		Kind: spells.OpKindInstall,
		Install: &spells.InstallSpec{Spell: "typescript", Manifests: []spells.Manifest{{
			Value: "package.json", LockCandidates: []string{"pnpm-lock.yaml"}, Installs: map[string]spells.Install{"pnpm-lock.yaml": pnpm},
		}}},
	}}})}
	installs := m.projectInstalls(p)
	require.Len(t, installs, 1)
	assert.Equal(t, "pnpm-install", installTarget(p, installs[0].op), "a project with no install target runs the spell's op")

	assert.Equal(t, "no node_modules in web: run `magus run pnpm-install web`", m.installGap(dir, "pnpm-install", pnpm))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "node_modules"), 0o755))
	assert.Equal(t, "the install in web never finished (node_modules/.modules.yaml is missing): run `magus run pnpm-install web`",
		m.installGap(dir, "pnpm-install", pnpm))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "node_modules", ".modules.yaml"), nil, 0o644))
	assert.Empty(t, m.installGap(dir, "pnpm-install", pnpm))
	assert.Empty(t, m.installGap(dir, "go-mod-download", spells.Install{Name: "go-mod-download"}), "a global-store install leaves nothing in the tree to miss")
}

// installUndeclaredWriteSuite pins MGS4011 on a real install step.
// A file another target declares is that target's. A file no target declares is the install's.
type installUndeclaredWriteSuite struct {
	suite.Suite
	m      *Magus
	web    *types.Project
	choice spells.InstallChoice
}

func TestInstallUndeclaredWriteSuite(t *testing.T) {
	suite.Run(t, new(installUndeclaredWriteSuite))
}

func (s *installUndeclaredWriteSuite) SetupTest() {
	w := testkit.NewWorkspace(s.T())
	w.Magusfile(`import "magus";
magus\project({"outputs": ["**/stray.txt"]});
`)
	w.Write("web/package.json", "{}\n")
	w.Write("web/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	w.Write("web/magusfile.buzz", `import "magus";
magus\project({"targets": {"link": {"relinks": "web/tool"}}});
export fun gen(ctx: magus\Context, args: [str]) > void { ctx.writesFiles(["restored.txt"]); }
export fun link(ctx: magus\Context, args: [str]) > void {}
`)
	w.Write("web/inner/magusfile.buzz", "")
	m, err := Open(s.T().Context(), w.Root(), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = m.Close() })
	s.m = m
	s.web = m.Get("web")
	s.Require().NotNil(s.web)
	s.choice = spells.InstallChoice{
		Manifest: filepath.Join(s.web.Dir, "package.json"),
		Lock:     filepath.Join(s.web.Dir, "pnpm-lock.yaml"),
	}
}

// install runs one install step whose body writes each of rels, relative to the workspace.
func (s *installUndeclaredWriteSuite) install(rels ...string) error {
	runner := s.m.installRunner(installKeying{prober: s.m.newToolProber()})
	return runner(s.T().Context(), s.web.Dir, "typescript", "install", s.choice, func(context.Context) error {
		for _, rel := range rels {
			abs := filepath.Join(s.m.Root(), filepath.FromSlash(rel))
			s.Require().NoError(os.MkdirAll(filepath.Dir(abs), 0o755))
			s.Require().NoError(os.WriteFile(abs, []byte("written"), 0o644))
		}
		return nil
	})
}

func (s *installUndeclaredWriteSuite) TestAnotherTargetsDeclaredOutputIsNotTheInstallsWrite() {
	s.NoError(s.install("web/restored.txt"))
}

func (s *installUndeclaredWriteSuite) TestANestedProjectsFileIsNotTheInstallsWrite() {
	s.NoError(s.install("web/inner/out.txt"))
}

func (s *installUndeclaredWriteSuite) TestARelinkedBinaryIsNotTheInstallsWrite() {
	s.NoError(s.install("web/tool"))
}

// byHand runs a step naming nothing but its project and target, whose body writes rel.
func (s *installUndeclaredWriteSuite) byHand(project, rel string) error {
	step := cache.Step{ProjectPath: project, Target: "by-hand", WorkspaceRoot: s.m.Root(), NoCache: true}
	_, err := s.m.cache.RunAside(s.T().Context(), step, func(context.Context) error {
		return os.WriteFile(filepath.Join(s.m.Root(), filepath.FromSlash(rel)), []byte("written"), 0o644)
	})
	return err
}

func (s *installUndeclaredWriteSuite) TestAStepBuiltByHandIsNotBlamedForAnotherTargetsOutput() {
	s.NoError(s.byHand("web", "web/restored.txt"))
}

func (s *installUndeclaredWriteSuite) TestTheRootsOutputGlobExcusesTheRootAlone() {
	s.Require().NoError(s.byHand(".", "stray.txt"))
	s.ErrorIs(s.byHand("web", "web/stray.txt"), types.UndeclaredOutputWritten)
}

func (s *installUndeclaredWriteSuite) TestAFileNoTargetDeclaresIsStillTheInstallsWrite() {
	err := s.install("web/restored.txt", "web/stray.txt")
	s.Require().ErrorIs(err, types.UndeclaredOutputWritten)
	s.Contains(err.Error(), "web/stray.txt")
	s.NotContains(err.Error(), "restored.txt", "only the undeclared file is named")
}

// keysAlikeUnclaimed checks that a cache opened without claims keys step the same.
func (s *installUndeclaredWriteSuite) keysAlikeUnclaimed(step cache.Step) {
	ctx := s.T().Context()
	bare, err := cache.Open(ctx, s.T().TempDir())
	s.Require().NoError(err)
	claimed, _, err := s.m.cache.StepKey(ctx, &step)
	s.Require().NoError(err)
	unclaimed, _, err := bare.StepKey(ctx, &step)
	s.Require().NoError(err)
	s.Equal(unclaimed, claimed)
}

func (s *installUndeclaredWriteSuite) TestTheClaimsDoNotMoveTheInstallsKey() {
	s.keysAlikeUnclaimed(s.m.installStep(s.web, "typescript", "install", s.choice, nil, nil))
}

func (s *installUndeclaredWriteSuite) TestTheClaimsDoNotMoveATargetsKey() {
	s.keysAlikeUnclaimed(s.m.buildStep(s.web, "gen"))
}
