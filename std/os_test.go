package std

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/sandbox"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// TestOsExecTeesToOutputWriters verifies proc.exec sends output through the run's
// output writers (reusing the CLI's live+cached-log sink) while still capturing
// it into the returned object.
func TestOsExecTeesToOutputWriters(t *testing.T) {
	var tee bytes.Buffer
	ctx := spawn.WithOutputWriters(withSecrets(context.Background()), &tee, &tee)
	res, err := ProcExec(ctx, "printf", []string{"hello"}, "", types.ExecOptions{})
	require.NoError(t, err)
	got := res.Stdout
	assert.Equal(t, "hello", got)
	assert.Contains(t, tee.String(), "hello", "output was not teed to the run writer")
}

// TestOsExecStdin verifies opts.stdin is fed to the process: the plumbing under
// pipe-style chaining (a prior call's stdout becomes the next call's stdin).
func TestOsExecStdin(t *testing.T) {
	res, err := ProcExec(withSecrets(context.Background()), "cat", nil, "", types.ExecOptions{Stdin: "piped-input"})
	require.NoError(t, err)
	got := res.Stdout
	assert.Equal(t, "piped-input", got, "stdin not delivered")
}

func TestLooksLikeShellCommand(t *testing.T) {
	shellish := []string{
		"ls | grep foo",  // pipe
		"a && b",         // logical
		"echo hello",     // space (command line, not a program)
		"cat < in > out", // redirection
		"echo $HOME",     // variable expansion
		"rm *.tmp",       // glob (with space)
		"cd",             // shell builtin, no metachars
		"export",         // shell builtin
		"foo; bar",       // sequence
	}
	for _, c := range shellish {
		assert.True(t, looksLikeShellCommand(c), "looksLikeShellCommand(%q) should be true", c)
	}

	plain := []string{"go", "gofmt", "docker", "golangci-lint", "/usr/bin/env", "my-tool"}
	for _, c := range plain {
		assert.False(t, looksLikeShellCommand(c), "looksLikeShellCommand(%q) should be false", c)
	}
}

func TestShellExe(t *testing.T) {
	// An override is used verbatim as the shell; the flag is /c only for cmd.
	assertShell := func(override, wantFlag string) {
		shell, flag := shellExe(override)
		assert.Equal(t, override, shell, "shellExe(%q) shell", override)
		assert.Equal(t, wantFlag, flag, "shellExe(%q) flag", override)
	}
	assertShell("bash", "-c")
	assertShell("/bin/bash", "-c")
	assertShell("sh", "-c")
	assertShell("zsh", "-c")
	assertShell("dash", "-c")
	assertShell("cmd", "/c")
	assertShell("cmd.exe", "/c")
	assertShell("CMD.EXE", "/c")

	// No override: platform default (never $SHELL), with a matching flag.
	shell, flag := shellExe("")
	assert.NotEmpty(t, shell, `shellExe("") shell should be non-empty default`)
	assert.NotEmpty(t, flag, `shellExe("") flag should be non-empty default`)
}

// TestOsExecResolvesCwd is the load-bearing test for the unified exec
// primitives: the working directory comes from the context (WithCurrentWorkingDirectory) when no
// explicit dir is passed, and an explicit dir nests relative to that context
// cwd. It runs `pwd` (whose output is the resolved working directory) and
// checks where the subprocess actually ran.
func TestOsExecResolvesCwd(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "nested")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	// Resolve symlinks so the comparison holds on platforms (e.g. macOS) where
	// TempDir lives under a symlinked /var -> /private/var.
	baseReal, err := filepath.EvalSymlinks(base)
	require.NoError(t, err)
	subReal := filepath.Join(baseReal, "nested")

	runPwd := func(ctxCwd, dirArg, wantDir string) {
		ctx := WithCurrentWorkingDirectory(withSecrets(context.Background()), ctxCwd)
		res, err := ProcExec(ctx, "pwd", nil, dirArg, types.ExecOptions{})
		require.NoError(t, err)
		require.Equal(t, 0, res.Code, "pwd exit code")
		// exec trims stdout, so res.Stdout is the bare path.
		stdout := res.Stdout
		got, err := filepath.EvalSymlinks(stdout)
		require.NoError(t, err, "EvalSymlinks(%q)", stdout)
		assert.Equal(t, wantDir, got, "pwd ran in wrong dir")
	}

	t.Run("context cwd, no dir arg", func(t *testing.T) {
		runPwd(base, "", baseReal)
	})
	t.Run("context cwd + relative nested dir", func(t *testing.T) {
		runPwd(base, "nested", subReal)
	})
	t.Run("explicit absolute dir wins", func(t *testing.T) {
		runPwd(base, sub, subReal)
	})
	t.Run("no context cwd, explicit dir", func(t *testing.T) {
		runPwd("", sub, subReal)
	})
}

// cbFunc is the callback with_env and with_slots take.
type cbFunc func(context.Context) error

func TestOsWithSlots(t *testing.T) {
	lim := cache.NewLimiter(4)
	ctx := cache.ContextWithLimiter(context.Background(), lim)

	ran := false
	err := ProcWithSlots(ctx, 3, cbFunc(func(context.Context) error {
		ran = true
		assert.Equal(t, 3, lim.Snapshot().Running, "Running during with_slots")
		return nil
	}))
	require.NoError(t, err)
	assert.True(t, ran, "callback did not run")
	assert.Equal(t, 0, lim.Snapshot().Running, "Running after with_slots (slots not released)")
}

// With a held build slot, with_slots hands it back while it reserves n, so peak
// in-flight is n (not n+1).
func TestOsWithSlotsGivesBackHeldSlot(t *testing.T) {
	lim := cache.NewLimiter(3)
	require.NoError(t, lim.Acquire(context.Background())) // simulate the held build slot
	ctx := budget.WithSlotHeld(cache.ContextWithLimiter(context.Background(), lim))

	err := ProcWithSlots(ctx, 3, cbFunc(func(context.Context) error {
		assert.Equal(t, 3, lim.Snapshot().Running, "Running during with_slots (held slot should be handed back)")
		return nil
	}))
	require.NoError(t, err)
	// The held slot is reacquired on return.
	assert.Equal(t, 1, lim.Snapshot().Running, "Running after with_slots (held slot reacquired)")
}

