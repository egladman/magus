//go:build darwin

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// LauncherFiles is how many ExtraFiles a confining Cmd from Command carries ahead of
// any a caller appends: none on macOS, where the profile rides in argv.
const LauncherFiles = 0

// sandboxExec is deprecated in its man page and still ships; there is no cgo-free
// replacement.
const sandboxExec = "/usr/bin/sandbox-exec"

const requiredLevel = 1

// defaultProbe applies an allow-all profile once per process: the binary existing is
// not enough, since a process already sandboxed cannot apply another.
var defaultProbe = sync.OnceValues(func() (int, error) {
	if _, err := os.Stat(sandboxExec); err != nil {
		return 0, &UnsupportedError{Err: err}
	}
	out, err := exec.Command(sandboxExec, "-p", "(version 1)(allow default)", "/usr/bin/true").CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			err = fmt.Errorf("%s (%w)", msg, err)
		}
		return 0, &UnsupportedError{Err: fmt.Errorf("%s cannot apply a profile here, as inside another sandbox: %w", sandboxExec, err)}
	}
	return 1, nil
})

// confine creates the missing paths a bind may create, as the Linux launcher does.
func confine(ctx context.Context, p *Policy, path, _ string, args []string) (*exec.Cmd, error) {
	for _, r := range p.rules.Rules {
		if r.Write && r.Create {
			if _, err := os.Lstat(r.Path); errors.Is(err, os.ErrNotExist) {
				_ = os.MkdirAll(r.Path, 0o700)
			}
		}
	}
	argv := append([]string{"-p", seatbeltProfile(p.rules.Rules, path), path}, args...)
	return exec.CommandContext(ctx, sandboxExec, argv...), nil
}

// launch is unreachable: Command starts no launcher on macOS.
func launch([]string) error {
	return errors.New("sandbox: launcher: macOS confines through sandbox-exec, never a launcher")
}
