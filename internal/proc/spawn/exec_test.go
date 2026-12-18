package spawn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/proc/environ"
	"github.com/egladman/magus/internal/sandbox"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// withTestResolver gives ctx the resolver Exec requires before it hands back captured
// output: with none it refuses rather than return text it could not redact.
func withTestResolver(ctx context.Context) context.Context {
	return testkit.WithEnvResolver(ctx)
}

// TestExecRedactsSecretsFromEveryCapturedPath is the regression for two leaks found in
// review AFTER the feature was reported working off a terminal-only check:
//
//   - Capture buffers stdout/stderr through a MultiWriter that never reached the tap,
//     and ExecResult is what a magusfile, MCP, and the output store all read.
//   - Quiet replaces the tap with io.Discard, so a captured-and-quiet exec had no
//     redaction on any path at all.
//
// Both variants run here because Quiet is the one that leaves zero other coverage.
func TestExecRedactsSecretsFromEveryCapturedPath(t *testing.T) {
	ctx := testkit.WithEnvResolver(t.Context())
	t.Setenv("MAGUS_TEST_LEAK_TOKEN", "ghp_never_capture_me")
	_, err := secrets.ResolverFromContext(ctx).Read(ctx, "MAGUS_TEST_LEAK_TOKEN")
	require.NoError(t, err)

	for _, quiet := range []bool{false, true} {
		res, err := Exec(ctx, "sh",
			[]string{"-c", "echo tok=ghp_never_capture_me; echo tok=ghp_never_capture_me >&2"},
			ExecOptions{Dir: ".", Capture: true, Quiet: quiet})
		require.NoError(t, err)

		assert.NotContains(t, res.Stdout, "ghp_never_capture_me", "quiet=%v stdout", quiet)
		assert.NotContains(t, res.Stderr, "ghp_never_capture_me", "quiet=%v stderr", quiet)
		assert.Contains(t, res.Stdout, "tok=***", "quiet=%v", quiet)

		// BuzzObject is the exact value handed back to a magusfile.
		assert.NotContains(t, res.BuzzObject()["stdout"].(string), "ghp_never_capture_me")
	}
}

// TestExecCaptureWithoutAResolverRefuses pins that captured output is never returned
// unredacted: a context with no resolver is an error, not a pass-through.
func TestExecCaptureWithoutAResolverRefuses(t *testing.T) {
	res, err := Exec(t.Context(), "sh", []string{"-c", "echo plain output"},
		ExecOptions{Dir: ".", Capture: true, Quiet: true})
	var noResolver *secrets.NoResolverError
	require.ErrorAs(t, err, &noResolver)
	assert.Empty(t, res.Stdout)
}

// TestExecWithoutCaptureNeedsNoResolver pins that only a captured run needs the resolver.
func TestExecWithoutCaptureNeedsNoResolver(t *testing.T) {
	_, err := Exec(t.Context(), "sh", []string{"-c", "echo plain output"},
		ExecOptions{Dir: ".", Quiet: true})
	require.NoError(t, err)
}

// TestExecCapturesOutputWithNoTrailingNewline is the regression for a corruption a
// redaction writer introduced: its held-back tail was flushed in a defer that ran AFTER
// the capture buffers were read, so anything past the last newline vanished. It hit every
// run, not only ones touching a secret: `printf` came back empty.
func TestExecCapturesOutputWithNoTrailingNewline(t *testing.T) {
	res, err := Exec(withTestResolver(t.Context()), "printf", []string{"v1.2.3"},
		ExecOptions{Dir: ".", Capture: true, Quiet: true})
	require.NoError(t, err)
	assert.Equal(t, "v1.2.3", res.Stdout, "unterminated output must survive")
}

