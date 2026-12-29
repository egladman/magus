package bindings

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/internal/service"
	"github.com/egladman/magus/internal/service/gen/servicetest"
	"github.com/egladman/magus/internal/spell"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	spells "github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestExecCommandCollapsesProgressRedrawsOffATerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	script := []string{"-c", `printf 'a [0/3]\ra [1/3]\ra [3/3]\n'`}
	var out, errOut bytes.Buffer
	ctx := spawn.WithOutputWriters(testContext(), &out, &errOut)

	_, err := execCommand(ctx, t.TempDir(), "sh", script, nil, "", false, false)
	require.NoError(t, err)
	assert.Equal(t, "a [3/3]\n", out.String())

	out.Reset()
	_, err = execCommand(ctx, t.TempDir(), "sh", script, nil, "", true, false)
	require.NoError(t, err)
	assert.Equal(t, "a [3/3]\n", out.String(), "a captured command is collapsed in the log the same way")
}

func TestRedrawCollapserWritesAnUnterminatedLineAtTheEnd(t *testing.T) {
	var out bytes.Buffer
	c := &redrawCollapser{w: &out}
	_, err := c.Write([]byte("x\r\ny [1/2]\rz [2/2]"))
	require.NoError(t, err)
	c.flush()
	assert.Equal(t, "x\nz [2/2]", out.String())
}

// TestRunCommandResolvesCwdAgainstContext proves a command op with no explicit cwd
// runs in the context working directory (the project dir the magusfile runner sets via
// std.WithCurrentWorkingDirectory), not the process cwd. This is what lets a spell op invoked from a
// subproject target (go["go-run"] from docs/) resolve its relative paths correctly.
func TestRunCommandResolvesCwdAgainstContext(t *testing.T) {
	dir := t.TempDir()
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)

	op := spells.Op{Command: spells.Command{Bin: "sh", Args: []string{"-c", "echo hi > marker.txt"}}}
	_, err := runCommand(ctx, op, commandOpts{})
	require.NoError(t, err)

	assert.FileExists(t, filepath.Join(dir, "marker.txt"),
		"an op with no explicit cwd must run in the context cwd, not the process cwd")
}

// A spell op's child runs under the grants of the spells its project binds: the go
// spell's op gets the Go environment and an executable GOCACHE, and an op of a project
// without the go spell gets neither.
func TestRunCommandScopesAChildToItsProjectsSpells(t *testing.T) {
	dir := t.TempDir()
	gocache := filepath.Join(t.TempDir(), "gocache")
	decls := map[string]spells.Sandbox{}
	for _, name := range []string{"go", "markdown"} {
		decls[name] = *spell.Builtins()[name].Sandbox
	}
	p := sandbox.BuildPolicy(sandbox.PolicyOptions{
		Mode: types.SandboxModeBestEffort, Workspace: dir, Home: t.TempDir(), GOOS: runtime.GOOS,
		Environ: []string{"PATH=" + os.Getenv("PATH"), "GOCACHE=" + gocache, "GOFLAGS=-mod=mod"},
		Spells:  decls,
	})
	childEnv := func(projectSpells []string, opSpell string) string {
		ctx := std.WithCurrentWorkingDirectory(sandbox.WithStep(sandbox.WithPolicy(testContext(), p), projectSpells, nil), dir)
		res, err := runCommand(ctx, spells.Op{Command: spells.Command{Bin: "env", Capture: true}}, commandOpts{spell: opSpell})
		require.NoError(t, err)
		return res.Stdout
	}

	goChild := childEnv([]string{"go", "markdown"}, "go")
	assert.Contains(t, goChild, "GOFLAGS=-mod=mod")
	assert.Contains(t, goChild, "GOCACHE="+gocache)
	mdChild := childEnv([]string{"markdown"}, "markdown")
	assert.NotContains(t, mdChild, "GOFLAGS=")
	assert.NotContains(t, mdChild, "GOCACHE=")

	cached := filepath.Join(gocache, "ab", "tool")
	require.NoError(t, p.Scoped([]string{"go"}, nil).CheckExec(t.Context(), cached))
	assert.ErrorIs(t, p.Scoped([]string{"markdown"}, nil).CheckRead(t.Context(), cached), filesystem.ErrDenied)
}

// TestRunCommandSupervisesServiceDependency proves runCommand routes a service op to
// the supervisor (not a foreground fork) when supervision is active: the case of a
// service reached via magus.needs.
func TestRunCommandSupervisesServiceDependency(t *testing.T) {
	// The mock starts the service without forking a process: one start is the supervision.
	rr := servicetest.NewMockRunner(t)
	rr.EXPECT().Start(mock.Anything, mock.Anything).Return(struct{}{}, nil).Once()
	rr.EXPECT().Stop(mock.Anything, mock.Anything).Maybe()
	sess := service.NewSession(service.New(rr, 0), nil, nil)
	ctx := service.WithSupervision(service.WithSession(testContext(), sess))

	_, err := runCommand(ctx, spells.Op{
		Kind:    spells.OpKindService,
		Command: spells.Command{Bin: "true"},
		Service: &spells.Service{Command: spells.Command{Bin: "true"}},
	}, commandOpts{})
	require.NoError(t, err)
}

// TestRunCommandForegroundsDirectService proves a service op with no active
// supervision falls through to a real fork (the directly-run case), and is not
// handed to the supervisor.
func TestRunCommandForegroundsDirectService(t *testing.T) {
	// No expectations: a directly-run service must foreground, so any Start fails the test.
	rr := servicetest.NewMockRunner(t)
	sess := service.NewSession(service.New(rr, 0), nil, nil)
	// Session present but supervision NOT active: this is a directly-run service.
	ctx := service.WithSession(testContext(), sess)

	_, err := runCommand(ctx, spells.Op{
		Kind:    spells.OpKindService,
		Command: spells.Command{Bin: "true"},
		Service: &spells.Service{Command: spells.Command{Bin: "true"}},
	}, commandOpts{})
	require.NoError(t, err) // `true` exits 0
}