// The step's own pool was sized to the slots with_slots hands back, so the callback's
// processes get a pool of n, or none at all when n is one.
func TestOsWithSlotsReseatsTheJobserver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows has no pipe jobserver: exec.Cmd cannot hand a child extra descriptors there")
	}
	lim := cache.NewLimiter(4)
	require.NoError(t, lim.AcquireN(context.Background(), 4))
	stepCtx, closeStep, err := spawn.SeatJobserver(cache.ContextWithLimiter(withSecrets(context.Background()), lim), 4)
	require.NoError(t, err)
	defer closeStep()
	stepCtx = budget.WithSlotsHeld(stepCtx, 4)

	// Reads one token only when the pool should hold one: a read on a pool with none
	// blocks for as long as the test runs.
	probe := func(n int, script string) string {
		var got string
		err := ProcWithSlots(stepCtx, n, cbFunc(func(ctx context.Context) error {
			res, err := spawn.Exec(ctx, "sh", []string{"-c", script}, spawn.ExecOptions{Capture: true, Quiet: true})
			got = res.Stdout
			return err
		}))
		require.NoError(t, err)
		return got
	}
	assert.Equal(t, "-j --jobserver-fds=3,4 --jobserver-auth=3,4|+", probe(2, `printf '%s|' "$CARGO_MAKEFLAGS"; head -c 1 <&3`))
	assert.Equal(t, os.Getenv("CARGO_MAKEFLAGS")+"|", probe(1, `printf '%s|' "$CARGO_MAKEFLAGS"`))
}

func TestOsWithSlotsNoLimiter(t *testing.T) {
	ran := false
	err := ProcWithSlots(context.Background(), 4, cbFunc(func(context.Context) error {
		ran = true
		return nil
	}))
	require.NoError(t, err)
	assert.True(t, ran, "callback did not run without a limiter")
}

func TestFsExt(t *testing.T) {
	got, err := FsExt(context.Background(), "a/b/c.tar.gz")
	require.NoError(t, err)
	assert.Equal(t, ".gz", got)
}

func TestFsIsDirIsFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	file := filepath.Join(dir, "f.txt")
	require.NoError(t, os.WriteFile(file, []byte("hi"), 0o644))

	ok, _ := FsIsDir(ctx, dir)
	assert.True(t, ok, "is_dir(dir) should be true")
	ok, _ = FsIsDir(ctx, file)
	assert.False(t, ok, "is_dir(file) should be false")
	ok, _ = FsIsFile(ctx, file)
	assert.True(t, ok, "is_file(file) should be true")
	ok, _ = FsIsFile(ctx, dir)
	assert.False(t, ok, "is_file(dir) should be false")
	// A missing path is reported as neither, without error.
	ok, err := FsIsDir(ctx, filepath.Join(dir, "nope"))
	assert.False(t, ok, "is_dir(missing) should be false")
	require.NoError(t, err, "is_dir(missing) should not error")
}

func TestFsStat(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	file := filepath.Join(dir, "f.txt")
	require.NoError(t, os.WriteFile(file, []byte("hello"), 0o640))

	st, err := FsStat(ctx, file)
	require.NoError(t, err)
	// Mtime is the wall clock, so it is taken from st and checked for being set.
	assert.Equal(t, types.FileInfo{Size: 5, Mtime: st.Mtime, Mode: 0o640, IsDir: false}, st)
	assert.NotZero(t, st.Mtime, "mtime should be set")

	_, err = FsStat(ctx, filepath.Join(dir, "missing"))
	assert.Error(t, err, "stat of a missing path should error")
}

func TestFsCopyFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.txt")
	dst := filepath.Join(dir, "dst.txt")
	require.NoError(t, os.WriteFile(src, []byte("payload"), 0o644))
	require.NoError(t, FsCopyFile(ctx, src, dst))
	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(got))
}

func TestFsCopyDir(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dst := filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("b"), 0o644))

	require.NoError(t, FsCopyDir(ctx, src, dst))
	for rel, want := range map[string]string{
		"a.txt":     "a",
		"sub/b.txt": "b",
	} {
		got, err := os.ReadFile(filepath.Join(dst, filepath.FromSlash(rel)))
		require.NoError(t, err, "read %s", rel)
		assert.Equal(t, want, string(got), rel)
	}
}

// TestFsCopyDirChecksReadOnDeniedSubtree pins that a source directory the sandbox
// denies read on stops the copy: it must not be silently enumerated and have its
// layout recreated in dest. The bug: the WalkDir callback only called checkRead
// for FILE entries, never for a directory entry (nor the src root itself), so a
// src tree with no files at all (just a denied subdirectory) copied "clean"
// with no error and no read check ever firing.
func TestFsCopyDirChecksReadOnDeniedSubtree(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dst := filepath.Join(root, "dst")
	require.NoError(t, os.MkdirAll(filepath.Join(src, "secret"), 0o755))

	// Grants write under dst but no read rule covers src at all, not even a
	// directory-shaped one. Rule.Path must be pre-normalized the way policy-build
	// time does (ResolveRulePath), or the write grant silently fails to match on a
	// machine whose TMPDIR sits under a symlink (macOS: /var -> /private/var).
	p := &sandbox.Policy{
		FS: filesystem.Ruleset{Rules: []filesystem.Rule{
			{Path: filesystem.ResolveRulePath(dst), Write: true},
		}},
	}
	ctx := sandbox.WithPolicy(context.Background(), p)

	err := FsCopyDir(ctx, src, dst)
	require.Error(t, err, "a src tree with no read grant at all must not copy silently")

	_, statErr := os.Stat(filepath.Join(dst, "secret"))
	assert.True(t, os.IsNotExist(statErr), "dst/secret should never have been created for a read-denied source")
}

func TestEnvExpand(t *testing.T) {
	t.Setenv("MAGUS_EXTRA_TEST", "world")
	got, err := EnvExpand(context.Background(), "hello $MAGUS_EXTRA_TEST ${MAGUS_EXTRA_TEST}")
	require.NoError(t, err)
	assert.Equal(t, "hello world world", got)
}

