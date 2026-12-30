package bindings

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/interactive"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/internal/service"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/termkit"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

// commandOpts carries the per-invocation options a magusfile passes to a command spell
// target (e.g. go.build({...})).
//
//   - cwd: directory to run in; empty means the process cwd.
//   - args: raw tokens appended after the base command, so a build the op's bare base
//     cannot express is reachable through the spell rather than proc.exec.
//   - env: overlays the subprocess environment; later entries win.
//   - hasArgs: distinguishes "no args key" (fall back to project.ExtraArgs, keep the
//     op's DefaultArgs) from an explicit args list (which also replaces DefaultArgs).
//     Set on the Buzz path only.
//   - ignoreDirs: the issuing spell's own mgs_listIgnoreDirs, so a Command.Sources
//     expansion inherits them instead of the op re-declaring them.
//   - refs: op-specific runner-computed values a $NAME token may resolve to, alongside
//     spawn.SelfVars. Deliberately separate from env, which can carry a resolved Secret,
//     and a Secret must never be reachable through Args.
type commandOpts struct {
	spell      string // the spell declaring the op, whose sandbox grants its child gets; "" for none
	op         string // the op name, for error attribution; "" only on paths with no name to give
	cwd        string
	args       []string
	env        map[string]string
	stdin      string
	hasArgs    bool
	ignoreDirs []string
	refs       map[string]string
	// allowFailure says the caller reads a non-zero exit from the record, so
	// it is no failure to advise on.
	allowFailure bool
}

