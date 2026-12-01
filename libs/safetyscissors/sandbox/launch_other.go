//go:build !linux && !darwin && !windows

package sandbox

import (
	"context"
	"errors"
	"os/exec"
)

// LauncherFiles is how many ExtraFiles a confining Cmd from Command carries ahead of
// any a caller appends: none, since this platform has no kernel sandbox to confine one with.
const LauncherFiles = 0

// requiredLevel is never reached: defaultProbe always fails.
const requiredLevel = 1

func defaultProbe() (int, error) { return 0, &UnsupportedError{} }

// confine is reached only through a WithKernelProbe that claims a sandbox the host
// lacks.
func confine(context.Context, *Policy, string, string, []string) (*exec.Cmd, error) {
	return nil, &UnsupportedError{}
}

// launch is unreachable: Command starts no launcher here.
func launch([]string) error {
	return errors.New("sandbox: launcher: this platform has no kernel sandbox")
}