func TestEnvUnset(t *testing.T) {
	t.Setenv("MAGUS_EXTRA_UNSET", "x")
	require.NoError(t, EnvUnset(context.Background(), "MAGUS_EXTRA_UNSET"))
	_, ok := os.LookupEnv("MAGUS_EXTRA_UNSET")
	assert.False(t, ok, "env.unset did not remove the variable")
}

func TestEnvHome(t *testing.T) {
	got, err := EnvHome(context.Background())
	require.NoError(t, err)
	assert.NotEmpty(t, got, "env.home returned empty")
}

func TestOsNumCPU(t *testing.T) {
	got, err := OsNumCPU(context.Background())
	require.NoError(t, err)
	assert.GreaterOrEqual(t, got, 1, "num_cpu should be >= 1")
}

func TestOsHostname(t *testing.T) {
	got, err := OsHostname(context.Background())
	require.NoError(t, err)
	assert.NotEmpty(t, got, "os.hostname returned empty")
}

// os.executable exists to be paired with fs.stat by a long-lived watcher, so the
// contract that matters is not just "returns a string" but "returns a path fs.stat
// can actually resolve into a usable stamp". Assert the pairing, not the string.
func TestOsExecutable(t *testing.T) {
	ctx := context.Background()

	exe, err := OsExecutable(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, exe, "os.executable returned empty")
	assert.True(t, filepath.IsAbs(exe), "os.executable must return an absolute path, got %q", exe)

	// The whole point: fs.stat must succeed on it and yield a non-zero mtime and size,
	// because a stamp built from zero values could never detect a rebuild.
	info, err := FsStat(ctx, exe)
	require.NoError(t, err, "fs.stat could not resolve os.executable's path %q", exe)
	assert.Positive(t, info.Size, "stat size must be non-zero to be usable as a staleness stamp")
	assert.Positive(t, info.Mtime, "stat mtime must be non-zero to be usable as a staleness stamp")
	assert.False(t, info.IsDir, "os.executable must not be a directory")

	// Symlinks are resolved, so calling twice is stable: a stamp that changed on its
	// own would make the watcher's tripwire fire spuriously on every tick.
	again, err := OsExecutable(ctx)
	require.NoError(t, err)
	assert.Equal(t, exe, again, "os.executable must be stable across calls")
}

// FsStat's Buzz-boundary map is what a magusfile actually reads, and `size` collides
// with a built-in map method there, so a magusfile must use st["size"] rather than
// st.size. Lock the map's key set so the field names the serve tripwire depends on
// cannot be renamed out from under it.
func TestFsStatMapKeys(t *testing.T) {
	// Relative to the package dir, which is the test's working directory.
	info, err := FsStat(context.Background(), "os.go")
	require.NoError(t, err)

	// The KEY names are pinned where the encoder lives, in
	// internal/interp/bindings/gen's TestObjectKeys; std cannot import that package.
	// What this asserts is that stat fills the fields those keys are derived from.
	require.NotZero(t, info.Mtime, "serve's staleness stamp reads the mtime")
	require.NotZero(t, info.Size, "serve's staleness stamp reads the size")
	assert.NotZero(t, info.Mode)
	assert.False(t, info.IsDir)
}

func TestFsWatchRequiresPaths(t *testing.T) {
	t.Parallel()
	err := FsWatch(context.Background(), nil, func(context.Context, []string) (bool, error) { return true, nil })
	assert.Error(t, err, "FsWatch with no paths should error")
}

// TestFsWatchFiresCallbackAndStops drives FsWatch end-to-end: a real file change
// must reach the callback with a non-empty change set, and returning true must
// make the blocking call return nil.
func TestFsWatchFiresCallbackAndStops(t *testing.T) {
	dir := t.TempDir()
	fired := make(chan []string, 1)
	cb := func(_ context.Context, changed []string) (bool, error) {
		select {
		case fired <- changed:
		default:
		}
		return true, nil // stop after the first batch
	}

	done := make(chan error, 1)
	go func() { done <- FsWatch(context.Background(), []string{dir}, cb) }()

	// Poke the tree until the callback fires, which sidesteps the watcher's
	// arm-up race. Space the writes wider than the 200ms debounce so a batch
	// actually settles between them (continuous writes would keep resetting it).
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.go", i)), []byte("package p\n"), 0o644)
			time.Sleep(500 * time.Millisecond)
		}
	}()

	select {
	case changed := <-fired:
		assert.NotEmpty(t, changed, "callback received an empty change set")
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the watch callback")
	}

	select {
	case err := <-done:
		require.NoError(t, err, "FsWatch should return nil after the callback asked to stop")
	case <-time.After(5 * time.Second):
		t.Fatal("FsWatch did not return after the callback asked to stop")
	}
}

func TestRelToCwd(t *testing.T) {
	t.Parallel()
	base := filepath.FromSlash("/a/b")
	got := relToCurrentWorkingDirectory(base, []string{
		filepath.FromSlash("/a/b/sub/x.go"),
		filepath.FromSlash("/a/b/y.go"),
	})
	want := []string{filepath.FromSlash("sub/x.go"), "y.go"}
	assert.Equal(t, want, got)
}

// TestWithCwdPropagatesToBuzzStdlib verifies WithCurrentWorkingDirectory sets the run cwd for BOTH
// magus's exec primitives and Buzz's own stdlib (gopherbuzz io/fs/os), so a
// magusfile using the language built-ins (io.File, fs.list, os.execute) resolves
// relative paths against the project dir. Dropping the buzzstd.WithCurrentWorkingDirectory bridge would
// silently regress that (e.g. `magus run serve docs` reading ../README.md).
func TestWithCwdPropagatesToBuzzStdlib(t *testing.T) {
	dir := t.TempDir()
	ctx := WithCurrentWorkingDirectory(context.Background(), dir)

	got, ok := CurrentWorkingDirectoryFromContext(ctx)
	require.True(t, ok)
	assert.Equal(t, dir, got, "magus cwd")

	buzzCwd, ok := buzzstd.CurrentWorkingDirectoryFromContext(ctx)
	require.True(t, ok, "WithCwd must propagate to Buzz's stdlib (bridge dropped?)")
	assert.Equal(t, dir, buzzCwd, "buzz stdlib cwd")

	// An empty dir is a no-op for both the magus and Buzz cwd.
	base := context.Background()
	if _, ok := CurrentWorkingDirectoryFromContext(WithCurrentWorkingDirectory(base, "")); ok {
		t.Fatal(`WithCwd("") set a magus cwd, want none`)
	}
	if _, ok := buzzstd.CurrentWorkingDirectoryFromContext(WithCurrentWorkingDirectory(base, "")); ok {
		t.Fatal(`WithCwd("") set a buzz cwd, want none`)
	}
}

