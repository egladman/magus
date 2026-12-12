package magus

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/queue"
	queuetypes "github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
)

// suppliedEnvSuite starts children the way a spell op does, through spawn.SupplyEnv.
type suppliedEnvSuite struct {
	suite.Suite
	dir string
}

func TestSuppliedEnv(t *testing.T) { suite.Run(t, new(suppliedEnvSuite)) }

func (s *suppliedEnvSuite) SetupTest() { s.dir = testkit.NewWorkspace(s.T()).Root() }

func supplyScript(script string) map[string]spells.Command {
	return map[string]spells.Command{"TOOL_ROOT": {Bin: "sh", Args: []string{"-c", script}}}
}

// step is ctx inside a run of a project binding "tool", which supplies env, and "other".
func (s *suppliedEnvSuite) step(ctx context.Context, env map[string]spells.Command) context.Context {
	return withEnvSupplier(testkit.WithEnvResolver(ctx), &types.Project{Path: "lib", Dir: s.dir, ResolvedSpells: []*spells.Spell{
		spells.NewSpell("tool", spells.WithSuppliedEnv(env)), spells.NewSpell("other"),
	}})
}

// toolRoot is what a child of an op of spell sees for the supplied variable.
func (s *suppliedEnvSuite) toolRoot(ctx context.Context, spell string) string {
	ctx, err := spawn.SupplyEnv(ctx, spell)
	s.Require().NoError(err)
	res, err := spawn.Exec(ctx, "sh", []string{"-c", `echo "$TOOL_ROOT"`}, spawn.ExecOptions{Dir: s.dir, Capture: true, Quiet: true})
	s.Require().NoError(err, res.Stderr)
	return strings.TrimSpace(res.Stdout)
}

func (s *suppliedEnvSuite) TestReplacesAWrongInheritedValue() {
	s.T().Setenv("TOOL_ROOT", "/wrong")
	ctx := s.step(s.T().Context(), supplyScript(`echo "right, asked with [$TOOL_ROOT]"`))
	s.Equal("right, asked with []", s.toolRoot(ctx, "tool"))
}

func (s *suppliedEnvSuite) TestReplacesAValueTheSandboxPassesThrough() {
	policy := sandbox.BuildPolicy(sandbox.PolicyOptions{
		Mode: types.SandboxModeBestEffort, Workspace: s.dir, TempDir: s.T().TempDir(),
		Environ: []string{"PATH=" + os.Getenv("PATH"), "TOOL_ROOT=/wrong"},
		Sandbox: spells.Sandbox{Env: spells.SandboxEnv{Passthrough: []string{"TOOL_ROOT"}}},
	})
	ctx := s.step(sandbox.WithPolicy(s.T().Context(), policy), supplyScript(`echo "right, asked with [$TOOL_ROOT]"`))
	s.Equal("right, asked with []", s.toolRoot(ctx, "tool"))
}

func (s *suppliedEnvSuite) TestAsksInTheProjectDirectoryOncePerProject() {
	env := supplyScript("echo ran >> asked; pwd")
	first := s.toolRoot(s.step(s.T().Context(), env), "tool")
	s.Equal(filepath.Base(s.dir), filepath.Base(first))
	s.Equal(first, s.toolRoot(s.step(s.T().Context(), env), "tool"))
	asked, err := os.ReadFile(filepath.Join(s.dir, "asked"))
	s.Require().NoError(err)
	s.Equal("ran\n", string(asked))
}

func (s *suppliedEnvSuite) TestAsksNothingUntilAnOpOfThatSpell() {
	s.T().Setenv("TOOL_ROOT", "/inherited")
	ctx := s.step(s.T().Context(), supplyScript("touch asked; echo right"))
	s.Equal("/inherited", s.toolRoot(ctx, "other"))
	s.NoFileExists(filepath.Join(s.dir, "asked"))
	s.Equal("right", s.toolRoot(ctx, "tool"))
}

func (s *suppliedEnvSuite) TestAFailingCommandNamesItselfAndItsStderr() {
	_, err := spawn.SupplyEnv(s.step(s.T().Context(), supplyScript("echo no toolchain here >&2; exit 3")), "tool")
	s.Require().ErrorIs(err, types.SuppliedEnvFailed)
	s.ErrorContains(err, "TOOL_ROOT")
	s.ErrorContains(err, "`sh -c echo no toolchain here >&2; exit 3`")
	s.ErrorContains(err, ": no toolchain here")
}

func (s *suppliedEnvSuite) TestAnEmptyAnswerFails() {
	_, err := spawn.SupplyEnv(s.step(s.T().Context(), supplyScript("echo not set up >&2")), "tool")
	s.Require().ErrorIs(err, types.SuppliedEnvFailed)
	s.ErrorContains(err, "printed nothing")
	s.ErrorContains(err, ": not set up")
}

func (s *suppliedEnvSuite) TestATraceAsksNothing() {
	ctx := s.step(types.WithTrace(s.T().Context()), supplyScript("touch asked; echo right"))
	_, err := spawn.SupplyEnv(ctx, "tool")
	s.Require().NoError(err)
	s.NoFileExists(filepath.Join(s.dir, "asked"))
}