// TestExecClassifiesAMissingBinary covers Exec specifically, because Exec is the path
// every real caller takes (internal/interp/bindings/command.go's spell-op dispatch,
// std/os.go's proc\exec, std/magus.go, internal/service/journal.go). A missing tool is
// common enough that its classification should be checked directly, not left to the
// real-subprocess coverage below alone.
//
// Both name shapes, because only the bare one is exec.ErrNotFound: a path-form name
// never reaches LookPath and arrives as ENOENT instead, so matching one pattern left
// the other unclassified.
func TestExecClassifiesAMissingBinary(t *testing.T) {
	for _, name := range []string{"magus-no-such-binary-xyzzy", "./magus-no-such-binary-xyzzy"} {
		_, err := Exec(t.Context(), name, nil, ExecOptions{Dir: ".", Quiet: true})

		require.Error(t, err, name)
		assert.ErrorIs(t, err, types.ToolNotOnPath, "%s: classified as MGS3003, matching std/os.go's os\\which()", name)
	}
}

// TestExecMissingBinaryStaysUnwrappable pins wrap transparency: a caller matching the
// stdlib sentinel directly, rather than through types.ToolNotOnPath, must keep working
// through the diagnostic wrap.
func TestExecMissingBinaryStaysUnwrappable(t *testing.T) {
	_, err := Exec(t.Context(), "magus-no-such-binary-xyzzy", nil, ExecOptions{Dir: ".", Quiet: true})

	require.Error(t, err)
	assert.ErrorIs(t, err, exec.ErrNotFound, "the underlying *exec.Error stays reachable")
}

// TestExecConsultsTheStepGate is the regression for --step being a silent no-op. The
// gate is installed by `magus run/x/affected --step` on the run's root ctx, but only
// the old run.Run consulted it, and nothing in production called run.Run; every
// subprocess forks through Exec. So the flag forced concurrency to 1, demanded a TTY,
// and then ran everything without ever prompting.
func TestExecConsultsTheStepGate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		action  StepAction
		wantRun bool
		wantErr error
	}{
		{"step runs the command", StepActionStep, true, nil},
		{"continue runs the command", StepActionContinue, true, nil},
		{"skip does not run it", StepActionSkip, false, nil},
		{"abort does not run it", StepActionAbort, false, ErrAborted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := false
			ctx := WithStepGate(withTestResolver(t.Context()), func(_ context.Context, _ string, _ []string, _ string) StepAction {
				seen = true
				return tc.action
			})

			res, err := Exec(ctx, "printf", []string{"ran"}, ExecOptions{Dir: ".", Capture: true, Quiet: true})

			assert.True(t, seen, "the gate must be consulted before forking")
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantRun, res.Stdout == "ran", "command ran = %v", tc.wantRun)
		})
	}
}

// TestExecDoesNotClassifyAnExitedProcess guards classifyMissingBinary's `started`
// arm: a tool that RAN and failed for its own reasons must not be reported as a
// missing tool, however its error reads.
func TestExecDoesNotClassifyAnExitedProcess(t *testing.T) {
	_, err := Exec(t.Context(), "sh", []string{"-c", "cat /nonexistent-xyzzy; exit 1"},
		ExecOptions{Dir: ".", Quiet: true})

	require.Error(t, err)
	assert.NotErrorIs(t, err, types.ToolNotOnPath, "sh exists; its own ENOENT is not a missing tool")
}

// A sandboxed child's environment is the policy's, even an empty one: falling back to
// the host's would hand every secret in it to the child.
func TestChildEnvUnderAPolicyNeverInheritsTheHost(t *testing.T) {
	t.Setenv("MAGUS_TEST_HOST_SECRET", "s3cret")
	env, _ := childEnv(context.Background(), &sandbox.Policy{}, nil, firstExtraFD)
	for _, kv := range env {
		assert.False(t, strings.HasPrefix(kv, "MAGUS_TEST_HOST_SECRET="), "host env leaked: %s", kv)
	}
	env, _ = childEnv(context.Background(), nil, nil, firstExtraFD)
	assert.Contains(t, env, "MAGUS_TEST_HOST_SECRET=s3cret", "with the sandbox off the child inherits the host")
}

