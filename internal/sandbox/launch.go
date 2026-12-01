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

// Command returns a Cmd that runs name confined by the kernel to p's filesystem rules:
// landlock on Linux, sandbox-exec on macOS. A nil p means the sandbox is off and
// returns a plain exec.CommandContext.
//
// Where the host cannot confine, a best-effort p returns a plain Cmd and logs why. A
// required p is the module's *scissors.UnconfinedError. Ask KernelConfines first.
func Command(ctx context.Context, p *Policy, name string, args ...string) (*exec.Cmd, error) {
	if p == nil {
		return exec.CommandContext(ctx, name, args...), nil
	}
	confined, err := p.confinement()
	if err != nil {
		return nil, err
	}
	return scissors.Command(ctx, confined, name, args...)
}

// confinement is p's rules as the module policy Command starts children under: the
// one built with p, or for a policy assembled by hand, one built now.
func (p *Policy) confinement() (*scissors.Policy, error) {
	if p.confined != nil || p.confinedErr != nil {
		return p.confined, p.confinedErr
	}
	return newConfinement(p)
}

// withConfinement builds p's module policy from its rules once, where p is built,
// so a link planted at a rule path after that is never followed by a later Command.
func (p *Policy) withConfinement() *Policy {
	p.confined, p.confinedErr = newConfinement(p)
	return p
}

// newConfinement converts p's rules into module binds under p's mode and lease.
func newConfinement(p *Policy) (*scissors.Policy, error) {
	binds := make([]scissors.Bind, 0, len(p.FS.Rules))
	for _, r := range p.FS.Rules {
		mode, err := bindMode(r)
		if err != nil {
			return nil, err
		}
		binds = append(binds, scissors.Bind{Path: r.Path, Mode: mode, Create: r.Create})
	}
	opts := []scissors.Option{scissors.WithLauncherName(launcherName)}
	if p.Lease != "" {
		opts = append(opts, scissors.WithLease(p.Lease, p.LeaseFrom))
	}
	switch p.Mode.Resolved() {
	case types.SandboxModeRequired:
	case types.SandboxModeBestEffort, types.SandboxModeOff:
		// Off reaches here only on a policy assembled by hand: a workspace whose mode is
		// off attaches none.
		opts = append(opts, scissors.WithMode(scissors.BestEffort), scissors.WithUnconfined(warnUnconfined))
	}
	if p.probe != nil {
		opts = append(opts, scissors.WithKernelProbe(p.probe))
	}
	return scissors.New(scissors.Config{Binds: binds}, opts...)
}

// warnUnconfined says that a best-effort child runs without the kernel layer, and why.
func warnUnconfined(ctx context.Context, err error) {
	slog.With(attr.Component("magus")).WarnContext(ctx, "a best-effort sandbox started a child unconfined", "reason", err.Error())
}

// bindMode spells r's flags as a bind mode. Every rule magus builds reads; one that
// grants write or exec without read has no mode to spell it.
func bindMode(r filesystem.Rule) (string, error) {
	switch {
	case !r.Read && (r.Write || r.Exec):
		return "", fmt.Errorf("sandbox: the rule on %s grants write or exec without read, which no bind mode spells", r.Path)
	case r.Write && r.Exec:
		return "rwx", nil
	case r.Write:
		return "rw", nil
	case r.Exec:
		return "rx", nil
	}
	return "ro", nil
}

// KernelConfines reports whether p's children run under the kernel layer, as the
// module answers for landlock and Seatbelt alike. A nil p is false. So is a
// best-effort p on a host that cannot confine: its children run under the binding
// checks and the env allowlist alone. A required p there is an MGS2012 error naming why.
func (p *Policy) KernelConfines() (bool, error) {
	if p == nil {
		return false, nil
	}
	confined, err := p.confinement()
	if err != nil {
		return false, err
	}
	ok, err := confined.Confines()
	var unconfined *scissors.UnconfinedError
	switch {
	case err == nil:
		return ok, nil
	case !errors.As(err, &unconfined):
		return false, err
	case p.Mode.Resolved() != types.SandboxModeRequired:
		return false, nil
	case unconfined.Err != nil:
		return false, ErrorRequired(p.Workspace, "the kernel cannot confine its children: "+unconfined.Err.Error())
	}
	return false, ErrorRequired(p.Workspace, fmt.Sprintf("the kernel's sandbox level (on Linux, its landlock ABI) is %d, below the %d it needs", unconfined.Have, unconfined.Need))
}

// ErrorRequired returns the MGS2012 refusal of a required sandbox for the workspace at
// root, why saying what stands in the way. root may be empty.
func ErrorRequired(root, why string) error {
	subject := "sandbox mode is required"
	if root != "" {
		subject += " for " + root
	}
	return types.DiagnosticErrorf(types.SandboxRequired,
		"%s, and %s; run it on Linux 6.2 or newer with landlock enabled (/sys/kernel/security/landlock), or on macOS outside any other sandbox", subject, why)
}
