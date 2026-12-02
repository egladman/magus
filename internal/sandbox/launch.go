package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"

	"github.com/egladman/magus/internal/log/attr"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
)

// launcherName is argv[0] of the launcher scissors.Command starts on Linux, so a process
// listing names magus.
const launcherName = "magus-sandbox-launch"

// launchFailedExit is the launcher's exit status when it could not confine itself
// or exec the command: the shell's "found but could not execute".
const launchFailedExit = 126

// MaybeLaunch returns at once unless this process was started by Command. Then it
// confines itself and execs the requested command, never returning: on failure it
// writes the reason to stderr and exits 126 without running the command. Call it
// first in main, before any configuration, logging or connection is set up.
func MaybeLaunch() {
	handled, err := scissors.Relaunch(os.Args, scissors.WithLauncherName(launcherName))
	if !handled {
		return
	}
	fmt.Fprintf(os.Stderr, "magus: confined launch failed: %v\n", err)
	os.Exit(launchFailedExit)
}

// Option adjusts what [BuildPolicy] builds.
type Option func(*PolicyOptions)

// WithConfiner has every policy built from these options confine its children through
// c in place of [Kernel]. A provider stacks on Kernel rather than standing in for it. A
// nil c confines nothing: every child is refused, or warned of under best-effort.
func WithConfiner(c Confiner) Option {
	return func(o *PolicyOptions) {
		if c == nil {
			c = unavailable{why: "WithConfiner was given a nil Confiner"}
		}
		o.confiner = c
	}
}

// unavailable is a Confiner that never confines.
type unavailable struct{ why string }

func (u unavailable) Supported(context.Context) (bool, error) {
	return false, fmt.Errorf("sandbox: %s", u.why)
}

func (u unavailable) Confine(*exec.Cmd, Rules) (func(), error) {
	return nil, fmt.Errorf("sandbox: %s", u.why)
}

// confinement is how far a Confiner confines a child.
type confinement int

const (
	confinesNone confinement = iota
	confinesPartly
	confinesFully
)

// supported asks c how far it confines, holding it to the Supported contract: an
// answer outside it confines nothing, and the error says so.
func supported(ctx context.Context, c Confiner) (confinement, error) {
	ok, err := c.Supported(ctx)
	var partial *PartialError
	switch {
	case ok && err == nil:
		return confinesFully, nil
	case ok && errors.As(err, &partial):
		return confinesPartly, err
	case ok:
		return confinesNone, fmt.Errorf("sandbox: the confiner is supported with an error that is not a *PartialError: %w", err)
	case err == nil:
		return confinesNone, errors.New("sandbox: the confiner is unsupported and gave no reason")
	}
	return confinesNone, err
}

// confinerOrKernel is the Confiner p's children run under: Kernel on a policy that
// names none, as one assembled by hand does.
func (p *Policy) confinerOrKernel() Confiner {
	if p.confiner == nil {
		return Kernel{}
	}
	return p.confiner
}

// Rules is what p grants a child, for its Confiner. A nil p grants nothing.
func (p *Policy) Rules() Rules {
	if p == nil {
		return Rules{}
	}
	r := Rules{TempDir: p.TempDir}
	for _, fr := range p.FS.Rules {
		if fr.Read {
			r.Read = append(r.Read, fr.Path)
		}
		if fr.Write {
			r.Write = append(r.Write, fr.Path)
		}
		if fr.Exec {
			r.Exec = append(r.Exec, fr.Path)
		}
		if fr.Write && fr.Create {
			r.Create = append(r.Create, fr.Path)
		}
	}
	if p.opts != nil {
		for _, dir := range []string{p.opts.CacheDir, p.opts.StoreDir} {
			if dir != "" {
				r.Caches = append(r.Caches, filesystem.ResolveRulePath(dir))
			}
		}
	}
	return r
}

// Confine rewrites cmd to run under p's Confiner. Call release once cmd starts or never
// will; it is never nil. A nil p leaves cmd alone.
//
// Short of full confinement, a required p is an MGS2012 error. A best-effort p confines
// partially and logs what is missing, or logs why and runs cmd unconfined.
func (p *Policy) Confine(ctx context.Context, cmd *exec.Cmd) (release func(), err error) {
	release = func() {}
	if p == nil {
		return release, nil
	}
	c := p.confinerOrKernel()
	level, why := supported(ctx, c)
	switch {
	case level == confinesFully:
	case p.Mode.Resolved() == types.SandboxModeRequired:
		return release, p.errorRequired(why)
	case level == confinesNone:
		warnUnconfined(ctx, why)
		return release, nil
	default:
		warnPartial(ctx, why)
	}
	held, err := c.Confine(cmd, p.Rules())
	if err != nil {
		return release, err
	}
	if held != nil {
		release = held
	}
	return release, nil
}

// warnUnconfined says that a best-effort child runs without the kernel layer, and why.
func warnUnconfined(ctx context.Context, err error) {
	slog.With(attr.Component("magus")).WarnContext(ctx, "a best-effort sandbox started a child unconfined", "reason", err.Error())
}

// warnPartial says that a best-effort child runs under a kernel layer that cannot
// uphold every rule, and what it lacks.
func warnPartial(ctx context.Context, err error) {
	slog.With(attr.Component("magus")).WarnContext(ctx, "a best-effort sandbox started a child partially confined", "reason", err.Error())
}

// KernelConfines reports whether p's children run under its Confiner, [Kernel] unless
// built [WithConfiner]. A nil p is false. A best-effort p is true where the Confiner
// confines at all, partially included; elsewhere its children have the binding checks
// and env allowlist alone. A required p short of full confinement is an MGS2012 error.
func (p *Policy) KernelConfines() (bool, error) {
	if p == nil {
		return false, nil
	}
	// No ctx reaches here; Kernel's probe carries its own deadline.
	level, why := supported(context.Background(), p.confinerOrKernel())
	switch {
	case level == confinesFully:
		return true, nil
	case p.Mode.Resolved() == types.SandboxModeRequired:
		return false, p.errorRequired(why)
	}
	return level == confinesPartly, nil
}

func (p *Policy) errorRequired(why error) error {
	return ErrorRequired(p.Workspace, "its children cannot be confined: "+why.Error())
}

// ErrorRequired returns the MGS2012 refusal of a required sandbox for the workspace at
// root, why saying what stands in the way and what to do. root may be empty.
func ErrorRequired(root, why string) error {
	subject := "sandbox mode is required"
	if root != "" {
		subject += " for " + root
	}
	return types.DiagnosticErrorf(types.SandboxRequired, "%s, and %s", subject, why)
}
