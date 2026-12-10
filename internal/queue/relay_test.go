//go:build unix

package queue

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/queue/types"
)

// A signal validate receives reaches the gate's process group, and validate learns
// which signal it was.
func TestRelayedSendsTheSignalToTheGatesGroup(t *testing.T) {
	dir := t.TempDir()
	gate := CommandGate(script(`trap 'echo got > relayed; exit 0' TERM; touch started; while :; do sleep 0.1; done`), HookEnv{}, nil)
	go func() {
		for range 100 {
			if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	sig, err := Relayed(t.Context(), func(ctx context.Context) error {
		_, err := gate.Validate(ctx, boxed(t, types.Candidate{Commit: "s", Change: "1", Dir: dir}), nil)
		return err
	})
	require.NoError(t, err, "the gate's trap exited 0")
	assert.Equal(t, syscall.SIGTERM, sig)
	assert.FileExists(t, filepath.Join(dir, "relayed"), "the gate's group got the signal")
}

func TestRelayedReportsNoSignalWhenNoneArrived(t *testing.T) {
	sig, err := Relayed(t.Context(), func(context.Context) error { return nil })
	require.NoError(t, err)
	assert.Nil(t, sig)
}

// reraiseArg makes the test binary a child that reraises SIGTERM. An argument, since
// the sandbox strips a variable from the child's environment.
const reraiseArg = "magus-queue-test-reraise"

// validate exits by the signal it relayed, so its parent sees a death by that signal.
func TestReraiseEndsTheProcessByTheSignal(t *testing.T) {
	if slices.Contains(os.Args, reraiseArg) {
		Reraise(syscall.SIGTERM)
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestReraiseEndsTheProcessByTheSignal$", "--", reraiseArg)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	require.True(t, errors.As(err, &exit), "%v: %s", err, out)
	ws, ok := exit.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	assert.True(t, ws.Signaled(), "died by a signal, not exit status %d: %s", ws.ExitStatus(), out)
	assert.Equal(t, syscall.SIGTERM, ws.Signal())
}
