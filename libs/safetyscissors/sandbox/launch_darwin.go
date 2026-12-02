//go:build darwin

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
)

// KeepsArgv0 is false: sandbox-exec execs the path word as the command's argv[0].
const KeepsArgv0 = false

// sandboxExec is deprecated in its man page and still ships; there is no cgo-free
// replacement.
const sandboxExec = "/usr/bin/sandbox-exec"

const requiredLevel = 1

// remedy is what a person on this platform does to get a sandbox.
const remedy = "run outside any other sandbox, where /usr/bin/sandbox-exec can apply a profile"

// probeExec needs nothing beyond the base profile and its own grant.
const probeExec = "/usr/bin/true"

// probeTimeout bounds a probe on a host where sandbox-exec hangs.
const probeTimeout = 10 * time.Second

var probed struct {
	sync.Mutex
	ok bool
}

// defaultProbe confines probeExec as Command would. A process already sandboxed cannot
// apply another profile, and a host that rejects the base profile confines nothing.
// Only a success is kept, so a timeout is asked again.
func defaultProbe() (int, error) {
	probed.Lock()
	defer probed.Unlock()
	if probed.ok {
		return 1, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd, err := seatbeltCommand(ctx, []filesystem.Rule{{Path: probeExec, Read: true, Exec: true}}, probeExec, nil)
	if err != nil {
		return 0, &UnsupportedError{Err: err}
	}
	out, err := cmd.CombinedOutput()
	closeAll(cmd.ExtraFiles)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("no answer within %s: %w", probeTimeout, ctx.Err())
		}
		if msg := strings.TrimSpace(string(out)); msg != "" {
			err = fmt.Errorf("%s: %w", msg, err)
		}
		return 0, &UnsupportedError{Err: fmt.Errorf("%s %s: %w", sandboxExec, probeExec, err)}
	}
	probed.ok = true
	return 1, nil
}

func confine(ctx context.Context, p *Policy, path, _ string, args []string) (*exec.Cmd, error) {
	if err := createMissing(p.rules.Rules); err != nil {
		return nil, err
	}
	return seatbeltCommand(ctx, p.rules.Rules, path, args)
}

// seatbeltCommand runs path under rules' profile. The profile rides in ExtraFiles[0] as
// /dev/fd/3, so no process listing shows it and no argv limit caps it.
func seatbeltCommand(ctx context.Context, rules []filesystem.Rule, path string, args []string) (*exec.Cmd, error) {
	profile, err := pipeReader(seatbeltProfile(rules, path))
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, sandboxExec, append([]string{"-f", "/dev/fd/3", path}, args...)...)
	cmd.ExtraFiles = []*os.File{profile}
	return cmd, nil
}

// pipeReader returns a pipe's read end that yields s. A goroutine writes it, so a profile
// larger than the pipe buffer cannot block the caller. It ends once s is read or every
// copy of the read end is closed.
func pipeReader(s string) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("sandbox: profile pipe: %w", err)
	}
	go func() {
		// sandbox-exec refuses the truncated profile a short write leaves.
		_, _ = io.WriteString(w, s)
		_ = w.Close()
	}()
	return r, nil
}

func closeAll(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// launch is unreachable: Command starts no launcher on macOS.
func launch([]string) error {
	return errors.New("sandbox: launcher: macOS confines through sandbox-exec, never a launcher")
}
