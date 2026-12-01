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

// sandboxExec runs a command under an SBPL profile. It is deprecated in the macOS
// man page and still ships; there is no cgo-free replacement.
const sandboxExec = "/usr/bin/sandbox-exec"

// requiredLevel is the level defaultProbe reports where sandbox-exec applies a profile.
const requiredLevel = 1

// defaultProbe applies an allow-all profile once per process. The file existing is
// not enough: a process already under a sandbox cannot apply another.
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

// confine runs path under sandbox-exec with p's profile, so argv[0] is path. A
// missing path a bind may create is made first, as the Linux launcher does.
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

// launch is unreachable here: Command never starts a launcher on macOS.
func launch([]string) error {
	return errors.New("sandbox: launcher: macOS confines through sandbox-exec, never a launcher")
}
