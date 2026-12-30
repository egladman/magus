package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/internal/sandbox"
	sandboxenv "github.com/egladman/magus/internal/sandbox/env"
	scissors "github.com/egladman/magus/libs/safetyscissors/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	magustypes "github.com/egladman/magus/types"
)

var (
	hookChange = types.Change{ID: "7", Head: strings.Repeat("a", 40)}
	hookUnits  = []string{"app"}
)

func init() { retryDelay = time.Millisecond }

// kernelConfines reports whether this host confines a required hook.
func kernelConfines() bool {
	level, err := scissors.Probe()
	return err == nil && level >= scissors.RequiredLevel
}

// TestMain lets the test binary serve as the sandbox launcher, since a hook confined by
// the kernel re-executes it, and keeps the private temp dirs hook policies make out of
// the host's TMPDIR. The launcher runs before the environment is reduced: it reads the
// variables its parent passed.
func TestMain(m *testing.M) {
	sandbox.MaybeLaunch()
	tmp, err := os.MkdirTemp("", "queue-test")
	if err == nil {
		err = os.Setenv("TMPDIR", tmp)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := testkit.Isolated(m).Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

// script is a hook running body with sh, which reads the appended inputs as $1 onward.
func script(body string) Command { return Command{"sh", "-c", body, "hook"} }

// newBox makes a box's home and temporary directory as checkout does, and removes them
// even when a hook left them unwritable.
func newBox(t *testing.T) (home, tmp string) {
	t.Helper()
	box := t.TempDir()
	home, tmp = filepath.Join(box, "home"), filepath.Join(box, "tmp")
	for _, dir := range []string{home, tmp} {
		require.NoError(t, os.Mkdir(dir, 0o700))
	}
	t.Cleanup(func() { makeWritable(box) })
	return home, tmp
}

// boxed is cand in a box of its own, as checkout gives every candidate.
func boxed(t *testing.T, cand types.Candidate) types.Candidate {
	t.Helper()
	cand.Home, cand.TempDir = newBox(t)
	return cand
}

// boxedRegen is r in a box of its own, as a candidate's regeneration runs.
func boxedRegen(t *testing.T, r types.Regeneration) types.Regeneration {
	t.Helper()
	r.Home, r.TempDir = newBox(t)
	return r
}

// lines is what a hook log holds, one entry per line.
func lines(log *bytes.Buffer) []string { return strings.Split(strings.TrimSpace(log.String()), "\n") }

func TestParseCommandReadsLiteralWords(t *testing.T) {
	for line, want := range map[string]Command{
		"magus run ci --no-default-charms":         {"magus", "run", "ci", "--no-default-charms"},
		"magus --sandbox=required run generate:rw": {"magus", "--sandbox=required", "run", "generate:rw"},
		`'/opt/my magus' run "ci"`:                 {"/opt/my magus", "run", "ci"},
		`./gate.sh a\ b 'x; y' "\$HOME *"`:         {"./gate.sh", "a b", "x; y", "$HOME *"},
		`sh -c 'test -f ok || exit 3'`:             {"sh", "-c", "test -f ok || exit 3"},
		"  make   test  ":                          {"make", "test"},
		`tool a~b 'a*b' --pattern=\*.go`:           {"tool", "a~b", "a*b", "--pattern=*.go"},
	} {
		got, err := ParseCommand("--gate", line)
		require.NoError(t, err, line)
		assert.Equal(t, want, got, line)
	}
}

// No shell runs a hook, so whatever a shell would act on is refused rather than passed
// on as text the line does not read as.
func TestParseCommandRefusesShellSyntax(t *testing.T) {
	for line, why := range map[string]string{
		"":                             "it names no command",
		"  ":                           "it names no command",
		"magus run ci $PROJECTS":       "$PROJECTS is a variable",
		`magus run ci "${HOME}/x"`:     "$HOME is a variable",
		"magus run ci $(cat projects)": "$(...) is a command substitution",
		"magus run ci `cat projects`":  "$(...) is a command substitution",
		"echo $((1+1))":                "$((...)) is arithmetic",
		"magus run ci | tee log":       "| joins two commands",
		"make && magus run ci":         "&& joins two commands",
		"make || true":                 "|| joins two commands",
		"make; magus run ci":           "it holds more than one command",
		"make\nmagus run ci":           "it holds more than one command",
		"magus run ci > log":           "> redirects it",
		"magus run ci 2>&1":            ">& redirects it",
		"magus run ci &":               "& runs it in the background",
		"! magus run ci":               "! negates it",
		"GOFLAGS=-v magus run ci":      "GOFLAGS= sets a variable",
		"rm *.tmp":                     "* is a pattern",
		"ls file?":                     "? is a pattern",
		"ls [ab]":                      "[ is a pattern",
		"echo {a,b}":                   "{ is a pattern",
		"ls ~/x":                       "~ is a home directory",
		"magus run ci # all of it":     "# starts a comment",
		"{ make; }":                    "it is a compound command",
		"if true; then make; fi":       "it is a compound command",
		"magus run 'ci":                "it does not parse as sh words",
	} {
		_, err := ParseCommand("--gate", line)
		var diag *magustypes.DiagnosticError
		require.True(t, errors.As(err, &diag), "%q: %v", line, err)
		assert.Equal(t, magustypes.QueueHookNotACommand, diag.Code, line)
		assert.Contains(t, err.Error(), why, line)
		assert.Contains(t, err.Error(), `--gate `, line)
		assert.Contains(t, err.Error(), "put the line in a script and point --gate at it", line)
	}
}

// A hook gets exactly its words and the appended inputs: nothing splits, expands or
// globs them, and nothing reaches it through the environment.
func TestGateGetsExactlyItsWordsAndUnitsAndNoQueueEnvironment(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "x.go"), nil, 0o644))
	var log bytes.Buffer
	g := CommandGate(Command{"printf", `[%s]\n`, "*", "$HOME"}, HookEnv{}, NewHookLog(&log))
	res, err := g.Validate(context.Background(), boxed(t, types.Candidate{Commit: "s1", Change: "7", Dir: dir}), []string{"libs/a b", "$HOME", "*", "/"})
	require.NoError(t, err)
	assert.True(t, res.Green)
	assert.Equal(t, []string{"[s1 #7] [*]", "[s1 #7] [$HOME]", "[s1 #7] [libs/a b]", "[s1 #7] [$HOME]", "[s1 #7] [*]", "[s1 #7] [/]"}, lines(&log))

	log.Reset()
	_, err = CommandGate(script(`env`), HookEnv{}, NewHookLog(&log)).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s1", Change: "7", Dir: dir}), hookUnits)
	require.NoError(t, err)
	assert.NotContains(t, log.String(), "MERGEQUEUE_")
}

// A hook line's `--` ends its own options and starts what it forwards, so the units
// go ahead of it. Appended after, the change's projects became arguments forwarded to
// every step, and the gate ran over every project instead of them.
func TestAHooksUnitsGoAheadOfItsForwardedArgs(t *testing.T) {
	dir := t.TempDir()
	var log bytes.Buffer
	g := CommandGate(Command{"printf", `[%s]\n`, "run", "--", "--inherited=fatal", "--"}, HookEnv{}, NewHookLog(&log))
	res, err := g.Validate(context.Background(), boxed(t, types.Candidate{Commit: "s1", Change: "7", Dir: dir}), []string{"libs/a", "docs"})
	require.NoError(t, err)
	assert.True(t, res.Green)
	assert.Equal(t, []string{"[s1 #7] [run]", "[s1 #7] [libs/a]", "[s1 #7] [docs]", "[s1 #7] [--]", "[s1 #7] [--inherited=fatal]", "[s1 #7] [--]"}, lines(&log))
}

func TestGateIsGreenOnExitZeroAndRedOtherwise(t *testing.T) {
	dir := t.TempDir()
	g := CommandGate(script(`test -f ok`), HookEnv{}, nil)
	cand := boxed(t, types.Candidate{Commit: "s1", Change: "7", Dir: dir})
	res, err := g.Validate(context.Background(), cand, hookUnits)
	require.NoError(t, err)
	assert.False(t, res.Green)
	assert.Equal(t, "the gate exited 1", res.Summary, "the hook line is the verdict's to record, never the prose's")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "ok"), nil, 0o644))
	res, err = g.Validate(context.Background(), cand, hookUnits)
	require.NoError(t, err)
	assert.True(t, res.Green)
}

// seenEnv reads the environment a hook wrote with `env -0 > seen` in dir.
func seenEnv(t *testing.T, dir string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "seen"))
	require.NoError(t, err)
	seen := map[string]string{}
	for kv := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\x00"), "\x00") {
		name, value, _ := strings.Cut(kv, "=")
		seen[name] = value
	}
	return seen
}

// boxedNames are the variables boxEnv sets.
var boxedNames = []string{"HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "TMPDIR",
	"MAGUS_CACHE_DIR", "MAGUS_CACHE_WRITE_ENABLED", "MAGUS_BROKER", "GOTOOLCHAIN", "MISE_DATA_DIR", "MISE_CONFIG_DIR", "MISE_TRUSTED_CONFIG_PATHS"}