// A magusfile or spell that runs the bare word `magus` must get the binary running it.
// Without this a checkout's build handed its children whatever magus the inherited PATH
// held, an installed release too old to load the tree.
func TestChildEnvPutsTheRunningBinaryFirstOnPath(t *testing.T) {
	t.Setenv("PATH", "/usr/bin"+string(os.PathListSeparator)+"/bin")
	env, _ := childEnv(t.Context(), nil, nil, firstExtraFD)
	assert.Equal(t, []string{fmt.Sprintf("PATH=%s%c/usr/bin%c/bin", filepath.Dir(magusExe()), os.PathListSeparator, os.PathListSeparator)},
		envValues(env, "PATH"), "one PATH, the running binary's directory first")

	env, _ = childEnv(t.Context(), nil, []string{"PATH=/opt/target/bin"}, firstExtraFD)
	assert.Equal(t, "PATH=/opt/target/bin", envValues(env, "PATH")[len(envValues(env, "PATH"))-1],
		"a target that sets PATH itself keeps its own, which exec resolves as the last entry")
}

func TestWithSelfFirstOnPathResolvesAChildMagusToIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("resolves through sh")
	}
	self := filepath.Join(t.TempDir(), "magus")
	stale := filepath.Join(t.TempDir(), "magus")
	for _, bin := range []string{self, stale} {
		require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))
	}
	env := withSelfFirstOnPath([]string{fmt.Sprintf("PATH=%s:/usr/bin:/bin", filepath.Dir(stale))}, self)
	out, err := (&exec.Cmd{Path: "/bin/sh", Args: []string{"sh", "-c", "command -v magus"}, Env: env}).Output()
	require.NoError(t, err)
	assert.Equal(t, self, strings.TrimSpace(string(out)), "the spawning binary, not the one the inherited PATH held")

	assert.Equal(t, env, withSelfFirstOnPath(env, self), "already first: not prepended twice")
	assert.Equal(t, []string{"HOME=/h"}, withSelfFirstOnPath([]string{"HOME=/h"}, self),
		"no PATH stays none, or a shell would lose its default search path")
	assert.Equal(t, env, withSelfFirstOnPath(env, ""), "an unknown executable changes nothing")
}

func envValues(env []string, name string) []string {
	var out []string
	for _, kv := range env {
		if strings.HasPrefix(kv, name+"=") {
			out = append(out, kv)
		}
	}
	return out
}

// TestMain lets the test binary serve as the sandbox launcher: a confined Exec
// re-executes the running binary, which under go test is this one.
func TestMain(m *testing.M) {
	maybeForkTree()
	sandbox.MaybeLaunch()
	testkit.Main(m)
}

// Where the host confines, a policy's child is held by the kernel: cat cannot
// read a file outside the grant, though no binding ever sees that read. Without it
// best-effort still runs the child, and required refuses before anything starts.
func TestExecConfinesTheChildWhereTheKernelCan(t *testing.T) {
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("'cat' not available")
	}
	ws := t.TempDir()
	secretFile := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secretFile, []byte("s3cret"), 0o600))
	policy := func(mode types.SandboxMode) context.Context {
		p := sandbox.BuildPolicy(sandbox.PolicyOptions{Mode: mode, Workspace: ws, Environ: os.Environ(), GOOS: runtime.GOOS})
		return sandbox.WithPolicy(withTestResolver(t.Context()), p)
	}
	opts := ExecOptions{Dir: ws, Capture: true, Quiet: true}
	level, probeErr := scissors.Probe()
	confines := probeErr == nil && level >= scissors.RequiredLevel

	res, err := Exec(policy(types.SandboxModeBestEffort), "cat", []string{secretFile}, opts)
	if confines {
		assert.NotEqual(t, 0, res.Code, "the kernel refuses a read outside the grant")
		assert.NotContains(t, res.Stdout, "s3cret")
	} else {
		require.NoError(t, err)
		assert.Equal(t, "s3cret", res.Stdout, "best-effort without the kernel layer still runs the child")
	}

	res, err = Exec(policy(types.SandboxModeRequired), "cat", []string{secretFile}, opts)
	if !confines {
		require.ErrorIs(t, err, types.SandboxRequired)
		assert.False(t, res.Started, "nothing starts unconfined")
	} else {
		assert.NotEqual(t, 0, res.Code)
		assert.NotContains(t, res.Stdout, "s3cret")
	}
}

