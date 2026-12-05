//go:build !windows

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/egladman/magus/broker"
	"github.com/egladman/magus/internal/proc"
	"github.com/egladman/magus/internal/server"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/testkit"
)

func TestOwnsItsSignals(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"server", "broker"}, true},
		{[]string{"server", "broker", "--log", "/x"}, true},
		{[]string{"-v", "server", "broker"}, true},
		{[]string{"server", "broker", "status"}, false},
		{[]string{"server", "broker", "stop"}, false},
		{[]string{"server", "broker", "-h"}, false},
		{[]string{"server", "--foreground"}, true},
		{[]string{"server", "start", "--foreground"}, true},
		// The launcher returns once its child is up; the child is the server.
		{[]string{"server", "start"}, false},
		{[]string{"server", "reload"}, false},
		{[]string{"run", "test", "."}, false},
	} {
		assert.Equal(t, tc.want, ownsItsSignals(tc.args), "%v", tc.args)
	}
}

// lifecycleBound is how long a test waits for a child to reach a state it signals. It
// bounds a failure; nothing waits it out on success.
const lifecycleBound = 20 * time.Second

// magusBin is the test binary under the name `magus`, so testscript.Main runs the real
// CLI in it. A hard link rather than a symlink: on Linux os.Executable resolves a symlink,
// and a magus that re-execs itself (a detached run, a broker it starts) would start the
// test binary under its own name and run the tests instead.
func magusBin(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	bin := filepath.Join(t.TempDir(), "magus")
	if err := os.Link(self, bin); err == nil {
		return bin
	}
	src, err := os.Open(self)
	require.NoError(t, err)
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(bin, os.O_CREATE|os.O_WRONLY, 0o755)
	require.NoError(t, err)
	_, err = io.Copy(dst, src)
	require.NoError(t, err)
	require.NoError(t, dst.Close())
	return bin
}

// child is a real magus process a test signals.
type child struct {
	cmd    *exec.Cmd
	exited chan error
}

// startChild runs the magus CLI with args in its own process, stderr into a file the
// test can read while it runs.
func startChild(t *testing.T, stderrPath string, args ...string) *child {
	t.Helper()
	cmd := exec.Command(magusBin(t), args...)
	cmd.Dir = t.TempDir()
	if stderrPath != "" {
		f, err := os.Create(stderrPath)
		require.NoError(t, err)
		t.Cleanup(func() { _ = f.Close() })
		cmd.Stderr = f
	}
	require.NoError(t, cmd.Start())
	c := &child{cmd: cmd, exited: make(chan error, 1)}
	go func() { c.exited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-c.exited
	})
	return c
}

func (c *child) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	require.NoError(t, c.cmd.Process.Signal(sig))
}

// awaitExit returns the child's exit, failing the test if it keeps running.
func (c *child) awaitExit(t *testing.T, why string) error {
	t.Helper()
	select {
	case err := <-c.exited:
		c.exited <- err // for the cleanup's receive
		return err
	case <-time.After(lifecycleBound):
		t.Fatal(why)
		return nil
	}
}

func (c *child) running() bool {
	select {
	case err := <-c.exited:
		c.exited <- err
		return false
	default:
		return true
	}
}

func fileContains(path, want string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(string(b), want)
}

// brokerEnv isolates a real broker: its socket in a private runtime dir, its log and the
// services journal under a private state dir.
func brokerEnv(t *testing.T) (stateDir string) {
	t.Helper()
	privateSockDir(t)
	stateDir = t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("MAGUS_BROKER", "")
	t.Setenv("MAGUS_SHUTDOWN_GRACE", "")
	// These tests run a real broker, so the TestMain trap that stops one starting is lifted.
	t.Setenv(server.BrokerSpawnTrapEnv, "")
	return stateDir
}