// A hook runs the changes' code, so its environment is the sandbox's, built from the
// base's config: the names a sandboxed child gets and the base's passthrough, the mode,
// raised to best-effort, for a magus the hook runs, and over them the candidate's box.
// A credential, a GitHub Actions file command and anything else unnamed never reach it,
// and neither does any location of the queue's own caches, whatever the passthrough
// names: nothing inherited overrides the box.
func TestAHooksEnvironmentIsTheSandboxesInItsBox(t *testing.T) {
	for _, name := range []string{"MISE_GITHUB_TOKEN", "FOO_SECRET", "RANDOM_VAR", "MERGEQUEUE_TOKEN", "GITHUB_ENV"} {
		t.Setenv(name, "leaked")
	}
	runner := t.TempDir()
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "npm_config_cache", "XDG_RUNTIME_DIR", "XDG_CACHE_HOME", "MAGUS_CACHE_DIR", "TOOL_CACHE"} {
		t.Setenv(name, filepath.Join(runner, name))
	}
	t.Setenv("MAGUS_CACHE_WRITE_ENABLED", "false")
	t.Setenv("GOTOOLCHAIN", "auto")
	t.Setenv("MISE_DATA_DIR", "/runner/mise")
	t.Setenv("MISE_CONFIG_DIR", "/runner/mise-config")
	t.Setenv("MISE_TRUSTED_CONFIG_PATHS", "/work:/tmp")
	t.Setenv("PASSED", "p")
	t.Setenv("GLOB_X", "g")
	dir := t.TempDir()
	env := HookEnv{
		Sandbox: config.SandboxConfig{Env: config.SandboxEnv{Passthrough: []string{
			"PASSED", "GLOB_*", "GOCACHE", "GOMODCACHE", "GOPATH", "npm_config_cache", "XDG_*", "MAGUS_CACHE_DIR", "TOOL_CACHE", "HOME",
		}}},
		Spells: map[string]spell.Sandbox{"tool": {Allow: []spell.SandboxAllow{{Env: "TOOL_CACHE", Base: "xdgCache", Path: "tool", Mode: spell.SandboxAccessRW}}}},
		Fixed:  []string{"SET=s", "HOME=/fixed"},
	}
	cand := boxed(t, types.Candidate{Commit: "s", Dir: dir})
	_, err := CommandGate(script(`env -0 > seen`), env, nil).Validate(context.Background(), cand, hookUnits)
	require.NoError(t, err)
	seen := seenEnv(t, dir)

	for _, name := range []string{"MISE_GITHUB_TOKEN", "FOO_SECRET", "RANDOM_VAR", "MERGEQUEUE_TOKEN", "GITHUB_ENV", "GOCACHE", "GOMODCACHE", "GOPATH", "npm_config_cache", "XDG_RUNTIME_DIR", "TOOL_CACHE"} {
		assert.NotContains(t, seen, name, "%s reaches the hook", name)
	}
	home := cand.Home
	box := map[string]string{}
	for _, name := range boxedNames {
		box[name] = seen[name]
	}
	assert.Equal(t, map[string]string{
		"HOME":                      home,
		"XDG_CACHE_HOME":            filepath.Join(home, ".cache"),
		"XDG_CONFIG_HOME":           filepath.Join(home, ".config"),
		"XDG_DATA_HOME":             filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME":            filepath.Join(home, ".local", "state"),
		"TMPDIR":                    cand.TempDir,
		"MAGUS_CACHE_DIR":           filepath.Join(home, ".cache", "magus"),
		"MAGUS_CACHE_WRITE_ENABLED": "true",
		"MAGUS_BROKER":              "off",
		"GOTOOLCHAIN":               "local",
		"MISE_DATA_DIR":             "/runner/mise",
		"MISE_CONFIG_DIR":           "/runner/mise-config",
		"MISE_TRUSTED_CONFIG_PATHS": "/work:/tmp",
	}, box)
	require.NotEmpty(t, seen["MAGUS"])
	assert.Equal(t, fmt.Sprintf("%s%s%s", filepath.Dir(seen["MAGUS"]), string(os.PathListSeparator), os.Getenv("PATH")), seen["PATH"],
		"the inherited PATH, behind the running magus's own directory, so a bare magus in a hook is this build")
	assert.Equal(t, string(magustypes.SandboxModeBestEffort), seen[spawn.SandboxEnvVar])
	assert.Equal(t, "p", seen["PASSED"])
	assert.Equal(t, "g", seen["GLOB_X"])
	assert.Equal(t, "s", seen["SET"])
	assert.Equal(t, "/dev/null", seen["GIT_CONFIG_GLOBAL"], "a child reads no global git config")
	allowed := slices.Concat(sandboxenv.DefaultAllow(), boxedNames, []string{"PASSED", "GLOB_X", "SET"},
		// What magus gives every sandboxed child: itself, its mode, and no global git config.
		[]string{"MAGUS", "MAGUS_LEVEL", spawn.AncestorsEnvVar, spawn.SandboxEnvVar, spawn.TreeMarkEnv, "GIT_CONFIG_GLOBAL"},
		[]string{"SHLVL", "_", "OLDPWD", "PWD"}) // what sh sets itself
	for name := range seen {
		assert.Contains(t, allowed, name, "%s reaches the hook", name)
	}
}

// Where the runner names no mise directory, a hook's is where the runner's mise looks by
// default, and a runner with no trust list hands none on.
func TestBoxEnvFindsTheRunnersMiseByItsDefaults(t *testing.T) {
	t.Setenv("MISE_DATA_DIR", "")
	t.Setenv("MISE_CONFIG_DIR", "")
	t.Setenv("MISE_TRUSTED_CONFIG_PATHS", "")
	t.Setenv("XDG_DATA_HOME", "/runner/data")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "/runner/home")
	assert.Equal(t, []string{
		"HOME=/box/home",
		"XDG_CACHE_HOME=/box/home/.cache",
		"XDG_CONFIG_HOME=/box/home/.config",
		"XDG_DATA_HOME=/box/home/.local/share",
		"XDG_STATE_HOME=/box/home/.local/state",
		"TMPDIR=/box/tmp",
		"MAGUS_CACHE_DIR=/box/home/.cache/magus",
		"MAGUS_CACHE_WRITE_ENABLED=true",
		"MAGUS_BROKER=off",
		"GOTOOLCHAIN=local",
		"MISE_DATA_DIR=/runner/data/mise",
		"MISE_CONFIG_DIR=/runner/home/.config/mise",
	}, boxEnv("/box/home", "/box/tmp", ""))
}

// A base that requires the kernel sandbox keeps that mode for its hooks: where the
// kernel cannot confine them, none runs, and that is the machine's failure.
func TestARequiredBaseSandboxIsTheHooksToo(t *testing.T) {
	dir := t.TempDir()
	env := HookEnv{Sandbox: config.SandboxConfig{Mode: magustypes.SandboxModeRequired}}
	res, err := CommandGate(script(`echo "$MAGUS_SANDBOX" > seen`), env, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: dir}), hookUnits)
	if !kernelConfines() {
		require.ErrorIs(t, err, magustypes.SandboxRequired)
		assert.NoFileExists(t, filepath.Join(dir, "seen"))
		return
	}
	require.NoError(t, err)
	assert.True(t, res.Green)
	seen, err := os.ReadFile(filepath.Join(dir, "seen"))
	require.NoError(t, err)
	assert.Equal(t, "required\n", string(seen))
}

// A target's own grant bounds the hook as a spell's does, since the gate's magus stacks
// that target's sandbox on the hook's: the root test target's read of /proc reaches the
// box's policy read-only, and adds no other rule.
func TestABoxedHooksPolicyCarriesATargetsGrantAndNothingMore(t *testing.T) {
	home, tmp := newBox(t)
	without := hookCommand{Dir: t.TempDir(), Home: home, TempDir: tmp, Env: boxEnv(home, tmp, "")}
	with := without
	with.Spells = map[string]spell.Sandbox{".:test": {Allow: []spell.SandboxAllow{{Path: "/proc", Mode: spell.SandboxAccessRO}}}}
	before, err := without.policy()
	require.NoError(t, err)
	after, err := with.policy()
	require.NoError(t, err)

	ctx, status := t.Context(), "/proc/1/status"
	assert.ErrorIs(t, before.CheckRead(ctx, status), filesystem.ErrDenied)
	require.NoError(t, after.CheckRead(ctx, status))
	assert.ErrorIs(t, after.CheckWrite(ctx, status), filesystem.ErrDenied)
	assert.ErrorIs(t, after.CheckExec(ctx, status), filesystem.ErrDenied)
	added := slices.DeleteFunc(slices.Clone(after.FS.Rules), func(r filesystem.Rule) bool { return slices.Contains(before.FS.Rules, r) })
	dropped := slices.DeleteFunc(slices.Clone(before.FS.Rules), func(r filesystem.Rule) bool { return slices.Contains(after.FS.Rules, r) })
	assert.Equal(t, []filesystem.Rule{{Path: "/proc", Read: true}}, added)
	assert.Empty(t, dropped)
	assert.Empty(t, after.WritesOutside(with.Dir, home, tmp))
}

// goDecl stands in for the go spell's declaration: its toolchain read and run where the
// runner installed it, its caches written.
func goDecl(goroot string) map[string]spell.Sandbox {
	return map[string]spell.Sandbox{"go": {Allow: []spell.SandboxAllow{
		{Env: "MAGUS_TEST_GOROOT", Mode: spell.SandboxAccessRX},
		{Env: "GOCACHE", Base: "userCache", Path: "go-build", Mode: spell.SandboxAccessRWX},
		{Env: "GOMODCACHE", Base: "home", Path: "go/pkg/mod", Mode: spell.SandboxAccessRW},
	}}}
}

// A hook's policy is built from its box's environment: every cache a declaration grants
// resolves in its home, which it may write and run from, as go run runs what it caches in
// GOCACHE, while the runner's own caches are out of reach and the toolchain the runner
// installed is read and run where it is.
func TestABoxedHooksPolicyGrantsItsBoxAndNotTheRunnersCaches(t *testing.T) {
	runner := filesystem.ResolveRulePath(t.TempDir())
	goroot := filepath.Join(runner, "go")
	t.Setenv("GOCACHE", filepath.Join(runner, "gocache"))
	t.Setenv("GOMODCACHE", filepath.Join(runner, "gomod"))
	t.Setenv("MAGUS_TEST_GOROOT", goroot)
	home, tmp := newBox(t)
	c := hookCommand{Dir: t.TempDir(), Spells: goDecl(goroot), Home: home, TempDir: tmp, Env: boxEnv(home, tmp, "")}
	p, err := c.policy()
	require.NoError(t, err)

	ctx := t.Context()
	for _, path := range []string{
		filepath.Join(home, ".cache", "go-build", "29", "29d7-d", "magus-utils"),
		filepath.Join(home, "Library", "Caches", "go-build", "29", "29d7-d", "magus-utils"),
		filepath.Join(home, "go", "pkg", "mod", "cache", "x"),
		filepath.Join(tmp, "go-build1", "b001", "exe", "main"),
	} {
		require.NoError(t, p.CheckWrite(ctx, path), path)
		require.NoError(t, p.CheckExec(ctx, path), path)
	}
	require.NoError(t, p.CheckExec(ctx, filepath.Join(goroot, "bin", "go")))
	for _, path := range []string{
		filepath.Join(runner, "gocache", "ab", "x-d"),
		filepath.Join(runner, "gomod", "cache", "x"),
		filepath.Join(goroot, "bin", "go"),
		filepath.Join(filepath.Dir(home), "beside"),
	} {
		assert.ErrorIs(t, p.CheckWrite(ctx, path), filesystem.ErrDenied, path)
	}
	assert.Empty(t, p.WritesOutside(c.Dir, home, tmp))
}