// runCommand runs tgt.Bin as a subprocess with the base argv as reshaped by the
// active charms (see resolveCharmArgs). Empty Cmd is a no-op. opts.cwd defaults to
// "." (the process cwd). Write-mode rides along as the "rw" charm on ctx, so no
// separate write flag is needed.
func runCommand(ctx context.Context, tgt spells.Op, opts commandOpts) (spawn.ExecResult, error) {
	if tgt.Bin == "" {
		return spawn.ExecResult{}, nil
	}
	// Checked against the caller's args alone: Args and DefaultArgs are the op's own,
	// and an explicit empty list is no more an answer than none.
	if tgt.NeedsArgs != "" && len(opts.args) == 0 {
		if opts.op != "" {
			return spawn.ExecResult{}, fmt.Errorf("%s: %s", opts.op, tgt.NeedsArgs)
		}
		return spawn.ExecResult{}, errors.New(tgt.NeedsArgs)
	}
	dir := opts.cwd
	if dir == "" {
		dir = "."
	}
	// Resolve a relative dir against the context working directory (the project dir
	// the magusfile runner set via std.WithCurrentWorkingDirectory), matching proc.exec's resolvePath. Without
	// this, a spell op invoked from a subproject target (e.g. go["go-run"] from docs/)
	// would run in the process cwd, not the project dir, so its relative paths would
	// miss. Absolute dirs pass through unchanged (the scip op passes one).
	if !filepath.IsAbs(dir) {
		base, err := std.EffectiveCurrentWorkingDirectory(ctx)
		if err != nil {
			return spawn.ExecResult{}, err
		}
		dir = filepath.Join(base, dir)
	}
	args, err := resolveCharmArgs(ctx, tgt.Args, tgt.Charms)
	if err != nil {
		return spawn.ExecResult{}, err
	}
	// Warn on the real execution path only (not the describe/render path, which
	// resolveCharmArgs also serves and which surfaces conflicts in its own output).
	warnCharmConflicts(ctx, tgt.Args, tgt.Charms)
	pathScoped := !opts.hasArgs && len(tgt.PathScope) > 0 && len(opts.args) > 0
	if pathScoped {
		scoped, mapped, err := scopeForwardedPaths(ctx, tgt.Command, opName(opts.op, tgt.Bin), dir, opts.args)
		if err != nil {
			return spawn.ExecResult{}, err
		}
		// Each forwarded arg named a file the tool takes no operand for.
		// A bare run would widen the call to the whole project.
		if len(scoped) == 0 {
			return spawn.ExecResult{}, nil
		}
		opts.args, pathScoped = scoped, mapped
	}
	// Explicit call-site args replace the declared defaults; anything else
	// (including `magus run <t> -- <extra>` forwarding, which arrives with
	// hasArgs unset) keeps them. A forwarded test scope operand also replaces
	// them. See spells.Command.DefaultArgs.
	if !opts.hasArgs && !namesTestScope(tgt.Command, opts.args) {
		args = append(args, tgt.DefaultArgs...)
	}
	// TrailingArgs is DefaultArgs' opposite: ANY forwarded arg drops it, not just
	// an explicit one, because it exists for an operand a tool refuses to combine
	// with a flag at all (`go clean -cache ./...` errors "cannot be used with
	// package arguments", not just with the wrong order). See spells.Command.TrailingArgs.
	if !opts.hasArgs && len(opts.args) == 0 {
		args = append(args, tgt.TrailingArgs...)
	}
	args = spells.JoinFlags(append(args, opts.args...), tgt.Joins, tgt.Groups)
	args = project.NarrowOp(ctx, opts.op, tgt.Bin, dir, opts.env, args)
	// A static op is resolved to {bin, args} ONCE, with no Target (see recordOp in
	// internal/spell/resolve.go), so it cannot compute a value only the
	// runner knows (its own binary path, a per-run cache destination), which is
	// why a spell used to shell out to `sh -c` just to let the shell expand a
	// variable magus itself set ($MAGUS et al). Resolving a bare $NAME token here,
	// against exactly what the runner controls for this invocation, replaces that
	// shell with no shell at all.
	refs := runnerRefs(ctx, opts)
	bin, args, err := resolveRunnerRefs(opts.op, tgt.Bin, args, refs)
	if err != nil {
		return spawn.ExecResult{}, err
	}
	ctx, err = scopeOp(ctx, opts.spell, bin, refs["MAGUS"])
	if err != nil {
		return spawn.ExecResult{}, err
	}
	env, err := opEnv(ctx, tgt, opts)
	if err != nil {
		return spawn.ExecResult{}, err
	}
	opts.env = env
	// A service op reached as a dependency is supervised in the background (started,
	// readiness-gated, deduped by fingerprint) instead of forked to completion, which
	// would block the run forever. A directly-run service (no supervisor active) falls
	// through and foregrounds, blocking as intended (Ctrl-C stops it).
	if tgt.IsService() && tgt.Service != nil {
		// bin/args are the op's embedded command, charm-patched: a start service's
		// Start, else its Command.
		svc := spells.Service{
			Readiness: tgt.Service.Readiness,
			Stop:      tgt.Service.Stop,
			Idle:      tgt.Service.Idle,
			Distinct:  tgt.Service.Distinct,
		}
		if tgt.Service.Start.Bin != "" {
			svc.Start = spells.Command{Bin: bin, Args: args}
		} else {
			svc.Command = spells.Command{Bin: bin, Args: args}
		}
		// Scoped to the workspace: the broker hosts services for every workspace on
		// the machine, so a bare fingerprint would share one instance across them.
		var root string
		if ws := types.WorkspaceFromContext(ctx); ws != nil {
			root = ws.Root()
		}
		if handled, serr := service.TrySupervise(ctx, service.Key(root, svc), svc); handled {
			return spawn.ExecResult{}, serr
		}
	}
	// Failure advice tees a bounded TAIL of each stream so a non-zero exit can be
	// classified into a next step. Teeing rather than capturing keeps the tool's output
	// streaming live, which is the whole point of a non-capture op; the cost is paid only
	// by an op that actually declares hints.
	//
	// ONE TAIL PER STREAM, deliberately: os/exec drives stdout and stderr with a copy
	// goroutine each, so a shared buffer would hold an arbitrary interleaving of two
	// documents that never existed as one, and would make them compete for one budget,
	// letting stdout progress chatter evict the stderr error the advice exists to catch.
	//
	// The tail is FIRST in each MultiWriter: it cannot fail, and MultiWriter aborts on the
	// first error, so the real stream first would let a broken pipe stop feeding the
	// classifier.
	var outTail, errTail *outputTail
	if len(tgt.Hints) > 0 {
		outTail, errTail = newOutputTail(hintTailBytes), newOutputTail(hintTailBytes)
		stdout, stderr := spawn.OutputWriters(ctx)
		ctx = spawn.WithOutputWriters(ctx, io.MultiWriter(outTail, stdout), io.MultiWriter(errTail, stderr))
	}
	var res spawn.ExecResult
	// A forwarded scope operand or mapped file names the files; sources would widen it.
	if len(tgt.Sources) == 0 || pathScoped || namesTestScope(tgt.Command, opts.args) {
		res, err = execCommand(ctx, dir, bin, args, opts.env, opts.stdin, tgt.Capture, tgt.Quiet)
	} else {
		res, err = runSourcedCommand(ctx, tgt, bin, dir, args, opts)
	}
	// A REAL failure only: the process started and exited non-zero, and nothing cancelled
	// it. spawn.Exec joins ctx.Err() into its error, so gating on err alone would advise a
	// user who pressed Ctrl-C to go and authenticate, diagnosing a failure that never
	// happened.
	failed := res.Started && res.Code != 0 && ctx.Err() == nil && !opts.allowFailure
	if failed && tgt.Quiet {
		// A quiet op streamed nothing, so the captured stderr is the only copy of the
		// tool's diagnosis. Writing it through the step's stderr puts it in the log and,
		// through the tee, in front of the hints; stdout feeds its tail directly so it
		// stays out of the log.
		_, stderr := spawn.OutputWriters(ctx)
		_, _ = io.WriteString(stderr, res.Stderr)
		if outTail != nil {
			_, _ = io.WriteString(outTail, res.Stdout)
		}
	}
	if outTail != nil && failed {
		// Each stream is matched on its own; see the tee comment above. res.Stdout/Stderr
		// are deliberately NOT consulted: a capturing op streams through these same tees
		// (spawn.Exec buffers on top of the writers rather than instead of them), so reading
		// the result too would only add a duplicate and an unbounded copy of the whole log.
		if advice := hintAdvice(tgt.Hints, outTail.String(), errTail.String()); advice != "" {
			// Through the run's own stderr writer, not os.Stderr. That writer is the tap
			// that mirrors into the persisted log and the output ref, so advice printed
			// around it is invisible to exactly the reader it is for: someone reading a
			// CI failure after the fact. It also keeps the advice attributed and ordered
			// with the target's own output when several projects run at once.
			if _, ok := interactive.TakeHint(ctx, slog.LevelInfo, advice); ok {
				_, stderr := spawn.OutputWriters(ctx)
				_, _ = fmt.Fprintf(stderr, "%s: %s\n", attr.HintLabel, advice)
			}
		}
	}
	return res, err
}

