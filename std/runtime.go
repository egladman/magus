package std

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"
)

// Runtime is the set of capabilities the host supplies to the std modules.
// A nil field is a capability the host did not supply. Every call that needs
// it fails with an error naming the field, never a zero value or a permissive
// answer. Call capabilities through Runtime's methods, not the fields, so that
// refusal holds.
type Runtime struct {
	Policy    Policy
	Runner    Runner
	Limiter   Limiter
	Network   Network
	Terminal  Terminal
	Progress  Progress
	Overwrite Overwrite
}

// Policy decides what a script may read, write and see of the environment.
type Policy interface {
	// CheckRead returns nil when path may be read, and the refusal otherwise.
	CheckRead(path string) error
	// CheckWrite returns nil when path may be written, and the refusal otherwise.
	CheckWrite(path string) error
	// AllowsEnv reports whether the variable name may be read.
	AllowsEnv(name string) bool
	// TempBase is the directory temporary files are created under.
	TempBase() string
	// Denied records that op on path was refused.
	Denied(ctx context.Context, op, path string)
	// EnvWithheld records that the variable name was withheld.
	EnvWithheld(ctx context.Context, name string)
}

// Runner starts processes.
type Runner interface {
	// Exec runs req to completion. A process that ran and exited nonzero is a
	// reply with its ExitCode, not an error.
	Exec(ctx context.Context, req ExecRequest) (ExecReply, error)
	// LookPath resolves name to an executable path.
	LookPath(ctx context.Context, name string) (string, error)
}

// Limiter bounds how much work runs at once.
type Limiter interface {
	// Acquire blocks until weight units are free or ctx is done. The caller
	// calls release exactly once when the work ends.
	Acquire(ctx context.Context, weight int) (release func(), err error)
}

// Network supplies HTTP clients.
type Network interface {
	// Client derives the client a request goes through from base.
	Client(base *http.Client) (*http.Client, error)
	// Offline reports whether the network is closed to scripts.
	Offline() bool
}

// Terminal answers questions about the session's terminal.
type Terminal interface {
	// Interactive reports whether a person can answer a prompt.
	Interactive(ctx context.Context) bool
}

// Progress receives progress of a long operation.
type Progress interface {
	// Report records done of total units; total is 0 when unknown.
	Report(ctx context.Context, done, total int64)
}

// Overwrite guards writes over existing files.
type Overwrite interface {
	// Check returns nil when path may be overwritten, and the refusal otherwise.
	Check(ctx context.Context, path string) error
}

// ExecRequest is one process for a Runner to run.
type ExecRequest struct {
	// Argv is the program and its arguments; it must not be empty.
	Argv []string
	// Dir is the working directory; empty means the host's.
	Dir string
	// Env is the process environment, each entry in name=value form.
	Env []string
	// Stdin, Stdout and Stderr are the process's streams; nil means none.
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Forward names variables passed through from the host's environment
	// on top of Env.
	Forward []string
	// Seat asks for a jobserver seat for the process.
	Seat bool
	// Label names the sub-operation the run reports under.
	Label string
}

// ExecReply is how a process run by a Runner ended.
type ExecReply struct {
	ExitCode int
	Duration time.Duration
}

// ErrNoRuntime is returned by ContextRuntime when the context carries no Runtime.
var ErrNoRuntime = errors.New("std: the context carries no Runtime: the host supplies one with std.WithRuntime at session start")

type runtimeKey struct{}

// WithRuntime returns a child of ctx that carries rt.
func WithRuntime(ctx context.Context, rt Runtime) context.Context {
	return context.WithValue(ctx, runtimeKey{}, rt)
}

// ContextRuntime returns the Runtime WithRuntime put on ctx, or ErrNoRuntime.
func ContextRuntime(ctx context.Context) (Runtime, error) {
	rt, ok := ctx.Value(runtimeKey{}).(Runtime)
	if !ok {
		return Runtime{}, ErrNoRuntime
	}
	return rt, nil
}

func missing(field, op string) error {
	return fmt.Errorf("std: the host supplied no %s, so %s cannot run", field, op)
}

// CheckRead asks the Policy whether path may be read.
func (r Runtime) CheckRead(path string) error {
	if r.Policy == nil {
		return missing("Policy", "Policy.CheckRead")
	}
	return r.Policy.CheckRead(path)
}

// CheckWrite asks the Policy whether path may be written.
func (r Runtime) CheckWrite(path string) error {
	if r.Policy == nil {
		return missing("Policy", "Policy.CheckWrite")
	}
	return r.Policy.CheckWrite(path)
}

// AllowsEnv asks the Policy whether the variable name may be read.
func (r Runtime) AllowsEnv(name string) (bool, error) {
	if r.Policy == nil {
		return false, missing("Policy", "Policy.AllowsEnv")
	}
	return r.Policy.AllowsEnv(name), nil
}

// TempBase asks the Policy for the directory temporary files go under.
func (r Runtime) TempBase() (string, error) {
	if r.Policy == nil {
		return "", missing("Policy", "Policy.TempBase")
	}
	return r.Policy.TempBase(), nil
}