// A hook whose policy would still write outside its box, as a base's config granting the
// runner's own GOCACHE would, is the machine's error: another candidate's hook could
// plant there what this one's gate replays. It never runs.
func TestAHookIsRefusedWhenItsPolicyWouldWriteOutsideItsBox(t *testing.T) {
	gocache := filesystem.ResolveRulePath(t.TempDir())
	env := HookEnv{Sandbox: config.SandboxConfig{Allow: []spell.SandboxAllow{{Path: gocache, Mode: spell.SandboxAccessRW}}}}
	dir := t.TempDir()
	res, err := CommandGate(script(`touch ran`), env, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: dir}), hookUnits)
	require.ErrorContains(t, err, fmt.Sprintf("the sandbox grants a hook write on `%s`, outside its candidate's box", gocache))
	assert.Equal(t, types.GateResult{}, res)
	assert.NoFileExists(t, filepath.Join(dir, "ran"))

	err = CommandRegenerate(script(`touch ran`), env, nil)(context.Background(), boxedRegen(t, types.Regeneration{Dir: dir, Change: hookChange, Paths: []string{"x"}, Units: hookUnits}))
	var refused *types.RefusedError
	require.False(t, errors.As(err, &refused), "the machine's, not the change's: %v", err)
	require.ErrorContains(t, err, "outside its candidate's box")
}

// Only a hook the change ran can have changed its box, so a box whose home or temporary
// directory is not the private directory the queue made, or that holds a link leading a
// grant out of it, makes that change red and the run goes on.
func TestABoxAHookChangedIsTheChangesRed(t *testing.T) {
	outside := t.TempDir()
	cacheGrant := map[string]spell.Sandbox{"tool": {Allow: []spell.SandboxAllow{{Base: "xdgCache", Path: "tool", Mode: spell.SandboxAccessRW}}}}
	for name, tc := range map[string]struct {
		change func(t *testing.T, home string)
		why    string
	}{
		"home is a link": {func(t *testing.T, home string) {
			require.NoError(t, os.Remove(home))
			require.NoError(t, os.Symlink(outside, home))
		}, "is a symbolic link"},
		"home is a file": {func(t *testing.T, home string) {
			require.NoError(t, os.Remove(home))
			require.NoError(t, os.WriteFile(home, nil, 0o600))
		}, "is not a directory"},
		"home is mode 000": {func(t *testing.T, home string) {
			require.NoError(t, os.Chmod(home, 0))
		}, "is mode 0000, not 0700"},
		"a link in home leads a grant out": {func(t *testing.T, home string) {
			require.NoError(t, os.Symlink(outside, filepath.Join(home, ".cache")))
		}, fmt.Sprintf("found a link in its box leading a grant out of it, to `%s`", filepath.Join(filesystem.ResolveRulePath(outside), "tool"))},
	} {
		t.Run(name, func(t *testing.T) {
			env := HookEnv{Spells: cacheGrant}
			dir := t.TempDir()
			cand := boxed(t, types.Candidate{Commit: "s", Dir: dir})
			tc.change(t, cand.Home)
			res, err := CommandGate(script(`touch ran`), env, nil).Validate(context.Background(), cand, hookUnits)
			require.NoError(t, err)
			assert.False(t, res.Green)
			assert.Contains(t, res.Summary, tc.why)
			assert.NoFileExists(t, filepath.Join(dir, "ran"))

			r := boxedRegen(t, types.Regeneration{Dir: dir, Change: hookChange, Paths: []string{"x"}, Units: hookUnits})
			tc.change(t, r.Home)
			err = CommandRegenerate(script(`touch ran`), env, nil)(context.Background(), r)
			var refused *types.RefusedError
			require.ErrorAs(t, err, &refused)
			assert.Contains(t, refused.Reason, tc.why)
		})
	}
}

// A hook builds a tool into its cache and runs it from there.
func TestAHookRunsWhatItBuildsInItsCache(t *testing.T) {
	dir := t.TempDir()
	body := `mkdir -p "$XDG_CACHE_HOME/go-build" && printf '#!/bin/sh\necho ran\n' > "$XDG_CACHE_HOME/go-build/tool" &&
		chmod +x "$XDG_CACHE_HOME/go-build/tool" && "$XDG_CACHE_HOME/go-build/tool" > seen`
	cand := boxed(t, types.Candidate{Commit: "s", Dir: dir})
	res, err := CommandGate(script(body), HookEnv{}, nil).Validate(context.Background(), cand, hookUnits)
	require.NoError(t, err)
	assert.True(t, res.Green, res.Summary)
	seen, err := os.ReadFile(filepath.Join(dir, "seen"))
	require.NoError(t, err)
	assert.Equal(t, "ran\n", string(seen))
	assert.FileExists(t, filepath.Join(cand.Home, ".cache", "go-build", "tool"))
}

// Two candidates of one validation keep separate caches: neither's hook finds the
// other's entries in its own, and where the kernel confines hooks, cannot read them.
func TestTwoCandidatesCannotSeeEachOthersCaches(t *testing.T) {
	first := boxed(t, types.Candidate{Commit: "a", Change: "1", Dir: t.TempDir()})
	res, err := CommandGate(script(`mkdir -p "$MAGUS_CACHE_DIR" && echo first > "$MAGUS_CACHE_DIR/entry"`), HookEnv{}, nil).
		Validate(context.Background(), first, hookUnits)
	require.NoError(t, err)
	require.True(t, res.Green, res.Summary)
	planted := filepath.Join(first.Home, ".cache", "magus", "entry")
	require.FileExists(t, planted)

	second := boxed(t, types.Candidate{Commit: "b", Change: "2", Dir: t.TempDir()})
	body := `ls -A "$MAGUS_CACHE_DIR" > own 2>/dev/null; echo "$MAGUS_CACHE_DIR" > dir; cat "$1" > read 2>/dev/null; true`
	res, err = CommandGate(Command{"sh", "-c", body, "hook", planted}, HookEnv{}, nil).Validate(context.Background(), second, nil)
	require.NoError(t, err)
	require.True(t, res.Green, res.Summary)
	own, err := os.ReadFile(filepath.Join(second.Dir, "own"))
	require.NoError(t, err)
	assert.Empty(t, string(own), "the second candidate's cache holds nothing the first wrote")
	cacheDir, err := os.ReadFile(filepath.Join(second.Dir, "dir"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(second.Home, ".cache", "magus")+"\n", string(cacheDir))
	if kernelConfines() {
		read, err := os.ReadFile(filepath.Join(second.Dir, "read"))
		require.NoError(t, err)
		assert.Empty(t, string(read), "landlock keeps the first candidate's box out of reach")
	}
}

// Where the kernel has landlock, a hook writes in its checkout and its box and nowhere
// else, and a process it starts is held to the same.
func TestAHookIsConfinedToItsBoxWhereTheKernelCan(t *testing.T) {
	if !kernelConfines() {
		t.Skip("no kernel sandbox on this host: best-effort confines the environment only")
	}
	dir, outside := t.TempDir(), t.TempDir()
	body := `touch in "$HOME/home-file" "$TMPDIR/tmp-file" && sh -c 'touch "$1/escaped"' child "$1"`
	cand := boxed(t, types.Candidate{Commit: "s", Dir: dir})
	res, err := CommandGate(Command{"sh", "-c", body, "hook", outside}, HookEnv{}, nil).Validate(context.Background(), cand, nil)
	require.NoError(t, err)
	assert.False(t, res.Green, "the write outside the grant fails")
	assert.FileExists(t, filepath.Join(dir, "in"))
	assert.FileExists(t, filepath.Join(cand.Home, "home-file"))
	assert.FileExists(t, filepath.Join(cand.TempDir, "tmp-file"))
	assert.NoFileExists(t, filepath.Join(outside, "escaped"))
}

// A target's read of /proc reaches a boxed hook's tree through the kernel, and stops at
// its landlock domain: the hook lists /proc and reads its own entries, and cannot read
// the environment of the process that started it, which sits outside that domain.
// Without the grant it cannot list /proc at all.
func TestAHooksProcGrantStopsAtItsLandlockDomainWhereTheKernelCan(t *testing.T) {
	if runtime.GOOS != "linux" || !kernelConfines() {
		t.Skip("no landlock on this host: /proc and its domains are Linux's")
	}
	body := `ls /proc >/dev/null && cat /proc/$$/status >/dev/null && touch listed
if cat "/proc/$1/environ" >/dev/null; then touch leaked; fi`
	proc := map[string]spell.Sandbox{".:test": {Allow: []spell.SandboxAllow{{Path: "/proc", Mode: spell.SandboxAccessRO}}}}
	for name, c := range map[string]struct {
		env    HookEnv
		listed bool
	}{"granted": {HookEnv{Spells: proc}, true}, "not granted": {HookEnv{}, false}} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cand := boxed(t, types.Candidate{Commit: "s", Dir: dir})
			_, err := CommandGate(Command{"sh", "-c", body, "hook", strconv.Itoa(os.Getpid())}, c.env, nil).Validate(context.Background(), cand, nil)
			require.NoError(t, err)
			if c.listed {
				assert.FileExists(t, filepath.Join(dir, "listed"))
			} else {
				assert.NoFileExists(t, filepath.Join(dir, "listed"))
			}
			assert.NoFileExists(t, filepath.Join(dir, "leaked"))
		})
	}
}