// scopeOp gives ctx the variables the spell supplies, then the spell's sandbox policy,
// whose grants can name one of them. self is the running magus's own path.
func scopeOp(ctx context.Context, spell, bin, self string) (context.Context, error) {
	ctx, err := spawn.SupplyEnv(ctx, spell)
	if err != nil {
		return ctx, err
	}
	// A nested magus keeps the workspace's grants: landlock domains stack, so whatever
	// this child is denied, every target the nested run starts is denied too.
	if bin == self || filepath.Base(bin) == "magus" {
		return ctx, nil
	}
	return sandbox.ScopeToSpell(ctx, spell), nil
}

// runnerRefPattern matches a token that is one bare $NAME, whatever the name.
var runnerRefPattern = regexp.MustCompile(`^\$[A-Za-z_][A-Za-z0-9_]*$`)

// embeddedRefPattern finds $NAME inside a longer token. Only MAGUS and MAGUS_*
// names are runner refs there; the shell owns the rest. pytest-cov's lcov:PATH
// has no token of its own.
var embeddedRefPattern = regexp.MustCompile(`\$[A-Za-z_][A-Za-z0-9_]*`)

// runnerRefs returns the values a static op's Bin/Args may reference via a bare
// $NAME token (see resolveRunnerRefs): spawn.SelfVars for this invocation (MAGUS,
// MAGUS_LEVEL, the ancestor chain; the same values every spell subprocess
// already receives in its own environment) plus whatever opts.refs adds
// explicitly for one op (e.g. the per-run cache destination dispatchOp sets for
// the scip op via MAGUS_SYMBOL_INDEX). It is NOT the process environment or
// the sandbox's BaseEnv, and it is NOT commandOpts.env: env can carry a
// resolved Secret (runCommand's tgt.Secrets), and Secrets exists precisely so
// that value never reaches Args: folding env in here would defeat that the
// moment a spell wrote $A_SECRET_NAME.
func runnerRefs(ctx context.Context, opts commandOpts) map[string]string {
	refs := make(map[string]string, len(opts.refs)+2)
	for _, kv := range spawn.SelfVars(ctx) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			refs[k] = v
		}
	}
	if width, ok := slotWidth(ctx); ok {
		refs[spawn.SlotsEnvVar] = width
	}
	for k, v := range opts.refs {
		refs[k] = v
	}
	return refs
}