// exec runs a relative command from Dir, so the policy checks it there too: checked
// from this process's directory it would lie outside the workspace and be refused.
func TestExecChecksARelativeCommandWhereItRuns(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("'sh' not available")
	}
	ws := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ws, "tool.sh"), []byte("#!/bin/sh\necho ran\n"), 0o755))
	p := sandbox.BuildPolicy(sandbox.PolicyOptions{Mode: types.SandboxModeBestEffort, Workspace: ws, Environ: os.Environ(), GOOS: runtime.GOOS})
	res, err := Exec(sandbox.WithPolicy(withTestResolver(t.Context()), p), "./tool.sh", nil, ExecOptions{Dir: ws, Capture: true, Quiet: true})
	require.NoError(t, err)
	assert.Equal(t, "ran\n", res.Stdout)
}

func TestExecWorkdirRespected(t *testing.T) {
	if _, err := exec.LookPath("pwd"); err != nil {
		t.Skip("'pwd' not available")
	}
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	out := testkit.CaptureStdout(t, func() {
		_, err = Exec(context.Background(), "pwd", nil, ExecOptions{Dir: dir})
	})
	require.NoError(t, err)
	got := strings.TrimRight(out, "\n")
	assert.Equal(t, resolved, got, "working dir")
}

func TestExecStdoutPassthrough(t *testing.T) {
	if _, err := exec.LookPath("echo"); err != nil {
		t.Skip("'echo' not available")
	}
	var err error
	out := testkit.CaptureStdout(t, func() {
		_, err = Exec(context.Background(), "echo", []string{"hello"}, ExecOptions{Dir: t.TempDir()})
	})
	require.NoError(t, err)
	assert.Equal(t, "hello\n", out)
}

func TestExecStderrPassthrough(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("'sh' not available")
	}
	var err error
	out := testkit.CaptureStderr(t, func() {
		_, err = Exec(context.Background(), "sh", []string{"-c", "echo err 1>&2"}, ExecOptions{Dir: t.TempDir()})
	})
	require.NoError(t, err)
	assert.Equal(t, "err\n", out)
}

// A shell that only waits on two spinning children reports their CPU time as its own.
// Compared against the same spin run in the shell itself, not against the wall clock:
// CPU time is the same work on a loaded machine, while CPU over wall only exceeds 1
// when the two children get a core each, which a full test run does not promise.
func TestExecCPUMsCountsWaitedForChildren(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("'sh' not available")
	}
	ctx := types.WithExecCost(t.Context())
	cpuMs := func(script string) int64 {
		spin := `spin() { i=0; while [ "$i" -lt 100000 ]; do i=$((i + 1)); done; }; `
		res, err := Exec(ctx, "sh", []string{"-c", spin + script}, ExecOptions{Dir: t.TempDir(), Quiet: true})
		require.NoError(t, err)
		return res.CPUMs
	}
	inShell := cpuMs("spin")
	inChildren := cpuMs("spin & spin & wait")
	unwaited := cpuMs("spin &")

	require.GreaterOrEqual(t, inShell, int64(10), "the spin must be long enough to measure")
	// Twice inShell is expected; half of it leaves room for one spin landing on an
	// efficiency core and another on a performance one.
	assert.Greater(t, inChildren, inShell/2, "a shell that only waited reports its children's CPU time")
	assert.Less(t, unwaited, inShell/2, "a child killed with the group after the shell exited is not counted")
	assert.Equal(t, inShell+inChildren+unwaited, types.CPUMs(ctx), "Exec reports each process's CPU time to the collector")
}

func TestExecNonZeroExit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("'sh' not available")
	}
	_, err := Exec(context.Background(), "sh", []string{"-c", "exit 7"}, ExecOptions{Dir: t.TempDir(), Quiet: true})
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 7, exitErr.ExitCode())
}