// Denied records a refused op on path with the Policy.
func (r Runtime) Denied(ctx context.Context, op, path string) error {
	if r.Policy == nil {
		return missing("Policy", "Policy.Denied")
	}
	r.Policy.Denied(ctx, op, path)
	return nil
}

// EnvWithheld records a withheld variable with the Policy.
func (r Runtime) EnvWithheld(ctx context.Context, name string) error {
	if r.Policy == nil {
		return missing("Policy", "Policy.EnvWithheld")
	}
	r.Policy.EnvWithheld(ctx, name)
	return nil
}

// Exec runs req through the Runner.
func (r Runtime) Exec(ctx context.Context, req ExecRequest) (ExecReply, error) {
	if r.Runner == nil {
		return ExecReply{}, missing("Runner", "Runner.Exec")
	}
	return r.Runner.Exec(ctx, req)
}

// LookPath resolves name through the Runner.
func (r Runtime) LookPath(ctx context.Context, name string) (string, error) {
	if r.Runner == nil {
		return "", missing("Runner", "Runner.LookPath")
	}
	return r.Runner.LookPath(ctx, name)
}

// Acquire takes weight units from the Limiter.
func (r Runtime) Acquire(ctx context.Context, weight int) (func(), error) {
	if r.Limiter == nil {
		return nil, missing("Limiter", "Limiter.Acquire")
	}
	return r.Limiter.Acquire(ctx, weight)
}

// Client derives an HTTP client from base through the Network.
func (r Runtime) Client(base *http.Client) (*http.Client, error) {
	if r.Network == nil {
		return nil, missing("Network", "Network.Client")
	}
	return r.Network.Client(base)
}

// Offline asks the Network whether it is closed to scripts.
func (r Runtime) Offline() (bool, error) {
	if r.Network == nil {
		return false, missing("Network", "Network.Offline")
	}
	return r.Network.Offline(), nil
}

// Interactive asks the Terminal whether a person can answer a prompt.
func (r Runtime) Interactive(ctx context.Context) (bool, error) {
	if r.Terminal == nil {
		return false, missing("Terminal", "Terminal.Interactive")
	}
	return r.Terminal.Interactive(ctx), nil
}

// Report sends progress to the Progress.
func (r Runtime) Report(ctx context.Context, done, total int64) error {
	if r.Progress == nil {
		return missing("Progress", "Progress.Report")
	}
	r.Progress.Report(ctx, done, total)
	return nil
}

// CheckOverwrite asks the Overwrite guard whether path may be overwritten.
func (r Runtime) CheckOverwrite(ctx context.Context, path string) error {
	if r.Overwrite == nil {
		return missing("Overwrite", "Overwrite.Check")
	}
	return r.Overwrite.Check(ctx, path)
}

// Direct returns a Runtime with no confinement: the explicit choice for an
// embedder that runs scripts with the host process's authority. It is chosen,
// never applied for you. Its Runner uses os/exec with Env plus Forward. Its
// Policy, Limiter, Network and Overwrite allow everything. Terminal and
// Progress stay nil, so their calls refuse until the embedder sets them.
func Direct() Runtime {
	return Runtime{
		Policy:    directPolicy{},
		Runner:    directRunner{},
		Limiter:   directLimiter{},
		Network:   directNetwork{},
		Overwrite: directOverwrite{},
	}
}

type directRunner struct{}

func (directRunner) Exec(ctx context.Context, req ExecRequest) (ExecReply, error) {
	if len(req.Argv) == 0 {
		return ExecReply{}, errors.New("std: exec request has no argv")
	}
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	cmd.Dir = req.Dir
	env := append([]string{}, req.Env...)
	for _, name := range req.Forward {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, fmt.Sprintf("%s=%s", name, value))
		}
	}
	cmd.Env = env
	cmd.Stdin = req.Stdin
	cmd.Stdout = req.Stdout
	cmd.Stderr = req.Stderr
	start := time.Now()
	err := cmd.Run()
	reply := ExecReply{Duration: time.Since(start)}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		reply.ExitCode = exitErr.ExitCode()
		return reply, nil
	}
	if err != nil {
		return reply, fmt.Errorf("std: exec %s: %w", req.Argv[0], err)
	}
	return reply, nil
}

func (directRunner) LookPath(_ context.Context, name string) (string, error) {
	return exec.LookPath(name)
}

type directPolicy struct{}

func (directPolicy) CheckRead(string) error                 { return nil }
func (directPolicy) CheckWrite(string) error                { return nil }
func (directPolicy) AllowsEnv(string) bool                  { return true }
func (directPolicy) TempBase() string                       { return os.TempDir() }
func (directPolicy) Denied(context.Context, string, string) {}
func (directPolicy) EnvWithheld(context.Context, string)    {}

type directLimiter struct{}

func (directLimiter) Acquire(ctx context.Context, _ int) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return func() {}, nil
}

type directNetwork struct{}

func (directNetwork) Client(base *http.Client) (*http.Client, error) { return base, nil }
func (directNetwork) Offline() bool                                  { return false }

type directOverwrite struct{}

func (directOverwrite) Check(context.Context, string) error { return nil }