// TestExecCancelledReportsCancellation pins the reporting fix for a cascade. A cancelled
// run kills in-flight children, ExitCode() is -1 for a signalled process, and rendering
// that as "exit -1" made one real failure look like several unrelated ones.
func TestExecCancelledReportsCancellation(t *testing.T) {
	// Cancel AFTER the child is running, which is the shape that produced the confusing
	// output: an already-cancelled context never starts the process and takes a different
	// branch, so it would not exercise this at all.
	ctx, cancel := context.WithCancel(withSecrets(context.Background()))
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()

	_, err := ProcExec(ctx, "sleep", []string{"30"}, ".", types.ExecOptions{})
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled, "a cancelled run must say so")
	assert.NotContains(t, err.Error(), "exit -1",
		"exit -1 is the signal-kill artifact, not the reason the command failed")
}

// TestExecSignalKilledNamesTheSignal covers the case that produced an unexplained CI
// job: a child killed by SIGKILL (the OOM killer's weapon, and uncatchable) reported
// only "exit -1", so the console said nothing about why the run ended.
func TestExecSignalKilledNamesTheSignal(t *testing.T) {
	// Kill the child from outside with SIGKILL, leaving the context alone, so this is
	// the OOM shape rather than the cancellation one covered above. The child is found by
	// the pid it writes, since finding it by name reads other processes' /proc entries,
	// which a sandboxed test may not.
	pidFile := filepath.Join(t.TempDir(), "pid")
	go func() {
		for t.Context().Err() == nil {
			if b, err := os.ReadFile(pidFile); err == nil {
				if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
					if p, err := os.FindProcess(pid); err == nil {
						_ = p.Kill()
					}
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	// The rename publishes the pid whole, and the exec keeps it for sleep.
	_, err := ProcExec(withSecrets(context.Background()), "sh", []string{"-c", `echo $$ > "$0.new" && mv "$0.new" "$0" && exec sleep 31`, pidFile}, ".", types.ExecOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "signal: killed", "the signal is the whole diagnosis")
	assert.Contains(t, err.Error(), "OOM killer", "say what usually does this on CI")
	assert.NotContains(t, err.Error(), "exit -1")
}

// allow_failure hands back the result instead of raising, and a signal leaves no status
// and no stderr, so the signal goes in Stderr or the caller reads a bare -1.
func TestExecAllowFailureNamesTheSignal(t *testing.T) {
	res, err := ProcExec(withSecrets(context.Background()), "sh", []string{"-c", "kill -9 $$"}, ".", types.ExecOptions{AllowFailure: true})
	require.NoError(t, err)
	assert.Equal(t, -1, res.Code)
	assert.Contains(t, res.Stderr, "signal: killed")
}

// quiet is read in runResult, the one path proc.exec, proc.shell, and vcs.cmd share, so
// the three cannot drift into offering different option sets. Capture stays on
// regardless: a quiet call is still consuming the value, just not echoing it.
func TestOsExecQuietStillCaptures(t *testing.T) {
	res, err := ProcExec(withSecrets(context.Background()), "sh", []string{"-c", "echo captured"}, "",
		types.ExecOptions{Quiet: true})
	require.NoError(t, err)
	assert.Equal(t, types.ExecResult{Stdout: "captured", Code: 0, OK: true}, res, "proc.exec trims captured output")
}

func TestProcShellQuietStillCaptures(t *testing.T) {
	c, err := ProcShell(context.Background(), "echo captured", "")
	require.NoError(t, err)
	res, err := ProcExec(withSecrets(context.Background()), c.Bin, c.Args, "", types.ExecOptions{Quiet: true})
	require.NoError(t, err)
	assert.Equal(t, "captured", res.Stdout, "proc.exec trims captured output")
}

// Absent quiet must keep the streaming default. The option is opt-in because a build
// log that silently stopped showing command output would be a worse regression than
// any noise it removed.
func TestOsExecDefaultsToNotQuiet(t *testing.T) {
	res, err := ProcExec(withSecrets(context.Background()), "sh", []string{"-c", "echo shown"}, "", types.ExecOptions{})
	require.NoError(t, err)
	assert.Equal(t, "shown", res.Stdout)
}

// attempts is an os\retry fn that fails its first failures calls with err,
// then answers ret. It counts every call.
type attempts struct {
	failures int
	err      error
	ret      any
	calls    int
}

func (a *attempts) run(context.Context) (any, error) {
	a.calls++
	if a.calls <= a.failures {
		return nil, a.err
	}
	return a.ret, nil
}

// failThenAnswer fails failures calls, then answers ret.
func failThenAnswer(failures int, ret any) *attempts {
	return &attempts{failures: failures, err: errors.New("attempt failed"), ret: ret}
}

// alwaysFail fails every call with err.
func alwaysFail(err error) *attempts {
	return &attempts{failures: math.MaxInt, err: err}
}

// covFastRetry keeps the backoff below a millisecond so exercising the retry loop
// costs no wall clock.
var covFastRetry = types.RetryOptions{BackoffMs: new(0.1), MaxBackoffMs: new(1.0)}

func TestOsRetryReturnsTheFirstSuccess(t *testing.T) {
	cb := failThenAnswer(0, "answer")
	got, err := OsRetry(context.Background(), 3, cb.run, types.RetryOptions{})
	require.NoError(t, err)
	assert.Equal(t, "answer", got)
	assert.Equal(t, 1, cb.calls, "a success is not retried")
}

func TestOsRetryRetriesUntilItSucceeds(t *testing.T) {
	cb := failThenAnswer(2, 42)
	got, err := OsRetry(context.Background(), 5, cb.run, covFastRetry)
	require.NoError(t, err)
	assert.Equal(t, 42, got)
	assert.Equal(t, 3, cb.calls)
}

// TestOsRetryWithNoReturnValue: a callback that returns nothing succeeded, so the
// result is the no-value result rather than an error.
func TestOsRetryWithNoReturnValue(t *testing.T) {
	got, err := OsRetry(context.Background(), 2, failThenAnswer(0, nil).run, types.RetryOptions{})
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestOsRetryExhaustsAndReportsTheLastError(t *testing.T) {
	boom := errors.New("still broken")
	cb := alwaysFail(boom)

	_, err := OsRetry(context.Background(), 3, cb.run, covFastRetry)
	require.Error(t, err)
	assert.ErrorIs(t, err, boom, "the caller needs the reason, not just the count")
	assert.Contains(t, err.Error(), `os\retry: 3 attempt(s)`)
	assert.Equal(t, 3, cb.calls)
}

func TestOsRetryRejectsANilCallback(t *testing.T) {
	_, err := OsRetry(context.Background(), 3, nil, types.RetryOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fn must not be nil")
}

// TestOsRetryRefusesAMisconfiguredBackoff: a negative or NaN option is an error naming
// the field, raised before fn runs, never a silent fall back to the default.
func TestOsRetryRefusesAMisconfiguredBackoff(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts types.RetryOptions
		key  string
	}{
		{"negative backoff", types.RetryOptions{BackoffMs: new(-1.0)}, "backoffMs"},
		{"negative cap", types.RetryOptions{MaxBackoffMs: new(-5.0)}, "maxBackoffMs"},
		{"NaN backoff", types.RetryOptions{BackoffMs: new(math.NaN())}, "backoffMs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cb := failThenAnswer(0, nil)
			_, err := OsRetry(context.Background(), 2, cb.run, tc.opts)
			require.Error(t, err)
			assert.Contains(t, err.Error(), `os\retry: `+tc.key)
			assert.Zero(t, cb.calls, "fn does not run")
		})
	}
}

// TestOsRetryStopsOnANonRetryableError: the classification is shared with retry.Do, so
// an error typed non-retryable gets one call and comes back as it is, not as an
// exhaustion count.
func TestOsRetryStopsOnANonRetryableError(t *testing.T) {
	boom := types.NonRetryable(errors.New("hook is not a command"), job.RetryAfterConfig, "edit the hook")
	cb := alwaysFail(boom)

	_, err := OsRetry(context.Background(), 5, cb.run, covFastRetry)
	require.Error(t, err)
	assert.Same(t, boom, err)
	assert.Equal(t, 1, cb.calls)
}

// TestOsRetryHonorsCancellationDuringBackoff: an interrupted run must wake out of
// the backoff sleep rather than serving the full delay.
func TestOsRetryHonorsCancellationDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cb := alwaysFail(errors.New("attempt failed"))
	_, err := OsRetry(ctx, 3, cb.run, types.RetryOptions{BackoffMs: new(60000.0)})
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, cb.calls, "the cancellation lands in the first backoff")
}

// TestOsWithEnv: the overrides ride the context so subprocesses started inside the
// callback inherit them. The process's own environment is never touched, which is
// what keeps a server serving other workspaces unaffected.
func TestOsWithEnv(t *testing.T) {
	var inner []string
	var nested []string

	err := OsWithEnv(context.Background(), map[string]string{"MAGUS_COV_WITH_ENV": "outer"},
		cbFunc(func(ctx context.Context) error {
			inner, _ = ctx.Value(withEnvKey{}).([]string)
			return OsWithEnv(ctx, map[string]string{"MAGUS_COV_WITH_ENV_INNER": "inner"},
				cbFunc(func(ctx context.Context) error {
					nested, _ = ctx.Value(withEnvKey{}).([]string)
					return nil
				}))
		}))
	require.NoError(t, err)

	assert.Equal(t, []string{"MAGUS_COV_WITH_ENV=outer"}, inner)
	assert.Equal(t, []string{"MAGUS_COV_WITH_ENV=outer", "MAGUS_COV_WITH_ENV_INNER=inner"}, nested,
		"a nested with_env merges onto the outer overrides rather than replacing them")

	_, ok := os.LookupEnv("MAGUS_COV_WITH_ENV")
	assert.False(t, ok, "with_env must never reach the process environment")
}

func TestOsWithEnvPropagatesTheCallbackError(t *testing.T) {
	boom := errors.New("callback failed")
	err := OsWithEnv(context.Background(), map[string]string{"A": "1"},
		cbFunc(func(context.Context) error { return boom }))
	assert.ErrorIs(t, err, boom)
}

func TestOsSleep(t *testing.T) {
	ctx := context.Background()

	start := time.Now()
	require.NoError(t, OsSleep(ctx, 0))
	require.NoError(t, OsSleep(ctx, -5))
	assert.Less(t, time.Since(start), 50*time.Millisecond, "a non-positive duration must not sleep")

	require.NoError(t, OsSleep(ctx, 1))

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	start = time.Now()
	assert.ErrorIs(t, OsSleep(cancelled, 60000), context.Canceled)
	assert.Less(t, time.Since(start), time.Second,
		"an interrupted run wakes immediately rather than serving the full duration")
}

// TestOsExit does not exit: it returns an ExitError the engine maps to a process
// status, and records the code on ctx so it survives a VM that stringifies the
// error type away.
func TestOsExit(t *testing.T) {
	ctx, readExit := types.WithExitCapture(context.Background())

	err := OsExit(ctx, 3)
	var exitErr types.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 3, exitErr.Code)

	code, set := readExit()
	assert.True(t, set, "the code must survive out-of-band")
	assert.Equal(t, 3, code)

	// Outside a captured run it is a plain error and nothing records the code.
	err = OsExit(context.Background(), 1)
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 1, exitErr.Code)
}