func TestExecContextCancelMidRun(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("'sleep' not available")
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := Exec(ctx, "sleep", []string{"30"}, ExecOptions{Dir: t.TempDir(), Quiet: true})
	assert.Error(t, err, "want non-nil error after context cancel")
	assert.LessOrEqual(t, time.Since(start), 2*time.Second, "Exec should exit < 2s after cancel")
}

func TestExecContextDeadline(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("'sleep' not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Exec(ctx, "sleep", []string{"30"}, ExecOptions{Dir: t.TempDir(), Quiet: true})
	assert.Error(t, err, "want non-nil error after deadline")
	assert.LessOrEqual(t, time.Since(start), 2*time.Second, "Exec should exit < 2s after deadline")
}

// TestExecResolvesAgainstTheRunsPATH: a PATH one run set with env\set decides which
// binary that run starts, and no other run's. exec.LookPath read the process PATH, so a
// server resolved every run's commands through whichever PATH was last written there.
func TestExecResolvesAgainstTheRunsPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("lookPath defers to exec.LookPath on windows")
	}
	dir := t.TempDir()
	const tool = "magus-environ-probe"
	require.NoError(t, os.WriteFile(filepath.Join(dir, tool), []byte("#!/bin/sh\necho found $MAGUS_ENVIRON_VAR\n"), 0o755))

	ctx := environ.With(withTestResolver(t.Context()))
	environ.From(ctx).Set("PATH", fmt.Sprintf("%s%c%s", dir, os.PathListSeparator, os.Getenv("PATH")))
	environ.From(ctx).Set("MAGUS_ENVIRON_VAR", "x")

	res, err := Exec(ctx, tool, nil, ExecOptions{Dir: dir, Capture: true, Quiet: true})
	require.NoError(t, err)
	assert.Equal(t, "found x", strings.TrimSpace(res.Stdout))
	got, err := LookPath(ctx, tool)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, tool), got)

	_, err = Exec(environ.With(t.Context()), tool, nil, ExecOptions{Dir: dir, Quiet: true})
	require.ErrorIs(t, err, types.ToolNotOnPath, "another run's PATH does not carry the tool")
}

// TestChildEnvHoldsTheSandboxFloor: every child of a sandboxed run is told the mode a
// nested magus must run under, and an override from the target cannot say otherwise. The
// cache and state dirs the scrub drops reach it too, so a nested magus reads the same
// lease marker and job store.
func TestChildEnvHoldsTheSandboxFloor(t *testing.T) {
	t.Setenv("MAGUS_CACHE_DIR", "/parent/cache")
	t.Setenv("XDG_STATE_HOME", "/parent/state")
	t.Setenv("MAGUS_HISTORY_PATH", "/parent/run-history.jsonl")
	p := &sandbox.Policy{BaseEnv: []string{"PATH=/usr/bin"}, Mode: types.SandboxModeRequired}
	env, _ := childEnv(sandbox.WithPolicy(t.Context(), p), p,
		[]string{SandboxEnvVar + "=off", "XDG_STATE_HOME=/target/state"}, firstExtraFD)

	var got []string
	for _, kv := range env {
		if name, value, _ := strings.Cut(kv, "="); name == SandboxEnvVar {
			got = append(got, value)
		}
	}
	assert.Equal(t, []string{"required"}, got)
	assert.Equal(t, "/parent/cache", envValue(env, "MAGUS_CACHE_DIR"))
	assert.Equal(t, "/target/state", envValue(env, "XDG_STATE_HOME"), "a location the target set wins")
	assert.Equal(t, "/parent/run-history.jsonl", envValue(env, "MAGUS_HISTORY_PATH"), "a nested run records history where the parent does")

	env, _ = childEnv(sandbox.WithPolicy(t.Context(), p), p, []string{"MAGUS_HISTORY_PATH=/target/history.jsonl"}, firstExtraFD)
	assert.Equal(t, "/target/history.jsonl", envValue(env, "MAGUS_HISTORY_PATH"), "a history path the target set wins")

	t.Setenv(SandboxEnvVar, "")
	env, _ = childEnv(t.Context(), nil, nil, firstExtraFD)
	assert.Empty(t, envValue(env, SandboxEnvVar), "an unsandboxed run adds nothing")
}

