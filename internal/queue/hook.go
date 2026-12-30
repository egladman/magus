package queue

// The queue's hooks, run with no shell. A hook's failure is the change's unless the
// queue proves it the machine's. A gate dying by signal, 126 or 127 judges nothing.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/spell"
	magustypes "github.com/egladman/magus/types"
)

// ExitTempFail is EX_TEMPFAIL from sysexits.h: the hook could not run right now (a build
// tool's lock was held, say). It is run again, and a failure that outlasts the retries
// is the change's like any other.
const ExitTempFail = 75

// attempts bounds how often a hook exiting ExitTempFail is run.
const attempts = 3

// retryDelay is the wait before running a hook again after ExitTempFail.
var retryDelay = 5 * time.Second

// interruptGrace is how long a cancelled hook gets to stop before it is killed.
const interruptGrace = 30 * time.Second

// Command is a hook: a program and the arguments it always takes. The queue appends its
// inputs and runs it with no shell between, so nothing in it or them is expanded.
type Command []string

// ParseCommand reads flag's value as a command and its arguments, in sh's word syntax:
// quotes and backslashes group and escape, and nothing expands. Anything a shell would
// act on (a variable, a substitution, an operator, a redirection, a glob, a leading
// assignment, a comment) is refused with MGS3026, naming flag, since no shell runs it.
func ParseCommand(flag, line string) (Command, error) {
	refuse := func(what string) (Command, error) {
		return nil, magustypes.DiagnosticErrorf(magustypes.QueueHookNotACommand,
			"%s %q: %s, and a hook is a command and its arguments with no shell to act on it; put the line in a script and point %s at it",
			flag, line, what, flag)
	}
	f, err := syntax.NewParser(syntax.Variant(syntax.LangPOSIX), syntax.KeepComments(true)).Parse(strings.NewReader(line), "")
	switch {
	case err != nil:
		return refuse(fmt.Sprintf("it does not parse as sh words (%s)", err.Error()))
	case len(f.Stmts) == 0:
		return refuse("it names no command")
	case len(f.Stmts) != 1:
		return refuse("it holds more than one command")
	}
	st := f.Stmts[0]
	call, isCall := st.Cmd.(*syntax.CallExpr)
	switch {
	case len(st.Comments) > 0 || len(f.Last) > 0:
		return refuse("# starts a comment")
	case st.Background:
		return refuse("& runs it in the background")
	case st.Negated:
		return refuse("! negates it")
	case len(st.Redirs) > 0:
		return refuse(st.Redirs[0].Op.String() + " redirects it")
	case !isCall:
		if bc, ok := st.Cmd.(*syntax.BinaryCmd); ok {
			return refuse(bc.Op.String() + " joins two commands")
		}
		return refuse("it is a compound command")
	case len(call.Assigns) > 0:
		return refuse(call.Assigns[0].Name.Value + "= sets a variable")
	}
	for _, w := range call.Args {
		if what := shellSyntax(w.Parts, false); what != "" {
			return refuse(what)
		}
	}
	// Literal words only, so this is quote and escape removal: no ReadDir, no glob.
	cmd, err := expand.Fields(&expand.Config{}, call.Args...)
	if err != nil || len(cmd) != len(call.Args) {
		return refuse(fmt.Sprintf("its words do not read as literal text (%v)", err))
	}
	return cmd, nil
}

// shellSyntax names the first thing in parts a shell would expand, or "" when they are
// literal text.
func shellSyntax(parts []syntax.WordPart, quoted bool) string {
	for i, part := range parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if !quoted {
				if what := pattern(p.Value, i == 0); what != "" {
					return what
				}
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "$'...' is a shell quote"
			}
		case *syntax.DblQuoted:
			if p.Dollar {
				return `$"..." is a shell quote`
			}
			if what := shellSyntax(p.Parts, true); what != "" {
				return what
			}
		case *syntax.ParamExp:
			return fmt.Sprintf("$%s is a variable", p.Param.Value)
		case *syntax.CmdSubst:
			return "$(...) is a command substitution"
		case *syntax.ArithmExp:
			return "$((...)) is arithmetic"
		default:
			return "it holds shell syntax"
		}
	}
	return ""
}

// pattern names an unescaped glob or brace character in an unquoted literal, or a
// tilde leading its word.
func pattern(lit string, leads bool) string {
	if leads && strings.HasPrefix(lit, "~") {
		return "~ is a home directory"
	}
	for i := 0; i < len(lit); i++ {
		switch c := lit[i]; {
		case c == '\\':
			i++
		case strings.IndexByte("*?[{", c) >= 0:
			return string(c) + " is a pattern"
		}
	}
	return ""
}

// hookCommand is one hook invocation: Command run with Args appended, ahead of
// Command's first `--` when it has one.
type hookCommand struct {
	Command Command
	Args    []string
	// AllUnits says Args is [types.BuildFacts.AllUnits]'s answer, which may be an option.
	AllUnits bool
	Dir      string
	// Sandbox is the base's config the hook runs under, and Spells the grants of the
	// spells it loaded; see [HookEnv].
	Sandbox config.SandboxConfig
	Spells  map[string]spell.Sandbox
	// Home and TempDir are the candidate's box (see [types.Candidate]); both empty for a
	// facts hook, which runs in the base's own checkout with the queue's own.
	Home, TempDir string
	// Cache is a directory outside the box its magus keeps its local cache tier in, the
	// one write the box grants outside itself; empty keeps that tier in the box.
	Cache  string
	Env    []string // set over what the sandbox passes from the queue's environment
	Stdin  string
	Stdout io.Writer // nil discards
	Stderr io.Writer // nil discards
	// Capture also returns stdout in the result, redacted.
	Capture bool
}

