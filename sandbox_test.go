package magus

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sandbox"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

// openSandboxed opens a workspace whose magus.yaml sets the sandbox mode.
func openSandboxed(t *testing.T, mode types.SandboxMode) *Magus {
	t.Helper()
	root := writeWorkspace(t, map[string]string{
		"magusfile.buzz": "",
		"magus.yaml": fmt.Sprintf(`sandbox:
  mode: %s
`, string(mode)),
	})
	m, err := Open(t.Context(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func TestApplySandboxLeavesAnOffWorkspaceAlone(t *testing.T) {
	m := openSandboxed(t, types.SandboxModeOff)
	ctx, err := m.ApplySandbox(t.Context())
	require.NoError(t, err)
	assert.Nil(t, sandbox.PolicyFromContext(ctx))
	_, ok := std.LanguagesFromContext(ctx)
	assert.True(t, ok, "an off sandbox still installs the languages host modules read")
}

// Best-effort attaches the policy whatever the host: the binding checks and the env
// allowlist hold everywhere, and the kernel layer joins them where it can.
func TestApplySandboxAttachesTheWorkspacePolicy(t *testing.T) {
	m := openSandboxed(t, types.SandboxModeBestEffort)
	ctx, err := m.ApplySandbox(t.Context())
	require.NoError(t, err)
	p := sandbox.PolicyFromContext(ctx)
	require.NotNil(t, p)
	assert.Equal(t, types.SandboxModeBestEffort, p.Mode)
	assert.Equal(t, types.SandboxModeBestEffort, m.SandboxMode())
	_, ok := std.LanguagesFromContext(ctx)
	assert.True(t, ok)
}

// The daemon applies the sandbox for a run it adopted, and its own environment names
// nobody's lease, so the client's lease on ctx is the boundary the policy narrows to.
func TestApplySandboxNarrowsToTheLeaseOnTheContext(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(recorder.EnvBaggage, "")
	m := openSandboxed(t, types.SandboxModeBestEffort)
	store := jobs.NewStore(m.jobPlace())
	for _, id := range []string{"fleet/client", "fleet/daemon"} {
		_, err := store.Update(t.Context(), id, func(cur *jobtypes.Job) {
			*cur = jobtypes.Job{ID: id, Parent: "fleet/root", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"pkg/**"}}}
		})
		require.NoError(t, err)
	}
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=fleet/daemon")
	leaseOf := func(ctx context.Context) string {
		t.Helper()
		ctx, err := m.ApplySandbox(ctx)
		require.NoError(t, err)
		p := sandbox.PolicyFromContext(ctx)
		require.NotNil(t, p)
		return p.Lease
	}

	assert.Equal(t, "fleet/client", leaseOf(leased(t, t.Context(), "fleet/client")))
	assert.Equal(t, "fleet/daemon", leaseOf(t.Context()), "with no lease on ctx the environment's claim stands")

	// A stale checkout cannot clear the same rows through the SDK's workspace.
	lock := filepath.Join(m.Root(), "internal/commands/testdata/api.lock")
	require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o755))
	require.NoError(t, os.WriteFile(lock, []byte("stale"), 0o600))
	_, err := std.MagusClearJob(m.Context(jobtypes.WithoutLease(t.Context())))
	require.ErrorIs(t, err, types.WorkspaceNeedsNewerMagus)
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	assert.Len(t, rows, 2)
}

// Required is refused where the kernel cannot confine the children, before any run
// starts, rather than at the first child.
func TestApplySandboxRefusesARequiredWorkspaceTheKernelCannotConfine(t *testing.T) {
	if level, err := scissors.Probe(); err == nil && level >= scissors.RequiredLevel {
		t.Skipf("the %s at level %d confines children here", kernelLayer(runtime.GOOS), level)
	}
	m := openSandboxed(t, types.SandboxModeRequired)
	_, err := m.ApplySandbox(t.Context())
	require.ErrorIs(t, err, types.SandboxRequired)
	assert.ErrorContains(t, err, "sandbox mode is required for /")
}

// MGS2005 is said once, by the invocation a person started, and never by a nested magus.
func TestWarnKernelUnavailableOncePerTopLevelInvocation(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	warnedKernelUnavailable = sync.Once{}
	t.Cleanup(func() { warnedKernelUnavailable = sync.Once{} })
	ctx := context.Background()

	t.Setenv("MAGUS_LEVEL", "1")
	warnKernelUnavailable(ctx)
	assert.Empty(t, buf.String(), "a nested magus stays quiet")

	t.Setenv("MAGUS_LEVEL", "0")
	warnKernelUnavailable(ctx)
	warnKernelUnavailable(ctx)
	assert.Contains(t, buf.String(), string(types.SandboxUnsupported))
	assert.Equal(t, 1, strings.Count(buf.String(), kernelLayer(runtime.GOOS)+" unavailable"), "once per process")
}

// Partial confinement is said once, naming what is missing, and never by a nested magus.
func TestWarnKernelPartialOncePerTopLevelInvocation(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	warnedKernelPartial = sync.Once{}
	t.Cleanup(func() { warnedKernelPartial = sync.Once{} })
	ctx := context.Background()
	why := &sandbox.PartialError{Missing: "denying truncation"}

	t.Setenv("MAGUS_LEVEL", "1")
	warnKernelPartial(ctx, why)
	assert.Empty(t, buf.String(), "a nested magus stays quiet")

	t.Setenv("MAGUS_LEVEL", "0")
	warnKernelPartial(ctx, fmt.Errorf("wrapped: %w", why))
	warnKernelPartial(ctx, why)
	assert.Equal(t, 1, strings.Count(buf.String(), "denying truncation"), "once per process")
}