// TestOsExitClampsToAProcessStatus pins the clamp at the source, so the CLI, the server
// reply and the out-of-band capture cannot disagree. Unclamped, os.exit(256) truncated
// to 0 in os.Exit and a failing run reported success.
func TestOsExitClampsToAProcessStatus(t *testing.T) {
	ctx, readExit := types.WithExitCapture(context.Background())

	err := OsExit(ctx, 256)
	var exitErr types.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 1, exitErr.Code, "a failure that would truncate to 0 fails as 1")

	code, set := readExit()
	require.True(t, set)
	assert.Equal(t, 1, code, "the capture must agree with the error")
}

func TestOsPlatform(t *testing.T) {
	osName, arch, variant, err := OsPlatform(context.Background())
	require.NoError(t, err)

	wantOS, wantArch, wantVariant := HostPlatform()
	assert.Equal(t, wantOS, osName)
	assert.Equal(t, wantArch, arch)
	assert.Equal(t, wantVariant, variant)
	assert.NotEmpty(t, osName)
	assert.NotEmpty(t, arch)
}

func TestOsStdinIsTerminal(t *testing.T) {
	got, err := ProcStdinIsTerminal(context.Background())
	require.NoError(t, err)
	assert.False(t, got, "the test binary's stdin is never a terminal")
}