// Run runs c under its sandbox policy in a process group of its own. Cancelling sends
// the group SIGTERM, then kills it after interruptGrace. What outlives the hook is
// killed before Run returns, unless it left the group (setsid). Args follow Command's
// own, so one [types.CheckUnit] refuses is an error; under AllUnits only an empty one is.
func (c hookCommand) Run(ctx context.Context) (spawn.ExecResult, error) {
	if len(c.Command) == 0 {
		return spawn.ExecResult{}, errors.New("empty command hook")
	}
	for _, a := range c.Args {
		if c.AllUnits && a != "" {
			continue
		}
		if err := types.CheckUnit(a); err != nil {
			return spawn.ExecResult{}, fmt.Errorf("%s hook: %w", c.Command[0], err)
		}
	}
	policy, err := c.policy()
	if err != nil {
		return spawn.ExecResult{}, err
	}
	stdout, stderr := c.Stdout, c.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	ctx = spawn.WithOutputWriters(sandbox.WithPolicy(ctx, policy), stdout, stderr)
	if c.Home != "" {
		// The box's off, handed the way the queue would hand its own policy, which it replaces.
		ctx = spawn.WithBrokerPolicy(ctx, magustypes.BrokerOff)
	}
	argv := c.argv()
	return spawn.Exec(ctx, argv[0], argv[1:], spawn.ExecOptions{
		Dir:         c.Dir,
		Env:         c.Env,
		Stdin:       c.Stdin,
		Capture:     c.Capture,
		CancelGrace: interruptGrace,
	})
}

// argv is the program and every argument c runs, executed as given with no shell.
func (c hookCommand) argv() []string {
	// A `--` ends the line's own options and starts what it forwards, and the units are
	// operands of the line itself: after it, `magus run ci -- --x` forwarded them to
	// every step and selected no project.
	words := c.Command[1:]
	if i := slices.Index(words, "--"); i >= 0 {
		words = slices.Concat(words[:i], c.Args, words[i:])
	} else {
		words = slices.Concat(words, c.Args)
	}
	return append([]string{c.Command[0]}, words...)
}

// policy is the base's sandbox for a hook in c.Dir, its mode raised to at least
// best-effort, since a hook runs a change's code whatever the base asks. A hook in a
// candidate's box runs under [sandbox.FromConfigBoxed] with its environment, so every
// grant a declaration makes writable resolves in the box, with c.Home read, write and
// exec: go run executes what it caches in GOCACHE. The toolchains the runner installed
// are read and run where they are, and the object store every candidate's checkout
// shares is read and never written. c.Cache, when set, is read and written where it is,
// and the spells' caches [HookEnv] keeps under it resolve there in the modes the spells
// declare. The nested magus a hook runs stacks its own sandbox on this one, so a right
// withheld here is withheld from every child whatever that inner policy grants.
//
// A write the base's config grants outside the box is an error, the machine's: another
// candidate's hook could plant there what this one's gate replays. A box whose home or
// temporary directory is not the private directory the queue made, or where a link
// leads a grant out of the box, is a changeFailure: only a hook the change ran can have
// made it so.
func (c hookCommand) policy() (*sandbox.Policy, error) {
	cfg := c.Sandbox
	if cfg.Mode.WeakerThan(magustypes.SandboxModeBestEffort) {
		cfg.Mode = magustypes.SandboxModeBestEffort
	}
	if c.Home == "" {
		return sandbox.FromConfig(c.Dir, "", "", cfg, c.Spells, nil)
	}
	for _, dir := range []string{c.Home, c.TempDir} {
		if err := privateDir(dir); err != nil {
			return nil, changeFailure{why: "found its box changed: " + err.Error()}
		}
	}
	cfg.Allow = append(slices.Clone(cfg.Allow), spell.SandboxAllow{Path: c.Home, Mode: spell.SandboxAccessRWX})
	if c.Cache != "" {
		cfg.Allow = append(cfg.Allow, spell.SandboxAllow{Path: c.Cache, Mode: spell.SandboxAccessRW})
	}
	p, err := sandbox.FromConfigBoxed(c.Dir, cfg, c.Spells, sandbox.Box{Environ: c.environ(), TempDir: c.TempDir})
	if err != nil {
		return nil, err
	}
	// Every candidate shares the store, and git fetches no object it already holds: one
	// planted by an earlier candidate's hook would stand in for a later one's head.
	if p, err = p.WithReadOnlyObjects(); err != nil {
		return nil, err
	}
	var placed, linked []string
	for _, w := range p.WritesOutside(c.Dir, c.Home, c.TempDir, c.Cache) {
		if w.Linked {
			linked = append(linked, w.Path)
		} else {
			placed = append(placed, w.Path)
		}
	}
	switch {
	case len(placed) > 0:
		return nil, fmt.Errorf("the sandbox grants a hook write on %s, outside its candidate's box, where another candidate's hook can plant what this one's gate trusts, drop the grant from the base's sandbox config or spells", joinPaths(placed))
	case len(linked) > 0:
		return nil, changeFailure{why: "found a link in its box leading a grant out of it, to " + joinPaths(linked)}
	}
	return p, nil
}