// git needs nothing from the runner's home: a hook runs it in its checkout with its box's.
func TestAHookRunsGitWithItsBoxsHome(t *testing.T) {
	dir := t.TempDir()
	res, err := CommandGate(script(`git init -q . && git status --porcelain > seen`), HookEnv{}, nil).
		Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: dir}), hookUnits)
	require.NoError(t, err)
	assert.True(t, res.Green, res.Summary)
	assert.FileExists(t, filepath.Join(dir, "seen"))
}

// A hook in a candidate's checkout reads the object store every candidate shares and
// writes none of it; its checkout's own git directory, where the index lives, stays its
// to write. Where the kernel has landlock, a write into the store fails.
func TestAHookCannotWriteTheSharedObjectStore(t *testing.T) {
	root, commit := gitRepository(t, map[string]string{"a.txt": "a\n"})
	drv := gitDriver(t, root)
	cand, err := checkout(t.Context(), drv, root, t.TempDir(), "candidate-1", commit)
	require.NoError(t, err)
	t.Cleanup(func() { _ = discard(context.Background(), drv, root, cand) })
	objects := filepath.Join(root, ".git", "objects")
	own := filepath.Join(root, ".git", "worktrees", "checkout")
	require.DirExists(t, own)

	p, err := hookCommand{Dir: cand.Dir, Home: cand.Home, TempDir: cand.TempDir, Env: boxEnv(cand.Home, cand.TempDir, "")}.policy()
	require.NoError(t, err)
	assert.ErrorIs(t, p.CheckWrite(t.Context(), filepath.Join(objects, "ab", "cd")), filesystem.ErrDenied)
	require.NoError(t, p.CheckRead(t.Context(), filepath.Join(objects, "ab", "cd")))
	require.NoError(t, p.CheckWrite(t.Context(), filepath.Join(own, "index")))
	assert.Empty(t, p.WritesOutside(cand.Dir, cand.Home, cand.TempDir), "the checkout's own git directory is its to write")

	if !kernelConfines() {
		t.Skip("no kernel sandbox on this host: best-effort confines the environment only")
	}
	res, err := CommandGate(script(fmt.Sprintf(`touch %q && touch %q`, filepath.Join(own, "probe"), filepath.Join(objects, "planted"))), HookEnv{}, nil).
		Validate(t.Context(), cand, hookUnits)
	require.NoError(t, err)
	assert.False(t, res.Green)
	assert.FileExists(t, filepath.Join(own, "probe"))
	assert.NoFileExists(t, filepath.Join(objects, "planted"))
}

// Every kind of hook takes the same HookEnv: a passthrough name and a fixed assignment
// reach a gate, a regeneration and a facts hook alike, over the queue's own value.
func TestEveryHookTakesItsHookEnv(t *testing.T) {
	t.Setenv("PASSED", "p")
	t.Setenv("FIXED", "queue")
	env := HookEnv{Sandbox: config.SandboxConfig{Env: config.SandboxEnv{Passthrough: []string{"PASSED", "FIXED"}}}, Fixed: []string{"FIXED=f"}}
	record := script(`echo "$PASSED $FIXED" > seen; echo '{"units": ["//..."]}'`)
	ctx := withSecrets(context.Background())

	gated := t.TempDir()
	_, err := CommandGate(record, env, nil).Validate(ctx, boxed(t, types.Candidate{Commit: "s", Dir: gated}), hookUnits)
	require.NoError(t, err)
	regenerated := t.TempDir()
	require.NoError(t, CommandRegenerate(record, env, nil)(ctx, boxedRegen(t, types.Regeneration{Dir: regenerated, Change: hookChange, Paths: []string{"x"}, Units: hookUnits})))
	asked := t.TempDir()
	_, err = NewInspector(record, asked, env, nil).AllUnits(ctx)
	require.NoError(t, err)

	for _, dir := range []string{gated, regenerated, asked} {
		seen, err := os.ReadFile(filepath.Join(dir, "seen"))
		require.NoError(t, err)
		assert.Equal(t, "p f\n", string(seen), dir)
	}
}

// A hook is usually a nested magus, and landlock domains stack, so the hook gets the
// declarations of every spell the base loaded: a spell's toolchain variable reaches a
// gate, which may run the toolchain, and a facts hook, which runs in the base's own
// checkout with the queue's own caches, may write a spell's cache there.
func TestAHookGetsEverySpellTheBaseLoaded(t *testing.T) {
	tool, cache := filesystem.ResolveRulePath(t.TempDir()), filesystem.ResolveRulePath(t.TempDir())
	t.Setenv("MAGUS_TEST_SPELL_TOOL", tool)
	t.Setenv("MAGUS_TEST_SPELL_CACHE", cache)
	dir := t.TempDir()
	env := HookEnv{Spells: map[string]spell.Sandbox{"tool": {
		Allow: []spell.SandboxAllow{
			{Env: "MAGUS_TEST_SPELL_TOOL", Mode: spell.SandboxAccessRX},
			{Env: "MAGUS_TEST_SPELL_CACHE", Base: "userCache", Path: "tool", Mode: spell.SandboxAccessRW},
		},
		Env: spell.SandboxEnv{Passthrough: []string{"MAGUS_TEST_SPELL_TOOL", "MAGUS_TEST_SPELL_CACHE"}},
	}}}
	cand := boxed(t, types.Candidate{Commit: "s", Dir: dir})
	res, err := CommandGate(script(`echo "$MAGUS_TEST_SPELL_TOOL" > seen`), env, nil).Validate(context.Background(), cand, hookUnits)
	require.NoError(t, err)
	assert.True(t, res.Green)
	seen, err := os.ReadFile(filepath.Join(dir, "seen"))
	require.NoError(t, err)
	assert.Equal(t, tool+"\n", string(seen))
	gate, err := hookCommand{Dir: dir, Spells: env.Spells, Home: cand.Home, TempDir: cand.TempDir, Env: boxEnv(cand.Home, cand.TempDir, "")}.policy()
	require.NoError(t, err)
	require.NoError(t, gate.CheckExec(context.Background(), filepath.Join(tool, "bin", "tool")))
	assert.ErrorIs(t, gate.CheckWrite(context.Background(), filepath.Join(cache, "x")), filesystem.ErrDenied, "the runner's cache is not the box's")

	p, err := hookCommand{Dir: dir, Spells: env.Spells}.policy()
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(p.TempDir) })
	require.NoError(t, p.CheckWrite(context.Background(), filepath.Join(cache, "x")))
	withoutSpells, err := hookCommand{Dir: dir}.policy()
	require.NoError(t, err)
	assert.ErrorIs(t, withoutSpells.CheckWrite(context.Background(), filepath.Join(cache, "x")), filesystem.ErrDenied)
}

func TestAPassthroughThatIsNoGlobIsAnError(t *testing.T) {
	env := HookEnv{Sandbox: config.SandboxConfig{Env: config.SandboxEnv{Passthrough: []string{"*"}}}}
	_, err := CommandGate(Command{"true"}, env, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: t.TempDir()}), hookUnits)
	require.ErrorIs(t, err, magustypes.AllowlistUnresolved)
}

// A candidate's lines name its change, and a commit gated as it stands says it is the
// base, so the interleaved log of several gates reads on its own.
func TestGateTagsEveryOutputLineWithTheCommitAndWhatItHolds(t *testing.T) {
	var log bytes.Buffer
	g := CommandGate(script(`printf 'one\ntwo\n'; echo three >&2; printf 'no newline'`), HookEnv{}, NewHookLog(&log))
	_, err := g.Validate(context.Background(), boxed(t, types.Candidate{Commit: "0123456789abcdef", Change: "7", Dir: t.TempDir()}), hookUnits)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"[0123456789ab #7] one", "[0123456789ab #7] two", "[0123456789ab #7] three", "[0123456789ab #7] no newline"}, lines(&log))

	log.Reset()
	_, err = CommandGate(script(`echo one`), HookEnv{}, NewHookLog(&log)).Validate(context.Background(), boxed(t, types.Candidate{Commit: "fedcba9876543210", Dir: t.TempDir()}), hookUnits)
	require.NoError(t, err)
	assert.Equal(t, []string{"[fedcba987654 base] one"}, lines(&log))
}

func TestHookLogSpoolsLongLinesWithoutBlockingAnotherPipe(t *testing.T) {
	var log bytes.Buffer
	logger := NewHookLog(&log)
	out, diag := logger.Prefixed("out: "), logger.Prefixed("err: ")
	line := fmt.Sprintf("%s☀%s", strings.Repeat("a", hookLineBytes-1), strings.Repeat("b", hookLineBytes-2))
	data := []byte(line)
	for i := range data {
		if n, err := out.Write(data[i : i+1]); n != 1 || err != nil {
			t.Fatalf("byte %d: wrote %d, error %v", i, n, err)
		}
	}
	p := out.(*prefixed)
	require.NotNil(t, p.spool)
	require.LessOrEqual(t, len(p.buf), hookLineBytes)
	require.Empty(t, log.String())
	_, err := diag.Write([]byte("ready\n"))
	require.NoError(t, err)
	require.NoError(t, diag.Close())
	require.Equal(t, "err: ready\n", log.String())

	// End the first line exactly at a buffer boundary. Leave the last
	// unterminated and hand it to the writer in one large write.
	tail := line + "\r"
	rest := []byte("\n\nshort\n" + tail)
	n, err := out.Write(rest)
	require.NoError(t, err)
	require.Equal(t, len(rest), n)
	want := strings.Join([]string{"err: ready", "out: " + line, "out: ", "out: short", ""}, "\n")
	require.Equal(t, want, log.String())
	require.NoError(t, out.Close())
	require.Equal(t, fmt.Sprintf("%sout: %s\n", want, tail), log.String())
}

type failedHookLog struct {
	out, diag error
}

func (w failedHookLog) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("diagnostic")) {
		return 0, w.diag
	}
	return 0, w.out
}