// streamOp runs a shell line under capture (and quiet when asked) and returns what
// the call returned alongside what reached the step's output writers.
func streamOp(t *testing.T, script string, quiet bool) (res spawn.ExecResult, stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	ctx := spawn.WithOutputWriters(std.WithCurrentWorkingDirectory(testContext(), t.TempDir()), &out, &errOut)
	op := spells.Op{Command: spells.Command{Bin: "sh", Args: []string{"-c", script}, Capture: true, Quiet: quiet}}
	res, err = runCommand(ctx, op, commandOpts{})
	return res, out.String(), errOut.String(), err
}

func TestRunCommandQuietCaptureReturnsOutputWithoutStreaming(t *testing.T) {
	res, stdout, stderr, err := streamOp(t, `echo '{"Module":{}}'; echo note >&2`, true)
	require.NoError(t, err)
	res.MaxRSSBytes, res.CPUMs = 0, 0
	assert.Equal(t, spawn.ExecResult{Stdout: "{\"Module\":{}}\n", Stderr: "note\n", Code: 0, Started: true}, res)
	assert.Empty(t, stdout, "a quiet op's stdout belongs to its caller, not the step log")
	assert.Empty(t, stderr, "a quiet op that succeeds writes nothing to the step log")
}

func TestRunCommandCaptureStillStreams(t *testing.T) {
	res, stdout, stderr, err := streamOp(t, `echo out; echo note >&2`, false)
	require.NoError(t, err)
	assert.Equal(t, "out\n", res.Stdout)
	assert.Equal(t, "out\n", stdout)
	assert.Equal(t, "note\n", stderr)
}

// A failing quiet op must still show why it failed: its stderr reaches the log, its
// stdout does not.
func TestRunCommandQuietFailureWritesStderr(t *testing.T) {
	_, stdout, stderr, err := streamOp(t, `echo '{"partial":'; echo 'go: errors parsing go.mod' >&2; exit 1`, true)
	require.Error(t, err)
	assert.Empty(t, stdout)
	assert.Equal(t, "go: errors parsing go.mod\n", stderr)
}

// TestExecCommandReportsCancellationNotExitCode proves a child killed because the
// RUN was cancelled reports the cancellation, not a verdict on the tool. A killed
// process has no exit code of its own (ExitCode() is -1), so synthesizing "exited
// 1" for it is indistinguishable from the tool genuinely failing, and is printed
// with a `reproduce:` line that does not reproduce. That is the shape that made a
// sibling project's failure surface as `docs content-generate: go exited 1` with no
// stderr, in a batch where docs alone passes.
func TestExecCommandReportsCancellationNotExitCode(t *testing.T) {
	ctx, cancel := context.WithCancel(testContext())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)

	_, err := execCommand(ctx, t.TempDir(), "sh", []string{"-c", "sleep 30"}, nil, "", true, false)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled,
		"a child killed by the run's cancellation must report the cancellation")
	assert.NotContains(t, err.Error(), "exited",
		"a killed child has no exit code of its own to report")
}

// TestExecCommandReportsRealExitCode is the other half: a tool that fails on its own
// still reports its own exit code, so the cancellation check above cannot swallow a
// genuine failure.
func TestExecCommandReportsRealExitCode(t *testing.T) {
	_, err := execCommand(testContext(), t.TempDir(), "sh", []string{"-c", "exit 3"}, nil, "", true, false)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "sh exited 3")
}

// TestExecCommandReportsNotStartedErrorNotExitCode proves a process that never
// started (binary missing from PATH) reports spawn.Exec's classified error, not a
// fabricated "exited 1". A process with no PID has no exit code of its own, and
// synthesizing one discards the MGS3003 tool-not-on-PATH diagnostic that explains
// WHY it failed, the same shape TestExecCommandReportsCancellationNotExitCode
// pins for the cancellation case.
func TestExecCommandReportsNotStartedErrorNotExitCode(t *testing.T) {
	_, err := execCommand(testContext(), t.TempDir(), "magus-does-not-exist-on-path", nil, nil, "", true, false)

	require.Error(t, err)
	assert.ErrorIs(t, err, exec.ErrNotFound,
		"a start failure must propagate spawn.Exec's classified error, not a fabricated exit code")
	assert.NotContains(t, err.Error(), "exited",
		"a process that never started has no exit code of its own to report")
}

// TestHintAdvice pins the failure-classification rule a command op declares. Declaration
// order is the precedence, so a spell author reads the outcome off the file.
func TestHintAdvice(t *testing.T) {
	hints := []spells.Hint{
		{Contains: "denied: requested access", Advise: "specific"},
		{Contains: "denied", Advise: "general"},
	}
	t.Run("first declared match wins", func(t *testing.T) {
		assert.Equal(t, "specific", hintAdvice(hints, "error: denied: requested access to the resource"),
			"declaration order is the precedence, not match length")
	})
	t.Run("falls through to a later rule", func(t *testing.T) {
		assert.Equal(t, "general", hintAdvice(hints, "push denied by policy"))
	})
	t.Run("no match is silent", func(t *testing.T) {
		assert.Empty(t, hintAdvice(hints, "compilation failed"), "an unrecognized failure must not invent advice")
	})
	t.Run("an empty Contains never fires", func(t *testing.T) {
		// strings.Contains(x, "") is TRUE, so an unguarded empty rule would advise on
		// every failure of the command. decode rejects it; this covers a value built in Go.
		assert.Empty(t, hintAdvice([]spells.Hint{{Advise: "no contains set"}, {Contains: "x"}}, "anything x"))
	})
	// The bug this signature exists to prevent: stdout ending mid-word and stderr
	// beginning mid-word must not be joined into a match that appeared in neither.
	t.Run("a match cannot straddle two streams", func(t *testing.T) {
		h := []spells.Hint{{Contains: "unauthorized", Advise: "should not fire"}}
		assert.Empty(t, hintAdvice(h, "...ends with unauth", "orized: denied..."),
			"sources are matched independently, never concatenated")
	})
	t.Run("either stream alone can match", func(t *testing.T) {
		h := []spells.Hint{{Contains: "unauthorized", Advise: "fires"}}
		assert.Equal(t, "fires", hintAdvice(h, "unauthorized", ""), "stdout")
		assert.Equal(t, "fires", hintAdvice(h, "", "unauthorized"), "stderr")
	})
}