// startBroker runs `magus server broker` with args and waits until it answers.
func startBroker(t *testing.T, stderrPath string, args ...string) *child {
	t.Helper()
	c := startChild(t, stderrPath, append([]string{"server", "broker"}, args...)...)
	addr := broker.DefaultAddr()
	require.Eventually(t, func() bool { return broker.Live(t.Context(), addr) || !c.running() },
		lifecycleBound, 10*time.Millisecond, "the broker never bound its socket")
	require.True(t, c.running(), "the broker exited before it served")
	st, err := broker.QueryStatus(t.Context(), addr)
	require.NoError(t, err)
	require.Equal(t, c.cmd.Process.Pid, st.PID, "the broker answering is the one under test")
	return c
}

// holdClaim takes a claim on the broker over its own connection, which holds it until
// the returned client closes.
func holdClaim(t *testing.T) *broker.Client {
	t.Helper()
	c, err := broker.Dial(t.Context(), broker.DefaultAddr())
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	v, err := c.Request(t.Context(), budget.Claim{Project: ".", Target: "test", Slots: 1})
	require.NoError(t, err)
	require.True(t, v.Granted)
	return c
}

func awaitBrokerDraining(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		st, err := broker.QueryStatus(t.Context(), broker.DefaultAddr())
		return err == nil && st.Draining
	}, lifecycleBound, 10*time.Millisecond, "the broker never started draining")
}

// TestExitProcessHelper is the child of the tests below, never a test of its own. The
// signal number is its first argument: the test environment is scrubbed.
func TestExitProcessHelper(t *testing.T) {
	v := flag.Arg(0)
	if v == "" {
		t.Skip("runs only as a child")
	}
	n, err := strconv.Atoi(v)
	require.NoError(t, err)
	exitProcess(128+n, syscall.Signal(n))
}

// TestExitProcessReraises: a shell running `a; b` drops b only if a died by the signal.
func TestExitProcessReraises(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestExitProcessHelper$", strconv.Itoa(int(sig)))
		var exitErr *exec.ExitError
		require.ErrorAs(t, cmd.Run(), &exitErr)
		status, ok := exitErr.Sys().(syscall.WaitStatus)
		require.True(t, ok)
		assert.True(t, status.Signaled(), "%v: died by exit %d, not by the signal", sig, status.ExitStatus())
		assert.Equal(t, sig, status.Signal())
	}
}

// TestWithInterruptNamesTheSignal pins the 128+N code and the signal it stands for.
func TestWithInterruptNamesTheSignal(t *testing.T) {
	stopped := func() (syscall.Signal, bool) { return syscall.SIGINT, true }
	idle := func() (syscall.Signal, bool) { return 0, false }

	code, sig := withInterrupt(0, nil, stopped)
	assert.Equal(t, 130, code)
	assert.Equal(t, syscall.SIGINT, sig)

	code, sig = withInterrupt(1, context.Canceled, stopped)
	assert.Equal(t, 130, code)
	assert.Equal(t, syscall.SIGINT, sig)

	code, sig = withInterrupt(3, errors.New("boom"), stopped)
	assert.Equal(t, 3, code, "a failure of its own keeps its code")
	assert.Zero(t, sig)

	code, sig = withInterrupt(0, nil, idle)
	assert.Zero(t, code)
	assert.Zero(t, sig)
}

// TestBrokerHangupReopensItsLog is what a log rotator relies on: move the file aside,
// send SIGHUP, and the broker writes a new one instead of exiting or writing on into the
// file that was moved.
func TestBrokerHangupReopensItsLog(t *testing.T) {
	stateDir := brokerEnv(t)
	logPath := filepath.Join(stateDir, "magus", "broker.log")
	b := startBroker(t, "", "--log", logPath)
	require.Eventually(t, func() bool { return fileContains(logPath, "serving") },
		lifecycleBound, 10*time.Millisecond, "the broker's banner never reached --log")

	rotated := logPath + ".1"
	require.NoError(t, os.Rename(logPath, rotated))
	b.signal(t, syscall.SIGHUP)

	require.Eventually(t, func() bool { return fileContains(logPath, "reopened its log") },
		lifecycleBound, 10*time.Millisecond, "SIGHUP did not start a new log at --log")
	assert.False(t, fileContains(rotated, "reopened"), "nothing after the hangup lands in the rotated file")
	assert.True(t, b.running(), "SIGHUP does not stop the broker")
	st, err := broker.QueryStatus(t.Context(), broker.DefaultAddr())
	require.NoError(t, err)
	assert.Equal(t, b.cmd.Process.Pid, st.PID)
}