func TestGateReportsErrorsClosingBothPipesAndTheSharedSpool(t *testing.T) {
	w := failedHookLog{out: errors.New("stdout failed"), diag: errors.New("stderr failed")}
	logger := NewHookLog(w)
	cand := boxed(t, types.Candidate{Commit: "s", Dir: t.TempDir()})
	cmd := script("printf output; printf diagnostic >&2")
	_, err := SingleCommandGate(cmd, HookEnv{}, logger).Validate(t.Context(), cand, hookUnits)
	require.ErrorIs(t, err, w.out)
	require.ErrorIs(t, err, w.diag)
	_, err = CommandGate(script("printf output"), HookEnv{}, logger).Validate(t.Context(), cand, hookUnits)
	require.ErrorIs(t, err, w.out)
}

// The child can reach its intended exit only if the log publishes its first
// line while the gate is running. Both pipes end with independent fragments.
func TestGateStreamsBeforeExitAndKeepsTheFaultTail(t *testing.T) {
	dir := t.TempDir()
	log := &gateHandshake{path: filepath.Join(dir, "seen")}
	cmd := script(`printf 'ready\nout'
		while ! test -f seen; do sleep 0.01; done
		printf 'No space left on device' >&2
		exit 3`)
	g := SingleCommandGate(cmd, HookEnv{CriticalFree: math.MaxInt64}, NewHookLog(log))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	res, err := g.Validate(ctx, boxed(t, types.Candidate{Commit: "s", Change: "7", Dir: dir}), hookUnits)
	require.NoError(t, err)
	assert.Equal(t, types.GateResult{
		Summary:  "the gate exited 3",
		Fault:    types.FaultDisk,
		Argv:     slices.Concat([]string(cmd), hookUnits),
		ExitCode: new(3),
	}, res)
	assert.ElementsMatch(t, []string{"[s #7] ready", "[s #7] out", "[s #7] No space left on device"}, lines(&log.Buffer))
}

type gateHandshake struct {
	bytes.Buffer
	path string
}

func (w *gateHandshake) Write(p []byte) (int, error) {
	if string(p) == "[s #7] ready\n" {
		if err := os.WriteFile(w.path, nil, 0o600); err != nil {
			return 0, err
		}
	}
	return w.Buffer.Write(p)
}

func TestGateRunsATemporaryFailureAgainAndThenCallsItRed(t *testing.T) {
	g := CommandGate(script(`echo x >> tries; test "$(wc -l < tries)" -ge 3 || exit 75`), HookEnv{}, nil)
	res, err := g.Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: t.TempDir()}), hookUnits)
	require.NoError(t, err)
	assert.True(t, res.Green)

	res, err = CommandGate(script(`exit 75`), HookEnv{}, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: t.TempDir()}), hookUnits)
	require.NoError(t, err, "the change's processes chose the exit status, so it proves nothing about the machine")
	assert.False(t, res.Green)
	assert.Equal(t, "the gate exited 75 (temporary failure) 3 times", res.Summary)
}

// A gate that exits with a signal's status chose it, so it is the change's red verdict.
// Only the gate's own death by a signal is unjudged.
func TestAGateExitingWithASignalStatusIsTheChangesRedVerdict(t *testing.T) {
	for body, why := range map[string]string{
		`sh -c 'kill -KILL $$'; exit $?`: "exited 137",
		`exit 143`:                       "exited 143",
	} {
		res, err := CommandGate(script(body), HookEnv{}, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: t.TempDir()}), hookUnits)
		require.NoError(t, err, body)
		assert.False(t, res.Green)
		assert.Contains(t, res.Summary, why, body)
	}
}

func TestAVariablePassedToTheGateReachesIt(t *testing.T) {
	t.Setenv("TZ", "Australia/Lord_Howe")
	env, err := HookEnv{}.Pass([]string{"TZ"})
	require.NoError(t, err)
	dir := t.TempDir()
	res, err := CommandGate(script(`printf %s "$TZ" > tz`), env, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: dir}), hookUnits)
	require.NoError(t, err)
	require.True(t, res.Green)
	got, err := os.ReadFile(filepath.Join(dir, "tz"))
	require.NoError(t, err)
	assert.Equal(t, "Australia/Lord_Howe", string(got))
}

func runGateFault(t *testing.T, env HookEnv, body string) types.Fault {
	t.Helper()
	res, err := CommandGate(script(body), env, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: t.TempDir()}), hookUnits)
	require.NoError(t, err)
	return res.Fault
}

const noSpace = `echo 'write /tmp/x: No space left on device' >&2; exit 1`

type gateFaultSuite struct{ suite.Suite }

func TestQueueGateFaultSuite(t *testing.T) { suite.Run(t, new(gateFaultSuite)) }

func (s *gateFaultSuite) TestExit75IsATemporaryFailure() {
	s.Equal(types.FaultTempFail, runGateFault(s.T(), HookEnv{}, `exit 75`))
}

func (s *gateFaultSuite) TestExitOneCarriesNoFault() {
	s.Equal(types.FaultNone, runGateFault(s.T(), HookEnv{}, `exit 1`))
}

func (s *gateFaultSuite) TestNoSpaceOnADiskUnderTheFloorIsADiskFault() {
	s.Equal(types.FaultDisk, runGateFault(s.T(), HookEnv{CriticalFree: math.MaxInt64}, noSpace))
}

func (s *gateFaultSuite) TestNoSpaceWithTheFloorOffCarriesNoFault() {
	s.Equal(types.FaultNone, runGateFault(s.T(), HookEnv{}, noSpace))
}

func (s *gateFaultSuite) TestNoSpaceOnADiskAboveTheFloorCarriesNoFault() {
	s.Equal(types.FaultNone, runGateFault(s.T(), HookEnv{CriticalFree: 1}, noSpace))
}

func (s *gateFaultSuite) TestARedOnADiskUnderTheFloorWithoutNoSpaceCarriesNoFault() {
	s.Equal(types.FaultNone, runGateFault(s.T(), HookEnv{CriticalFree: math.MaxInt64}, `exit 1`))
}

func (s *gateFaultSuite) TestGateFaultNeedsTheOutputToSayNoSpace() {
	failed := changeFailure{why: "exited 1", code: 1}
	s.Equal(types.FaultNone, gateFault(failed, "boom", s.T().TempDir(), math.MaxInt64))
	s.Equal(types.FaultDisk, gateFault(failed, "No space left on device", s.T().TempDir(), math.MaxInt64))
}

func (s *gateFaultSuite) TestAnOutputTailKeepsTheEndOfALongOutput() {
	tail := &outputTail{max: 8}
	for range 10 {
		_, err := tail.Write([]byte("0123456789"))
		s.Require().NoError(err)
	}
	s.Equal("23456789", tail.String())
}

// Nothing a hook started outlives it: before, a background process kept running after
// the gate returned, into the next candidate and past the verdict it led to.
func TestAHooksProcessesDoNotOutliveIt(t *testing.T) {
	dir := t.TempDir()
	res, err := CommandGate(script(`(sleep 0.3; touch late) & echo started`), HookEnv{}, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: dir}), hookUnits)
	require.NoError(t, err)
	assert.True(t, res.Green)
	time.Sleep(600 * time.Millisecond)
	assert.NoFileExists(t, filepath.Join(dir, "late"))
}

func TestARegenerationGetsItsUnitsAsArgumentsAndIsRefusedWhenItFails(t *testing.T) {
	regen := CommandRegenerate(script(`cat > got; printf '[%s]' "$@" > units`), HookEnv{}, nil)
	dir := t.TempDir()
	require.NoError(t, regen(context.Background(), boxedRegen(t, types.Regeneration{Dir: dir, Change: hookChange, Paths: []string{"app/gen/a", "app/gen/b"}, Units: []string{"app", "lib"}})))
	got, err := os.ReadFile(filepath.Join(dir, "got"))
	require.NoError(t, err)
	assert.Equal(t, "app/gen/a\napp/gen/b\n", string(got))
	units, err := os.ReadFile(filepath.Join(dir, "units"))
	require.NoError(t, err)
	assert.Equal(t, "[app][lib]", string(units))

	err = CommandRegenerate(script(`exit 3`), HookEnv{}, nil)(context.Background(), boxedRegen(t, types.Regeneration{Dir: t.TempDir(), Change: hookChange, Paths: []string{"x"}, Units: hookUnits}))
	var refused *types.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, &types.RefusedError{Reason: "the regeneration exited 3", Paths: []string{"x"}}, refused)

	err = CommandRegenerate(script(`kill -KILL $$`), HookEnv{}, nil)(context.Background(), boxedRegen(t, types.Regeneration{Dir: t.TempDir(), Change: hookChange, Paths: []string{"x"}, Units: hookUnits}))
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Reason, "was killed")
}

// A gate or a regeneration always runs in a box; one with none never runs with the
// queue's own home and caches instead.
func TestAHookWithNoBoxIsTheMachinesError(t *testing.T) {
	dir := t.TempDir()
	_, err := CommandGate(script(`touch ran`), HookEnv{}, nil).Validate(context.Background(), types.Candidate{Commit: "s", Dir: dir}, hookUnits)
	require.EqualError(t, err, "gate on `s`: the candidate has no box to run its hooks in")
	err = CommandRegenerate(script(`touch ran`), HookEnv{}, nil)(context.Background(), types.Regeneration{Dir: dir, Change: hookChange, Paths: []string{"x"}, Units: hookUnits})
	require.EqualError(t, err, fmt.Sprintf("regenerate %s: the candidate has no box to run its hooks in", hookChange.Label()))
	assert.NoFileExists(t, filepath.Join(dir, "ran"))
}

// A hook that cannot start is a machine failure: a checkout gone, or a program nothing
// provides, which no change's code chose.
func TestAHookThatCannotStartIsTheMachinesFailure(t *testing.T) {
	_, err := CommandGate(Command{"true"}, HookEnv{}, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: filepath.Join(t.TempDir(), "gone")}), hookUnits)
	require.ErrorContains(t, err, "gate on `s`")
	_, err = CommandGate(Command{"no-such-gate-program"}, HookEnv{}, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: t.TempDir()}), hookUnits)
	require.ErrorContains(t, err, "gate on `s`")
}