// The proc.exec warning is worth reading only where a typed member answers the invocation,
// so each case pins whether one does and which.
func TestTypedMagusMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"run", "go-build", "."}, "run"},
		{[]string{"describe", "file", "go.mod"}, "describe.file"},
		{[]string{"describe", "spells", "-o", "json"}, "describe.spell"},
		{[]string{"describe", "targets"}, "describe.target"},
		{[]string{"describe", "target", "go-build", "-o", "json"}, "describe.evaluatedTarget"},
		{[]string{"query", "output", "ref1"}, "output"},
		{[]string{"query", "kind=spell"}, "graph().query"},
		{[]string{"ls"}, "describe.project"},
		{[]string{"ls", "-o", "json"}, "describe.project"},
		{[]string{"ls", "targets"}, "describe.graph"},
		{[]string{"ls", "jobs", "-o", "json"}, "workspace().jobs"},
		{[]string{"affected", "--impact"}, "change().impact"},
		{[]string{"affected", "--base", "main"}, "change().affected"},
		{[]string{"vcs", "checkpoint", "-o", "name"}, ""},
		{[]string{"job", "fork", "--stdin"}, "workspace().putJob"},
		// No member answers these, so proc.exec is the right call and a warning is noise.
		{[]string{"job", "exec", "tooling-gaps"}, ""},
		{[]string{"describe", "job", "x"}, ""},
		{[]string{"describe"}, ""},
		{[]string{"affected", "ci"}, ""},
		{[]string{"ls", "deps"}, ""},
		{[]string{"queue", "ls"}, ""},
		{[]string{"server", "start"}, ""},
		{[]string{"--root", "x", "run", "lint"}, ""},
		{nil, ""},
	} {
		assert.Equal(t, tc.want, typedMagusMember(tc.args), "magus %s", strings.Join(tc.args, " "))
	}
}

// Every member the warning names must be one the magus module declares, or the hint sends
// the author to a call that does not exist.
func TestTypedMagusMembersAreDeclared(t *testing.T) {
	t.Parallel()
	declared := map[string]bool{}
	for _, m := range Magus.Methods {
		declared[CamelCase(m.Name)] = true
	}
	for _, ns := range Magus.Namespaces {
		for _, m := range ns.Methods {
			declared[fmt.Sprintf("%s.%s", ns.Name, CamelCase(m.Name))] = true
		}
	}
	for _, root := range Magus.Methods {
		for _, ret := range root.Returns {
			for _, obj := range Magus.Objects {
				if obj.Name != ret.Object {
					continue
				}
				for _, method := range obj.Methods {
					ctor := CamelCase(root.Name) + "()"
					if root.Name == "job" {
						ctor = "job(id)"
					}
					declared[fmt.Sprintf("%s.%s", ctor, BuzzMethodName(method))] = true
				}
			}
		}
	}
	named := []string{"describe.project", "describe.target", "describe.evaluatedTarget", "change().affected", "change().impact"}
	for _, member := range typedMagusMembers {
		named = append(named, member)
	}
	for _, member := range named {
		assert.True(t, declared[member], "magus\\%s is not a member of the magus module", member)
	}
}

func TestAuthoringChildKeepsTheInstalledVerifierAvailable(t *testing.T) {
	bin, err := os.Executable()
	require.NoError(t, err)
	ctx := WithEditJudge(t.Context(), EditJudge{})
	for _, args := range [][]string{{"shell", "--observe"}, {"version"}, {"session", "checkpoint", "--agent-name", "codex"}, {"session", "--brief"}} {
		child, err := AuthoringChildContext(ctx, bin, args, "")
		require.NoError(t, err)
		require.Equal(t, ctx, child)
	}
	for _, args := range [][]string{{"buzz"}, {"version", "-o", "template=x", "--tee", "exec.go"}, {"version", "--tee=exec.go"}, {"shell", "--tee", "exec.go"}, {"shell", "-o", "json", "-tee=exec.go"}} {
		_, err = AuthoringChildContext(ctx, bin, args, "")
		require.ErrorContains(t, err, "agent-authoring", args)
	}
	_, err = AuthoringChildContext(ctx, filepath.Join(t.TempDir(), "magus"), []string{"shell"}, "")
	require.ErrorContains(t, err, "agent-authoring")
}

// A nested magus from standalone Buzz is a child like any other: it gets no write the
// interpreter's own children are refused.
func TestStandaloneNestedMagusIsConfinedAsAnAuthoringChild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in binary is a shell script")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	bin := filepath.Join(dir, "magus")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755))
	ctx := WithEditJudge(WithCurrentWorkingDirectory(t.Context(), dir), EditJudge{})
	opts := types.MagusCommandOptions{Binary: bin}
	_, err := MagusCommand(ctx, "version", []string{"--tee", "nested.go"}, opts)
	require.ErrorContains(t, err, "agent-authoring")
	_, err = MagusCommandAll(ctx, []types.MagusSubcommand{{Sub: "version", Args: []string{"--tee", "nested.go"}, Opts: opts}})
	require.ErrorContains(t, err, "agent-authoring")
	require.NoFileExists(t, marker)
}