// suppliedWorkspace is a repository whose root binds a spell supplying TOOL_ROOT. The
// spell's command leaves the file asked behind, and its show target the file seen.
func (s *suppliedEnvSuite) suppliedWorkspace() string {
	return testkit.NewRepository(s.T(), map[string]string{
		".gitignore": ".magus/\nasked\nseen\n",
		"spells/rooted.buzz": `import "magus/spell";
export fun mgs_getName() > str { return "rooted"; }
export fun mgs_getSandbox() > Sandbox { return Sandbox{env = SandboxEnv{passthrough = ["ROOTED_HOME"]}}; }
export fun mgs_getSuppliedEnv() > {str: Command} {
    return {"TOOL_ROOT": Command{bin = "sh", args = ["-c", "echo ran >> asked; echo right"]}};
}
fun show(target: Target) > Command { return Command{bin = "sh", args = ["-c", "echo $TOOL_ROOT > seen"]}; }
export fun mgs_listTargets() > {str: fun(Target) Command} { return {"show": show}; }
`,
		"magusfile.buzz": `import "magus";
import "spells/rooted";
magus\project({"spells": [rooted]});
export fun ci(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["asked", "seen"]);
    rooted["show"](ctx);
}
`,
	}).Root()
}

func (s *suppliedEnvSuite) read(root, name string) string {
	got, err := os.ReadFile(filepath.Join(root, name))
	s.Require().NoError(err)
	return string(got)
}

func (s *suppliedEnvSuite) TestOnlyARunAsksNeverLoadGraphOrDescribe() {
	s.T().Setenv("TOOL_ROOT", "/wrong")
	ctx, root := s.T().Context(), s.suppliedWorkspace()
	m, err := Open(ctx, root, WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = m.Close() })
	ci := types.Target{Path: ".", Name: "ci"}

	plan, err := m.EvaluateTarget(ctx, ci)
	s.Require().NoError(err)
	s.NotEmpty(plan)
	_, err = m.EvaluateProjects(ctx)
	s.Require().NoError(err)
	_, err = m.ListTargets(ctx)
	s.Require().NoError(err)
	_, err = m.TargetGraph(ctx)
	s.Require().NoError(err)
	_, err = m.ClassifyFiles(ctx, []string{"magusfile.buzz"})
	s.Require().NoError(err)
	s.NoFileExists(filepath.Join(root, "asked"))

	s.Require().NoError(m.Run(ctx, []types.Target{ci}))
	s.Equal("ran\n", s.read(root, "asked"))
	s.Equal("right\n", s.read(root, "seen"))
}

// The queue's own process loads the base and starts a hook on its spells' grants. It holds
// the grants alone, so the command is left to the magus inside the hook's sandbox.
func (s *suppliedEnvSuite) TestTheQueuesProcessNeverSeesTheCommand() {
	ctx, root := testkit.WithEnvResolver(s.T().Context()), s.suppliedWorkspace()
	m, err := Open(ctx, root, WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = m.Close() })
	bound := m.Get(".").ResolvedSpells
	s.Require().Contains(slices.Collect(maps.Keys(spells.Sandboxes(bound))), "rooted")
	s.Require().NotEmpty(suppliedEnv(m.Get("."), "rooted"), "the command is there for the queue to see")

	env := queue.HookEnv{Spells: spells.Sandboxes(bound)}
	s.NotContains(fmt.Sprintf("%+v", env), "echo ran >> asked")
	box := s.T().TempDir()
	cand := queuetypes.Candidate{Commit: "c", Dir: s.dir, Home: filepath.Join(box, "home"), TempDir: filepath.Join(box, "tmp")}
	s.Require().NoError(os.Mkdir(cand.Home, 0o700))
	s.Require().NoError(os.Mkdir(cand.TempDir, 0o700))
	res, err := queue.CommandGate(queue.Command{"sh", "-c", `echo "[$TOOL_ROOT]" > seen`, "hook"}, env, nil).Validate(ctx, cand, []string{"."})
	s.Require().NoError(err)
	s.True(res.Green, "%+v", res)
	s.Equal("[]\n", s.read(s.dir, "seen"))
	s.NoFileExists(filepath.Join(s.dir, "asked"))
	s.NoFileExists(filepath.Join(root, "asked"))
}

// A -trimpath test binary has no toolchain root built in, so it finds one only in its
// environment.
func (s *suppliedEnvSuite) TestATrimpathTestBinarySeesARootItsCallerLacks() {
	if _, err := exec.LookPath("go"); err != nil {
		s.T().Skip("needs go on PATH")
	}
	// A version manager's shim sets the root itself, so the go beside the toolchain runs.
	root, err := exec.Command("go", "env", "GOROOT").Output()
	s.Require().NoError(err)
	s.T().Setenv("PATH", fmt.Sprintf("%s%c%s", filepath.Join(strings.TrimSpace(string(root)), "bin"), os.PathListSeparator, os.Getenv("PATH")))
	s.T().Setenv("GOROOT", "")
	s.T().Setenv("GOFLAGS", "")
	s.T().Setenv("GOWORK", "off")
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, "go.mod"), []byte("module example.com/lib\n\ngo 1.26\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, "lib_test.go"), []byte(`package lib

import (
	"os"
	"testing"
)

func TestRoot(t *testing.T) {
	if os.Getenv("GOROOT") == "" {
		t.Fatal("no root")
	}
}
`), 0o644))
	ctx := s.step(s.T().Context(), map[string]spells.Command{"GOROOT": {Bin: "go", Args: []string{"env", "GOROOT"}}})
	test := func(ctx context.Context) (string, error) {
		res, err := spawn.Exec(ctx, "go", []string{"test", "-count=1", "-trimpath", "./..."}, spawn.ExecOptions{Dir: s.dir, Capture: true, Quiet: true})
		return res.Stdout, err
	}
	out, err := test(ctx)
	s.Require().Error(err, out)
	s.Contains(out, "no root")

	ctx, err = spawn.SupplyEnv(ctx, "tool")
	s.Require().NoError(err)
	out, err = test(ctx)
	s.Require().NoError(err, out)
}