// TestChildEnvReplacesWhatASpellSupplies: a supplied name loses every inherited value, one
// supplied as "" is gone, and only a command's own override outranks it.
func TestChildEnvReplacesWhatASpellSupplies(t *testing.T) {
	t.Setenv("TOOL_ROOT", "/inherited")
	t.Setenv("TOOL_HOME", "/inherited")
	policy := &sandbox.Policy{BaseEnv: []string{"PATH=/usr/bin", "TOOL_ROOT=/passed", "TOOL_HOME=/passed"}}
	ctx := WithSuppliedEnv(t.Context(), map[string]string{"TOOL_ROOT": "/supplied", "TOOL_HOME": ""})
	for _, p := range []*sandbox.Policy{nil, policy} {
		env, _ := childEnv(ctx, p, nil, firstExtraFD)
		assert.Equal(t, "/supplied", envValue(env, "TOOL_ROOT"))
		assert.False(t, hasEnvVar(env, "TOOL_HOME"))
		assert.NotContains(t, env, "TOOL_ROOT=/inherited")
		assert.NotContains(t, env, "TOOL_ROOT=/passed")

		env, _ = childEnv(ctx, p, []string{"TOOL_ROOT=/call"}, firstExtraFD)
		assert.Equal(t, "/call", envValue(env, "TOOL_ROOT"))
	}
}

// A child is handed the broker policy its parent resolved, however the parent was given
// it, and a target cannot hand it another.
type BrokerHandDownSuite struct{ suite.Suite }

func TestBrokerHandDownSuite(t *testing.T) { suite.Run(t, new(BrokerHandDownSuite)) }

func (s *BrokerHandDownSuite) TestTheParentsResolvedPolicyReachesAChild() {
	s.T().Setenv(brokerEnvVar, "best-effort")
	env, _ := childEnv(WithBrokerPolicy(s.T().Context(), types.BrokerOff), nil, []string{brokerEnvVar + "=required"}, firstExtraFD)
	s.Equal("off", envValue(env, brokerEnvVar))
}

func (s *BrokerHandDownSuite) TestAnUnsetPolicyIsHandedResolved() {
	env, _ := childEnv(WithBrokerPolicy(s.T().Context(), ""), nil, nil, firstExtraFD)
	s.Equal("best-effort", envValue(env, brokerEnvVar))
}

func (s *BrokerHandDownSuite) TestASandboxedChildIsHandedWhatItsConfinementAllows() {
	p := sandbox.BuildPolicy(sandbox.PolicyOptions{Mode: types.SandboxModeBestEffort, Workspace: s.T().TempDir()})
	env, _ := childEnv(sandbox.WithPolicy(WithBrokerPolicy(s.T().Context(), types.BrokerRequired), p), p, nil, firstExtraFD)
	confined, _ := p.KernelConfines()
	s.Equal(handedBroker(types.BrokerRequired, confined).String(), envValue(env, brokerEnvVar))
}

func (s *BrokerHandDownSuite) TestAConfinedChildHoldsNoHandleToTheBroker() {
	s.Equal(types.BrokerOff, handedBroker(types.BrokerRequired, true))
	s.Equal(types.BrokerRequired, handedBroker(types.BrokerRequired, false))
}

func (s *BrokerHandDownSuite) TestARunThatResolvedNoneHandsNone() {
	p := &sandbox.Policy{BaseEnv: []string{"PATH=/usr/bin"}, Mode: types.SandboxModeRequired}
	env, _ := childEnv(sandbox.WithPolicy(s.T().Context(), p), p, nil, firstExtraFD)
	s.Empty(envValue(env, brokerEnvVar))
}

// WithheldStateSuite pins when a child is told that magus's state directory is withheld.
type WithheldStateSuite struct {
	suite.Suite
	home string
}

func TestWithheldStateSuite(t *testing.T) { suite.Run(t, new(WithheldStateSuite)) }

func (s *WithheldStateSuite) SetupTest() {
	s.home = s.T().TempDir()
	s.T().Setenv("HOME", s.home)
	s.T().Setenv("XDG_STATE_HOME", "")
	s.T().Setenv(config.StateWithheldEnvVar, "")
}