// TestOutputTailKeepsTheEnd covers the bounded buffer advice is matched against. The tail is
// what matters: a tool's explanation of why it failed is the last thing it prints.
func TestOutputTailKeepsTheEnd(t *testing.T) {
	tail := newOutputTail(8)
	n, err := tail.Write([]byte("0123456789"))
	require.NoError(t, err)
	assert.Equal(t, 10, n, "must report the full write so a MultiWriter does not short-circuit the real stream")
	assert.Equal(t, "23456789", tail.String(), "keeps the LAST limit bytes")

	tail.Write([]byte("abc"))
	assert.Equal(t, "56789abc", tail.String(), "still bounded after a second write")

	small := newOutputTail(64)
	small.Write([]byte("short"))
	assert.Equal(t, "short", small.String(), "under the limit is kept whole")
}

// TestNewOutputTailFloorsLimit: a zero limit would make Write discard everything, so advice
// would silently never fire.
func TestNewOutputTailFloorsLimit(t *testing.T) {
	tail := newOutputTail(0)
	tail.Write([]byte("kept"))
	assert.Equal(t, "kept", tail.String())
}

// hintOp is a command that always fails with text a declared hint matches.
func hintOp() spells.Op {
	return spells.Op{Command: spells.Command{
		Bin:   "sh",
		Args:  []string{"-c", "echo 'denied: authentication required' >&2; exit 1"},
		Hints: []spells.Hint{{Contains: "authentication required", Advise: "run docker login"}},
	}}
}

// TestRunCommandAdvisesOnRealFailure covers the WIRING (the tee, the fire condition, and
// the sink) rather than hintAdvice in isolation. Every defect the review found lived in
// these lines and none of them were reachable from a unit test of the matcher.
func TestRunCommandAdvisesOnRealFailure(t *testing.T) {
	run6 := func(ctx context.Context, op spells.Op) string {
		var stderr bytes.Buffer
		ctx = std.WithCurrentWorkingDirectory(ctx, t.TempDir())
		// The advice must ride the run's OWN writers: that is what puts it in the
		// persisted log and the output ref rather than only on a terminal.
		ctx = spawn.WithOutputWriters(ctx, io.Discard, &stderr)
		_, _ = runCommand(ctx, op, commandOpts{})
		return stderr.String()
	}

	t.Run("a real non-zero exit advises through the run writers", func(t *testing.T) {
		got := run6(testContext(), hintOp())
		assert.Contains(t, got, "run docker login", "advice must reach the run's stderr writer")
		assert.Contains(t, got, "authentication required", "the tool's own error still streams")
	})

	t.Run("a cancelled run advises nothing", func(t *testing.T) {
		// The critical case: spawn.Exec joins ctx.Err() into its error, so gating on err
		// alone told a user who pressed Ctrl-C to go and authenticate.
		ctx, cancel := context.WithCancel(testContext())
		cancel()
		assert.NotContains(t, run6(ctx, hintOp()), "run docker login",
			"a cancelled run must not be diagnosed as an authentication failure")
	})

	t.Run("a success advises nothing", func(t *testing.T) {
		ok := spells.Op{Command: spells.Command{
			Bin:   "sh",
			Args:  []string{"-c", "echo 'authentication required'"},
			Hints: hintOp().Hints,
		}}
		assert.NotContains(t, run6(testContext(), ok), "run docker login",
			"matching text on a PASSING command must not advise")
	})

	t.Run("an op declaring no hints installs no tee", func(t *testing.T) {
		bare := spells.Op{Command: spells.Command{Bin: "sh", Args: []string{"-c", "echo hi >&2; exit 1"}}}
		assert.NotContains(t, run6(testContext(), bare), "hint:")
	})
}

// TestRunCommandDefaultArgs pins the argv assembly around Command.DefaultArgs: the
// defaults ride every invocation that passes no explicit args (including
// `magus run <t> -- <extra>` forwarding, which arrives with hasArgs unset), and
// explicit call-site args replace them. This is what lets go-test declare `./...`
// as scope a magusfile can narrow to one package instead of a fixed arg it can
// only append to.
func TestRunCommandDefaultArgs(t *testing.T) {
	runWith := func(t *testing.T, opts commandOpts) []string {
		t.Helper()
		dir := t.TempDir()
		logFile := filepath.Join(dir, "calls.log")
		op := spells.Op{Command: spells.Command{
			Bin:         "sh",
			Args:        []string{"-c", `echo "$@" >> "$LOGFILE"`, "sh", "base"},
			DefaultArgs: []string{"DEFAULT"},
		}}
		opts.env = map[string]string{"LOGFILE": logFile}
		_, err := runCommand(std.WithCurrentWorkingDirectory(testContext(), dir), op, opts)
		require.NoError(t, err)
		lines := logLines(t, logFile)
		require.Len(t, lines, 1)
		return strings.Fields(lines[0])
	}

	t.Run("no args appends the defaults", func(t *testing.T) {
		assert.Equal(t, []string{"base", "DEFAULT"}, runWith(t, commandOpts{}))
	})

	t.Run("explicit args replace the defaults", func(t *testing.T) {
		assert.Equal(t, []string{"base", "narrow"},
			runWith(t, commandOpts{args: []string{"narrow"}, hasArgs: true}),
			"a call-site args list must displace the declared defaults, not follow them")
	})

	t.Run("forwarded extras keep the defaults", func(t *testing.T) {
		// The dispatchOp/ExtraArgs shape: args present, hasArgs unset. A forwarded
		// `-run X` must still scope to the default package list.
		assert.Equal(t, []string{"base", "DEFAULT", "extra"},
			runWith(t, commandOpts{args: []string{"extra"}}))
	})
}