// privateDir refuses dir unless it is a directory, not a link to one, that only its
// owner may use: what checkout makes a box's home and temporary directory.
func privateDir(dir string) error {
	info, err := os.Lstat(dir)
	switch {
	case err != nil:
		return err
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link", dir)
	case !info.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	case info.Mode().Perm() != 0o700:
		return fmt.Errorf("%s is mode %04o, not 0700", dir, info.Mode().Perm())
	}
	return nil
}

// environ is the environment c's policy is built from, the one its hook starts with:
// the queue's own less every [boxedLocations] variable and every name c.Env sets, with
// c.Env after it.
func (c hookCommand) environ() []string {
	boxed := boxedLocations(c.Sandbox, c.Spells)
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return boxed(name) || slices.ContainsFunc(c.Env, func(set string) bool { return strings.HasPrefix(set, name+"=") })
	})
	return append(env, c.Env...)
}

// boxedFloor are the locations [boxedLocations] withholds even where no loaded
// declaration names them.
var boxedFloor = []string{"GOCACHE", "GOMODCACHE", "GOPATH", "CARGO_HOME", "npm_config_cache", "PIP_CACHE_DIR", "UV_CACHE_DIR", "MISE_CACHE_DIR"}

// boxedLocations reports the variables no hook in a box inherits from the queue, even
// when the base's passthrough names them: each locates a directory a tool writes, and
// inherited, it would point that tool at the runner's own cache rather than the box's.
// They are every variable a writable grant of cfg or grants names, as its env or as a
// $VAR base, so a spell's new cache is covered with no list here to extend, the XDG
// base directories, and boxedFloor.
func boxedLocations(cfg config.SandboxConfig, grants map[string]spell.Sandbox) func(name string) bool {
	names := map[string]bool{}
	for _, n := range boxedFloor {
		names[n] = true
	}
	decls := append([]spell.Sandbox{cfg.Declaration()}, slices.Collect(maps.Values(grants))...)
	for _, d := range decls {
		for _, a := range d.Allow {
			if a.Mode != spell.SandboxAccessRW && a.Mode != spell.SandboxAccessRWX {
				continue
			}
			if a.Env != "" {
				names[a.Env] = true
			}
			if name, ok := strings.CutPrefix(a.Base, "$"); ok {
				names[name] = true
			}
		}
	}
	return func(name string) bool { return names[name] || strings.HasPrefix(name, "XDG_") }
}

// boxEnv is what every hook in the box at home and tmp is given over anything it would
// inherit. HOME and the XDG base directories are in the box, so every cache a tool keeps
// by default lands there, magus's own among them with writes on, unless cache names
// where magus keeps it. The toolchains the runner installed are used in place: mise
// finds its installs, config and trust where the queue's own mise does, and
// GOTOOLCHAIN=local runs the Go the runner installed rather than one a change's go.mod
// has go download into the box.
func boxEnv(home, tmp, cache string) []string {
	xdgCache := filepath.Join(home, ".cache")
	if cache == "" {
		cache = filepath.Join(xdgCache, "magus")
	}
	env := []string{
		"HOME=" + home,
		"XDG_CACHE_HOME=" + xdgCache,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"TMPDIR=" + tmp,
		"MAGUS_CACHE_DIR=" + cache,
		"MAGUS_CACHE_WRITE_ENABLED=true",
		// A broker a hook's magus bound in the box would outlive the box.
		"MAGUS_BROKER=" + string(magustypes.BrokerOff),
		"GOTOOLCHAIN=local",
	}
	for _, v := range []struct{ name, xdg, under string }{
		{"MISE_DATA_DIR", "XDG_DATA_HOME", ".local/share"},
		{"MISE_CONFIG_DIR", "XDG_CONFIG_HOME", ".config"},
	} {
		if dir := runnerMise(v.name, v.xdg, v.under); dir != "" {
			env = append(env, fmt.Sprintf("%s=%s", v.name, dir))
		}
	}
	if v := os.Getenv("MISE_TRUSTED_CONFIG_PATHS"); v != "" {
		env = append(env, "MISE_TRUSTED_CONFIG_PATHS="+v)
	}
	return env
}

// runnerMise is where the queue's own mise keeps what name locates: name's value, else
// mise's directory under the XDG base xdg names, else under the runner's home.
func runnerMise(name, xdg, under string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	if v := os.Getenv(xdg); v != "" {
		return filepath.Join(v, "mise")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, filepath.FromSlash(under), "mise")
	}
	return ""
}