// TestBrokerTermDrainsUntilItsHoldersFinish is the first SIGTERM: the broker turns new
// claims away with the reason, keeps serving the run holding it, and exits cleanly the
// moment that run lets go.
func TestBrokerTermDrainsUntilItsHoldersFinish(t *testing.T) {
	brokerEnv(t)
	b := startBroker(t, "")
	holder := holdClaim(t)

	b.signal(t, syscall.SIGTERM)
	awaitBrokerDraining(t)

	late, err := broker.Dial(t.Context(), broker.DefaultAddr())
	require.NoError(t, err)
	t.Cleanup(func() { _ = late.Close() })
	_, err = late.Request(t.Context(), budget.Claim{Project: "api", Target: "build", Slots: 1})
	var be *broker.Error
	require.ErrorAs(t, err, &be)
	assert.Equal(t, broker.CodeDraining, be.Code)
	assert.Contains(t, be.Message, fmt.Sprintf("the broker (pid %d) is shutting down", b.cmd.Process.Pid))
	assert.True(t, b.running(), "a draining broker waits for the run holding it")

	require.NoError(t, holder.Close())
	require.NoError(t, b.awaitExit(t, "the broker kept running after its last holder let go"),
		"a completed drain is a clean exit")
	assert.False(t, broker.Live(t.Context(), broker.DefaultAddr()))
}

// TestBrokerSecondTermStopsNow: a supervisor that will not wait sends another SIGTERM,
// and the broker exits with the claim still held.
func TestBrokerSecondTermStopsNow(t *testing.T) {
	brokerEnv(t)
	b := startBroker(t, "")
	holdClaim(t)

	b.signal(t, syscall.SIGTERM)
	awaitBrokerDraining(t)
	b.signal(t, syscall.SIGTERM)
	require.NoError(t, b.awaitExit(t, "a second SIGTERM did not stop a draining broker"))
}

func TestBrokerInterruptStopsNow(t *testing.T) {
	brokerEnv(t)
	b := startBroker(t, "")
	holdClaim(t)

	b.signal(t, syscall.SIGINT)
	require.NoError(t, b.awaitExit(t, "SIGINT did not stop a broker holding a claim"))
}