// opEnv returns opts.env plus the op's resolved secrets and slotsEnv names. Every
// command spawn funnels through runCommand, so `magus run publish` and a magusfile
// body's `npm.publish(ctx)` inject the same env. Service ops never reach this:
// decode rejects secrets on them.
func opEnv(ctx context.Context, tgt spells.Op, opts commandOpts) (map[string]string, error) {
	env := opts.env
	if len(tgt.Secrets) > 0 {
		resolved, err := resolveSecretEnv(ctx, opts.op, tgt.Secrets, env)
		if err != nil {
			return nil, err
		}
		env = resolved
	}
	if len(tgt.SlotsEnv) > 0 {
		return slotsEnv(ctx, opName(opts.op, tgt.Bin), tgt.SlotsEnv, env)
	}
	return env, nil
}

// Plans trace the command before the runner grants a seat. Keep its width
// symbolic in both argv and the environment until execution.
func slotWidth(ctx context.Context) (string, bool) {
	if types.Tracing(ctx) {
		return "$" + spawn.SlotsEnvVar, true
	}
	if n := budget.SlotsHeld(ctx); n > 0 {
		return strconv.Itoa(n), true
	}
	return "", false
}

// slotsEnv returns base plus each of names set to the seat's slots, as a fresh map. It
// refuses outside a seat, as $MAGUS_SLOTS does, and refuses a name base already sets.
func slotsEnv(ctx context.Context, op string, names []string, base map[string]string) (map[string]string, error) {
	width, ok := slotWidth(ctx)
	if !ok {
		return nil, fmt.Errorf("op %q: slotsEnv %q is set only while the step holds a seat, and this one holds none", op, names)
	}
	env := make(map[string]string, len(base)+len(names))
	maps.Copy(env, base)
	for _, name := range names {
		if _, exists := env[name]; exists {
			return nil, fmt.Errorf("op %q: slotsEnv %q collides with env already set for this op", op, name)
		}
		env[name] = width
	}
	return env, nil
}

// resolveRunnerRefs replaces each runner ref in bin/args with its value.
// A ref absent from refs is a hard error naming the op, not "": an empty
// value would surface later as a confusing tool failure.
func resolveRunnerRefs(opName, bin string, args []string, refs map[string]string) (string, []string, error) {
	resolve := func(tok string) (string, error) {
		return resolveRunnerRefToken(opName, tok, refs)
	}
	rbin, err := resolve(bin)
	if err != nil {
		return "", nil, err
	}
	rargs := make([]string, len(args))
	for i, a := range args {
		rargs[i], err = resolve(a)
		if err != nil {
			return "", nil, err
		}
	}
	return rbin, rargs, nil
}

func resolveRunnerRefToken(opName, tok string, refs map[string]string) (string, error) {
	if runnerRefPattern.MatchString(tok) {
		if v, ok := refs[tok[1:]]; ok {
			return v, nil
		}
		return "", unknownRunnerRef(opName, tok)
	}
	return resolveEmbeddedRefs(opName, tok, refs)
}

func resolveEmbeddedRefs(opName, tok string, refs map[string]string) (string, error) {
	var missing string
	out := embeddedRefPattern.ReplaceAllStringFunc(tok, func(ref string) string {
		name := ref[1:]
		if name != "MAGUS" && !strings.HasPrefix(name, "MAGUS_") {
			return ref
		}
		v, ok := refs[name]
		if !ok && missing == "" {
			missing = ref
		}
		return v
	})
	if missing != "" {
		return "", unknownRunnerRef(opName, missing)
	}
	return out, nil
}