// pathLines is paths one per line, as a hook reads them on stdin. Git allows a line
// break in a path, which that protocol would read as two paths, so such paths are
// returned as refused and left out rather than carried.
func pathLines(paths []string) (lines string, refused []string) {
	kept := make([]string, 0, len(paths))
	for _, p := range paths {
		if strings.ContainsAny(p, "\n\r") {
			refused = append(refused, p)
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		return "", refused
	}
	return strings.Join(kept, "\n") + "\n", refused
}

// changeFailure is a hook failing on the change: what it says is about the
// change, unless fault names a machine condition it ran under. code is the
// status the hook exited with, 0 when it exited with none.
type changeFailure struct {
	why      string
	code     int
	fault    types.Fault
	signaled bool // a signal ended it
}

func (f changeFailure) Error() string { return f.why }

// HookFailed reports whether err is a hook failing on the checkout's code, which a gate
// records as red, what it did, and the status it exited with, 1 when it exited with none.
func HookFailed(err error) (why string, code int, ok bool) {
	var f changeFailure
	if !errors.As(err, &f) {
		return "", 0, false
	}
	if f.code == 0 {
		return f.why, 1, true
	}
	return f.why, f.code, true
}

// runHook runs c, running it again after ExitTempFail. It returns a changeFailure for
// anything the hook's process tree did, and any other error only when the hook could
// not run.
//
// Not retry.Do: only ExitTempFail reruns, and the queue reads the last run's bare changeFailure.
func runHook(ctx context.Context, c hookCommand) (spawn.ExecResult, error) {
	for attempt := 1; ; attempt++ {
		res, err := c.Run(ctx)
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		var exit *exec.ExitError
		var failed changeFailure
		switch {
		case errors.As(err, &failed):
			return res, failed
		case errors.As(err, &exit):
		// The hook exited 0 and a process that left its group held its output past
		// the grace: the stray is the change's, and the exit is the verdict.
		case err == nil, errors.Is(err, exec.ErrWaitDelay) && res.Started:
			return res, nil
		default:
			return res, err
		}
		code := exit.ExitCode()
		switch {
		case code < 0:
			failed := changeFailure{why: fmt.Sprintf("was killed (%s)", exit.String()), signaled: true}
			if sigkilled(exit) {
				failed.fault = types.FaultKilled
			}
			return res, failed
		case code != ExitTempFail:
			return res, changeFailure{why: fmt.Sprintf("exited %d", code), code: code}
		case attempt == attempts:
			return res, changeFailure{why: fmt.Sprintf("exited %d (temporary failure) %d times", ExitTempFail, attempts), code: code, fault: types.FaultTempFail}
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(retryDelay):
		}
	}
}

// sigkilled reports whether SIGKILL ended the process. Another signal, SIGSEGV
// say, is the change's own crash and carries no fault.
func sigkilled(e *exec.ExitError) bool {
	ws, ok := e.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL
}

// HookEnv is the sandbox a hook runs in and what its environment adds.
type HookEnv struct {
	// Sandbox is the base's sandbox config, never a candidate's. Every hook runs under
	// the policy it builds, rooted at the hook's checkout, in its mode raised to at
	// least best-effort. So of the queue's own environment a hook gets only what the
	// sandbox gives a sandboxed child and the passthrough names, less what would locate a
	// cache outside its box, and where the kernel has landlock its whole process tree is
	// held to the policy's files. A credential the passthrough names reaches every hook,
	// which is the workspace's choice.
	Sandbox config.SandboxConfig
	// Spells is the sandbox declaration of every spell the base's projects resolved and
	// of every target that declares its own (see client.Workspace.Sandboxes). A hook is
	// usually a nested magus, whose own children need any project's toolchain and any
	// target's grant, and landlock domains stack: a grant the hook lacks is one no
	// process under it can have.
	Spells map[string]spell.Sandbox
	// Fixed are NAME=VALUE assignments every hook takes as given, such as a
	// [CacheReadProxy]'s stand-ins or what [HookEnv.Pass] passes.
	Fixed []string
	// Cache is where a boxed hook's magus keeps its local cache tier, outside the box,
	// for a caller that carries that tier from one run to the next, and where every cache
	// a spell in Spells declares is kept beside it (see [cache.SpellCacheDir]). Empty
	// keeps all of them in the box, as the queue does, so no candidate replays or builds
	// with what another's hook wrote.
	Cache string
	// CriticalFree is disk.critical_free_mb in bytes; zero is off. A red gate
	// that printed ENOSPC is a disk fault only below it.
	CriticalFree int64
}

// assignments is every assignment a gate or a regeneration in the box at home and tmp takes:
// e.Fixed, then [boxEnv] and the spells' caches under e.Cache, which nothing overrides.
func (e HookEnv) assignments(home, tmp string) ([]string, error) {
	switch {
	case home == "" || tmp == "":
		return nil, errors.New("the candidate has no box to run its hooks in")
	case e.Cache != "" && !filepath.IsAbs(e.Cache):
		return nil, fmt.Errorf("the cache directory %s is not absolute", e.Cache)
	}
	caches, err := spellCacheEnv(e.Cache, e.Spells)
	if err != nil {
		return nil, err
	}
	return slices.Concat(e.Fixed, boxEnv(home, tmp, e.Cache), caches), nil
}

// spellCacheEnv points each cache a spell of grants declares at its directory under
// dir, through the variable the declaration names. The spell's own grant for that
// variable then resolves there in the mode it declares, so the box grants those
// directories and nothing else of the spell's. None when dir is empty.
func spellCacheEnv(dir string, grants map[string]spell.Sandbox) ([]string, error) {
	if dir == "" {
		return nil, nil
	}
	var env []string
	owner := map[string]string{}
	for _, spell := range slices.Sorted(maps.Keys(grants)) {
		for _, c := range grants[spell].Caches {
			if other, ok := owner[c.Env]; ok {
				return nil, fmt.Errorf("spells %s and %s both declare %s a cache, which a box can point at only one directory", other, spell, c.Env)
			}
			owner[c.Env] = spell
			env = append(env, fmt.Sprintf("%s=%s", c.Env, cache.SpellCacheDir(dir, spell, c.Env)))
		}
	}
	return env, nil
}

// Pass returns e with every variable in names that this process's environment sets
// added to Fixed, at its value here, for a caller whose hooks read what no sandbox passthrough may
// carry to every child: a credential or a setting only the hook's own magus reads. A
// name the box sets, one locating a cache the box withholds, or the sandbox mode, is
// refused, so nothing passed moves the box.
func (e HookEnv) Pass(names []string) (HookEnv, error) {
	boxed := boxedLocations(e.Sandbox, e.Spells)
	set := map[string]bool{spawn.SandboxEnvVar: true}
	for _, kv := range boxEnv("/", "/", "") {
		name, _, _ := strings.Cut(kv, "=")
		set[name] = true
	}
	fixed := slices.Clone(e.Fixed)
	for _, name := range names {
		switch {
		case name == "" || strings.ContainsAny(name, "=\x00"):
			return e, fmt.Errorf("%q is not a variable name", name)
		case set[name] || boxed(name):
			return e, fmt.Errorf("%s locates the box or its mode, which every gate is given as the queue gives it", name)
		}
		if v, ok := os.LookupEnv(name); ok {
			fixed = append(fixed, fmt.Sprintf("%s=%s", name, v))
		}
	}
	e.Fixed = fixed
	return e, nil
}

// brokerOffInBox is said once per queue run: [boxEnv] turns the broker off in every box.
const brokerOffInBox = "host capacity is not arbitrated in a gate: the broker is off inside each candidate's box"

// gate runs cmd with args appended in cand's box and returns the argv it executed. An
// empty stdin is /dev/null, never this process's own. A changeFailure is the
// checkout's red; any other error is the machine's.
func (e HookEnv) gate(ctx context.Context, cmd Command, args []string, stdin string, cand types.Candidate, stdout, stderr io.Writer) ([]string, error) {
	env, err := e.assignments(cand.Home, cand.TempDir)
	if err != nil {
		return nil, err
	}
	h := hookCommand{Command: cmd, Args: args, AllUnits: cand.AllUnits, Dir: cand.Dir, Sandbox: e.Sandbox, Spells: e.Spells,
		Home: cand.Home, TempDir: cand.TempDir, Cache: e.Cache, Env: env, Stdin: stdin, Stdout: stdout, Stderr: stderr}
	_, err = runHook(ctx, h)
	return h.argv(), err
}

// GateCommit checks commit out of the repository at root into a box under scratch and
// runs cmd there, as validation gates a candidate. stdin goes to cmd, and the box is
// removed after. [HookFailed] reports the error of a red gate; any other error is the
// machine's.
func GateCommit(ctx context.Context, v types.BuildVCS, root, scratch, commit string, cmd Command, stdin string, env HookEnv, stdout, stderr io.Writer) (err error) {
	if len(cmd) == 0 {
		return errors.New("empty gate command")
	}
	cand, err := checkout(ctx, v, root, scratch, "gate", commit)
	if err != nil {
		return err
	}
	defer func() {
		if rmErr := discard(ctx, v, root, cand); err == nil {
			err = rmErr
		}
	}()
	slog.InfoContext(ctx, brokerOffInBox, attr.Notice(""), attr.Component("magus queue"))
	_, err = env.gate(ctx, cmd, nil, stdin, cand, stdout, stderr)
	return err
}

// unjudgedError is a gate run that says nothing about its change. Its command was not
// found or not executable (126, 127), or a signal ended it. Validation stops rather
// than condemn the candidate.
type unjudgedError struct {
	Commit string
	Argv   []string
	Why    string
}

func (e *unjudgedError) Error() string {
	return fmt.Sprintf("the gate on `%s` could not judge it: `%s` %s", short(e.Commit), strings.Join(e.Argv, " "), e.Why)
}

// unjudged reports whether failed is a run of the gate that says nothing about the
// checkout, and why.
func unjudged(failed changeFailure) (string, bool) {
	switch {
	case failed.signaled:
		return failed.why, true
	case failed.code == 126:
		return "exited 126: the command is not executable", true
	case failed.code == 127:
		return "exited 127: the command was not found", true
	}
	return "", false
}

// notStarted reports whether err is the gate's program failing to start. With no shell
// to exit 127 or 126, a missing or unexecutable program fails here.
func notStarted(err error) bool {
	var start *fs.PathError
	return errors.Is(err, exec.ErrNotFound) || errors.As(err, &start) && start.Op == "fork/exec"
}

// CommandGate is a [types.Gate] running cmd with the units appended in each candidate's
// box, its stdin /dev/null. Exit 0 is green and any other status red, except an
// [unjudgedError]. Each run's output reaches logger in one piece once the run ends, so
// parallel runs never interleave. Each line is tagged with the commit and its change.
func CommandGate(cmd Command, env HookEnv, logger *HookLog) *commandGate {
	return &commandGate{cmd: cmd, env: env, logger: logger}
}

// SingleCommandGate runs a gate for one change. No other candidate can interleave
// its output, so each pipe can publish complete lines as they arrive.
func SingleCommandGate(cmd Command, env HookEnv, logger *HookLog) *commandGate {
	return &commandGate{cmd: cmd, env: env, logger: logger, live: true}
}

type commandGate struct {
	cmd           Command
	env           HookEnv
	logger        *HookLog
	live          bool
	saidBrokerOff sync.Once
}

func (g *commandGate) Validate(ctx context.Context, cand types.Candidate, units []string) (res types.GateResult, err error) {
	g.saidBrokerOff.Do(func() { slog.InfoContext(ctx, brokerOffInBox, attr.Notice(""), attr.Component("magus queue")) })
	of := "base"
	if cand.Change != "" {
		of = "#" + cand.Change
	}
	prefix := fmt.Sprintf("[%s %s] ", short(cand.Commit), of)
	tail := &outputTail{max: gateTailBytes}
	var stdout, stderr io.Writer
	if g.live {
		out, diag := g.logger.Prefixed(prefix), g.logger.Prefixed(prefix)
		defer func() { err = errors.Join(err, diag.Close(), out.Close()) }()
		stdout = io.MultiWriter(tail, out)
		stderr = io.MultiWriter(tail, diag)
	} else {
		spool, spoolErr := g.logger.captured(prefix)
		if spoolErr != nil {
			return types.GateResult{}, spoolErr
		}
		defer func() { err = errors.Join(err, spool.Close()) }()
		stdout = io.MultiWriter(tail, spool)
		stderr = stdout
	}
	argv, err := g.env.gate(ctx, g.cmd, units, "", cand, stdout, stderr)
	var failed changeFailure
	switch {
	case errors.As(err, &failed):
		if why, ok := unjudged(failed); ok {
			return types.GateResult{}, &unjudgedError{Commit: cand.Commit, Argv: argv, Why: why}
		}
		return types.GateResult{Summary: "the gate " + failed.why, Fault: gateFault(failed, tail.String(), cand.Dir, g.env.CriticalFree),
			Argv: argv, ExitCode: new(failed.code)}, nil
	case notStarted(err):
		return types.GateResult{}, &unjudgedError{Commit: cand.Commit, Argv: argv, Why: "could not start: " + err.Error()}
	case err != nil:
		return types.GateResult{}, fmt.Errorf("gate on `%s`: %w", short(cand.Commit), err)
	}
	return types.GateResult{Green: true, Argv: argv, ExitCode: new(0)}, nil
}

// gateFault is the machine fault a red gate ran under. A full disk needs the
// ENOSPC text in output and dir's disk under floor, as [cache.DiskFullCause]
// does. It wins, as it starves every other step; an unreadable disk is no
// verdict.
func gateFault(failed changeFailure, output, dir string, floor int64) types.Fault {
	if _, full, err := cache.DiskFull(output, dir, floor); err == nil && full {
		return types.FaultDisk
	}
	return failed.fault
}

// gateTailBytes is how much gate output is kept to look for a full disk.
const gateTailBytes = 64 << 10

// outputTail keeps the last max bytes from the gate's two pipes.
type outputTail struct {
	max int

	mu  sync.Mutex
	buf []byte
}

func (t *outputTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*t.max {
		t.buf = slices.Clone(t.buf[len(t.buf)-t.max:])
	}
	t.mu.Unlock()
	return len(p), nil
}

func (t *outputTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf[max(0, len(t.buf)-t.max):])
}