func TestWarnIfMagusBinaryNamesTheTypedMember(t *testing.T) {
	// slog.SetDefault and magusWarned are process-global, so this test is not parallel.
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	magusWarned.Delete("run")

	own := filepath.Join(t.TempDir(), "magus")
	self, err := os.Executable()
	require.NoError(t, err)
	if err := os.Symlink(self, own); err != nil {
		t.Skipf("no symlinks: %v", err)
	}

	warnIfMagusBinary(t.Context(), own, "", []string{"job", "exec", "x"})
	warnIfMagusBinary(t.Context(), "go", "", []string{"run", "."})
	assert.Empty(t, buf.String(), "job exec has no member, and go is not magus")

	warnIfMagusBinary(t.Context(), own, "", []string{"run", "go-build", "."})
	assert.Contains(t, buf.String(), `call magus\\run instead`)
	assert.Contains(t, buf.String(), "magus run go-build .")

	buf.Reset()
	warnIfMagusBinary(t.Context(), "magus", "", []string{"run", "lint", "."})
	assert.Empty(t, buf.String(), "a member is named once per process")
}

func TestWarnIfMagusBinaryIgnoresAnotherCheckoutsBinary(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	magusWarned.Delete("run")

	other := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(other, "magus"), []byte("#!/bin/sh\n"), 0o755))
	warnIfMagusBinary(t.Context(), filepath.Join(other, "magus"), "", []string{"run", "go-build", "."})
	warnIfMagusBinary(t.Context(), "./magus", other, []string{"run", "go-build", "."})
	assert.Empty(t, buf.String())
}

func TestProcExecTimeoutKillsASlowCommandAndRaises(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep is a unix binary")
	}
	start := time.Now()
	_, err := ProcExec(t.Context(), "sleep", []string{"30"}, "", types.ExecOptions{TimeoutMs: 200, AllowFailure: true})
	require.Error(t, err, "a call cut off raises even with allowFailure")
	assert.Contains(t, err.Error(), "killed after its 200ms timeoutMs")
	assert.Less(t, time.Since(start), 10*time.Second, "the process group was killed, not waited out")
}

func TestProcExecTimeoutLeavesAFastCommandAlone(t *testing.T) {
	res, err := ProcExec(withSecrets(t.Context()), "printf", []string{"ok"}, "", types.ExecOptions{TimeoutMs: 10000})
	require.NoError(t, err)
	assert.Equal(t, "ok", res.Stdout)
}

func TestProcExecRefusesANegativeTimeout(t *testing.T) {
	_, err := ProcExec(t.Context(), "printf", []string{"ok"}, "", types.ExecOptions{TimeoutMs: -1})
	require.ErrorContains(t, err, "timeoutMs is -1")
}

func TestProcExecDetachReturnsBeforeTheChildExits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh is a unix binary")
	}
	marker := filepath.Join(t.TempDir(), "done")
	start := time.Now()
	res, err := ProcExec(t.Context(), "sh", []string{"-c", "sleep 1; echo done > " + marker}, "", types.ExecOptions{Detach: true})
	require.NoError(t, err)
	assert.True(t, res.OK)
	assert.Less(t, time.Since(start), time.Second, "detach does not wait for the child")
	assert.NoFileExists(t, marker, "the child is still running when the call returns")
	assert.Eventually(t, func() bool { _, err := os.Stat(marker); return err == nil }, 10*time.Second, 50*time.Millisecond,
		"the detached child runs to completion after the caller moved on")
}

func TestProcExecDetachRefusesWhatNothingCouldHonor(t *testing.T) {
	for name, opts := range map[string]types.ExecOptions{
		"no timeoutMs": {Detach: true, TimeoutMs: 100},
		"no stdin":     {Detach: true, Stdin: "x"},
		"no terminal":  {Detach: true, TTY: true},
	} {
		_, err := ProcExec(t.Context(), "true", nil, "", opts)
		assert.Error(t, err, name)
	}
	ctx := sandbox.WithPolicy(t.Context(), &sandbox.Policy{})
	_, err := ProcExec(ctx, "true", nil, "", types.ExecOptions{Detach: true})
	assert.ErrorContains(t, err, "sandbox policy")
}

type RunSeatedSuite struct{ suite.Suite }

func TestRunSeatedSuite(t *testing.T) { suite.Run(t, new(RunSeatedSuite)) }

func seatLabel(i int) string { return fmt.Sprintf("call %d", i) }

// stepHolding is a context whose step holds n slots of a limiter of capacity.
func (s *RunSeatedSuite) stepHolding(capacity, n int) (context.Context, *budget.Limiter) {
	lim := cache.NewLimiter(capacity)
	s.Require().NoError(lim.AcquireN(s.T().Context(), n))
	s.T().Cleanup(func() { lim.ReleaseN(n) })
	return budget.WithSlotsHeld(cache.ContextWithLimiter(s.T().Context(), lim), n), lim
}

// watchedWriter is a run writer a call can watch from inside the batch.
type watchedWriter struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	seen map[string]chan struct{}
}

func newRecorder(watch ...string) *watchedWriter {
	r := &watchedWriter{seen: map[string]chan struct{}{}}
	for _, w := range watch {
		r.seen[w] = make(chan struct{})
	}
	return r
}

func (r *watchedWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf.Write(p)
	if ch, ok := r.seen[string(p)]; ok {
		close(ch)
		delete(r.seen, string(p))
	}
	return len(p), nil
}

func (r *watchedWriter) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

// Call 0 waits until call 1's output reached the console, so a slow call
// holds back only its own output.
func (s *RunSeatedSuite) TestOutputReachesTheWritersAsEachCallEnds() {
	out := newRecorder("1;")
	wrote := out.seen["1;"]
	ctx, _ := s.stepHolding(2, 2)
	errs := runSeated(spawn.WithOutputWriters(ctx, out, out), 2, seatLabel, func(ctx context.Context, i int) error {
		stdout, _ := spawn.OutputWriters(ctx)
		if i == 0 {
			select {
			case <-wrote:
			case <-time.After(5 * time.Second):
				return errors.New("call 1's output was held back")
			}
		}
		_, err := fmt.Fprintf(stdout, "%d;", i)
		return err
	})
	s.Equal([]error{nil, nil}, errs)
	s.Equal("1;0;", out.String())
}