func unknownRunnerRef(opName, ref string) error {
	where := ""
	if opName != "" {
		where = fmt.Sprintf("op %q: ", opName)
	}
	if ref == "$"+spawn.SlotsEnvVar {
		return fmt.Errorf("%s%q is set only while the step holds a seat, and this one holds none", where, ref)
	}
	return fmt.Errorf("%s%q is not a value the runner provides", where, ref)
}

// hintTailBytes bounds the output kept per stream for classification. A tool's failure
// explanation is the last thing it prints, and holding a whole build log in memory to
// classify one exit code is the wrong trade, so this keeps the tail and forgets the rest.
const hintTailBytes = 8 << 10

// hintAdvice returns the Advise of the first declared hint whose Contains appears in any of
// sources, or "" when none matches. Declaration order is the precedence, so a spell author
// orders specific before general and reads the outcome off the file rather than guessing at
// a scoring rule.
//
// Sources are matched INDEPENDENTLY rather than joined: a Contains spanning the seam of two
// separate streams would fire on text that appeared in neither of them.
func hintAdvice(hints []spells.Hint, sources ...string) string {
	for _, h := range hints {
		// An empty Contains matches every string, so it would advise on every failure of
		// this command. decodeCommand rejects that, which covers every spell-authored
		// value; this guards one built in Go, where nothing does.
		if h.Contains == "" || h.Advise == "" {
			continue
		}
		for _, src := range sources {
			if strings.Contains(src, h.Contains) {
				return h.Advise
			}
		}
	}
	return ""
}

// outputTail keeps the LAST limit bytes written to it and discards the rest.
//
// It is written from a subprocess copy goroutine, so Write must never fail: it drops old
// bytes rather than growing, and reports every write as fully accepted so the MultiWriter
// it sits in never short-circuits the real output stream on its account.
//
// The bytes it holds are pre-redaction: the capture tap redacts inside its own Write, and
// MultiWriter hands each writer the same original slice. Nothing here is ever printed (only
// the spell author's own Advise text is), and the buffer dies with the call, but it is a
// window where resolved secrets exist outside the redaction boundary and that is worth
// knowing before anything is added that surfaces it.
type outputTail struct {
	mu    sync.Mutex
	buf   []byte
	limit int
}

// newOutputTail returns a tail bounded to limit bytes. A zero limit would make Write
// discard everything and advice silently never fire, so it is floored rather than trusted.
func newOutputTail(limit int) *outputTail {
	if limit <= 0 {
		limit = hintTailBytes
	}
	return &outputTail{limit: limit}
}