// TestRunCommandGoCleanTrailingArgs pins the argv assembly around
// Command.TrailingArgs: DefaultArgs' opposite, for an operand a tool refuses
// to combine with certain flags at all, not just in the wrong order.
// go-clean is exactly this shape (see spells/golang/spell.buzz): Args
// ["clean"], TrailingArgs ["./..."], so `magus run go::go-clean . -- -cache`
// produces `clean -cache` (no pattern) instead of `clean ./... -cache` (a
// malformed import path) or even `clean -cache ./...` (go: "clean -cache
// cannot be used with package arguments"; the flag rejects a pattern in
// EITHER position).
func TestRunCommandGoCleanTrailingArgs(t *testing.T) {
	runWith := func(t *testing.T, opts commandOpts) []string {
		t.Helper()
		dir := t.TempDir()
		logFile := filepath.Join(dir, "calls.log")
		op := spells.Op{Command: spells.Command{
			Bin:          "sh",
			Args:         []string{"-c", `echo "$@" >> "$LOGFILE"`, "sh", "clean"},
			TrailingArgs: []string{"./..."},
		}}
		opts.env = map[string]string{"LOGFILE": logFile}
		_, err := runCommand(std.WithCurrentWorkingDirectory(testContext(), dir), op, opts)
		require.NoError(t, err)
		lines := logLines(t, logFile)
		require.Len(t, lines, 1)
		return strings.Fields(lines[0])
	}

	t.Run("no args matches today's go-clean argv", func(t *testing.T) {
		assert.Equal(t, []string{"clean", "./..."}, runWith(t, commandOpts{}))
	})

	t.Run("a forwarded flag drops the trailing operand entirely", func(t *testing.T) {
		// The dispatchOp/ExtraArgs shape: args present, hasArgs unset. Unlike
		// DefaultArgs (kept over forwarding), TrailingArgs disappears: go clean
		// rejects -cache combined with any package pattern, in any order.
		assert.Equal(t, []string{"clean", "-cache"},
			runWith(t, commandOpts{args: []string{"-cache"}}))
	})

	t.Run("explicit args replace the trailing operand too", func(t *testing.T) {
		assert.Equal(t, []string{"clean", "-n"},
			runWith(t, commandOpts{args: []string{"-n"}, hasArgs: true}),
			"a call-site args list must displace TrailingArgs the same way it displaces DefaultArgs")
	})
}

// runCommandPathScopeSuite pins Command.PathScope on go-vet's shape: a
// forwarded file becomes its package, and a file the tool takes no operand for
// is left out.
type runCommandPathScopeSuite struct {
	suite.Suite
	dir     string
	logFile string
	stderr  bytes.Buffer
}

func TestRunCommandPathScope(t *testing.T) { suite.Run(t, new(runCommandPathScopeSuite)) }

func (s *runCommandPathScopeSuite) SetupTest() {
	s.dir = s.T().TempDir()
	s.logFile = filepath.Join(s.T().TempDir(), "calls.log")
	s.stderr.Reset()
	for _, f := range []string{"main.go", "pkg/a.go", "pkg/b.go", "pkg/testdata/x.go", "README.md"} {
		path := filepath.Join(s.dir, filepath.FromSlash(f))
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, nil, 0o644))
	}
}

// run runs the op with opts and returns the argv it ran with, or nil when it
// did not run.
func (s *runCommandPathScopeSuite) run(opts commandOpts) []string {
	argv, err := s.runScoped([]string{"./{dir}"}, []string{"**/*.go", "!**/testdata/**"}, opts)
	s.Require().NoError(err)
	return argv
}

// runScoped is run for an op mapping the files pathScopeFiles takes through
// pathScope, returning its error.
func (s *runCommandPathScopeSuite) runScoped(pathScope, pathScopeFiles []string, opts commandOpts) ([]string, error) {
	op := spells.Op{Command: spells.Command{
		Bin:            "sh",
		Args:           []string{"-c", `echo "$@" >> "$LOGFILE"`, "sh", "vet"},
		TrailingArgs:   []string{"./..."},
		PathScope:      pathScope,
		PathScopeFiles: pathScopeFiles,
	}}
	opts.op = "go-vet"
	opts.env = map[string]string{"LOGFILE": s.logFile}
	ctx := std.WithCurrentWorkingDirectory(testContext(), s.dir)
	ctx = spawn.WithOutputWriters(ctx, io.Discard, &s.stderr)
	if _, err := runCommand(ctx, op, opts); err != nil {
		return nil, err
	}
	if _, err := os.Stat(s.logFile); os.IsNotExist(err) {
		return nil, nil
	}
	lines := logLines(s.T(), s.logFile)
	s.Require().Len(lines, 1)
	return strings.Fields(lines[0]), nil
}

func (s *runCommandPathScopeSuite) TestForwardedFilesBecomeTheirPackagesOnce() {
	s.Equal([]string{"vet", "./pkg", "./."}, s.run(commandOpts{args: []string{"pkg/a.go", "pkg/b.go", "main.go"}}))
}

func (s *runCommandPathScopeSuite) TestFilesTheToolTakesNoOperandForAreLeftOutAndNamed() {
	s.Equal([]string{"vet", "./pkg"}, s.run(commandOpts{args: []string{"README.md", "pkg/testdata/x.go", "pkg/a.go"}}))
	s.Contains(s.stderr.String(), "go-vet: takes no operand for the forwarded file(s) README.md pkg/testdata/x.go")
}

func (s *runCommandPathScopeSuite) TestOnlyLeftOutFilesRunsNothing() {
	s.Nil(s.run(commandOpts{args: []string{"README.md"}}), "a bare go vet would widen the call to ./...")
	s.Contains(s.stderr.String(), "README.md")
}

func (s *runCommandPathScopeSuite) TestAForwardedPackageAndFlagPassUnchanged() {
	s.Equal([]string{"vet", "-v", "./pkg"}, s.run(commandOpts{args: []string{"-v", "./pkg"}}))
}

func (s *runCommandPathScopeSuite) TestAForwardedPathNamingNoFileFailsBeforeTheToolRuns() {
	_, err := s.runScoped([]string{"./{dir}"}, []string{"**/*.go"}, commandOpts{args: []string{"pkg/a.go", "pkg/digest_open_unix.go"}})

	s.Require().Error(err)
	s.Contains(err.Error(), "go-vet: the forwarded path(s) pkg/digest_open_unix.go name no file")
	s.Contains(err.Error(), "create each one, or drop it from the args")
	s.NoFileExists(s.logFile, "the tool never sees the path")
}

