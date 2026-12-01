package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/config"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
)

// Best-effort takes the kernel layer wherever there is one and runs without it where
// there is not; required refuses below the module's RequiredLevel.
type KernelConfinesSuite struct{ suite.Suite }

func TestKernelConfinesSuite(t *testing.T) { suite.Run(t, new(KernelConfinesSuite)) }

func answering(mode types.SandboxMode, level int, err error) *Policy {
	return &Policy{Mode: mode, Workspace: "/ws", probe: func() (int, error) { return level, err }}
}

func (s *KernelConfinesSuite) TestANilPolicyConfinesNothing() {
	var off *Policy
	ok, err := off.KernelConfines()
	s.Require().NoError(err)
	s.False(ok)
}

func (s *KernelConfinesSuite) TestWithoutAKernelSandbox() {
	ok, err := answering(types.SandboxModeBestEffort, 0, &scissors.UnsupportedError{}).KernelConfines()
	s.Require().NoError(err)
	s.False(ok)

	_, err = answering(types.SandboxModeRequired, 0, &scissors.UnsupportedError{}).KernelConfines()
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.ErrorContains(err, "/ws")
	s.ErrorContains(err, "unsupported", "the refusal names the host's answer")
}

func (s *KernelConfinesSuite) TestBelowTheRequiredLevel() {
	if scissors.RequiredLevel <= 1 {
		s.T().Skipf("%s has no partial level: it confines or it does not", runtime.GOOS)
	}
	ok, err := answering(types.SandboxModeBestEffort, scissors.RequiredLevel-1, nil).KernelConfines()
	s.Require().NoError(err)
	s.True(ok, "best-effort takes an old kernel's partial confinement")

	_, err = answering(types.SandboxModeRequired, scissors.RequiredLevel-1, nil).KernelConfines()
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.ErrorContains(err, "below the")
}

func (s *KernelConfinesSuite) TestAtTheRequiredLevel() {
	ok, err := answering(types.SandboxModeRequired, scissors.RequiredLevel, nil).KernelConfines()
	s.Require().NoError(err)
	s.True(ok)
}

// macOS confines natively, so required runs there rather than refusing.
func (s *KernelConfinesSuite) TestRequiredRunsOnMacOS() {
	requireSeatbelt(s.T())
	ok, err := (&Policy{Mode: types.SandboxModeRequired, Workspace: "/ws"}).KernelConfines()
	s.Require().NoError(err)
	s.True(ok)
}

// Command hands the module the policy's rules under its mode.
type CommandSuite struct{ suite.Suite }

func TestCommandSuite(t *testing.T) { suite.Run(t, new(CommandSuite)) }

func (s *CommandSuite) TestANilPolicyIsPlain() {
	cmd, err := Command(s.T().Context(), nil, "true")
	s.Require().NoError(err)
	s.Equal([]string{"true"}, cmd.Args)
	s.Empty(cmd.ExtraFiles)
}

func (s *CommandSuite) TestAHostThatCannotConfine() {
	cmd, err := Command(s.T().Context(), answering(types.SandboxModeBestEffort, 0, &scissors.UnsupportedError{}), "true")
	s.Require().NoError(err)
	s.Equal([]string{"true"}, cmd.Args, "best-effort runs the child plainly")

	cmd, err = Command(s.T().Context(), answering(types.SandboxModeRequired, 0, &scissors.UnsupportedError{}), "true")
	var unconfined *scissors.UnconfinedError
	s.Require().ErrorAs(err, &unconfined, "required never starts the child unconfined")
	s.Nil(cmd)
}

// requireModuleMode checks that mode reaches the module as want, on a host that cannot
// confine.
func (s *CommandSuite) requireModuleMode(mode types.SandboxMode, want scissors.Mode) {
	confined, err := answering(mode, 0, nil).confinement()
	s.Require().NoError(err)
	ok, err := confined.Confines()
	s.False(ok)
	var unconfined *scissors.UnconfinedError
	s.Require().ErrorAs(err, &unconfined, "%s says it cannot confine the host", mode)
	s.Equal(want, unconfined.Mode, mode)
}

func (s *CommandSuite) TestRequiredStaysRequired() {
	s.requireModuleMode(types.SandboxModeRequired, scissors.Required)
}