func (t *outputTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.limit; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

func (t *outputTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// resolveCharmArgs reshapes base by the charms active on ctx. Each active charm
// contributes an RFC 6902 JSON Patch over the argv; the patches are concatenated in
// sorted-name order (so the result is deterministic and immune to CLI activation order
// or duplicate charms) and applied as one sequential patch. Because charms are
// element-level (no root replace), disjoint edits compose freely; overlapping
// positions resolve by name order. The result is always a fresh slice (callers may
// mutate it; base is the shared cached spec).
func resolveCharmArgs(ctx context.Context, base []string, charms map[string]spells.Charm) ([]string, error) {
	var activeNames []string
	for name := range charms {
		if types.HasCharm(ctx, name) {
			activeNames = append(activeNames, name)
		}
	}
	return spells.ApplyCharms(base, charms, activeNames)
}

// charmConflictWarned dedups the run-time conflict warning: the same overridden
// charm on the same command recurs across every project a target fans out to, so one
// warning per unique conflict per process is enough.
var charmConflictWarned sync.Map // signature string -> struct{}

// warnCharmConflicts emits a one-time soft warning when two active charms edit the
// same argv position and one silently overrides the other (the winner decided by
// alphabetical name, so the loser has no effect). It never blocks the run (the
// command still resolves deterministically), but an author almost never means to
// declare a charm whose edit is thrown away, so magus says so.
func warnCharmConflicts(ctx context.Context, base []string, charms map[string]spells.Charm) {
	var activeNames []string
	for name := range charms {
		if types.HasCharm(ctx, name) {
			activeNames = append(activeNames, name)
		}
	}
	conflicts, err := spells.CharmConflicts(base, charms, activeNames)
	if err != nil {
		return
	}
	for _, c := range conflicts {
		winner := c.OverriddenBy
		if winner == "" {
			winner = "another active charm"
		}
		sig := fmt.Sprintf("%s|%s>%s", strings.Join(base, "\x00"), c.Name, winner)
		if _, seen := charmConflictWarned.LoadOrStore(sig, struct{}{}); seen {
			continue
		}
		slog.With(attr.Component("magus")).WarnContext(ctx, "an active charm is overridden by another and has no effect",
			"charm", c.Name,
			"overridden_by", winner,
			"hint", fmt.Sprintf("charms %q and %q both edit the same argument; %q wins by name order, so %q does nothing here. Drop one, or make their edits disjoint.", c.Name, winner, winner, c.Name))
	}
}

// collapseRedraws keeps only the last frame of each carriage-return redraw going to a
// non-terminal, since a log would keep every frame of a progress bar as its own line.
// Terminals and debug logging see every frame. Call the returned func once the command
// ends, to write a trailing partial line.
func collapseRedraws(ctx context.Context) (context.Context, func()) {
	if slog.Default().Enabled(ctx, slog.LevelDebug) {
		return ctx, func() {}
	}
	stdout, stderr := spawn.OutputWriters(ctx)
	var flushes []func()
	wrap := func(w io.Writer) io.Writer {
		if termkit.IsTerminalWriter(w, termkit.SystemProbe) {
			return w
		}
		c := &redrawCollapser{w: w}
		flushes = append(flushes, c.flush)
		return c
	}
	stdout, stderr = wrap(stdout), wrap(stderr)
	return spawn.WithOutputWriters(ctx, stdout, stderr), func() {
		for _, f := range flushes {
			f()
		}
	}
}

// redrawCollapser buffers a line and writes only what follows its last carriage return.
type redrawCollapser struct {
	mu  sync.Mutex
	w   io.Writer
	buf []byte
}

func (c *redrawCollapser) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf = append(c.buf, p...)
	for {
		i := bytes.IndexByte(c.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		line := bytes.TrimSuffix(c.buf[:i], []byte{'\r'})
		if j := bytes.LastIndexByte(line, '\r'); j >= 0 {
			line = line[j+1:]
		}
		if _, err := c.w.Write(append(bytes.Clone(line), '\n')); err != nil {
			return len(p), err
		}
		c.buf = c.buf[i+1:]
	}
}

func (c *redrawCollapser) flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.buf) == 0 {
		return
	}
	line := c.buf
	if j := bytes.LastIndexByte(line, '\r'); j >= 0 && j < len(line)-1 {
		line = line[j+1:]
	}
	_, _ = c.w.Write(line)
	c.buf = nil
}

// directMagusBinaryWarnOnce is process-global so the "use magus.cmd/..." hint fires
// at most once per process, not once per command: avoids log spam in a wide run.
var directMagusBinaryWarnOnce sync.Once