// facts is a build tool's facts command: the queue appends the fact it asks for, as a
// person running `facts affected` would type it.
var facts = script(`case "$1" in
	affected) read p; printf '{"count": 1, "matrix": [], "affected": ["%s"], "unbounded_by": ""}' "${p%%/*}";;
	outputs) echo '{"outputs": ["gen/a", "elsewhere"], "updated": ["docs/b.md", "gen/a"], "maintained": [".gitattributes"]}';;
	generation) cat > asked; echo '{"units": ["app"], "code": ["app/gen.go"], "unbounded": ""}';;
	all) echo '{"units": ["//..."]}';;
	*) exit 9;;
	esac`)

// withSecrets gives ctx the resolver spawn requires before it hands back captured output:
// with none it refuses rather than return text it could not redact.
func withSecrets(ctx context.Context) context.Context {
	return testkit.WithEnvResolver(ctx)
}

func TestInspectorPassesTheQueryAsAnArgument(t *testing.T) {
	// magus affected --plan prints a shard plan with affected and unbounded_by beside it.
	got, unboundedBy, err := NewInspector(facts, t.TempDir(), HookEnv{}, nil).Affected(withSecrets(context.Background()), hookChange, []string{"app/main.go"})
	require.NoError(t, err)
	assert.Equal(t, []string{"app"}, got)
	assert.Empty(t, unboundedBy)
}

func TestInspectorDistinguishesAnUnboundedSetFromAFailedQuery(t *testing.T) {
	ctx := withSecrets(context.Background())
	_, unboundedBy, err := NewInspector(script(`echo '{}'`), t.TempDir(), HookEnv{}, nil).Affected(ctx, hookChange, []string{"x"})
	require.NoError(t, err)
	assert.Equal(t, "the affected hook printed no affected set", unboundedBy)

	_, _, err = NewInspector(script(`exit 3`), t.TempDir(), HookEnv{}, nil).Affected(ctx, hookChange, []string{"x"})
	require.EqualError(t, err, "affected hook: exited 3")

	got, unboundedBy, err := NewInspector(script(`exit 3`), t.TempDir(), HookEnv{}, nil).Affected(ctx, hookChange, nil)
	require.NoError(t, err, "a change touching nothing is not asked about")
	assert.Equal(t, []string{}, got)
	assert.Empty(t, unboundedBy)
}

// A facts command that answers only "outputs" declares no update and maintains nothing.
func TestInspectorReadsAnOutputsOnlyAnswer(t *testing.T) {
	writes, err := NewInspector(script(`echo '{"outputs": ["gen/a"]}'`), t.TempDir(), HookEnv{}, nil).Classify(withSecrets(context.Background()), []string{"gen/a", ".gitattributes"})
	require.NoError(t, err)
	assert.Equal(t, map[string]types.Writes{"gen/a": {Output: true}}, writes)
}

// The auto_resolve fact is the build tool's classification of one merge, asked with the
// merge base's content and the merge; a command that cannot answer it settles nothing.
func TestInspectorChecksAutoResolution(t *testing.T) {
	dir := t.TempDir()
	facts := script(`case "$1" in
	auto_resolve) cat > asked; echo '{"auto_resolve": true, "verdict": "CHANGELOG.md: prose (a glob)"}';;
	*) exit 9;;
	esac`)
	verdict, ok, err := NewInspector(facts, dir, HookEnv{}, nil).AutoResolvable(withSecrets(context.Background()), "CHANGELOG.md", []byte("a\n"), []byte("a\nb\n"))
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "CHANGELOG.md: prose (a glob)", verdict)
	asked, err := os.ReadFile(filepath.Join(dir, "asked"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"path": "CHANGELOG.md", "base": "a\n", "merged": "a\nb\n"}`, string(asked))

	verdict, ok, err = NewInspector(script(`exit 9`), dir, HookEnv{}, nil).AutoResolvable(withSecrets(context.Background()), "x.go", nil, nil)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, "x.go: the facts command answered no auto_resolve (auto_resolve hook: exited 9)", verdict)
}

// The classify_edit fact is asked with both sides of one path, null where it is absent;
// a command that cannot answer it, or answers a tier no path has, classifies the path as
// code.
func TestInspectorClassifiesEdits(t *testing.T) {
	ctx := withSecrets(context.Background())
	dir := t.TempDir()
	facts := script(`case "$1" in
	classify_edit) cat > asked; echo '{"tier": "prose", "why": "a glob"}';;
	*) exit 9;;
	esac`)
	got, err := NewInspector(facts, dir, HookEnv{}, nil).ClassifyEdit(ctx, "CHANGELOG.md", nil, []byte("a\n"))
	require.NoError(t, err)
	assert.Equal(t, types.ClassifiedPath{Path: "CHANGELOG.md", Tier: types.CarryProse, Why: "a glob"}, got)
	asked, err := os.ReadFile(filepath.Join(dir, "asked"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"path": "CHANGELOG.md", "old": null, "cur": "a\n"}`, string(asked))

	got, err = NewInspector(script(`echo '{"tier": "rebase", "why": "a guess"}'`), dir, HookEnv{}, nil).ClassifyEdit(ctx, "x.go", nil, nil)
	require.NoError(t, err)
	assert.Equal(t, types.ClassifiedPath{Path: "x.go", Tier: types.CarryCode, Why: `the classify_edit hook answered tier "rebase"`}, got)

	got, err = NewInspector(script(`exit 9`), dir, HookEnv{}, nil).ClassifyEdit(ctx, "x.go", nil, nil)
	require.NoError(t, err)
	assert.Equal(t, types.ClassifiedPath{Path: "x.go", Tier: types.CarryCode, Why: "the facts command answered no classify_edit (classify_edit hook: exited 9)"}, got)
}