func (s *runCommandPathScopeSuite) TestAMissingPathInAnotherLanguageFailsTheSameWay() {
	_, err := s.runScoped([]string{"{file}"}, []string{"**/*.ts"}, commandOpts{args: []string{"web/app.ts"}})

	s.Require().Error(err)
	s.Contains(err.Error(), "web/app.ts name no file")
	s.NoFileExists(s.logFile)
}

func (s *runCommandPathScopeSuite) TestAMissingPathTheOpTakesNoOperandForPassesUnchanged() {
	s.Equal([]string{"vet", "./internal/..."}, s.run(commandOpts{args: []string{"./internal/..."}}), "a package pattern names no file")
}

func (s *runCommandPathScopeSuite) TestExplicitArgsAreNotScoped() {
	s.Equal([]string{"vet", "pkg/a.go"}, s.run(commandOpts{args: []string{"pkg/a.go"}, hasArgs: true}))
}

func (s *runCommandPathScopeSuite) TestNoArgsKeepsTheTrailingPattern() {
	s.Equal([]string{"vet", "./..."}, s.run(commandOpts{}))
}

// runSourced runs an op on gofmt's shape: Sources walk the project, and PathScope
// maps a forwarded file to itself. It returns each argv the op ran with.
func (s *runCommandPathScopeSuite) runSourced(opts commandOpts) [][]string {
	op := spells.Op{Command: spells.Command{
		Bin:            "sh",
		Args:           []string{"-c", `echo "$@" >> "$LOGFILE"`, "sh", "fmt"},
		Sources:        []string{"**/*.go"},
		PathScope:      []string{"{file}"},
		PathScopeFiles: []string{"**/*.go"},
	}}
	opts.op = "go-fmt"
	opts.env = map[string]string{"LOGFILE": s.logFile}
	ctx := std.WithCurrentWorkingDirectory(testContext(), s.dir)
	ctx = spawn.WithOutputWriters(ctx, io.Discard, &s.stderr)
	_, err := runCommand(ctx, op, opts)
	s.Require().NoError(err)
	var argvs [][]string
	for _, line := range logLines(s.T(), s.logFile) {
		argvs = append(argvs, strings.Fields(line))
	}
	return argvs
}

func (s *runCommandPathScopeSuite) TestAForwardedFileReplacesTheSources() {
	s.Equal([][]string{{"fmt", "pkg/a.go"}}, s.runSourced(commandOpts{args: []string{"pkg/a.go"}}),
		"a rewriting tool handed the whole walk writes past the file it was given")
}

func (s *runCommandPathScopeSuite) TestAForwardedFlagKeepsTheSources() {
	s.Equal([][]string{{"fmt", "-l", "main.go", "pkg/a.go", "pkg/b.go", "pkg/testdata/x.go"}},
		s.runSourced(commandOpts{args: []string{"-l"}}))
}

// TestRunCommandNeedsArgs pins the refusal: no caller args, absent or empty, stops the
// command before it spawns, and the op's own Args and DefaultArgs do not satisfy it.
func TestRunCommandNeedsArgs(t *testing.T) {
	const msg = "name the command"
	invoke := func(t *testing.T, opts commandOpts) ([]string, error) {
		t.Helper()
		dir := t.TempDir()
		logFile := filepath.Join(dir, "calls.log")
		op := spells.Op{Command: spells.Command{
			Bin:         "sh",
			Args:        []string{"-c", `echo "$@" >> "$LOGFILE"`, "sh", "exec"},
			DefaultArgs: []string{"default"},
			NeedsArgs:   msg,
		}}
		opts.op = "serve"
		opts.env = map[string]string{"LOGFILE": logFile}
		_, err := runCommand(std.WithCurrentWorkingDirectory(testContext(), dir), op, opts)
		if err != nil {
			assert.NoFileExists(t, logFile, "a refused command must not spawn")
			return nil, err
		}
		lines := logLines(t, logFile)
		require.Len(t, lines, 1)
		return strings.Fields(lines[0]), nil
	}

	for name, opts := range map[string]commandOpts{
		"no args":             {},
		"an explicit empty":   {hasArgs: true, args: []string{}},
		"empty forwarded set": {args: []string{}},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			_, err := invoke(t, opts)
			require.EqualError(t, err, "serve: "+msg)
		})
	}

	t.Run("runs with args", func(t *testing.T) {
		argv, err := invoke(t, commandOpts{hasArgs: true, args: []string{"vite"}})
		require.NoError(t, err)
		assert.Equal(t, []string{"exec", "vite"}, argv)
	})
}

// logInvocationOp is a Command that appends one line per invocation to a log
// file (every arg of that invocation, space-separated) so a test can tell
// how many times it ran and with what argv, without a real tool on PATH.
func logInvocationOp(sources []string, each bool) spells.Op {
	return spells.Op{Command: spells.Command{
		Bin:         "sh",
		Args:        []string{"-c", `echo "$@" >> "$LOGFILE"`, "sh"},
		Sources:     sources,
		SourcesEach: each,
	}}
}

// writeSourceFixture lays out a small tree under dir: two source files at the
// root, one nested under a subdirectory, and one under thirdparty/: a name
// NOT in the core project.IgnoreDirs default, so pruning it proves the
// exclusion came from a declared ignore dir (commandOpts.ignoreDirs), not the
// walk's always-on defaults. Returns the sorted list of the three files an
// unfiltered **/*.txt glob is expected to match, relative to dir.
func writeSourceFixture(t *testing.T, dir string) []string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "thirdparty"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "c.txt"), []byte("c"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "thirdparty", "skip.txt"), []byte("s"), 0o644))
	return []string{"a.txt", "b.txt", filepath.Join("sub", "c.txt")}
}

// logLines reads path's lines, or nil if it does not exist: the empty-match
// case must never create it.
func logLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	s := strings.TrimRight(string(data), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// TestRunCommandSourcesBatchesAllMatches proves the default (SourcesEach
// unset) mode invokes Bin ONCE with every matched file appended to argv: the
// `xargs` (no -n1) shape shellcheck relies on.
func TestRunCommandSourcesBatchesAllMatches(t *testing.T) {
	dir := t.TempDir()
	files := writeSourceFixture(t, dir)
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)
	logFile := filepath.Join(dir, "calls.log")

	op := logInvocationOp([]string{"**/*.txt"}, false)
	_, err := runCommand(ctx, op, commandOpts{env: map[string]string{"LOGFILE": logFile}, ignoreDirs: []string{"thirdparty"}})
	require.NoError(t, err)

	lines := logLines(t, logFile)
	require.Len(t, lines, 1, "batched mode must run Bin exactly once")
	assert.Equal(t, strings.Join(files, " "), lines[0], "every matched file must be on the one invocation, in sorted order")
}