// TestServerHangupReloadsAndTermStops runs a real foreground server: SIGHUP reloads it
// the way `magus server reload` does and leaves it serving, and SIGTERM stops it cleanly.
func TestServerHangupReloadsAndTermStops(t *testing.T) {
	stateDir := brokerEnv(t)
	t.Setenv("MAGUS_BROKER", "off")
	t.Setenv("MAGUS_MCP_ENABLED", "false")
	t.Setenv("MAGUS_SERVER_ADDRESS", "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	stderr := filepath.Join(stateDir, "server.stderr")
	s := startChild(t, stderr, "server", "--foreground")
	addr := proc.ServerDefaultAddr()
	require.Eventually(t, func() bool { return proc.SocketLive(t.Context(), addr) || !s.running() },
		lifecycleBound, 10*time.Millisecond, "the server never bound its socket")
	if !s.running() {
		logged, _ := os.ReadFile(stderr)
		t.Fatalf("the server exited before it served:\n%s", logged)
	}

	s.signal(t, syscall.SIGHUP)
	require.Eventually(t, func() bool { return fileContains(stderr, "reloaded configuration on SIGHUP") },
		lifecycleBound, 10*time.Millisecond, "SIGHUP did not reload the server")
	assert.True(t, s.running(), "SIGHUP does not stop the server")
	assert.True(t, proc.SocketLive(t.Context(), addr), "and it keeps serving")

	s.signal(t, syscall.SIGTERM)
	require.NoError(t, s.awaitExit(t, "SIGTERM did not stop the server"), "a server stopped by SIGTERM exits 0")
	assert.False(t, proc.SocketLive(t.Context(), addr))
}

// stopBroker stops the broker a run started and waits for its process to exit.
// The broker can leave its socket first, so the caller names it by pid.
func stopBroker(t *testing.T, pid *int) {
	t.Helper()
	ctx := context.Background()
	if c, err := broker.Dial(ctx, broker.DefaultAddr()); err == nil {
		_ = c.Shutdown(ctx)
		_ = c.Close()
	}
	if *pid == 0 {
		return
	}
	assert.Eventually(t, func() bool { return errors.Is(syscall.Kill(*pid, 0), syscall.ESRCH) },
		lifecycleBound, 10*time.Millisecond, "the broker the run started never exited")
}

// TestDetachRunsAsItsOwnSessionWithABrokerAndNoServer runs `magus run --detach` for real.
// The detached run must be its own session leader, write to the log it named, hold its
// claim on the broker like any run, and neither need nor start a server. Its step blocks
// on a FIFO, so the test decides when it finishes rather than racing it.
func TestDetachRunsAsItsOwnSessionWithABrokerAndNoServer(t *testing.T) {
	stateDir := brokerEnv(t)
	t.Setenv("MAGUS_BROKER", "best-effort")
	t.Setenv("MAGUS_SERVER_ADDRESS", "")
	// A run's disk sampler outlives it and writes to the state dir.
	t.Setenv("MAGUS_DISK_SAMPLE_EVERY", "0")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	wsDir := testkit.NewWorkspace(t)
	ws := wsDir.Root()
	// The run's broker lives in the workspace. Cleanups run last in, first out,
	// so this stops it before the TempDir goes.
	var brokerPID int
	t.Cleanup(func() { stopBroker(t, &brokerPID) })
	gate := filepath.Join(t.TempDir(), "gate")
	require.NoError(t, unix.Mkfifo(gate, 0o600))
	done := filepath.Join(t.TempDir(), "done")
	wsDir.Magusfile(fmt.Sprintf(`import "magus";
import "proc";

export fun block(ctx: magus\Context, args: [str]) > void !> any {
    proc\exec("sh", ["-c", "cat %s > %s"]);
}
`, gate, done))

	cmd := exec.Command(magusBin(t), "run", "--detach", "block", ".")
	cmd.Dir = ws
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	m := regexp.MustCompile(`detached as pid (\d+); its output goes to (\S+)`).FindSubmatch(out)
	require.NotNil(t, m, "the pid and log path are on stderr:\n%s", out)
	pid, err := strconv.Atoi(string(m[1]))
	require.NoError(t, err)
	logPath := string(m[2])
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	assert.Equal(t, filepath.Join(stateDir, "magus", "detached"), filepath.Dir(logPath))

	sid, err := unix.Getsid(pid)
	require.NoError(t, err)
	assert.Equal(t, pid, sid, "the detached run leads its own session")

	require.Eventually(t, func() bool {
		st, err := broker.QueryStatus(t.Context(), broker.DefaultAddr())
		if err != nil {
			return false
		}
		for _, h := range st.Capacity.Holders {
			if h.PID == pid {
				brokerPID = st.PID
				return true
			}
		}
		return false
	}, lifecycleBound, 10*time.Millisecond, "the detached run never held a claim on the broker")
	assert.False(t, proc.SocketLive(t.Context(), proc.ServerDefaultAddr()), "detaching started no server")

	require.NoError(t, os.WriteFile(gate, []byte("released\n"), 0o600))
	require.Eventually(t, func() bool { return fileContains(done, "released") },
		lifecycleBound, 10*time.Millisecond, "the detached run's step never finished")
	require.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) },
		lifecycleBound, 10*time.Millisecond, "the detached run never exited")
	assert.True(t, fileContains(logPath, "block"), "the run wrote its report to the log it named")
}