// CommandRegenerate is a [types.RegenerateFunc] running cmd in a checkout with the
// units appended as arguments, the generated paths on stdin, one per line, and hookEnv
// added to its environment. A failure of the hook's processes is a
// *[types.RefusedError] naming the paths: the change did not regenerate. So is a path
// holding a line break, which the hook is never run for.
func CommandRegenerate(cmd Command, hookEnv HookEnv, log *HookLog) types.RegenerateFunc {
	return func(ctx context.Context, r types.Regeneration) error {
		env, err := hookEnv.assignments(r.Home, r.TempDir)
		if err != nil {
			return fmt.Errorf("regenerate %s: %w", r.Change.Label(), err)
		}
		stdin, refused := pathLines(r.Paths)
		if len(refused) > 0 {
			return &types.RefusedError{Reason: fmt.Sprintf("the regeneration reads one path per line, and %s holds a line break", joinPaths(refused)), Paths: refused}
		}
		out := log.Prefixed(fmt.Sprintf("[regenerate #%s] ", r.Change.ID))
		defer out.Close()
		_, err = runHook(ctx, hookCommand{
			Command:  cmd,
			Args:     r.Units,
			AllUnits: r.AllUnits,
			Dir:      r.Dir,
			Sandbox:  hookEnv.Sandbox,
			Spells:   hookEnv.Spells,
			Home:     r.Home,
			TempDir:  r.TempDir,
			Cache:    hookEnv.Cache,
			Env:      env,
			Stdin:    stdin,
			Stdout:   out,
			Stderr:   out,
		})
		var failed changeFailure
		if errors.As(err, &failed) {
			return &types.RefusedError{Reason: "the regeneration " + failed.why, Paths: r.Paths}
		}
		return err
	}
}

