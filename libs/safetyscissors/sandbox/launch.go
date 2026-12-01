package sandbox

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
)

// RequiredABI is the lowest landlock ABI a Required policy accepts on Linux. Below v3
// the kernel cannot deny truncation, so a confined child could empty any file its user
// owns (https://docs.kernel.org/userspace-api/landlock.html#file-truncation-abi-3).
const RequiredABI = 3

// RequiredLevel is the lowest host level a Required policy accepts: RequiredABI on
// Linux, 1 on macOS.
const RequiredLevel = requiredLevel

// Probe reports the host's confinement level, or why there is none. The level is the
// landlock ABI on Linux and 1 on a macOS where sandbox-exec applies a profile; else it
// is an *UnsupportedError. On macOS the first call starts one sandbox-exec.
func Probe() (int, error) { return defaultProbe() }

// Command returns a Cmd that runs name confined to p's rules. A nil p is a
// *[NilPolicyError]. On a host that cannot confine, Required (the default) is an
// *UnconfinedError and BestEffort returns a plain Cmd after telling [WithUnconfined].
//
// Appended ExtraFiles entry i is descriptor 3+LauncherFiles+i.
// Replacing ExtraFiles, Path or Args[1:] makes the confinement refuse to run name.
func Command(ctx context.Context, p *Policy, name string, args ...string) (*exec.Cmd, error) {
	if p == nil {
		return nil, &NilPolicyError{Op: "Command"}
	}
	if _, err := p.Confines(); err != nil {
		var unconfined *UnconfinedError
		if p.mode != BestEffort || !errors.As(err, &unconfined) {
			return nil, err
		}
		p.unconfined(ctx, err)
		return exec.CommandContext(ctx, name, args...), nil
	}
	path := name
	var err error
	if filepath.Base(name) == name {
		if path, err = exec.LookPath(name); err != nil {
			return nil, err
		}
	}
	return confine(ctx, p, path, name, args)
}

// Relaunch is the launcher half of Command. Call it first in main with os.Args. opts
// must name the launcher as Command's policy does ([WithLauncherName]). It reports false
// unless Command started this process. Otherwise it confines itself and execs the
// command, returning only the error that stopped it; the caller then exits
// 126. Refused options are [*OptionError]s.
func Relaunch(args []string, opts ...Option) (handled bool, err error) {
	var c Config
	for _, o := range opts {
		o(&c)
	}
	if err := errors.Join(c.errs...); err != nil {
		return false, err
	}
	if len(args) == 0 || args[0] != c.launcherName() {
		return false, nil
	}
	return true, launch(args[1:])
}

// Confines reports whether Command confines p's children on this host. A nil p is a
// *[NilPolicyError]. Where it cannot, or below RequiredABI on Linux for a Required p,
// it is false with an *UnconfinedError carrying p's Mode.
func (p *Policy) Confines() (bool, error) {
	if p == nil {
		return false, &NilPolicyError{Op: "Confines"}
	}
	probe := p.probe
	if probe == nil {
		probe = defaultProbe
	}
	need := requiredLevel
	if p.mode == BestEffort {
		need = 1
	}
	level, err := probe()
	switch {
	case err != nil:
		return false, &UnconfinedError{Mode: p.mode, Err: err}
	case level < need:
		return false, &UnconfinedError{Mode: p.mode, Have: level, Need: need}
	}
	return true, nil
}