// TestRunCommandSourcesChunksPastTheBatchLimit proves batched mode SPLITS once the
// match set exceeds sourcesBatchLimit, rather than handing the OS one oversized argv.
// The other batch test uses a small fixture, so it only ever exercised the
// single-invocation path: the chunking loop this asserts had no coverage at all, and a
// regression to "one invocation, every file" would have passed the whole suite while
// blowing ARG_MAX on any real repo.
func TestRunCommandSourcesChunksPastTheBatchLimit(t *testing.T) {
	dir := t.TempDir()
	// One and a half batches: enough to prove it splits AND that the tail is a short
	// batch rather than being dropped or padded.
	const n = sourcesBatchLimit + sourcesBatchLimit/2
	for i := range n {
		require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%04d.txt", i)), nil, 0o644))
	}
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)
	logFile := filepath.Join(dir, "calls.log")

	op := logInvocationOp([]string{"*.txt"}, false)
	_, err := runCommand(ctx, op, commandOpts{env: map[string]string{"LOGFILE": logFile}})
	require.NoError(t, err)

	lines := logLines(t, logFile)
	require.Len(t, lines, 2, "%d files must split into two batches at a limit of %d", n, sourcesBatchLimit)
	assert.Len(t, strings.Fields(lines[0]), sourcesBatchLimit, "first batch is full")
	assert.Len(t, strings.Fields(lines[1]), n-sourcesBatchLimit, "second batch carries the remainder")

	// No file may be lost or repeated across the split.
	var got []string
	for _, l := range lines {
		got = append(got, strings.Fields(l)...)
	}
	assert.Len(t, got, n, "every matched file reaches exactly one invocation")
}

// TestRunCommandSourcesEachInvokesPerFile proves SourcesEach = true invokes
// Bin once per matched file (the `xargs -n1` shape buzz --check/--test/magus
// buzz rely on).
func TestRunCommandSourcesEachInvokesPerFile(t *testing.T) {
	dir := t.TempDir()
	files := writeSourceFixture(t, dir)
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)
	logFile := filepath.Join(dir, "calls.log")

	op := logInvocationOp([]string{"**/*.txt"}, true)
	_, err := runCommand(ctx, op, commandOpts{env: map[string]string{"LOGFILE": logFile}, ignoreDirs: []string{"thirdparty"}})
	require.NoError(t, err)

	lines := logLines(t, logFile)
	require.Len(t, lines, len(files), "each mode must run Bin once per matched file")
	assert.Equal(t, files, lines, "one file per invocation, in sorted order")
}

// TestRunCommandSourcesEmptyMatchIsNoop proves a Sources glob matching nothing
// runs Bin ZERO times and reports success (the engine-side `xargs -r`) rather
// than invoking it with no files or failing.
func TestRunCommandSourcesEmptyMatchIsNoop(t *testing.T) {
	dir := t.TempDir()
	writeSourceFixture(t, dir)
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)
	logFile := filepath.Join(dir, "calls.log")

	op := logInvocationOp([]string{"**/*.doesnotexist"}, false)
	res, err := runCommand(ctx, op, commandOpts{env: map[string]string{"LOGFILE": logFile}})
	require.NoError(t, err)
	assert.Equal(t, spawn.ExecResult{}, res, "an empty match must report the same zero result as a skipped step")
	assert.NoFileExists(t, logFile, "Bin must never have been invoked")
}

// TestRunCommandSourcesHonorsIgnoreDirs proves a declared ignore dir (threaded
// through commandOpts.ignoreDirs, as dispatchOp threads a spell's own
// mgs_listIgnoreDirs) is pruned from the Sources walk WITHOUT the op's own
// glob naming it: the mechanism spells/bash/spell.buzz's shellcheck op relies
// on for "worktrees"/"node_modules" instead of hardcoding a find prune.
func TestRunCommandSourcesHonorsIgnoreDirs(t *testing.T) {
	dir := t.TempDir()
	writeSourceFixture(t, dir)
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)
	logFile := filepath.Join(dir, "calls.log")

	op := logInvocationOp([]string{"**/*.txt"}, false)
	_, err := runCommand(ctx, op, commandOpts{env: map[string]string{"LOGFILE": logFile}, ignoreDirs: []string{"thirdparty"}})
	require.NoError(t, err)

	lines := logLines(t, logFile)
	require.Len(t, lines, 1)
	assert.NotContains(t, lines[0], "skip.txt", "a file under a declared ignore dir must never reach argv")

	// Without the declared ignore dir, the same file DOES survive the walk,
	// proving the exclusion above came from opts.ignoreDirs, not the glob.
	require.NoError(t, os.Remove(logFile))
	_, err = runCommand(ctx, op, commandOpts{env: map[string]string{"LOGFILE": logFile}})
	require.NoError(t, err)
	lines = logLines(t, logFile)
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "skip.txt", "without the declared ignore dir the file is walked")
}