// NewInspector runs cmd in dir to answer the queue's [types.BuildFacts] queries.
// The queue appends the query name to cmd as one argument, and cmd
// prints one JSON object answering it; other keys are ignored, so a build tool's richer
// structured output can be the answer as it stands.
//
//	affected    stdin: the change's paths, one per line
//	            prints {"affected": [unit], "unbounded_by": why}; a missing "affected" is unbounded
//	outputs     stdin: paths, one per line
//	            prints {"outputs": [path], "updated": [path], "maintained": [path]}: the
//	            ones some target writes whole, the ones a target rewrites in place, and
//	            the ones the build tool rewrites itself on every run; a missing key
//	            names none
//	generation  stdin: {"outputs": [path], "changed": [path]}
//	            prints {"units": [unit], "code": [path], "unbounded": why}
//	all         stdin: empty
//	            prints {"units": [unit]}: how the build tool names every unit
//	auto_resolve  stdin: {"path": path, "base": text, "merged": text}, a conflicted
//	            source file's merge base content and the merge the queue settled
//	            prints {"auto_resolve": bool, "verdict": line}: whether the merge may
//	            go without a person, and the build tool's line on the path either way;
//	            a command that fails this query settles nothing
//	classify_edit  stdin: {"path": path, "old": text or null, "cur": text or null},
//	            one path's content on both sides of an edit, null where it is absent
//	            prints {"tier": "generated"|"prose"|"comment-only"|"code", "why": text};
//	            a command that fails this query, or answers another tier, classifies
//	            the path as code
//
// A path holding a line break is never written: affected answers unbounded for it, and
// outputs leaves it unclassified, which is source.
//
// A failing command is an error, auto_resolve and classify_edit aside, since the hook reads only the base,
// never the change's code. Its environment is a gate's under env, less the box: facts
// run in dir, the base's own checkout, with the queue's home and caches.
func NewInspector(cmd Command, dir string, env HookEnv, logger *HookLog) *inspector {
	return &inspector{cmd: cmd, dir: dir, env: env, logger: logger}
}

