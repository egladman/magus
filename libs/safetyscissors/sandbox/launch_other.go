//go:build !linux && !darwin

package sandbox

import (
	"context"
	"errors"
	"os/exec"
)

// KeepsArgv0 is false: Command confines nothing here.
const KeepsArgv0 = false

// requiredLevel is never reached: defaultProbe always fails.
const requiredLevel = 1

// remedy is what a person on this platform does to get a sandbox.
const remedy = "run on Linux or macOS, the platforms with a kernel sandbox to confine with"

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