func (s *RunSeatedSuite) TestOneCallsOutputIsNotInterleavedWithAnothers() {
	out := newRecorder()
	ctx, _ := s.stepHolding(4, 4)
	runSeated(spawn.WithOutputWriters(ctx, out, out), 4, seatLabel, func(ctx context.Context, i int) error {
		stdout, _ := spawn.OutputWriters(ctx)
		for range 3 {
			_, _ = fmt.Fprintf(stdout, "%d", i)
		}
		return nil
	})
	got := out.String()
	s.Len(got, 12)
	for i := range 4 {
		s.Contains(got, strings.Repeat(strconv.Itoa(i), 3))
	}
}

func (s *RunSeatedSuite) TestStdoutAndStderrKeepTheirStreams() {
	var out, errw bytes.Buffer
	ctx, _ := s.stepHolding(1, 1)
	runSeated(spawn.WithOutputWriters(ctx, &out, &errw), 1, seatLabel, func(ctx context.Context, _ int) error {
		stdout, stderr := spawn.OutputWriters(ctx)
		_, _ = fmt.Fprint(stdout, "o")
		_, _ = fmt.Fprint(stderr, "e")
		return nil
	})
	s.Equal("o", out.String())
	s.Equal("e", errw.String())
}

// A call that writes callBlockBytes has its output written before it ends,
// so buffering stays bounded.
func (s *RunSeatedSuite) TestAChattyCallsOutputIsWrittenBeforeItEnds() {
	out := newRecorder()
	ctx, _ := s.stepHolding(1, 1)
	var before int
	runSeated(spawn.WithOutputWriters(ctx, out, out), 1, seatLabel, func(ctx context.Context, _ int) error {
		stdout, _ := spawn.OutputWriters(ctx)
		_, _ = stdout.Write(bytes.Repeat([]byte("x"), callBlockBytes))
		before = len(out.String())
		_, _ = fmt.Fprint(stdout, "end")
		return nil
	})
	s.Equal(callBlockBytes, before)
	s.Len(out.String(), callBlockBytes+3)
}

// Calls wait for their siblings, so a batch any wider than the step's two
// slots would run three at once.
func (s *RunSeatedSuite) TestNoMoreRunAtOnceThanTheStepHoldsSlots() {
	ctx, lim := s.stepHolding(8, 2)
	var running, peak, arrived atomic.Int32
	all := make(chan struct{})
	errs := runSeated(ctx, 3, seatLabel, func(context.Context, int) error {
		n := running.Add(1)
		defer running.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		if arrived.Add(1) == 3 {
			close(all)
		}
		select {
		case <-all:
		case <-time.After(100 * time.Millisecond):
		}
		return nil
	})
	s.Equal([]error{nil, nil, nil}, errs)
	s.Equal(int32(2), peak.Load())
	s.Equal(2, lim.Snapshot().Running, "the step's slots, never handed back")
}

func (s *RunSeatedSuite) TestTheStepKeepsItsSlotsWhileItsCallsRun() {
	ctx, lim := s.stepHolding(2, 2)
	var during int
	runSeated(ctx, 1, seatLabel, func(context.Context, int) error {
		during = lim.Snapshot().Running
		return nil
	})
	s.Equal(2, during)
}

func (s *RunSeatedSuite) TestEveryCallRunsAndKeepsItsOwnError() {
	ctx, _ := s.stepHolding(2, 2)
	var ran atomic.Int32
	boom := errors.New("boom")
	errs := runSeated(ctx, 6, seatLabel, func(_ context.Context, i int) error {
		ran.Add(1)
		if i == 1 || i == 4 {
			return boom
		}
		return nil
	})
	s.Equal(int32(6), ran.Load())
	s.Equal([]error{nil, boom, nil, nil, boom, nil}, errs)
}

func (s *RunSeatedSuite) TestACancelledBatchStartsNothingMore() {
	step, _ := s.stepHolding(1, 1)
	ctx, cancel := context.WithCancel(step)
	defer cancel()
	var ran atomic.Int32
	errs := runSeated(ctx, 3, seatLabel, func(context.Context, int) error {
		ran.Add(1)
		cancel()
		return nil
	})
	s.Equal(int32(1), ran.Load())
	s.Require().Len(errs, 3)
	s.Require().NoError(errs[0])
	s.ErrorIs(errs[1], context.Canceled)
	s.ErrorContains(errs[1], "call 1: not started")
	s.ErrorContains(errs[2], "call 2: not started")
}

func (s *RunSeatedSuite) TestWithNoLimiterTheCallsRunOneAtATime() {
	s.Equal(1, seatWidth(s.T().Context(), 4))
}

func (s *RunSeatedSuite) TestACallerHoldingNoSlotRunsTheCallsOneAtATime() {
	ctx := cache.ContextWithLimiter(s.T().Context(), cache.NewLimiter(8))
	s.Equal(1, seatWidth(ctx, 4))
}

func (s *RunSeatedSuite) TestTheWidthIsTheSlotsTheStepHolds() {
	ctx, _ := s.stepHolding(8, 3)
	s.Equal(3, seatWidth(ctx, 4))
}

// BenchmarkRunSeated is 32 processes sleeping 50ms each, on a step holding 8
// slots and on one holding none, which runs them one at a time.
func BenchmarkRunSeated(b *testing.B) {
	sleep := func(ctx context.Context, _ int) error {
		_, err := spawn.Exec(ctx, "sleep", []string{"0.05"}, spawn.ExecOptions{Quiet: true})
		return err
	}
	b.Run("slots=8", func(b *testing.B) {
		lim := cache.NewLimiter(8)
		if err := lim.AcquireN(b.Context(), 8); err != nil {
			b.Fatal(err)
		}
		ctx := budget.WithSlotsHeld(cache.ContextWithLimiter(b.Context(), lim), 8)
		for b.Loop() {
			runSeated(ctx, 32, seatLabel, sleep)
		}
	})
	b.Run("serial", func(b *testing.B) {
		for b.Loop() {
			runSeated(b.Context(), 32, seatLabel, sleep)
		}
	})
}