// TestResolveRunnerRefs pins the $NAME rule: a reference resolves or errors
// naming the op, and anything else passes through untouched.
func TestResolveRunnerRefs(t *testing.T) {
	refs := map[string]string{"MAGUS": "/path/to/magus", "MAGUS_LEVEL": "1"}

	t.Run("a known reference resolves in bin and args", func(t *testing.T) {
		bin, args, err := resolveRunnerRefs("magus-buzz", "$MAGUS", []string{"buzz", "$MAGUS_LEVEL"}, refs)
		require.NoError(t, err)
		assert.Equal(t, "/path/to/magus", bin)
		assert.Equal(t, []string{"buzz", "1"}, args)
	})
	t.Run("an unknown reference is a hard error naming the op and the token", func(t *testing.T) {
		_, _, err := resolveRunnerRefs("magus-buzz", "shellcheck", []string{"$NOT_A_REAL_REF"}, refs)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"magus-buzz"`)
		assert.Contains(t, err.Error(), "$NOT_A_REAL_REF")
	})
	t.Run("a reference inside a token resolves up to the first non-identifier byte", func(t *testing.T) {
		bin, args, err := resolveRunnerRefs("", "shellcheck", []string{"--output=$MAGUS", "lcov:$MAGUS_LEVEL/x.info"}, refs)
		require.NoError(t, err)
		assert.Equal(t, "shellcheck", bin)
		assert.Equal(t, []string{"--output=/path/to/magus", "lcov:1/x.info"}, args)
	})
	t.Run("an unknown MAGUS_ name inside a token is a hard error", func(t *testing.T) {
		_, _, err := resolveRunnerRefs("cov", "go", []string{"-coverprofile=$MAGUS_COVRAGE_DIR/cover.out"}, refs)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `"cov"`)
		assert.Contains(t, err.Error(), "$MAGUS_COVRAGE_DIR")
	})
	t.Run("another name inside a token belongs to the shell", func(t *testing.T) {
		_, args, err := resolveRunnerRefs("", "sh", []string{"-c", "echo $HOME $MAGUSX"}, refs)
		require.NoError(t, err)
		assert.Equal(t, []string{"-c", "echo $HOME $MAGUSX"}, args)
	})
	t.Run("a braced or positional dollar is left alone", func(t *testing.T) {
		_, args, err := resolveRunnerRefs("", "sh", []string{"${MAGUS}", "$1", "$$", "$"}, refs)
		require.NoError(t, err)
		assert.Equal(t, []string{"${MAGUS}", "$1", "$$", "$"}, args)
	})
	t.Run("an ordinary arg is untouched", func(t *testing.T) {
		_, args, err := resolveRunnerRefs("", "shellcheck", []string{"-c", "**/*.sh"}, refs)
		require.NoError(t, err)
		assert.Equal(t, []string{"-c", "**/*.sh"}, args)
	})
}

type slotsRefSuite struct {
	suite.Suite
}

func TestSlotsRefSuite(t *testing.T) {
	suite.Run(t, new(slotsRefSuite))
}

func (s *slotsRefSuite) writeOp(arg string) spells.Op {
	return spells.Op{Command: spells.Command{
		Bin:  "sh",
		Args: []string{"-c", `printf '%s' "$1" > out.txt`, "sh", arg},
	}}
}

func (s *slotsRefSuite) TestTraceKeepsSlotRefsSymbolic() {
	ctx := types.WithTrace(testContext())
	refs := runnerRefs(ctx, commandOpts{})
	args := []string{"-p", "$MAGUS_SLOTS", "-p=$MAGUS_SLOTS"}
	_, got, err := resolveRunnerRefs("go-vet", "go", args, refs)
	s.Require().NoError(err)
	s.Equal(args, got)

	_, _, err = resolveRunnerRefs("go-vet", "go", []string{"-p=$MAGUS_SLOTZ"}, refs)
	s.Require().ErrorContains(err, "$MAGUS_SLOTZ")
}

func (s *slotsRefSuite) TestRefExpandsToTheSeatsWidth() {
	dir := s.T().TempDir()
	ctx := budget.WithSlotsHeld(std.WithCurrentWorkingDirectory(testContext(), dir), 3)

	_, err := runCommand(ctx, s.writeOp("$MAGUS_SLOTS"), commandOpts{})
	s.Require().NoError(err)

	got, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	s.Require().NoError(err)
	s.Equal("3", string(got))
}

func (s *slotsRefSuite) TestRefRefusesOutsideASeat() {
	dir := s.T().TempDir()
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)

	_, err := runCommand(ctx, s.writeOp("$MAGUS_SLOTS"), commandOpts{op: "fmt"})
	s.Require().Error(err)
	s.Contains(err.Error(), `"fmt"`)
	s.Contains(err.Error(), "$MAGUS_SLOTS")
	s.Contains(err.Error(), "seat")
	s.NoFileExists(filepath.Join(dir, "out.txt"), "the op must not run with the ref unresolved")
}

func (s *slotsRefSuite) TestChildEnvLacksTheParentsGrant() {
	s.T().Setenv("MAGUS_SLOTS", "7")
	dir := s.T().TempDir()
	ctx := budget.WithSlotsHeld(std.WithCurrentWorkingDirectory(testContext(), dir), 3)

	op := spells.Op{Command: spells.Command{
		Bin:  "sh",
		Args: []string{"-c", `printf '%s' "${MAGUS_SLOTS-unset}" > env.txt`},
	}}
	_, err := runCommand(ctx, op, commandOpts{})
	s.Require().NoError(err)
	env, err := os.ReadFile(filepath.Join(dir, "env.txt"))
	s.Require().NoError(err)
	s.Equal("unset", string(env), "a nested magus must never read its parent's grant")
}

type slotsEnvSuite struct {
	suite.Suite
}

func TestSlotsEnvSuite(t *testing.T) {
	suite.Run(t, new(slotsEnvSuite))
}

func (s *slotsEnvSuite) envOp() spells.Op {
	return spells.Op{Command: spells.Command{
		Bin:      "sh",
		Args:     []string{"-c", `printf '%s %s' "${WIDTH-unset}" "${THREADS-unset}" > env.txt`},
		SlotsEnv: []string{"WIDTH", "THREADS"},
	}}
}

func (s *slotsEnvSuite) TestTraceKeepsSlotEnvSymbolic() {
	ctx := types.WithTrace(testContext())
	env, err := opEnv(ctx, s.envOp(), commandOpts{})
	s.Require().NoError(err)
	s.Equal(map[string]string{"WIDTH": "$MAGUS_SLOTS", "THREADS": "$MAGUS_SLOTS"}, env)

	_, err = opEnv(ctx, s.envOp(), commandOpts{env: map[string]string{"WIDTH": "9"}})
	s.Require().ErrorContains(err, "collides")
}

func (s *slotsEnvSuite) TestEachNameCarriesTheSeatsWidth() {
	dir := s.T().TempDir()
	ctx := budget.WithSlotsHeld(std.WithCurrentWorkingDirectory(testContext(), dir), 4)

	_, err := runCommand(ctx, s.envOp(), commandOpts{})
	s.Require().NoError(err)

	got, err := os.ReadFile(filepath.Join(dir, "env.txt"))
	s.Require().NoError(err)
	s.Equal("4 4", string(got))
}

func (s *slotsEnvSuite) TestRefusesOutsideASeat() {
	dir := s.T().TempDir()
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)

	_, err := runCommand(ctx, s.envOp(), commandOpts{op: "fmt"})
	s.Require().Error(err)
	s.Contains(err.Error(), `"fmt"`)
	s.Contains(err.Error(), "seat")
	s.NoFileExists(filepath.Join(dir, "env.txt"), "the op must not run with no width to give")
}

func (s *slotsEnvSuite) TestRefusesANameTheOpAlreadySets() {
	dir := s.T().TempDir()
	ctx := budget.WithSlotsHeld(std.WithCurrentWorkingDirectory(testContext(), dir), 2)

	_, err := runCommand(ctx, s.envOp(), commandOpts{op: "fmt", env: map[string]string{"WIDTH": "9"}})
	s.Require().Error(err)
	s.Contains(err.Error(), "WIDTH")
	s.NoFileExists(filepath.Join(dir, "env.txt"))
}

// TestRunCommandResolvesMagusRef is the integration proof that runCommand
// itself feeds spawn.SelfVars into resolveRunnerRefs: an op referencing
// $MAGUS_LEVEL in Args (the same shape magus-buzz uses for $MAGUS) receives the
// runner's own value, with no shell involved.
func TestRunCommandResolvesMagusRef(t *testing.T) {
	dir := t.TempDir()
	ctx := std.WithCurrentWorkingDirectory(testContext(), dir)

	op := spells.Op{Command: spells.Command{
		Bin:  "sh",
		Args: []string{"-c", `printf '%s' "$1" > level.txt`, "sh", "$MAGUS_LEVEL"},
	}}
	_, err := runCommand(ctx, op, commandOpts{})
	require.NoError(t, err)

	got, err := os.ReadFile(filepath.Join(dir, "level.txt"))
	require.NoError(t, err)
	// Not hardcoded to "1": this test process's own MAGUS_LEVEL is whatever
	// invoked it (0 when run directly, higher under a nested magus run; see
	// spawn.CurrentLevel), and the child is always one past that.
	want := strconv.Itoa(spawn.CurrentLevel() + 1)
	assert.Equal(t, want, string(got), "MAGUS_LEVEL is this process's level plus one for the child")
}

// TestRunCommandUnresolvedRefFailsBeforeExec proves an op referencing a $NAME
// the runner does not provide fails with a diagnosis naming the reference,
// rather than either exec'ing a literal "$NOT_A_REAL_REF" or silently dropping
// it as an empty argument.
func TestRunCommandUnresolvedRefFailsBeforeExec(t *testing.T) {
	ctx := std.WithCurrentWorkingDirectory(testContext(), t.TempDir())
	op := spells.Op{Command: spells.Command{Bin: "sh", Args: []string{"-c", "echo $1", "sh", "$NOT_A_REAL_REF"}}}

	_, err := runCommand(ctx, op, commandOpts{op: "example"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"example"`)
	assert.Contains(t, err.Error(), "$NOT_A_REAL_REF")
}

type TestScopeArgsSuite struct{ suite.Suite }

func TestTestScopeArgsSuite(t *testing.T) { suite.Run(t, new(TestScopeArgsSuite)) }

func (s *TestScopeArgsSuite) argv(forwarded ...string) []string {
	dir := s.T().TempDir()
	logFile := filepath.Join(dir, "calls.log")
	op := spells.Op{Command: spells.Command{
		Bin:         "sh",
		Args:        []string{"-c", `echo "$@" >> "$LOGFILE"`, "sh", "test"},
		DefaultArgs: []string{"./..."},
		TestScope:   []string{"./{dir}"},
	}}
	opts := commandOpts{args: forwarded, env: map[string]string{"LOGFILE": logFile}}
	_, err := runCommand(std.WithCurrentWorkingDirectory(testContext(), dir), op, opts)
	s.Require().NoError(err)
	lines := logLines(s.T(), logFile)
	s.Require().Len(lines, 1)
	return strings.Fields(lines[0])
}

func (s *TestScopeArgsSuite) TestAScopeOperandReplacesTheDefaultPackages() {
	s.Equal([]string{"test", "./calc"}, s.argv("./calc"))
}

func (s *TestScopeArgsSuite) TestAForwardedFlagStillAppendsToTheDefaults() {
	s.Equal([]string{"test", "./...", "-run", "X"}, s.argv("-run", "X"))
}

func (s *TestScopeArgsSuite) TestAScopeOperandBesideAFlagKeepsTheFlag() {
	s.Equal([]string{"test", "./calc", "-run", "X"}, s.argv("./calc", "-run", "X"))
}

// sourcedArgv runs a sourced op scoped by {file} over a tree holding a.txt
// and b.txt, and returns each invocation's argv.
func (s *TestScopeArgsSuite) sourcedArgv(forwarded ...string) [][]string {
	dir := s.T().TempDir()
	for _, name := range []string{"a.txt", "b.txt"} {
		s.Require().NoError(os.WriteFile(filepath.Join(dir, name), nil, 0o644))
	}
	logFile := filepath.Join(dir, "calls.log")
	op := logInvocationOp([]string{"*.txt"}, false)
	op.TestScope = []string{"{file}"}
	opts := commandOpts{args: forwarded, env: map[string]string{"LOGFILE": logFile}}
	_, err := runCommand(std.WithCurrentWorkingDirectory(testContext(), dir), op, opts)
	s.Require().NoError(err)
	var out [][]string
	for _, line := range logLines(s.T(), logFile) {
		out = append(out, strings.Fields(line))
	}
	return out
}

func (s *TestScopeArgsSuite) TestAScopeOperandReplacesTheSources() {
	s.Equal([][]string{{"a.txt"}}, s.sourcedArgv("a.txt"))
}

func (s *TestScopeArgsSuite) TestAForwardedFlagKeepsTheSources() {
	s.Equal([][]string{{"-v", "a.txt", "b.txt"}}, s.sourcedArgv("-v"))
}