// execCommand runs cmd with args in dir, inheriting stdio and sandbox policy. When
// env is non-empty it overlays the base environment (the sandbox baseline when
// present, else the process env); later entries win per Go's exec duplicate-key rule.
func execCommand(ctx context.Context, dir, cmd string, args []string, env map[string]string, stdin string, capture, quiet bool) (spawn.ExecResult, error) {
	if filepath.Base(cmd) == "magus" {
		directMagusBinaryWarnOnce.Do(func() {
			slog.With(attr.Component("magus")).WarnContext(ctx, "command spell target called with 'magus' binary",
				"hint", "use magus.cmd(...) or a typed magus.run/describe/insight/doctor(...) instead; contextual cwd, version-pinned, no arg-quoting issues")
		})
	}
	// Sort the per-call env overrides so the subprocess environment is deterministic
	// regardless of map iteration order; spawn.Exec applies them over the sandbox
	// BaseEnv (later entries win).
	var overrides []string
	if len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		overrides = make([]string, 0, len(env))
		for _, k := range keys {
			overrides = append(overrides, fmt.Sprintf("%s=%s", k, env[k]))
		}
	}
	if !quiet {
		var flush func()
		ctx, flush = collapseRedraws(ctx)
		defer flush()
	}
	res, err := spawn.Exec(ctx, cmd, args, spawn.ExecOptions{Dir: dir, Env: overrides, Stdin: stdin, Capture: capture, Quiet: quiet})
	if err != nil && errors.Is(err, types.ExecDenied) {
		return res, err // sandbox exec denial: surface the diagnostic verbatim
	}
	// A cancelled run kills this child, and a killed process has no verdict of its
	// own: ExitCode() reports -1, which the floor below would turn into "<cmd> exited
	// 1": indistinguishable from the tool genuinely failing, printed with a
	// `reproduce:` line that does not reproduce it and (because a killed child writes
	// no stderr) no diagnostic to explain it. spawn.Exec already joins ctx.Err() for
	// exactly this; propagate it instead of blaming the tool. A child that reached a
	// real exit code before the kill landed still reports that code.
	if ctx.Err() != nil && (!res.Started || res.Code <= 0) {
		if err != nil {
			return res, err // already carries ctx.Err(), joined by spawn.Exec
		}
		return res, ctx.Err()
	}
	if !res.Started {
		if err != nil {
			// A process that never started has no exit code of its own: fabricating
			// "%s exited %d" here would discard spawn.Exec's classified error (e.g. the
			// MGS3003 tool-not-on-PATH diagnostic) and print a verdict on a tool that
			// never ran. Mirrors the cancellation branch above: propagate, don't invent.
			return res, err
		}
		return res, fmt.Errorf("%s exited %d", cmd, 1) // start failure with no error to propagate
	}
	if res.Code != 0 {
		// cmd is the executable that was exec'd (markdownlint, go, tsc), not a spell:
		// a spell is the adapter that chose to run it. Calling it one taught readers
		// a wrong mapping and sent them looking for a spell by the tool's name.
		return res, fmt.Errorf("%s exited %d", cmd, res.Code)
	}
	return res, nil
}

// sourcesBatchLimit caps how many files one batched Sources invocation carries in
// its argv. Mirrors gitTrackedBatch's approach (vcs/git.go): pick a round count
// comfortably under the OS's argv/environment limit rather than compute an exact
// byte budget that varies with path length and environment size. ARG_MAX is
// roughly 2MB on Linux and 256KB-1MB on macOS (historically floored at 4KB by
// POSIX); even generously long project-relative paths (a few hundred bytes) keep
// 256 of them a couple of orders of magnitude under the smallest of those.
const sourcesBatchLimit = 256

// runSourcedCommand runs bin once per file tgt.Sources matches (tgt.SourcesEach)
// or in as few batches as fit under sourcesBatchLimit (the default), appending
// the matched files to baseArgs exactly where `find | xargs` used to place them:
// after the declared/charm-patched/extra args. It is the execution half of
// spells.Command.Sources; see that field's doc for the full design.
//
// A glob set matching nothing runs bin ZERO times and reports success rather than
// invoking it with no files, mirroring `xargs -r` and the --step gate's
// skip-is-not-a-failure convention.
//
// Every batch still runs after an earlier one exits non-zero, so a check across many
// files reports every failure in one run, but the FIRST error is what the caller sees,
// so the op still fails overall. A process that never started (bad exec, sandbox denial)
// or a cancelled run stops the loop immediately: every remaining invocation would fail
// identically, or should not proceed.
func runSourcedCommand(ctx context.Context, tgt spells.Op, bin, dir string, baseArgs []string, opts commandOpts) (spawn.ExecResult, error) {
	files, err := cache.ExpandSources(tgt.Sources, dir, nil, opts.ignoreDirs)
	if err != nil {
		return spawn.ExecResult{}, err
	}
	if len(files) == 0 {
		return spawn.ExecResult{}, nil
	}

	var combined spawn.ExecResult
	var firstErr error
	for _, batch := range sourceBatches(files, tgt.SourcesEach) {
		args := append(append([]string(nil), baseArgs...), batch...)
		res, err := execCommand(ctx, dir, bin, args, opts.env, opts.stdin, tgt.Capture, tgt.Quiet)
		combined.Started = combined.Started || res.Started
		if res.MaxRSSBytes > combined.MaxRSSBytes {
			combined.MaxRSSBytes = res.MaxRSSBytes
		}
		if tgt.Capture {
			combined.Stdout = joinNonEmpty(combined.Stdout, res.Stdout)
			combined.Stderr = joinNonEmpty(combined.Stderr, res.Stderr)
		}
		if err == nil {
			continue
		}
		if firstErr == nil {
			firstErr = err
			combined.Code = res.Code
		}
		if !res.Started || ctx.Err() != nil || errors.Is(err, types.ExecDenied) {
			return combined, firstErr
		}
	}
	return combined, firstErr
}