func TestInspectorReportsWritesGenerationAndEveryUnit(t *testing.T) {
	ctx := withSecrets(context.Background())
	dir := t.TempDir()
	f := NewInspector(facts, dir, HookEnv{}, nil)
	writes, err := f.Classify(ctx, []string{"gen/a", "src/b", "docs/b.md", ".gitattributes"})
	require.NoError(t, err)
	assert.Equal(t, map[string]types.Writes{"gen/a": {Output: true, Updated: true}, "docs/b.md": {Updated: true}, ".gitattributes": {Maintained: true}}, writes,
		"only what was asked about")

	g, err := f.Generation(ctx, []string{"gen/a"}, []string{"app/gen.go", "docs/x.md"})
	require.NoError(t, err)
	assert.Equal(t, types.Generation{Units: []string{"app"}, Code: []string{"app/gen.go"}}, g)
	assert.False(t, regenerationProven(g))
	asked, err := os.ReadFile(filepath.Join(dir, "asked"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"outputs": ["gen/a"], "changed": ["app/gen.go", "docs/x.md"]}`, string(asked))

	all, err := f.AllUnits(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"//..."}, all, "the build tool's own spelling of every unit")

	_, err = NewInspector(script(`echo '{"units": []}'`), dir, HookEnv{}, nil).AllUnits(ctx)
	require.EqualError(t, err, "all hook named no unit", "no arguments would leave what runs to the tool's default")
}

// The queue appends units after the hook's own words with no "--" between, so a unit
// a hook could read as an option never reaches it.
func TestAUnitAHookCouldReadAsAnOptionIsNeverAppended(t *testing.T) {
	for _, unit := range []string{"-x", "--gate=sh", ""} {
		dir := t.TempDir()
		_, err := CommandGate(script(`touch ran`), HookEnv{}, nil).Validate(context.Background(), boxed(t, types.Candidate{Commit: "s", Dir: dir}), []string{"app", unit})
		require.ErrorContains(t, err, "which a hook would read as an option", "%q", unit)
		assert.NoFileExists(t, filepath.Join(dir, "ran"), "%q", unit)
	}
	_, err := CommandGate(Command{"true"}, HookEnv{}, nil).Validate(t.Context(), boxed(t, types.Candidate{Commit: "s", Dir: t.TempDir(), AllUnits: true}), []string{""})
	require.ErrorContains(t, err, "is empty", "the build tool's answer may be an option, never nothing")
}

// Paths reach a hook's stdin one per line, and git allows a line break in a path, which
// would read as two paths: such a path is never written.
func TestAPathWithALineBreakNeverReachesAHooksStdin(t *testing.T) {
	ctx := withSecrets(context.Background())
	for _, broken := range []string{"gen/a\napp/main.go", "gen/a\r"} {
		dir := t.TempDir()
		err := CommandRegenerate(script(`cat > got`), HookEnv{}, nil)(ctx, boxedRegen(t, types.Regeneration{Dir: dir, Change: hookChange, Paths: []string{"gen/ok", broken}, Units: hookUnits}))
		var refused *types.RefusedError
		require.ErrorAs(t, err, &refused, "%q", broken)
		assert.Equal(t, []string{broken}, refused.Paths)
		assert.NoFileExists(t, filepath.Join(dir, "got"), "the regeneration never ran")

		got, unboundedBy, err := NewInspector(script(`exit 9`), dir, HookEnv{}, nil).Affected(ctx, hookChange, []string{"app/x.go", broken})
		require.NoError(t, err, "the hook is not asked")
		assert.Nil(t, got)
		assert.Contains(t, unboundedBy, "holds a line break", "every unit is gated instead")

		writes, err := NewInspector(script(`cat > asked; echo '{"outputs": ["gen/ok"]}'`), dir, HookEnv{}, nil).Classify(ctx, []string{"gen/ok", broken})
		require.NoError(t, err)
		assert.Equal(t, map[string]types.Writes{"gen/ok": {Output: true}}, writes, "left unclassified, which is source")
		asked, err := os.ReadFile(filepath.Join(dir, "asked"))
		require.NoError(t, err)
		assert.Equal(t, "gen/ok\n", string(asked))
	}
}

// boxedRun is what a probe printed from a box, one line each, with the box's own
// directory written <box> so that two boxes compare.
func boxedRun(t *testing.T, out string) []string {
	t.Helper()
	var home string
	for line := range strings.SplitSeq(out, "\n") {
		if v, ok := strings.CutPrefix(line, "HOME="); ok {
			home = v
		}
	}
	require.NotEmpty(t, home, "the probe printed no HOME: %s", out)
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(out, filepath.Dir(home), "<box>")), "\n")
	// The tree mark names this run's own process tree, so no two runs share it.
	return slices.DeleteFunc(lines, func(l string) bool { return strings.HasPrefix(l, spawn.TreeMarkEnv+"=") })
}

// CI gates a change with GateCommit and the queue with a CommandGate: a gate on the same
// commit under the same HookEnv starts in the same checkout layout, with the same
// environment, whichever of them runs it.
func TestGateCommitGatesInTheBoxAndEnvironmentValidationGivesACandidate(t *testing.T) {
	root, commit := gitRepository(t, map[string]string{"a.txt": "a\n"})
	drv := gitDriver(t, root)
	t.Setenv("PASSED", "p")
	t.Setenv("MISE_DATA_DIR", "/runner/mise")
	env := HookEnv{Sandbox: config.SandboxConfig{Env: config.SandboxEnv{Passthrough: []string{"PASSED"}}}, Fixed: []string{"SET=s"}}
	probe := script(`pwd; cat a.txt; env | grep -v -e '^_=' -e '^SHLVL=' | sort`)

	var direct bytes.Buffer
	scratch := t.TempDir()
	require.NoError(t, GateCommit(t.Context(), drv, root, scratch, commit, probe, "", env, &direct, &direct))
	left, err := os.ReadDir(scratch)
	require.NoError(t, err)
	assert.Empty(t, left, "GateCommit removes its box")

	cand, err := checkout(t.Context(), drv, root, t.TempDir(), "candidate-1", commit)
	require.NoError(t, err)
	t.Cleanup(func() { _ = discard(context.Background(), drv, root, cand) })
	var log bytes.Buffer
	res, err := CommandGate(probe, env, NewHookLog(&log)).Validate(t.Context(), cand, nil)
	require.NoError(t, err)
	require.True(t, res.Green, res.Summary)
	queued := strings.ReplaceAll(log.String(), fmt.Sprintf("[%s base] ", short(commit)), "")

	got := boxedRun(t, direct.String())
	assert.Equal(t, boxedRun(t, queued), got)
	// pwd names the box through its links (/private/var on macOS), HOME as it was made.
	assert.True(t, strings.HasSuffix(got[0], "<box>/checkout"), "%s is not a checkout in the box", got[0])
	assert.Equal(t, "a", got[1], "a checkout of the commit")
	for _, want := range []string{"HOME=<box>/home", "TMPDIR=<box>/tmp", "MAGUS_CACHE_DIR=<box>/home/.cache/magus", "GOTOOLCHAIN=local", "PASSED=p", "SET=s"} {
		assert.Contains(t, got, want)
	}
}

// The box reads its repository's config and nothing the config includes from outside
// it. actions/checkout persists its credential that way, in a file under runner.temp, and
// git reads a denied include as a broken config, so a gate on such a checkout fails
// every git call: the reason a gated checkout persists no credential.
func TestTheBoxReadsNoConfigIncludedFromOutsideIt(t *testing.T) {
	if !kernelConfines() {
		t.Skip("only the kernel sandbox confines git itself")
	}
	root, commit := gitRepository(t, map[string]string{"a.txt": "a\n"})
	drv := gitDriver(t, root)
	env := HookEnv{Sandbox: config.SandboxConfig{Mode: magustypes.SandboxModeRequired}}
	status := script(`git status --porcelain`)
	require.NoError(t, GateCommit(t.Context(), drv, root, t.TempDir(), commit, status, "", env, nil, nil))

	creds := filepath.Join(t.TempDir(), "git-credentials.config")
	require.NoError(t, os.WriteFile(creds, []byte("[http]\n\textraheader = AUTHORIZATION: basic x\n"), 0o600))
	include := exec.Command("git", "config", "--local", "include.path", creds)
	include.Dir = root
	out, err := include.CombinedOutput()
	require.NoError(t, err, "%s", out)
	var log bytes.Buffer
	err = GateCommit(t.Context(), drv, root, t.TempDir(), commit, status, "", env, &log, &log)
	_, code, ok := HookFailed(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, 128, code)
	assert.Contains(t, log.String(), creds)
}

// A caller carrying its cache tier between runs gets it written where it keeps it, and
// GateCommit reports a red gate as HookFailed with the status the command exited with.
func TestGateCommitKeepsTheCallersCacheAndReportsTheExitStatus(t *testing.T) {
	root, commit := gitRepository(t, map[string]string{"a.txt": "a\n"})
	drv := gitDriver(t, root)
	cache := t.TempDir()
	env := HookEnv{Cache: cache}
	require.NoError(t, GateCommit(t.Context(), drv, root, t.TempDir(), commit,
		Command{"sh", "-c", `test "$MAGUS_CACHE_DIR" = "$1" && echo kept > "$MAGUS_CACHE_DIR/entry"`, "hook", cache}, "", env, nil, nil))
	kept, err := os.ReadFile(filepath.Join(cache, "entry"))
	require.NoError(t, err)
	assert.Equal(t, "kept\n", string(kept))

	err = GateCommit(t.Context(), drv, root, t.TempDir(), commit, script(`exit 3`), "", env, nil, nil)
	why, code, ok := HookFailed(err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "exited 3", why)
	assert.Equal(t, 3, code)
	_, _, ok = HookFailed(errors.New("the machine"))
	assert.False(t, ok)
}

// goCachingDecl is goDecl with the caches the go spell declares, and a writable grant
// that is not one.
func goCachingDecl(goroot string) map[string]spell.Sandbox {
	decl := goDecl(goroot)
	sb := decl["go"]
	sb.Allow = append(sb.Allow, spell.SandboxAllow{Env: "GOLANGCI_LINT_CACHE", Base: "workspace", Path: ".magus/golangci-lint", Mode: spell.SandboxAccessRW})
	sb.Caches = []spell.SandboxCache{{Env: "GOCACHE", StampsUse: true}, {Env: "GOMODCACHE"}}
	decl["go"] = sb
	return decl
}

// A caller keeping the local tier outside the box gets the spells' caches kept beside
// it: the gate's go builds into the directories the next box's restore and save reach.
func TestGateCommitBuildsWithTheSpellsCachesUnderTheCallersCache(t *testing.T) {
	root, commit := gitRepository(t, map[string]string{"a.txt": "a\n"})
	drv := gitDriver(t, root)
	dir := t.TempDir()
	env := HookEnv{Cache: dir, Spells: map[string]spell.Sandbox{"go": {
		Allow:  []spell.SandboxAllow{{Env: "GOCACHE", Mode: spell.SandboxAccessRWX}, {Env: "GOMODCACHE", Mode: spell.SandboxAccessRW}},
		Env:    spell.SandboxEnv{Passthrough: []string{"GOCACHE", "GOMODCACHE"}},
		Caches: []spell.SandboxCache{{Env: "GOCACHE"}, {Env: "GOMODCACHE"}},
	}}}
	require.NoError(t, GateCommit(t.Context(), drv, root, t.TempDir(), commit,
		Command{"sh", "-c", `test "$GOCACHE" = "$1/spell-caches/go/GOCACHE" && test "$GOMODCACHE" = "$1/spell-caches/go/GOMODCACHE" && mkdir -p "$GOCACHE/ab" "$GOMODCACHE" && echo built > "$GOCACHE/ab/entry" && echo fetched > "$GOMODCACHE/entry"`, "hook", dir}, "", env, nil, nil))
	for path, want := range map[string]string{
		filepath.Join(dir, "spell-caches", "go", "GOCACHE", "ab", "entry"): "built\n",
		filepath.Join(dir, "spell-caches", "go", "GOMODCACHE", "entry"):    "fetched\n",
	} {
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}

	env.Cache = "relative"
	err := GateCommit(t.Context(), drv, root, t.TempDir(), commit, script(`true`), "", env, nil, nil)
	require.ErrorContains(t, err, "the cache directory relative is not absolute")
	_, _, failed := HookFailed(err)
	assert.False(t, failed, "the caller's, not the change's")
}

// The cache directory moves the spells' declared caches, and only them, out of the box
// beside the local tier, each in the mode its spell grants it: the build cache is run
// from, the module cache is not, and nothing else of the directory is run from. A grant
// the spell does not call a cache stays in the box. Without the directory, as validate
// and apply run hooks, the box is as the queue gives every candidate.
func TestTheCacheDirCarriesOnlyTheSpellsCachesOutOfTheBox(t *testing.T) {
	runner := filesystem.ResolveRulePath(t.TempDir())
	goroot := filepath.Join(runner, "go")
	t.Setenv("GOCACHE", filepath.Join(runner, "gocache"))
	t.Setenv("GOMODCACHE", filepath.Join(runner, "gomod"))
	t.Setenv("MAGUS_TEST_GOROOT", goroot)
	dir := filesystem.ResolveRulePath(t.TempDir())
	gocache, gomodcache := filepath.Join(dir, "spell-caches", "go", "GOCACHE"), filepath.Join(dir, "spell-caches", "go", "GOMODCACHE")
	home, tmp := newBox(t)
	decl := goCachingDecl(goroot)

	queued, err := HookEnv{Spells: decl}.assignments(home, tmp)
	require.NoError(t, err)
	assert.Equal(t, boxEnv(home, tmp, ""), queued, "the queue's box keeps every cache in it")
	carried, err := HookEnv{Spells: decl, Cache: dir}.assignments(home, tmp)
	require.NoError(t, err)
	assert.Equal(t, append(boxEnv(home, tmp, dir), "GOCACHE="+gocache, "GOMODCACHE="+gomodcache), carried)

	without := hookCommand{Dir: t.TempDir(), Spells: decl, Home: home, TempDir: tmp, Env: queued}
	with := without
	with.Cache, with.Env = dir, carried
	before, err := without.policy()
	require.NoError(t, err)
	after, err := with.policy()
	require.NoError(t, err)

	added := slices.DeleteFunc(slices.Clone(after.FS.Rules), func(r filesystem.Rule) bool { return slices.Contains(before.FS.Rules, r) })
	dropped := slices.DeleteFunc(slices.Clone(before.FS.Rules), func(r filesystem.Rule) bool { return slices.Contains(after.FS.Rules, r) })
	assert.ElementsMatch(t, []filesystem.Rule{
		{Path: dir, Read: true, Write: true, Create: true},
		{Path: gocache, Read: true, Write: true, Exec: true, Create: true},
		{Path: gomodcache, Read: true, Write: true, Create: true},
	}, added)
	// The user cache dir is per-OS (~/Library/Caches on darwin), so the paths are checked by base.
	require.Len(t, dropped, 2, "the spell's cache grants follow GOCACHE and GOMODCACHE out of the box")
	for _, r := range dropped {
		assert.True(t, filesystem.Under(r.Path, filesystem.ResolveRulePath(home)), "%s is the box's", r.Path)
		assert.Equal(t, filepath.Base(r.Path) == "go-build", r.Exec, r.Path)
	}
	assert.Empty(t, after.WritesOutside(with.Dir, home, tmp, dir))

	ctx := t.Context()
	require.NoError(t, after.CheckExec(ctx, filepath.Join(gocache, "29", "29d7-d", "magus-utils")))
	require.NoError(t, after.CheckWrite(ctx, filepath.Join(gomodcache, "cache", "x")))
	for _, path := range []string{filepath.Join(gomodcache, "cache", "x"), filepath.Join(dir, "cas", "x"), filepath.Join(dir, "spell-caches", "x")} {
		assert.ErrorIs(t, after.CheckExec(ctx, path), filesystem.ErrDenied, path)
	}
	for _, path := range []string{filepath.Join(runner, "gocache", "ab", "x-d"), filepath.Join(runner, "gomod", "cache", "x")} {
		assert.ErrorIs(t, after.CheckWrite(ctx, path), filesystem.ErrDenied, path)
		assert.ErrorIs(t, after.CheckRead(ctx, path), filesystem.ErrDenied, path)
	}
}

// A box points a variable at one directory, so two spells may not both call it theirs.
func TestSpellCacheEnvRefusesACacheTwoSpellsDeclare(t *testing.T) {
	grant := spell.Sandbox{Allow: []spell.SandboxAllow{{Env: "SHARED_CACHE", Mode: spell.SandboxAccessRW}}, Caches: []spell.SandboxCache{{Env: "SHARED_CACHE"}}}
	_, err := spellCacheEnv("/c", map[string]spell.Sandbox{"a": grant, "b": grant})
	require.ErrorContains(t, err, "spells a and b both declare SHARED_CACHE a cache")
	env, err := spellCacheEnv("", map[string]spell.Sandbox{"a": grant, "b": grant})
	require.NoError(t, err)
	assert.Empty(t, env, "no directory keeps every cache in the box")
}

// Pass carries what a caller names to the gate's own magus, and nothing that would move
// the box: a variable the box sets, one locating a cache it withholds, or the mode.
func TestPassCarriesNamedVariablesAndRefusesWhatWouldMoveTheBox(t *testing.T) {
	t.Setenv("CI_PROVIDER", "github-actions")
	t.Setenv("MAGUS_CACHE_SIGNING_KEY", "")
	t.Setenv("TOOL_CACHE", "/runner/tool")
	env := HookEnv{Fixed: []string{"SET=s"}, Spells: map[string]spell.Sandbox{"tool": {Allow: []spell.SandboxAllow{{Env: "TOOL_CACHE", Mode: spell.SandboxAccessRW}}}}}
	got, err := env.Pass([]string{"CI_PROVIDER", "MAGUS_CACHE_SIGNING_KEY", "NEVER_SET_ANYWHERE"})
	require.NoError(t, err)
	assert.Equal(t, []string{"SET=s", "CI_PROVIDER=github-actions", "MAGUS_CACHE_SIGNING_KEY="}, got.Fixed)
	assert.Equal(t, []string{"SET=s"}, env.Fixed, "env itself is unchanged")

	for _, name := range []string{"HOME", "TMPDIR", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR", "MAGUS_CACHE_DIR", "MAGUS_CACHE_WRITE_ENABLED",
		"GOTOOLCHAIN", "GOCACHE", "GOPATH", "MISE_DATA_DIR", "TOOL_CACHE", "MAGUS_BROKER", spawn.SandboxEnvVar, "", "A=B"} {
		_, err := env.Pass([]string{name})
		assert.Error(t, err, "%q", name)
	}
}

// A gate runs with the broker off in its box, whatever the queue itself runs under. A
// queue run says so once however many candidates it gates. The suite swaps the
// process's default logger, so no test in this package may run in parallel with it.
type GateBrokerSuite struct {
	suite.Suite
	log bytes.Buffer
}

func TestGateBrokerSuite(t *testing.T) {
	suite.Run(t, new(GateBrokerSuite))
}

func (s *GateBrokerSuite) SetupTest() {
	s.log.Reset()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&s.log, nil)))
	s.T().Cleanup(func() { slog.SetDefault(prev) })
}

func (s *GateBrokerSuite) TestAQueueRunSaysOnceTheBrokerIsOff() {
	gate := CommandGate(script(`env -0 > seen`), HookEnv{}, nil)
	ctx := spawn.WithBrokerPolicy(context.Background(), magustypes.BrokerRequired)
	for range 2 {
		dir := s.T().TempDir()
		_, err := gate.Validate(ctx, boxed(s.T(), types.Candidate{Commit: "s", Dir: dir}), hookUnits)
		s.Require().NoError(err)
		s.Equal("off", seenEnv(s.T(), dir)["MAGUS_BROKER"], "the box's policy, not the queue's")
	}
	s.Equal(1, strings.Count(s.log.String(), brokerOffInBox))
}

// What a validation gate runs and how its run is judged.
type gateRunSuite struct{ suite.Suite }

func TestGateRunSuite(t *testing.T) { suite.Run(t, new(gateRunSuite)) }

func (s *gateRunSuite) validate(cmd Command, log *HookLog) (types.GateResult, string, error) {
	dir := s.T().TempDir()
	res, err := CommandGate(cmd, HookEnv{}, log).Validate(s.T().Context(), boxed(s.T(), types.Candidate{Commit: "s", Change: "1", Dir: dir}), hookUnits)
	return res, dir, err
}

func (s *gateRunSuite) TestTheArgvRunsWithNoShell() {
	var log bytes.Buffer
	res, _, err := s.validate(Command{"printf", `%s\n`, "$HOME; echo injected"}, NewHookLog(&log))
	s.Require().NoError(err)
	s.Equal(types.GateResult{Green: true, Argv: []string{"printf", `%s\n`, "$HOME; echo injected", "app"}, ExitCode: new(0)}, res, "the units follow the argv")
	s.Equal("[s #1] $HOME; echo injected\n[s #1] app\n", log.String(), "no shell expanded or split a word")
}

func (s *gateRunSuite) TestTheGateReadsDevNull() {
	res, _, err := s.validate(script(`test -c /dev/stdin && ! test -p /dev/stdin && test -z "$(cat)"`), nil)
	s.Require().NoError(err)
	s.True(res.Green, "stdin is /dev/null: %s", res.Summary)
}

func (s *gateRunSuite) TestARedGateRecordsItsExitCode() {
	res, _, err := s.validate(script(`exit 3`), nil)
	s.Require().NoError(err)
	s.Equal(types.GateResult{Summary: "the gate exited 3", Argv: []string{"sh", "-c", `exit 3`, "hook", "app"}, ExitCode: new(3)}, res)
}

func (s *gateRunSuite) TestAGateThatCannotJudgeIsNoVerdict() {
	for name, cmd := range map[string]Command{
		"not executable": script(`exit 126`),
		"not found":      script(`exit 127`),
		"signal":         script(`kill -TERM $$`),
		"no program":     {"magus-queue-test-no-such-program"},
	} {
		res, _, err := s.validate(cmd, nil)
		var unjudged *unjudgedError
		s.Require().ErrorAs(err, &unjudged, name)
		s.Equal(types.GateResult{}, res, name)
		s.Equal("s", unjudged.Commit, name)
		s.NotEmpty(unjudged.Argv, name)
	}
}

func (s *gateRunSuite) TestParallelGatesNeverInterleaveTheirOutput() {
	var log bytes.Buffer
	hl := NewHookLog(&log)
	var wg sync.WaitGroup
	for _, id := range []string{"1", "2", "3"} {
		wg.Go(func() {
			dir := s.T().TempDir()
			cmd := script(fmt.Sprintf(`for i in 1 2 3; do echo %s-$i; sleep 0.05; done`, id))
			_, err := CommandGate(cmd, HookEnv{}, hl).Validate(s.T().Context(), boxed(s.T(), types.Candidate{Commit: "s", Change: id, Dir: dir}), nil)
			s.NoError(err)
		})
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	s.Require().Len(lines, 9)
	for i := 0; i < 9; i += 3 {
		id, _, _ := strings.Cut(strings.TrimPrefix(lines[i], "[s #"), "]")
		s.Equal([]string{
			fmt.Sprintf("[s #%s] %s-1", id, id), fmt.Sprintf("[s #%s] %s-2", id, id), fmt.Sprintf("[s #%s] %s-3", id, id),
		}, lines[i:i+3], "one candidate's output in one piece")
	}
}

func (s *gateRunSuite) TestGateCommitHandsItsStdinToTheGate() {
	t := s.T()
	root, commit := gitRepository(t, map[string]string{"a.txt": "a\n"})
	drv := gitDriver(t, root)
	var out bytes.Buffer
	s.Require().NoError(GateCommit(t.Context(), drv, root, t.TempDir(), commit, script(`echo "read [$(cat)]"`), "plan", HookEnv{}, &out, &out))
	s.Equal("read [plan]\n", out.String())
}

func (s *gateRunSuite) TestGateCommitRefusesAnEmptyCommand() {
	err := GateCommit(s.T().Context(), nil, "", "", "", nil, "", HookEnv{}, nil, nil)
	s.EqualError(err, "empty gate command")
}
