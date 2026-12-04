package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"

	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
)

// Confiner holds a child process to a policy's [Rules]. [Kernel] is the built-in one. A
// provider that adds a layer wraps Kernel and calls its Confine before its own, so it
// stacks on the kernel and never replaces it. A Confiner decides nothing about mode:
// the Policy calls Supported and refuses or warns itself.
type Confiner interface {
	// Supported reports how far this host can confine a child. ok with a nil err is
	// full. ok with a *[PartialError] is partial, and the error names what is missing.
	// Not ok confines nothing, and err says why.
	Supported(ctx context.Context) (ok bool, err error)
	// Confine may change cmd however it needs to run the process under rules. release
	// frees whatever it held for the launch once cmd has started, and is safe to call
	// when it held nothing.
	Confine(cmd *exec.Cmd, rules Rules) (release func(), err error)
}

// Rules is what a policy grants a child, as absolute host paths resolved through their
// symlinks when the policy was built. A provider confines to these and keeps every path
// identical inside its layer, since the child is handed them verbatim.
type Rules struct {
	// Read, Write and Exec are the trees a child may read, write and exec from. Every
	// path in Write and Exec is also in Read.
	Read, Write, Exec []string
	// Create are the Write paths made as directories when missing.
	Create []string
	// Caches are magus's cache and its store, both among Write.
	Caches []string
	// TempDir is the child's TMPDIR, inside Write; empty for none.
	TempDir string
}

// PartialError is a Confiner's answer that it confines a child without upholding every
// rule. Missing names what it cannot uphold.
type PartialError struct {
	Missing string
}

func (e *PartialError) Error() string { return "sandbox: partial confinement: " + e.Missing }

// Kernel confines with the host kernel: landlock on Linux, Seatbelt on macOS. Its zero
// value is ready to use.
type Kernel struct {
	// probe stands in for scissors.Probe in tests; nil asks the host.
	probe func() (int, error)
}

func (k Kernel) level() (int, error) {
	if k.probe != nil {
		return k.probe()
	}
	return scissors.Probe()
}

// Supported is full at the module's RequiredLevel. Below it, as on Linux before
// landlock ABI 3, the kernel confines without denying truncation: ok with a
// *[PartialError].
func (k Kernel) Supported(context.Context) (bool, error) {
	level, err := k.level()
	switch {
	case err != nil:
		return false, err
	case level < 1:
		return false, &scissors.UnsupportedError{Err: fmt.Errorf("the host's sandbox level is %d", level)}
	case level < scissors.RequiredLevel:
		return true, &PartialError{Missing: fmt.Sprintf("the host's landlock ABI is %d, below the %d that denies truncation, so a child could empty any file its user owns", level, scissors.RequiredLevel)}
	}
	return true, nil
}

// Confine rewrites cmd into the module's confining Cmd: the landlock launcher on Linux,
// sandbox-exec on macOS. cmd.Path must be absolute, and cmd.Args[0] the name it runs as.
//
// The module's ruleset or profile rides in ExtraFiles, so cmd must carry none yet:
// Kernel confines first. release closes this process's copies of those files.
func (k Kernel) Confine(cmd *exec.Cmd, rules Rules) (func(), error) {
	switch {
	case cmd.Err != nil:
		return nil, cmd.Err
	case len(cmd.ExtraFiles) > 0:
		return nil, errors.New("sandbox: the kernel confines first, and this command already carries ExtraFiles")
	case len(cmd.Args) == 0:
		return nil, errors.New("sandbox: the command has no argv")
	}
	level, err := k.level()
	if err != nil {
		return nil, err
	}
	var opts []scissors.Option
	if k.probe != nil {
		opts = append(opts, scissors.WithKernelProbe(k.probe))
	}
	// The module's best-effort mode runs a child unconfined where the host cannot
	// confine at all; that answer is refused here, so it never starts one.
	var unconfined error
	if level < scissors.RequiredLevel {
		opts = append(opts, scissors.WithMode(scissors.BestEffort),
			scissors.WithUnconfined(func(_ context.Context, err error) { unconfined = err }))
	}
	policy, err := kernelPolicy(rules, opts...)
	if err != nil {
		return nil, err
	}
	args := cmd.Args[1:]
	// The caller's ctx stays on cmd; this Cmd lends only its Path, Args and files.
	confined, err := scissors.Command(context.Background(), policy, cmd.Path, args...)
	if err == nil {
		err = unconfined
	}
	if err != nil {
		return nil, err
	}
	if scissors.KeepsArgv0 {
		confined.Args[len(confined.Args)-len(args)-1] = cmd.Args[0]
	}
	cmd.Path, cmd.Args, cmd.ExtraFiles = confined.Path, confined.Args, confined.ExtraFiles
	held := slices.Clone(confined.ExtraFiles)
	return func() {
		for _, f := range held {
			_ = f.Close() // the started child holds its own copy
		}
	}, nil
}

// kernelPolicy is rules as a module policy, Required unless opts say otherwise. The
// module resolves each path again; one that resolves elsewhere than at build time had
// a link planted on it, and is refused.
func kernelPolicy(rules Rules, opts ...scissors.Option) (*scissors.Policy, error) {
	binds, err := rules.binds()
	if err != nil {
		return nil, err
	}
	policy, err := scissors.New(scissors.Config{Binds: binds}, append([]scissors.Option{scissors.WithLauncherName(launcherName)}, opts...)...)
	if err != nil {
		return nil, err
	}
	for i, r := range policy.Rules() {
		if r.Path != binds[i].Path {
			return nil, fmt.Errorf("sandbox: refusing a link planted on a rule path: %s resolves to %s since the policy was built", binds[i].Path, r.Path)
		}
	}
	return policy, nil
}

// binds spells rules as module binds, one per path in first-seen order. Every rule magus
// builds reads; a write or exec without read has no bind mode.
func (r Rules) binds() ([]scissors.Bind, error) {
	var order []string
	seen := map[string]bool{}
	for _, list := range [][]string{r.Read, r.Write, r.Exec} {
		for _, p := range list {
			if !seen[p] {
				seen[p] = true
				order = append(order, p)
			}
		}
	}
	binds := make([]scissors.Bind, 0, len(order))
	for _, p := range order {
		read, write, exec := slices.Contains(r.Read, p), slices.Contains(r.Write, p), slices.Contains(r.Exec, p)
		var mode string
		switch {
		case !read:
			return nil, fmt.Errorf("sandbox: the rule on %s grants write or exec without read, which no bind mode spells", p)
		case write && exec:
			mode = "rwx"
		case write:
			mode = "rw"
		case exec:
			mode = "rx"
		default:
			mode = "ro"
		}
		binds = append(binds, scissors.Bind{Path: p, Mode: mode, Create: write && slices.Contains(r.Create, p)})
	}
	return binds, nil
}