type inspector struct {
	cmd    Command
	dir    string
	env    HookEnv
	logger *HookLog
}

func (b *inspector) ask(ctx context.Context, query, label, stdin string, answer any) error {
	stderr := b.logger.Prefixed(fmt.Sprintf("[%s] ", label))
	defer stderr.Close()
	res, err := runHook(ctx, hookCommand{
		Command: b.cmd,
		Args:    []string{query},
		Dir:     b.dir,
		Sandbox: b.env.Sandbox,
		Spells:  b.env.Spells,
		Env:     b.env.Fixed,
		Stdin:   stdin,
		Stderr:  stderr,
		Capture: true,
	})
	if err != nil {
		return fmt.Errorf("%s hook: %w", query, err)
	}
	if err := json.Unmarshal([]byte(res.Stdout), answer); err != nil {
		return fmt.Errorf("%s hook printed no JSON object: %w", query, err)
	}
	return nil
}

func (b *inspector) Affected(ctx context.Context, c types.Change, paths []string) ([]string, string, error) {
	if len(paths) == 0 {
		return []string{}, "", nil
	}
	stdin, refused := pathLines(paths)
	if len(refused) > 0 {
		return nil, fmt.Sprintf("the affected hook reads one path per line, and %s holds a line break", joinPaths(refused)), nil
	}
	var ans struct {
		Affected    []string `json:"affected"`
		UnboundedBy string   `json:"unbounded_by"`
	}
	if err := b.ask(ctx, "affected", "affected #"+c.ID, stdin, &ans); err != nil {
		return nil, "", err
	}
	if ans.Affected == nil && ans.UnboundedBy == "" {
		return nil, "the affected hook printed no affected set", nil
	}
	return ans.Affected, ans.UnboundedBy, nil
}

func (b *inspector) Classify(ctx context.Context, paths []string) (map[string]types.Writes, error) {
	out := map[string]types.Writes{}
	// A path the hook cannot be asked about stays unclassified, which is source: its
	// conflicts are the author's, and a review sees it.
	stdin, _ := pathLines(paths)
	if stdin == "" {
		return out, nil
	}
	var ans struct {
		Outputs    []string `json:"outputs"`
		Updated    []string `json:"updated"`
		Maintained []string `json:"maintained"`
	}
	if err := b.ask(ctx, "outputs", "outputs", stdin, &ans); err != nil {
		return nil, err
	}
	mark := func(answered []string, set func(*types.Writes)) {
		for _, p := range answered {
			if slices.Contains(paths, p) {
				writes := out[p]
				set(&writes)
				out[p] = writes
			}
		}
	}
	mark(ans.Outputs, func(w *types.Writes) { w.Output = true })
	mark(ans.Updated, func(w *types.Writes) { w.Updated = true })
	mark(ans.Maintained, func(w *types.Writes) { w.Maintained = true })
	return out, nil
}

func (b *inspector) AutoResolvable(ctx context.Context, path string, base, merged []byte) (string, bool, error) {
	in, err := json.Marshal(map[string]string{"path": path, "base": string(base), "merged": string(merged)})
	if err != nil {
		return "", false, err
	}
	var ans struct {
		AutoResolve bool   `json:"auto_resolve"`
		Verdict     string `json:"verdict"`
	}
	// A build tool that answers no auto_resolve settles nothing: the file stays the
	// author's conflict, as it was before the query existed.
	if err := b.ask(ctx, "auto_resolve", "auto_resolve", string(in), &ans); err != nil {
		return fmt.Sprintf("%s: the facts command answered no auto_resolve (%s)", path, err.Error()), false, nil
	}
	if ans.Verdict == "" {
		ans.Verdict = path + ": the auto_resolve hook gave no verdict"
	}
	return ans.Verdict, ans.AutoResolve, nil
}

func (b *inspector) ClassifyEdit(ctx context.Context, path string, old, cur []byte) (types.ClassifiedPath, error) {
	side := func(content []byte) *string {
		if content == nil {
			return nil
		}
		s := string(content)
		return &s
	}
	in, err := json.Marshal(map[string]any{"path": path, "old": side(old), "cur": side(cur)})
	if err != nil {
		return types.ClassifiedPath{}, err
	}
	var ans struct {
		Tier types.CarryTier `json:"tier"`
		Why  string          `json:"why"`
	}
	code := types.ClassifiedPath{Path: path, Tier: types.CarryCode}
	// Code is the safe side: the path keeps an approval from carrying.
	if err := b.ask(ctx, "classify_edit", "classify_edit", string(in), &ans); err != nil {
		code.Why = fmt.Sprintf("the facts command answered no classify_edit (%s)", err.Error())
		return code, nil
	}
	switch ans.Tier {
	case types.CarryGenerated, types.CarryProse, types.CarryCommentOnly, types.CarryCode:
	case types.CarryRebase:
		code.Why = fmt.Sprintf("the classify_edit hook answered tier %q", ans.Tier)
		return code, nil
	}
	if ans.Why == "" {
		ans.Why = "the classify_edit hook gave no reason"
	}
	return types.ClassifiedPath{Path: path, Tier: ans.Tier, Why: ans.Why}, nil
}