// MGS2005 names the layer the host lacks, never landlock where Seatbelt is the layer.
func TestKernelLayerNamesThePlatformsSandbox(t *testing.T) {
	assert.Equal(t, "kernel sandbox (landlock)", kernelLayer("linux"))
	assert.Equal(t, "kernel sandbox (Seatbelt)", kernelLayer("darwin"))
	assert.Equal(t, "kernel sandbox", kernelLayer("windows"))
}

// A nested magus can grant a target nothing its script's domain lacks.
type ScriptSandboxSuite struct {
	suite.Suite
	m       *Magus
	granted string
}

func TestScriptSandboxSuite(t *testing.T) {
	suite.Run(t, new(ScriptSandboxSuite))
}

func (s *ScriptSandboxSuite) SetupTest() {
	s.granted = s.T().TempDir()
	root := writeWorkspace(s.T(), map[string]string{
		"magusfile.buzz": fmt.Sprintf(`import "magus";

magus\project({"targets": {"test": {"sandbox": {"allow": [{"path": %q, "mode": "ro"}]}}}});

export fun test(ctx: magus\Context, args: [str]) > void {}
`, s.granted),
		"magus.yaml": "sandbox:\n  mode: best-effort\n",
	})
	m, err := Open(s.T().Context(), root, WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = m.Close() })
	s.m = m
}

func (s *ScriptSandboxSuite) TestTargetSandboxesKeysEachByProjectAndTarget() {
	got := s.m.TargetSandboxes()
	s.Require().Len(got, 1)
	s.Contains(got, ".:test")
}

func (s *ScriptSandboxSuite) TestANestedMagusReadsWhatATargetDeclares() {
	ctx, err := s.m.ApplySandbox(s.T().Context())
	s.Require().NoError(err)
	nested := sandbox.PolicyFromContext(ctx).ForNestedMagus()
	s.NoError(nested.CheckRead(ctx, filepath.Join(s.granted, "f")))
}

func (s *ScriptSandboxSuite) TestANestedMagusReachesNeitherMagusStateNorSockets() {
	state, sockets := s.T().TempDir(), s.T().TempDir()
	s.T().Setenv("XDG_STATE_HOME", state)
	s.T().Setenv("XDG_RUNTIME_DIR", sockets)
	ctx, err := s.m.ApplySandbox(s.T().Context())
	s.Require().NoError(err)
	nested := sandbox.PolicyFromContext(ctx).ForNestedMagus()
	for _, f := range []string{
		filepath.Join(state, "magus", "buzz-bytecode.key"),
		filepath.Join(sockets, "magus", "broker-v1alpha1.sock.handshake"),
	} {
		s.Error(nested.CheckRead(ctx, f), f)
		s.Error(nested.CheckWrite(ctx, f), f)
	}
}

func (s *ScriptSandboxSuite) TestAScriptsOwnExecLeavesTargetsToTheirSteps() {
	ctx, err := s.m.ApplySandbox(s.T().Context())
	s.Require().NoError(err)
	s.Error(sandbox.PolicyFromContext(ctx).CheckRead(ctx, filepath.Join(s.granted, "f")))
}

// leased is ctx carrying lease.
func leased(t testing.TB, ctx context.Context, lease string) context.Context {
	t.Helper()
	ctx, err := jobtypes.WithLease(ctx, lease)
	require.NoError(t, err)
	return ctx
}

func TestSpliceApplyThroughBuzzLease(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := testkit.NewRepository(t, map[string]string{"magusfile.buzz": "", "magus.yaml": "sandbox:\n  mode: best-effort\n"})
	root := repo.Root()
	m, err := Open(t.Context(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	const lease = "splice/writer"
	const allowed = "pkg/allowed.txt"
	require.NoError(t, os.Mkdir(filepath.Join(root, "pkg"), 0o755))
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: m.CacheDir(), Root: root})
	_, err = store.Update(t.Context(), lease, func(cur *jobtypes.Job) {
		*cur = jobtypes.Job{ID: lease, Parent: "splice/root", State: jobtypes.StateRunning, Authority: repo.Head(), CheckoutRoot: root, Registered: 1, Paths: jobtypes.Paths{Write: []string{allowed}}}
	})
	require.NoError(t, err)
	ctx, err := m.ApplySandbox(leased(t, t.Context(), lease))
	require.NoError(t, err)
	const script = `import "magus";
import "splice";
import "result";
export fun apply(ctx: magus\Context, args: [str]) > str {
    final change = splice\create(args[0], "written");
    final outcome: result\Result::<splice\Applied> = splice\apply(splice\plan([change]));
    if (outcome.error != null) {
        return outcome.error!.code + ": " + outcome.error!.message;
    }
    return outcome.value!.written[0].path;
}
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte(script), 0o644))
	// Only the hook judges agent authoring; in process the lease alone grades a write.
	require.NoError(t, std.FsWriteFile(ctx, filepath.Join(root, allowed), "raw"))
	require.NoError(t, os.Remove(filepath.Join(root, allowed)))
	got, err := interp.RunDir(ctx, root, "apply", []string{allowed})
	require.NoError(t, err)
	require.Equal(t, allowed, got)
	body, err := os.ReadFile(filepath.Join(root, allowed))
	require.NoError(t, err)
	assert.Equal(t, "written", string(body))

	got, err = interp.RunDir(ctx, root, "apply", []string{"denied.txt"})
	require.NoError(t, err)
	assert.Contains(t, got, string(types.EditPlanRefused))
	assert.NoFileExists(t, filepath.Join(root, "denied.txt"))
}
