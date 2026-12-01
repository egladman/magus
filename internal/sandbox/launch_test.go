package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/config"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
)

// Kernel confines through the module, and only a command it can rewrite whole.
type KernelSuite struct{ suite.Suite }

func TestKernelSuite(t *testing.T) { suite.Run(t, new(KernelSuite)) }

// macOS confines natively, so required runs there rather than refusing.
func (s *KernelSuite) TestRequiredRunsOnMacOS() {
	requireSeatbelt(s.T())
	ok, err := (&Policy{Mode: types.SandboxModeRequired, Workspace: "/ws"}).KernelConfines()
	s.Require().NoError(err)
	s.True(ok)
}

func (s *KernelSuite) TestSupportedAgreesWithTheModule() {
	level, err := scissors.Probe()
	ok, why := Kernel{}.Supported(s.T().Context())
	s.Equal(err == nil && level >= 1, ok)
	s.Equal(err == nil && level >= scissors.RequiredLevel, ok && why == nil)
}

// kernelAt is a policy confining through a Kernel whose host answers level and err.
func kernelAt(mode types.SandboxMode, level int, err error) *Policy {
	return BuildPolicy(PolicyOptions{Mode: mode, Workspace: "/ws"},
		WithConfiner(Kernel{probe: func() (int, error) { return level, err }}))
}

func (s *KernelSuite) TestWithoutAKernelSandbox() {
	ok, err := kernelAt(types.SandboxModeBestEffort, 0, &scissors.UnsupportedError{}).KernelConfines()
	s.Require().NoError(err)
	s.False(ok)

	_, err = kernelAt(types.SandboxModeRequired, 0, &scissors.UnsupportedError{}).KernelConfines()
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.ErrorContains(err, "unsupported", "the refusal names the host's answer")
}

func (s *KernelSuite) TestBelowTheRequiredLevel() {
	if scissors.RequiredLevel <= 1 {
		s.T().Skipf("%s has no partial level: it confines or it does not", runtime.GOOS)
	}
	ok, err := kernelAt(types.SandboxModeBestEffort, scissors.RequiredLevel-1, nil).KernelConfines()
	s.Require().NoError(err)
	s.True(ok, "best-effort takes an old kernel's partial confinement")

	_, err = kernelAt(types.SandboxModeRequired, scissors.RequiredLevel-1, nil).KernelConfines()
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.ErrorContains(err, "below the")

	_, why := Kernel{probe: func() (int, error) { return scissors.RequiredLevel - 1, nil }}.Supported(s.T().Context())
	var partial *PartialError
	s.Require().ErrorAs(why, &partial)
	s.Contains(partial.Missing, "truncation")
}

func (s *KernelSuite) TestAtTheRequiredLevel() {
	ok, err := kernelAt(types.SandboxModeRequired, scissors.RequiredLevel, nil).KernelConfines()
	s.Require().NoError(err)
	s.True(ok)
}

func (s *KernelSuite) TestEveryRuleMagusBuildsHasABindMode() {
	binds, err := (&Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{
		{Path: "/ro", Read: true},
		{Path: "/rw", Read: true, Write: true, Create: true},
		{Path: "/rx", Read: true, Exec: true},
		{Path: "/rwx", Read: true, Write: true, Exec: true},
	}}}).Rules().binds()
	s.Require().NoError(err)
	s.Equal([]scissors.Bind{
		{Path: "/ro", Mode: "ro"},
		{Path: "/rw", Mode: "rw", Create: true},
		{Path: "/rx", Mode: "rx"},
		{Path: "/rwx", Mode: "rwx"},
	}, binds)
}

func (s *KernelSuite) TestAWriteWithoutReadHasNoBindMode() {
	_, err := (&Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: "/w", Write: true}}}}).Rules().binds()
	s.ErrorContains(err, "without read")
}

// Kernel confines first: a command already carrying files would have them shifted.
func (s *KernelSuite) TestItRefusesACommandThatCarriesFiles() {
	cmd := exec.Command("/bin/true")
	cmd.ExtraFiles = []*os.File{os.Stdin}
	_, err := Kernel{}.Confine(cmd, Rules{})
	s.ErrorContains(err, "confines first")
}

// A link planted on a rule path after the policy was built grants nothing.
func (s *KernelSuite) TestItRefusesARulePathThatNowResolvesElsewhere() {
	planted := filepath.Join(filesystem.ResolveRulePath(s.T().TempDir()), "cache")
	s.Require().NoError(os.Symlink(s.T().TempDir(), planted))
	_, err := kernelPolicy(Rules{Read: []string{planted}, Write: []string{planted}})
	s.ErrorContains(err, "planted")
}

// requireSeatbelt skips t off macOS, and where sandbox-exec cannot apply a profile. On
// Linux a confined child needs the launcher, which this package's test binary does not
// serve.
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
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
	release, err := p.Confine(t.Context(), cmd)
	if err != nil {
		t.Fatalf("confine sh: %v", err)
	}
	defer release()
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