func (b *inspector) Generation(ctx context.Context, outputs, changed []string) (types.Generation, error) {
	in, err := json.Marshal(map[string][]string{"outputs": outputs, "changed": changed})
	if err != nil {
		return types.Generation{}, err
	}
	var ans struct {
		Units     []string `json:"units"`
		Code      []string `json:"code"`
		Unbounded string   `json:"unbounded"`
	}
	if err := b.ask(ctx, "generation", "generation", string(in), &ans); err != nil {
		return types.Generation{}, err
	}
	return types.Generation{Units: ans.Units, Code: ans.Code, Unbounded: ans.Unbounded}, nil
}

func (b *inspector) AllUnits(ctx context.Context) ([]string, error) {
	var ans struct {
		Units []string `json:"units"`
	}
	if err := b.ask(ctx, "all", "all", "", &ans); err != nil {
		return nil, err
	}
	if len(ans.Units) == 0 {
		return nil, errors.New("all hook named no unit")
	}
	return ans.Units, nil
}

// HookLog interleaves the output of concurrent hooks a whole line at a time, each line
// tagged with its hook's prefix. A nil *HookLog discards.
type HookLog struct {
	mu sync.Mutex
	w  io.Writer
}

// NewHookLog writes to w.
func NewHookLog(w io.Writer) *HookLog { return &HookLog{w: w} }

// Prefixed returns a writer tagging each of its lines with prefix. Close writes a final
// line that ended without a newline.
func (l *HookLog) Prefixed(prefix string) io.WriteCloser {
	if l == nil {
		return nopCloser{io.Discard}
	}
	return &prefixed{logger: l, prefix: prefix}
}

// captured spools output to disk. Close publishes it under one lock.
func (l *HookLog) captured(prefix string) (io.WriteCloser, error) {
	if l == nil {
		return nopCloser{io.Discard}, nil
	}
	f, err := os.CreateTemp("", "mergequeue-hook-*.log")
	if err != nil {
		return nil, fmt.Errorf("spool hook output: %w", err)
	}
	return &captured{logger: l, prefix: prefix, f: f}, nil
}

type captured struct {
	logger *HookLog
	prefix string
	mu     sync.Mutex // stdout and stderr write concurrently
	f      *os.File
}

func (c *captured) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.f.Write(b)
}

func (c *captured) Close() (err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() { err = errors.Join(err, c.f.Close(), os.Remove(c.f.Name())) }()
	if _, err := c.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	c.logger.mu.Lock()
	defer c.logger.mu.Unlock()
	// A single line can fill the spool. Only its first fragment gets a prefix.
	r := bufio.NewReader(c.f)
	continued := false
	for {
		part, err := r.ReadSlice('\n')
		if len(part) > 0 {
			prefix := c.prefix
			if continued {
				prefix = ""
			}
			if _, werr := fmt.Fprintf(c.logger.w, "%s%s", prefix, part); werr != nil {
				return werr
			}
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continued = true
		case errors.Is(err, io.EOF):
			if continued || len(part) > 0 {
				_, err = io.WriteString(c.logger.w, "\n")
				return err
			}
			return nil
		case err != nil:
			return err
		default:
			continued = false
		}
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// Keep short lines in memory. Spill a longer one until its newline arrives
// so neither pipe holds the log lock while waiting for the child.
const hookLineBytes = 64 << 10

type prefixed struct {
	logger *HookLog
	prefix string
	buf    []byte
	spool  io.WriteCloser
	err    error
}

func (p *prefixed) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 && p.err == nil {
		part, _, newline := bytes.Cut(b[:min(len(b), hookLineBytes)], []byte("\n"))
		if len(p.buf)+len(part) > hookLineBytes {
			if p.err = p.spill(); p.err != nil {
				break
			}
		}
		p.buf = append(p.buf, part...)
		b = b[len(part):]
		if newline {
			b = b[1:]
			p.err = p.line()
		}
	}
	return n - len(b), p.err
}

func (p *prefixed) spill() error {
	if p.spool == nil {
		spool, err := p.logger.captured(p.prefix)
		if err != nil {
			return err
		}
		p.spool = spool
	}
	_, err := p.spool.Write(p.buf)
	p.buf = p.buf[:0]
	return err
}

func (p *prefixed) Close() error {
	if p.err != nil && p.spool != nil {
		return errors.Join(p.err, p.spool.Close())
	}
	if p.err == nil && len(p.buf) > 0 {
		p.err = p.line()
	}
	return p.err
}

func (p *prefixed) line() error {
	if p.spool != nil {
		err := errors.Join(p.spill(), p.spool.Close())
		p.spool = nil
		return err
	}
	p.logger.mu.Lock()
	defer p.logger.mu.Unlock()
	_, err := fmt.Fprintf(p.logger.w, "%s%s\n", p.prefix, p.buf)
	p.buf = p.buf[:0]
	return err
}