// sourceBatches groups files into invocations: one file per batch when each is
// true (xargs -n1), otherwise as few batches as fit under sourcesBatchLimit.
func sourceBatches(files []string, each bool) [][]string {
	if each {
		batches := make([][]string, len(files))
		for i, f := range files {
			batches[i] = []string{f}
		}
		return batches
	}
	batches := make([][]string, 0, (len(files)+sourcesBatchLimit-1)/sourcesBatchLimit)
	for start := 0; start < len(files); start += sourcesBatchLimit {
		batches = append(batches, files[start:min(start+sourcesBatchLimit, len(files))])
	}
	return batches
}

// joinNonEmpty concatenates a and b with a newline separator, skipping either
// side that is empty rather than leaving a stray blank line.
var scopePlaceholder = regexp.MustCompile(`\{[^{}]*\}`)

// scopeForwardedPaths maps each existing file of args through c's PathScope,
// each operand once. A flag or package passes unchanged. PathScopeFiles
// drops a file with a notice, and a path it takes that names nothing errors:
// the tool would misread it.
func scopeForwardedPaths(ctx context.Context, c spells.Command, op, dir string, args []string) (_ []string, mapped bool, _ error) {
	var scoped, dropped, missing []string
	seen := map[string]bool{}
	for _, a := range args {
		rel, ok := forwardedFile(dir, a)
		if !ok {
			p := a
			if !filepath.IsAbs(p) {
				p = filepath.Join(dir, p)
			}
			_, err := os.Stat(p)
			if _, takes := c.ScopePath(filepath.ToSlash(filepath.Clean(a))); takes && !strings.HasPrefix(a, "-") && errors.Is(err, os.ErrNotExist) {
				missing = append(missing, a)
				continue
			}
			scoped = append(scoped, a)
			continue
		}
		operands, keep := c.ScopePath(rel)
		if !keep {
			dropped = append(dropped, a)
			continue
		}
		mapped = true
		for _, o := range operands {
			if !seen[o] {
				seen[o] = true
				scoped = append(scoped, o)
			}
		}
	}
	if len(missing) > 0 {
		return nil, false, fmt.Errorf("%s: the forwarded path(s) %s name no file under %s: create each one, or drop it from the args",
			op, strings.Join(missing, " "), dir)
	}
	if len(dropped) > 0 {
		_, stderr := spawn.OutputWriters(ctx)
		_, _ = fmt.Fprintf(stderr, "%s: takes no operand for the forwarded file(s) %s, so it leaves them out\n",
			op, strings.Join(dropped, " ")) // best effort: a lost notice changes no result
	}
	return scoped, mapped, nil
}

// forwardedFile is arg as a slash-separated path relative to dir when it names
// an existing regular file inside dir.
func forwardedFile(dir, arg string) (string, bool) {
	if arg == "" || strings.HasPrefix(arg, "-") {
		return "", false
	}
	p := arg
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	rel, err := filepath.Rel(dir, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// opName is op, or bin for a call with no op name to give.
func opName(op, bin string) string {
	if op != "" {
		return op
	}
	return bin
}

// namesTestScope tells a forwarded scope operand from a forwarded flag: the
// spell declares the operand's shape in TestScope, so no second declaration is
// needed. {dir}, {file} and {stem} match any text. An arg that starts with a
// dash is a flag, never an operand.
func namesTestScope(c spells.Command, args []string) bool {
	operand := func(re *regexp.Regexp) func(string) bool {
		return func(a string) bool { return !strings.HasPrefix(a, "-") && re.MatchString(a) }
	}
	for _, entry := range c.TestScope {
		parts := scopePlaceholder.Split(entry, -1)
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		re := regexp.MustCompile(fmt.Sprintf("^%s$", strings.Join(parts, ".+")))
		if slices.ContainsFunc(args, operand(re)) {
			return true
		}
	}
	return false
}

func joinNonEmpty(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return fmt.Sprintf("%s\n%s", a, b)
	}
}