func (s *CommandSuite) TestBestEffortStaysBestEffort() {
	s.requireModuleMode(types.SandboxModeBestEffort, scissors.BestEffort)
}

func (s *CommandSuite) TestOffAssembledByHandIsBestEffort() {
	s.requireModuleMode(types.SandboxModeOff, scissors.BestEffort)
}

func (s *CommandSuite) TestEveryRuleMagusBuildsHasABindMode() {
	p := &Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{
		{Path: "/ro", Read: true},
		{Path: "/rw", Read: true, Write: true, Create: true},
		{Path: "/rx", Read: true, Exec: true},
		{Path: "/rwx", Read: true, Write: true, Exec: true},
	}}, Lease: "fleet/w1"}
	confined, err := p.confinement()
	s.Require().NoError(err)
	s.Equal(p.FS.Rules, confined.Rules())
	id, _ := confined.Lease()
	s.Equal("fleet/w1", id)
}

func (s *CommandSuite) TestAWriteWithoutReadHasNoBindMode() {
	_, err := (&Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: "/w", Write: true}}}}).confinement()
	s.ErrorContains(err, "without read")
}

// requireSeatbelt skips t off macOS, and where sandbox-exec cannot apply a profile,
// as inside another sandbox. On Linux a confined child needs the launcher, which
// this package's test binary does not serve.
func requireSeatbelt(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("confines through sandbox-exec on macOS only")
	}
	if _, err := scissors.Probe(); err != nil {
		t.Skipf("sandbox-exec cannot confine here: %v", err)
	}
}

// runConfined runs script under sh, confined to p, with p's environment. A nonzero
// exit is an error carrying the script's stderr.
func runConfined(t *testing.T, p *Policy, script string) error {
	t.Helper()
	cmd, err := Command(t.Context(), p, "/bin/sh", "-c", script)
	if err != nil {
		t.Fatalf("confine sh: %v", err)
	}
	cmd.Env = p.BaseEnv
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// A child of a workspace policy writes its grants and nothing else, and keeps the
// cache dir and its private temp dir.
type ConfinedChildSuite struct {
	suite.Suite
	root, cacheDir string
	p              *Policy
}

func TestConfinedChildSuite(t *testing.T) { suite.Run(t, new(ConfinedChildSuite)) }

func (s *ConfinedChildSuite) SetupTest() {
	requireSeatbelt(s.T())
	s.root = filesystem.ResolveRulePath(s.T().TempDir())
	s.cacheDir = filesystem.ResolveRulePath(s.T().TempDir())
	s.p = fromConfig(s.T(), s.root, s.cacheDir, config.SandboxConfig{Mode: types.SandboxModeRequired})
	ok, err := s.p.KernelConfines()
	s.Require().NoError(err)
	s.Require().True(ok)
}

func (s *ConfinedChildSuite) TestItWritesTheWorkspace() {
	s.Require().NoError(runConfined(s.T(), s.p, "echo y > "+filepath.Join(s.root, "out")))
	s.FileExists(filepath.Join(s.root, "out"))
}

func (s *ConfinedChildSuite) TestItCannotWriteOutsideItsGrants() {
	outside := filepath.Join(filesystem.ResolveRulePath(s.T().TempDir()), "out")
	s.Error(runConfined(s.T(), s.p, "echo y > "+outside))
	s.NoFileExists(outside)
}

func (s *ConfinedChildSuite) TestItCannotReadOutsideItsGrants() {
	secret := filepath.Join(filesystem.ResolveRulePath(s.T().TempDir()), "secret")
	s.Require().NoError(os.WriteFile(secret, []byte("s3cret"), 0o600))
	s.Error(runConfined(s.T(), s.p, "cat "+secret))
}

func (s *ConfinedChildSuite) TestItKeepsTheCacheDir() {
	s.Require().NoError(runConfined(s.T(), s.p, "echo y > "+filepath.Join(s.cacheDir, "entry")))
	s.FileExists(filepath.Join(s.cacheDir, "entry"))
}

func (s *ConfinedChildSuite) TestItKeepsItsPrivateTempDir() {
	s.Require().NoError(runConfined(s.T(), s.p, `f=$(mktemp "$TMPDIR/x.XXXXXX") && echo y > "$f" && sh -c "cat $f"`))
}