type stubConfiner struct{ confines bool }

func (c stubConfiner) Supported(context.Context) (bool, error) {
	if !c.confines {
		return false, errors.New("no kernel layer")
	}
	return true, nil
}

func (stubConfiner) Confine(*exec.Cmd, sandbox.Rules) (func(), error) { return func() {}, nil }

func (s *WithheldStateSuite) told(confines bool, granted string, overrides ...string) string {
	cfg := config.SandboxConfig{Mode: types.SandboxModeBestEffort}
	if granted != "" {
		cfg.Allow = []spell.SandboxAllow{{Path: granted, Mode: spell.SandboxAccessRW}}
	}
	p, err := sandbox.FromConfig(s.T().TempDir(), s.T().TempDir(), "", cfg, nil, nil, sandbox.WithConfiner(stubConfiner{confines}))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = os.RemoveAll(p.TempDir) })
	env, _ := childEnv(sandbox.WithPolicy(s.T().Context(), p), p, overrides, firstExtraFD)
	return envValue(env, config.StateWithheldEnvVar)
}

func (s *WithheldStateSuite) dir() string { return filepath.Join(s.home, ".local", "state", "magus") }

func (s *WithheldStateSuite) TestAConfinedChildIsTold() {
	s.Equal(s.dir(), s.told(true, ""))
}

func (s *WithheldStateSuite) TestAChildThatCanReadItIsNotTold() {
	s.Empty(s.told(true, s.home), "a merge queue box grants its own home")
	s.Empty(s.told(false, ""), "no kernel layer holds the child")
}

func (s *WithheldStateSuite) TestATargetCannotSayOtherwise() {
	s.Equal(s.dir(), s.told(true, "", config.StateWithheldEnvVar+"=/elsewhere"))
	s.Empty(s.told(false, "", config.StateWithheldEnvVar+"=/elsewhere"))
}

func (s *WithheldStateSuite) TestADescendantStaysTold() {
	s.T().Setenv(config.StateWithheldEnvVar, s.dir())
	s.Equal(s.dir(), s.told(true, s.home), "this policy's grant cannot lift the outer sandbox")
	s.Equal(s.dir(), s.told(false, ""))
	env, _ := childEnv(s.T().Context(), nil, []string{config.StateWithheldEnvVar + "="}, firstExtraFD)
	s.Equal(s.dir(), envValue(env, config.StateWithheldEnvVar), "no policy of its own")
}

func TestExecArgsVerbatim(t *testing.T) {
	if _, err := exec.LookPath("printf"); err != nil {
		t.Skip("'printf' not available")
	}
	var err error
	out := testkit.CaptureStdout(t, func() {
		_, err = Exec(context.Background(), "printf", []string{"%s\n", "*"}, ExecOptions{Dir: t.TempDir()})
	})
	require.NoError(t, err)
	assert.Equal(t, "*\n", out, "args may have been shell-expanded")
}

// QuietActivitySuite pins that a quiet child's stderr is still activity.
type QuietActivitySuite struct{ suite.Suite }

func TestQuietActivitySuite(t *testing.T) { suite.Run(t, new(QuietActivitySuite)) }

func (s *QuietActivitySuite) TestAQuietChildsStderrIsActivity() {
	if runtime.GOOS == "windows" {
		s.T().Skip("needs sh")
	}
	var beats atomic.Int64
	ctx := WithActivity(withTestResolver(s.T().Context()), func() { beats.Add(1) })
	res, err := Exec(ctx, "sh", []string{"-c", "echo 'waiting for a seat' >&2"}, ExecOptions{Quiet: true, Capture: true})

	s.Require().NoError(err)
	s.Positive(beats.Load(), "the wait line beat the parent's progress")
	s.Contains(res.Stderr, "waiting for a seat", "and is still captured")
}

func (s *QuietActivitySuite) TestAQuietChildWithNoActivityHookStreamsNowhere() {
	s.Equal(io.Discard, quietStderr(s.T().Context()))
}
