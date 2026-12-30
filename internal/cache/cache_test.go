package cache

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/internal/ci/annotate"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// newMutableCache opens a mutable cache at <tmp>/.magus and
// returns a fresh workspace root, the cache directory, and an open
// cache. The caller may re-open the same cdir with different options.
func newMutableCache(t *testing.T, opts ...Option) (root, cdir string, c *Cache) {
	t.Helper()
	root = t.TempDir()
	cdir = filepath.Join(t.TempDir(), ".magus")
	c, err := Open(withResolver(t.Context()), cdir, append([]Option{WithLocalWrite(true)}, opts...)...)
	require.NoError(t, err, "cache.Open")
	return root, cdir, c
}

// writeMain writes the test project's main.go with the given body.
// Centralised so a future change to the project layout updates one
// place.
func writeMain(t *testing.T, root, body string) {
	t.Helper()
	abs := filepath.Join(root, "test", "pkg", "main.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755), "mkdir")
	require.NoError(t, os.WriteFile(abs, []byte(body), 0o644), "write")
}

// makeStep returns the canonical Step used across these tests:
// project test/pkg, sources "test/pkg/*.go", rooted at the given
// workspace.
func makeStep(root string) Step {
	return Step{
		ProjectPath:   "test/pkg",
		Sources:       types.MustParseGlobs("test/pkg/*.go"),
		WorkspaceRoot: root,
	}
}

// touchOut creates an empty file at <root>/test/pkg/out.txt and
// returns its absolute path. Tests use it as the declared output.
func touchOut(t *testing.T, root string) string {
	t.Helper()
	out := filepath.Join(root, "test", "pkg", "out.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(out), 0o755))
	return out
}

// TestMissThenHit verifies that the first Run is a miss (fn called)
// and a subsequent Run with the same inputs is a hit (fn not called).
func TestMissThenHit(t *testing.T) {
	root, cdir, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)

	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	calls := 0
	fn := func(_ context.Context) error {
		calls++
		return os.WriteFile(out, []byte("built"), 0o644)
	}

	r1, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "Run(miss)")
	require.False(t, r1.Hit, "first Run must miss")
	require.Equal(t, 1, calls, "fn called once")
	require.NotEmpty(t, r1.Hash, "Hash must not be empty after a successful run")

	// Re-open in read-only mode so the second call can hit.
	c2, err := Open(withResolver(t.Context()), cdir, WithLocalWrite(false))
	require.NoError(t, err, "cache.Open(read)")
	r2, err := c2.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "Run(hit)")
	assert.True(t, r2.Hit, "second Run must hit")
	assert.Equal(t, 1, calls, "fn must not run again after hit")
	assert.Equal(t, r1.Hash, r2.Hash, "hit hash must equal miss hash")
}

// TestCacheStateIsPrivateToItsOwner pins the modes a run creates: a log
// carries whatever the build printed.
func TestCacheStateIsPrivateToItsOwner(t *testing.T) {
	root, cdir, c := newMutableCache(t)
	writeMain(t, root, "package main")
	touchOut(t, root)
	step := makeStep(root)

	r, err := c.Run(withResolver(t.Context()), step, func(context.Context) error { return nil })
	require.NoError(t, err)

	perm := func(p string) os.FileMode {
		info, err := os.Stat(p)
		require.NoError(t, err)
		return info.Mode().Perm()
	}
	log := c.logPath(step.ProjectPath, r.Hash)
	assert.Equal(t, os.FileMode(0o700), perm(cdir), "the cache dir")
	assert.Equal(t, os.FileMode(0o700), perm(filepath.Dir(log)), "the log dir")
	assert.Equal(t, os.FileMode(0o600), perm(log), "the log")
}

// TestCacheHitReplaysLogToStderrNotStdout verifies a cache hit's log replay
// goes to stderr, matching the miss path (captureRun streams a live run to
// stderr specifically so stdout stays reserved for structured output like
// `-o json`). Before the fix, the hit path wrote the replayed log straight to
// os.Stdout, so a fully-cached `-o json` run had a subprocess's log bytes
// interleaved into the JSON document.
func TestCacheHitReplaysLogToStderrNotStdout(t *testing.T) {
	root, cdir, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)

	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	const marker = "BUILD OUTPUT MARKER"
	fn := func(ctx context.Context) error {
		stdout, _ := spawn.OutputWriters(ctx)
		fmt.Fprintln(stdout, marker)
		return os.WriteFile(out, []byte("built"), 0o644)
	}

	r1, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "Run(miss)")
	require.False(t, r1.Hit, "first Run must miss")

	// Re-open read-only so the second call can hit.
	c2, err := Open(withResolver(t.Context()), cdir, WithLocalWrite(false))
	require.NoError(t, err, "cache.Open(read)")

	var stdoutOut, stderrOut string
	stdoutOut = testkit.CaptureStdout(t, func() {
		stderrOut = testkit.CaptureStderr(t, func() {
			r2, err := c2.Run(withResolver(context.Background()), step, fn)
			require.NoError(t, err, "Run(hit)")
			require.True(t, r2.Hit, "second Run must hit")
		})
	})

	assert.NotContains(t, stdoutOut, marker, "hit replay must not write to stdout")
	assert.Contains(t, stderrOut, marker, "hit replay must write to stderr, like the miss path")
}

type testCI struct {
	annotate.Nop
	out *bytes.Buffer
}

func (*testCI) Active() bool { return true }

func (ci *testCI) StartGroup(g annotate.Group) error {
	_, err := fmt.Fprintf(ci.out, "open %t %s\n", g.Collapsed, g.Title)
	return err
}

func (ci *testCI) EndGroup(id string) error {
	_, err := fmt.Fprintln(ci.out, "close", id)
	return err
}

func (ci *testCI) Annotate(a annotate.Annotation) error {
	_, err := fmt.Fprintln(ci.out, "annotation", a.Title)
	return err
}

func (*testCI) Defang(text string) string {
	return annotate.DefangWith(text, []string{"::", "##["})
}

func TestCIConcurrentTargetOutput(t *testing.T) {
	var out bytes.Buffer
	root, _, c := newMutableCache(t, WithLogger(slog.New(NewPlainHandler(&out, slog.LevelInfo))))
	c.annotator = &testCI{out: &out}
	writeMain(t, root, "package main")
	ctx := withResolver(t.Context())
	const count = 6
	ready := make(chan struct{}, count)
	release := make(chan struct{})
	done := make(chan error, count)
	for i := range count {
		go func() {
			step := makeStep(root)
			step.Target = fmt.Sprintf("test%d", i)
			step.NoCache = true
			_, err := c.Run(ctx, step, func(ctx context.Context) error {
				w, stderr := spawn.OutputWriters(ctx)
				_, _ = fmt.Fprintln(w, "::error::", step.Target)
				ready <- struct{}{}
				<-release
				_, _ = fmt.Fprint(stderr, "##[endgroup]", step.Target)
				return nil
			})
			done <- err
		}()
	}
	for range count {
		select {
		case <-ready:
		case err := <-done:
			close(release)
			t.Fatalf("target exited before producing output: %v", err)
		case <-time.After(10 * time.Second):
			close(release)
			t.Fatal("targets did not run concurrently")
		}
	}
	before := out.String()
	close(release)
	for range count {
		require.NoError(t, <-done)
	}
	assert.Equal(t, count, strings.Count(before, "[run]"))
	assert.NotContains(t, before, "error::")
	got := out.String()
	assert.Equal(t, count, strings.Count(got, "open true"))
	assert.Equal(t, count, strings.Count(got, "[pass]"))
	assert.NotContains(t, got, "::error::")
	assert.NotContains(t, got, "##[")
	for i := range count {
		name := fmt.Sprintf("test%d", i)
		assert.Contains(t, got, fmt.Sprintf("open true %[1]s test/pkg\n:error:: %[1]s\n#[endgroup]%[1]s\nclose magus-%[1]s test/pkg\n", name))
		assert.Contains(t, got, fmt.Sprintf("[pass] %s test/pkg (ran, ", name))
	}
}

func TestPlainStartNeedsVerboseOutput(t *testing.T) {
	var out bytes.Buffer
	h := NewPlainHandler(&out, slog.LevelInfo)
	root, _, c := newMutableCache(t, WithLogger(slog.New(h)), WithCollapse(true))
	c.annotator = annotate.Nop{}
	writeMain(t, root, "package main")
	step := makeStep(root)
	step.Target = "build"
	step.NoCache = true
	ctx := withResolver(t.Context())
	_, err := c.Run(ctx, step, logs(nil))
	require.NoError(t, err)
	assert.NotContains(t, out.String(), "[run]")

	out.Reset()
	h.setLevel(slog.LevelDebug)
	_, err = c.Run(ctx, step, logs(nil))
	require.NoError(t, err)
	assert.Contains(t, out.String(), "[run] build test/pkg")
	assert.NotContains(t, out.String(), "OUTPUT MARKER")
}

func TestCIResultOutput(t *testing.T) {
	var out bytes.Buffer
	root, _, c := newMutableCache(t, WithLogger(slog.New(NewPlainHandler(&out, slog.LevelInfo))), WithCollapse(true))
	c.annotator = &testCI{out: &out}
	writeMain(t, root, "package main")
	ctx := withResolver(t.Context())
	step := makeStep(root)
	step.Target = "build"
	_, err := c.Run(ctx, step, logs(nil))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(out.String(), "OUTPUT MARKER"))
	assert.NotContains(t, out.String(), "loud", "the process logger already displayed this record")

	out.Reset()
	result, err := c.Run(ctx, step, logs(nil))
	require.NoError(t, err)
	require.True(t, result.Hit)
	assert.Contains(t, out.String(), "[pass] build test/pkg (cached, ")
	assert.NotContains(t, out.String(), "OUTPUT MARKER")
	assert.NotContains(t, out.String(), "[run]")
	assert.NotContains(t, out.String(), "open true")

	out.Reset()
	step.NoCache = true
	_, err = c.Run(ctx, step, func(context.Context) error { return nil })
	require.NoError(t, err)
	assert.Contains(t, out.String(), "[pass] build test/pkg (ran, ")
	assert.NotContains(t, out.String(), "open true")

	out.Reset()
	_, err = c.Run(ctx, step, logs(errors.New("boom")))
	require.Error(t, err)
	assert.Equal(t, 1, strings.Count(out.String(), "OUTPUT MARKER"))
	assert.NotContains(t, out.String(), "open true")
	assert.NotContains(t, out.String(), "close magus-")
	assert.Contains(t, out.String(), "annotation magus: build test/pkg")
}

type logReplaySuite struct {
	suite.Suite
	root, cdir string
	step       Step
}

func TestLogReplay(t *testing.T) { suite.Run(t, new(logReplaySuite)) }

func (s *logReplaySuite) SetupTest() {
	s.root, s.cdir = s.T().TempDir(), filepath.Join(s.T().TempDir(), ".magus")
	writeMain(s.T(), s.root, "package main")
	s.step = makeStep(s.root)
}

// logs is a target body that prints a line and logs one record at debug
// and one at info, then returns err.
func logs(err error) func(context.Context) error {
	return func(ctx context.Context) error {
		stdout, _ := spawn.OutputWriters(ctx)
		_, _ = fmt.Fprintln(stdout, "OUTPUT MARKER")
		for _, r := range []slog.Record{
			slog.NewRecord(time.Now(), slog.LevelDebug, "quiet", 0),
			slog.NewRecord(time.Now(), slog.LevelInfo, "loud", 0),
		} {
			if _, logErr := LogToStep(ctx, r); logErr != nil {
				return logErr
			}
		}
		return err
	}
}

// hit runs the step once to store it, then again at level, and returns
// what the hit printed on stderr.
func (s *logReplaySuite) hit(level slog.Level) string {
	c, err := Open(withResolver(s.T().Context()), s.cdir, WithLocalWrite(true), WithLog("text", slog.LevelInfo))
	s.Require().NoError(err)
	_ = testkit.CaptureStderr(s.T(), func() {
		_, err = c.Run(withResolver(s.T().Context()), s.step, logs(nil))
	})
	s.Require().NoError(err)

	c, err = Open(withResolver(s.T().Context()), s.cdir, WithLocalWrite(false), WithLog("text", level))
	s.Require().NoError(err)
	var r Result
	out := testkit.CaptureStderr(s.T(), func() {
		r, err = c.Run(withResolver(s.T().Context()), s.step, logs(nil))
	})
	s.Require().NoError(err)
	s.Require().True(r.Hit)
	return out
}

func (s *logReplaySuite) TestAHitHidesARecordBelowTheConsolesLevel() {
	out := s.hit(slog.LevelInfo)

	s.Contains(out, "OUTPUT MARKER\n")
	s.Contains(out, "level=INFO msg=loud\n")
	s.NotContains(out, "msg=quiet")
}

func (s *logReplaySuite) TestAHitAtDebugShowsEveryRecord() {
	out := s.hit(slog.LevelDebug)

	s.Contains(out, "OUTPUT MARKER\nlevel=DEBUG msg=quiet\nlevel=INFO msg=loud\n")
}

func (s *logReplaySuite) TestAFailureDumpHidesARecordBelowTheConsolesLevel() {
	c, err := Open(withResolver(s.T().Context()), s.cdir, WithLocalWrite(true), WithLog("text", slog.LevelInfo), WithCollapse(true))
	s.Require().NoError(err)

	out := testkit.CaptureStderr(s.T(), func() {
		_, err = c.Run(withResolver(s.T().Context()), s.step, logs(errors.New("boom")))
	})

	s.Require().Error(err)
	s.Contains(out, "OUTPUT MARKER\n")
	s.Contains(out, "level=INFO msg=loud\n")
	s.NotContains(out, "msg=quiet")
}

func (s *logReplaySuite) TestARecordOffItsLinesShowsTheLogWholeWithAnError() {
	data := []byte("out\nlevel=DEBUG msg=quiet\n")

	shown, err := logAtLevel(data, []logSpan{{Offset: 4, Length: 5, Level: slog.LevelDebug}}, slog.LevelInfo)

	s.Require().ErrorIs(err, errLogRecordsMismatch)
	s.Equal(data, shown)
}

func (s *logReplaySuite) TestARecordAtTheLevelStays() {
	data := []byte("out\nlevel=WARN msg=loud\n")

	shown, err := logAtLevel(data, []logSpan{{Offset: 4, Length: 20, Level: slog.LevelWarn}}, slog.LevelInfo)

	s.Require().NoError(err)
	s.Equal(data, shown)
}

// TestRunSnapshotFailureReportsLikeRunErr verifies that a snapshot failure
// after a successful fn is reported the same way an fn failure is: OnResult
// fires with the error, the Error stat is incremented, and
// recordOutput runs (result.Ref is set). Before the fix, this path returned
// bare, so observers and the journal never saw the step finish.
func TestRunSnapshotFailureReportsLikeRunErr(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)

	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	// A required output that fn never produces forces snapshot to fail
	// deterministically, after fn itself has already succeeded.
	step.RequiredOutputs = types.MustParseGlobs("other/project/missing.txt")

	fn := func(_ context.Context) error {
		return os.WriteFile(out, []byte("built"), 0o644)
	}

	var onResultErr error
	var onResultCalled bool
	opts := []RunOption{
		OnResult(func(_ *Step, _ *Result, err error) {
			onResultCalled = true
			onResultErr = err
		}),
	}

	r, err := c.Run(withResolver(context.Background()), step, fn, opts...)
	require.Error(t, err, "snapshot failure must surface as Run's error")

	assert.True(t, onResultCalled, "OnResult must fire on a snapshot failure")
	assert.Error(t, onResultErr, "OnResult must receive the snapshot error")
	assert.Equal(t, 1, c.Stats().Error, "the Error stat must count a snapshot failure")
	assert.NotEmpty(t, r.Ref, "recordOutput must still run so the failure is queryable by ref")
}

// A cancelled step whose fn succeeded still ends for observers: OnResult
// fires with the cancellation and the output is recorded under a ref.
func TestRunCancelledAfterSuccessReportsEnd(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	step := makeStep(root)

	ctx, cancel := context.WithCancel(withResolver(context.Background()))
	defer cancel()
	fn := func(_ context.Context) error {
		cancel()
		return nil
	}

	var onResultErr error
	var onResultCalled bool
	r, err := c.Run(ctx, step, fn, OnResult(func(_ *Step, _ *Result, err error) {
		onResultCalled = true
		onResultErr = err
	}))

	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, onResultCalled, "OnResult must fire when the context was cancelled")
	assert.ErrorIs(t, onResultErr, context.Canceled)
	assert.NotEmpty(t, r.Ref, "the cancelled step's output must be recorded")
}

// TestNoCacheAlwaysRuns verifies that a Step with NoCache=true never replays:
// fn runs on every Run with identical inputs (no snapshot, no hit), so a
// long-running target re-executes instead of replaying a cached completion.
func TestNoCacheAlwaysRuns(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)

	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	step.NoCache = true

	calls := 0
	fn := func(_ context.Context) error {
		calls++
		return os.WriteFile(out, []byte("built"), 0o644)
	}

	r1, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "first Run")
	require.False(t, r1.Hit, "first Run want miss")
	r2, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "second Run")
	require.False(t, r2.Hit, "second Run want miss (NoCache must never replay)")
	assert.Equal(t, 2, calls, "NoCache must run every time")
}

// TestSkipReplayForcesRerunButStillSnapshots verifies the magus run --no-cache
// contract: a Step with SkipReplay=true never replays a hit (fn runs every
// time), but (unlike NoCache) it still snapshots on success, so a later
// ordinary run (SkipReplay=false) hits the refreshed entry instead of missing
// or replaying something stale.
func TestSkipReplayForcesRerunButStillSnapshots(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)

	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	step.SkipReplay = true

	calls := 0
	fn := func(_ context.Context) error {
		calls++
		return os.WriteFile(out, []byte("built"), 0o644)
	}

	r1, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "first Run")
	require.False(t, r1.Hit, "first Run want miss")
	require.NotEmpty(t, r1.Hash, "SkipReplay must still snapshot: expected a hash")

	r2, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "second Run (still --no-cache)")
	require.False(t, r2.Hit, "second Run want miss (SkipReplay must never replay)")
	assert.Equal(t, 2, calls, "SkipReplay must run every time")

	// Drop SkipReplay: an ordinary run must now hit the entry SkipReplay refreshed.
	step.SkipReplay = false
	r3, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "third Run (ordinary)")
	assert.True(t, r3.Hit, "ordinary run must hit the entry a --no-cache run refreshed")
	assert.Equal(t, 2, calls, "hit must not call fn again")
}

// TestModeAutoWritesOnMiss verifies that the default ModeAuto writes
// a manifest on miss so the next run can hit.
func TestModeAutoWritesOnMiss(t *testing.T) {
	root := t.TempDir()
	cdir := filepath.Join(t.TempDir(), ".magus")
	c, err := Open(withResolver(t.Context()), cdir)
	require.NoError(t, err, "cache.Open")
	writeMain(t, root, "package main")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	calls := 0
	fn := func(_ context.Context) error { calls++; return os.WriteFile(out, []byte("built"), 0o644) }

	r1, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "Run(miss)")
	require.False(t, r1.Hit, "first Run must miss")

	// Re-open (same dir, same default mode) — must hit.
	c2, err := Open(withResolver(t.Context()), cdir)
	require.NoError(t, err, "cache.Open(auto, second)")
	r2, err := c2.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "Run(hit)")
	assert.True(t, r2.Hit, "ModeAuto must hit on second run")
	assert.Equal(t, 1, calls, "fn called once")
}

// TestModeAutoReplaysOnHit verifies that ModeAuto does not call fn
// when the cache already has a valid manifest for the step.
func TestModeAutoReplaysOnHit(t *testing.T) {
	root, cdir, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	fn := func(_ context.Context) error { return os.WriteFile(out, []byte("built"), 0o644) }

	_, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "prime")

	// Re-open (default mutable) — must hit without calling fn.
	c2, err := Open(withResolver(t.Context()), cdir)
	require.NoError(t, err, "cache.Open")
	calls := 0
	r, err := c2.Run(withResolver(context.Background()), step, func(_ context.Context) error { calls++; return fn(withResolver(context.Background())) })
	require.NoError(t, err, "Run")
	assert.True(t, r.Hit, "must replay on hit")
	assert.Equal(t, 0, calls, "fn must not run on hit")
}

// TestImmutableDoesNotWriteOnMiss verifies that a read-only cache never writes
// a manifest — a subsequent run still misses.
func TestImmutableDoesNotWriteOnMiss(t *testing.T) {
	root := t.TempDir()
	cdir := filepath.Join(t.TempDir(), ".magus")
	writeMain(t, root, "package main")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	fn := func(_ context.Context) error { return os.WriteFile(out, []byte("built"), 0o644) }

	c, err := Open(withResolver(t.Context()), cdir, WithLocalWrite(false))
	require.NoError(t, err, "cache.Open(immutable)")
	r, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "first Run")
	require.False(t, r.Hit, "first Run want miss")

	// Re-open mutable — must still miss (nothing was written).
	c2, err := Open(withResolver(t.Context()), cdir)
	require.NoError(t, err, "cache.Open")
	r, err = c2.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err, "second Run after immutable miss")
	assert.False(t, r.Hit, "second Run after immutable miss want miss")
}

// TestHashChangesOnSourceEdit verifies that editing a source file
// changes the hash.
func TestHashChangesOnSourceEdit(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main // v1")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	fn := func(_ context.Context) error { return os.WriteFile(out, []byte("out"), 0o644) }

	r1, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err)
	writeMain(t, root, "package main // v2")
	r2, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err)
	assert.NotEqual(t, r1.Hash, r2.Hash, "hash must change after source edit")
}

// TestActionDiscriminant verifies that two steps differing only in
// Action produce different hashes.
func TestActionDiscriminant(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)

	base := makeStep(root)
	base.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	fn := func(_ context.Context) error { return os.WriteFile(out, []byte("out"), 0o644) }

	build := base
	build.Target = "build"
	rBuild, err := c.Run(withResolver(context.Background()), build, fn)
	require.NoError(t, err)
	test := base
	test.Target = "test"
	rTest, err := c.Run(withResolver(context.Background()), test, fn)
	require.NoError(t, err)
	assert.NotEqual(t, rBuild.Hash, rTest.Hash, "different Target must yield different hash")
}

// TestClean verifies that Clean removes manifests, making a
// subsequent Run a miss.
func TestClean(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	fn := func(_ context.Context) error { return os.WriteFile(out, []byte("out"), 0o644) }

	_, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err)
	require.NoError(t, c.Delete(withResolver(context.Background()), "test/pkg"), "Clean")

	calls := 0
	wrapped := func(_ context.Context) error { calls++; return fn(withResolver(context.Background())) }
	r, err := c.Run(withResolver(context.Background()), step, wrapped)
	require.NoError(t, err)
	assert.False(t, r.Hit, "Run after Clean must miss")
	assert.Equal(t, 1, calls, "fn called once after Clean")
}

// TestStats verifies that the per-cache miss counter is bumped after
// a write-mode miss.
func TestStats(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	r, err := c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		return os.WriteFile(out, []byte("out"), 0o644)
	})
	require.NoError(t, err)
	want := Stats{Hit: 0, Miss: 1, Error: 0, Files: r.Files}
	assert.Equal(t, want, c.Stats())
}

type RunCountsSuite struct {
	suite.Suite
	c    *Cache
	step Step
	out  string
}

func TestRunCountsSuite(t *testing.T) { suite.Run(t, new(RunCountsSuite)) }

func (s *RunCountsSuite) SetupTest() {
	root, _, c := newMutableCache(s.T())
	writeMain(s.T(), root, "package main")
	s.c, s.out, s.step = c, touchOut(s.T(), root), makeStep(root)
	s.step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
}

func (s *RunCountsSuite) run() Result {
	r, err := s.c.Run(withResolver(context.Background()), s.step, func(_ context.Context) error {
		return os.WriteFile(s.out, []byte("out"), 0o644)
	})
	s.Require().NoError(err)
	return r
}

func (s *RunCountsSuite) TestRunRecordsItsInputFileCount() {
	r := s.run()
	s.Positive(r.Files, "the step hashes main.go")
	s.Equal(r.Files, s.c.Stats().Files)
}

func (s *RunCountsSuite) TestStatsSumsInputFilesOverAHitToo() {
	miss := s.run()
	hit := s.run()
	s.Require().True(hit.Hit)
	s.Equal(miss.Files, hit.Files)
	s.Equal(miss.Files+hit.Files, s.c.Stats().Files)
}

func (s *RunCountsSuite) TestStatsSlotsIsZeroWithoutAGrant() {
	s.run()
	s.Zero(s.c.Stats().Slots, "a bare Run took no grant, so none is reported")
}

// TestCacheSizeCapAccepted exercises MAGUS_CACHE_SIZE parsing: any
// recognised value (or unrecognised, which falls back to "no cap")
// must let Open succeed.
func TestCacheSizeCapAccepted(t *testing.T) {
	for _, env := range []string{"", "0", "1000", "500KB", "2MB", "1GB", "bad"} {
		t.Run(env, func(t *testing.T) {
			t.Setenv("MAGUS_CACHE_SIZE", env)
			_, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".cap"))
			require.NoErrorf(t, err, "Open with MAGUS_CACHE_SIZE=%q", env)
		})
	}
}

// TestPanicInFnDoesNotDeadlock guards the captureRun fix: if fn
// panics (e.g. a buggy build function), the cache must clean up its
// pipe readers and unwind without deadlocking. Without the
// defer-based cleanup, this test would hang.
func TestPanicInFnDoesNotDeadlock(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	// The panic from fn must propagate out of Run rather than deadlock.
	assert.Panics(t, func() {
		_, _ = c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
			panic(errors.New("boom"))
		})
	}, "expected panic to propagate from fn")
}

// TestExportImportRoundTrip verifies that a cache snapshot exported to a
// gzip-tar and imported into a fresh cache directory produces hits on the
// same step.
func TestExportImportRoundTrip(t *testing.T) {
	root, _, src := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	// Populate the source cache.
	_, err := src.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		return os.WriteFile(out, []byte("built"), 0o644)
	})
	require.NoError(t, err, "populate")

	// Export the source cache to an in-memory buffer.
	var rawBuf bytes.Buffer
	require.NoError(t, src.Export(withResolver(context.Background()), &rawBuf), "Export")

	// Import into a new cache directory (immutable so we test read-after-import).
	dstDir := filepath.Join(t.TempDir(), ".magus-dst")
	dst, err := Open(withResolver(t.Context()), dstDir, WithLocalWrite(false))
	require.NoError(t, err, "Open dst")
	require.NoError(t, dst.Import(withResolver(context.Background()), &rawBuf), "Import")

	// Verify that the step hits in the destination cache.
	calls := 0
	r, err := dst.Run(withResolver(context.Background()), step, func(_ context.Context) error { calls++; return nil })
	require.NoError(t, err, "Run after import")
	assert.True(t, r.Hit, "Run after Import must hit")
	assert.Equal(t, 0, calls, "fn must not run after Import hit")
}

// TestOnResult verifies that the OnResult callback fires exactly once
// after every Cache.Run regardless of whether the result is a hit, miss,
// or error, and that the Step and Result passed to it are consistent.
func TestOnResult(t *testing.T) {
	t.Parallel()
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	type call struct {
		projectPath string
		hit         bool
		err         error
	}
	var calls []call
	onResult := OnResult(func(s *Step, r *Result, err error) {
		calls = append(calls, call{s.ProjectPath, r.Hit, err})
	})

	// Miss: fn runs and writes out.txt.
	_, err := c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		return os.WriteFile(out, []byte("ok"), 0o644)
	}, onResult)
	require.NoError(t, err, "Run(miss)")
	require.Len(t, calls, 1, "after miss")
	assert.Equal(t, call{"test/pkg", false, nil}, calls[0], "after miss")

	// Hit: same step, fn must not run.
	_, err = c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		t.Error("fn must not run on hit")
		return nil
	}, onResult)
	require.NoError(t, err, "Run(hit)")
	require.Len(t, calls, 2, "after hit")
	assert.Equal(t, call{"test/pkg", true, nil}, calls[1], "after hit")

	// Error: fn fails; OnResult fires with the error.
	errStep := Step{
		ProjectPath:   "test/pkg/err",
		Sources:       types.MustParseGlobs("test/pkg/*.go"),
		WorkspaceRoot: root,
	}
	wantErr := errors.New("build failed")
	_, err = c.Run(withResolver(context.Background()), errStep, func(_ context.Context) error {
		return wantErr
	}, onResult)
	require.Error(t, err, "Run(error): expected error")
	require.Len(t, calls, 3, "after error")
	assert.False(t, calls[2].hit, "error result must not be a hit")
	assert.Error(t, calls[2].err, "OnResult must fire with the error")
}

// TestOnResultMultiple verifies that multiple OnResult callbacks accumulate and
// all fire, rather than the last registration clobbering the earlier ones. This
// guards the coexistence of independent result observers (report, telemetry,
// diagnostic capture), which each register their own OnResult on the same run.
func TestOnResultMultiple(t *testing.T) {
	t.Parallel()
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	var first, second int
	_, err := c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		return os.WriteFile(out, []byte("ok"), 0o644)
	},
		OnResult(func(*Step, *Result, error) { first++ }),
		OnResult(func(*Step, *Result, error) { second++ }),
	)
	require.NoError(t, err, "Run")
	assert.Equal(t, 1, first, "first OnResult must fire")
	assert.Equal(t, 1, second, "second OnResult must fire (not clobbered by the first)")
}

// casArchive builds a gzip-tar carrying one CAS member stored under name. mod
// matters when the blob already exists on disk: an older member is skipped by
// the mtime guard before any content check runs.
func casArchive(t *testing.T, name string, content []byte, mod time.Time) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     fmt.Sprintf("cas/%s/%s", name[:2], name),
		Size:     int64(len(content)),
		Mode:     0o644,
		ModTime:  mod,
	}))
	_, err := tw.Write(content)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return &buf
}

// TestImportRejectsPoisonedBlob verifies Cache.Import refuses a CAS blob whose
// content does not hash to the name it is stored under. Without this an archive
// could seat bytes that never hash to their content-address, and replay (which
// never re-hashes on read) would serve them as a legitimate output.
func TestImportRejectsPoisonedBlob(t *testing.T) {
	good := []byte("authentic blob bytes")
	sum := sha256.Sum256(good)
	name := hex.EncodeToString(sum[:])

	// Positive control: the same archive shape with matching content imports
	// cleanly, so the rejection below is due to the content/name mismatch alone,
	// not a malformed archive or misplaced entry.
	cGood, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"), WithLocalWrite(false))
	require.NoError(t, err)
	require.NoError(t, cGood.Import(withResolver(context.Background()), casArchive(t, name, good, time.Time{})), "control: well-formed blob must import")
	require.FileExists(t, cGood.blobPath(name), "control: blob must be present after a valid import")

	// Poison: the same (matching) name, tampered content.
	cBad, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"), WithLocalWrite(false))
	require.NoError(t, err)
	err = cBad.Import(withResolver(context.Background()), casArchive(t, name, []byte("tampered bytes"), time.Time{}))
	require.Error(t, err, "Import must reject a blob whose content does not match its name")
	assert.NoFileExists(t, cBad.blobPath(name), "a mismatched blob must not remain in the store")
}

// TestImportRejectedBlobKeepsTheStoredOne mirrors publish_test.go's
// TestImportWithCorruptBlobKeepsTheStoredOne for the archive path: a CAS blob is
// shared by every manifest whose output has those bytes, so a rejected archive
// member naming an existing blob must leave the stored bytes untouched. Writing
// at the final path is how one corrupt archive destroyed a valid blob other
// manifests still replayed from.
func TestImportRejectedBlobKeepsTheStoredOne(t *testing.T) {
	good := []byte("authentic blob bytes")
	sum := sha256.Sum256(good)
	name := hex.EncodeToString(sum[:])

	c, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"), WithLocalWrite(false))
	require.NoError(t, err)
	require.NoError(t, c.Import(withResolver(context.Background()), casArchive(t, name, good, time.Time{})), "seed: a valid blob must import")

	err = c.Import(withResolver(context.Background()), casArchive(t, name, []byte("tampered bytes"), time.Now().Add(time.Hour)))
	require.Error(t, err, "Import must reject the mismatched blob")

	after, err := os.ReadFile(c.blobPath(name))
	require.NoError(t, err, "the valid blob must survive a rejected import")
	assert.Equal(t, good, after, "a rejected import must not overwrite a valid CAS blob")

	var leftovers []string
	_ = filepath.WalkDir(filepath.Join(c.dir, "cas"), func(p string, d os.DirEntry, werr error) error {
		if werr == nil && !d.IsDir() && strings.Contains(d.Name(), ".tmp") {
			leftovers = append(leftovers, p)
		}
		return nil
	})
	assert.Empty(t, leftovers, "a rejected import must not leave staged bytes behind")
}

// TestImportSkipsEntriesOlderThanDisk pins the mtime skip: an archive entry
// older than the file on disk is skipped, a newer one overwrites.
func TestImportSkipsEntriesOlderThanDisk(t *testing.T) {
	entryArchive := func(mod time.Time, content []byte) *bytes.Buffer {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     "manifests/test/entry",
			Size:     int64(len(content)),
			Mode:     0o644,
			ModTime:  mod,
		}))
		_, err := tw.Write(content)
		require.NoError(t, err)
		require.NoError(t, tw.Close())
		require.NoError(t, gz.Close())
		return &buf
	}

	c, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"), WithLocalWrite(false))
	require.NoError(t, err)
	dest := filepath.Join(c.dir, "manifests", "test", "entry")
	require.NoError(t, os.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, os.WriteFile(dest, []byte("on disk"), 0o644))
	now := time.Now()
	require.NoError(t, os.Chtimes(dest, now, now))

	require.NoError(t, c.Import(withResolver(context.Background()), entryArchive(now.Add(-time.Hour), []byte("older"))))
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, "on disk", string(got), "an entry older than the file on disk must be skipped")

	require.NoError(t, c.Import(withResolver(context.Background()), entryArchive(now.Add(time.Hour), []byte("newer"))))
	got, err = os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, "newer", string(got), "an entry newer than the file on disk must overwrite it")
}

// TestExportImportUnsafePath verifies that Import rejects tar entries
// that would escape the cache directory via path traversal.
func TestExportImportUnsafePath(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(withResolver(t.Context()), filepath.Join(dir, ".magus"), WithLocalWrite(false))
	require.NoError(t, err)

	// Craft a malicious tar with a path traversal entry.
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     "../../../etc/evil",
		Size:     4,
	})
	_, _ = tw.Write([]byte("evil"))
	_ = tw.Close()
	_ = gz.Close()

	assert.Error(t, c.Import(withResolver(context.Background()), &buf), "Import with path traversal must return error")
}

// collapseCache builds a Cache in collapse-on-success mode at default verbosity.
func collapseCache(t *testing.T) *Cache {
	t.Helper()
	return &Cache{dir: t.TempDir(), log: slog.Default(), logLevel: slog.LevelInfo, collapse: true}
}

// TestCaptureRunCollapseSuppressesOutputOnSuccess verifies a passing project's
// subprocess output is withheld rather than streamed to stderr.
func TestCaptureRunCollapseSuppressesOutputOnSuccess(t *testing.T) {
	c := collapseCache(t)
	lp := c.logPath("svc/api", "deadbeef")

	out := testkit.CaptureStderr(t, func() {
		_, _, err := c.captureRun(withResolver(context.Background()), lp, "svc/api", "test", func(ctx context.Context) error {
			stdout, _ := spawn.OutputWriters(ctx)
			fmt.Fprintln(stdout, "compiling lots of noisy output...")
			return nil
		})
		require.NoError(t, err)
	})

	assert.Empty(t, out, "collapse mode should withhold subprocess output on success")
}

// TestCaptureRunCollapseShowsFailureExcerpt verifies that on failure collapse
// displays a bounded diagnostic excerpt on stderr, while retaining the full log.
func TestCaptureRunCollapseShowsFailureExcerpt(t *testing.T) {
	c := collapseCache(t)
	lp := c.logPath("svc/api", "cafef00d")
	want := errors.New("boom")

	stderrOut := testkit.CaptureStderr(t, func() {
		_, _, err := c.captureRun(withResolver(context.Background()), lp, "svc/api", "test", func(ctx context.Context) error {
			stdout, _ := spawn.OutputWriters(ctx)
			fmt.Fprintln(stdout, "lint: undefined symbol foo")
			return want
		})
		require.ErrorIs(t, err, want)
	})

	// Header and concise diagnostic are both on the human-facing stderr stream.
	assert.Contains(t, stderrOut, "-- svc/api (failed) --")
	assert.Contains(t, stderrOut, "lint: undefined symbol foo")
	// The failure log is retained (Run persists it to the output store under a ref
	// so `magus query ref...` can replay a failing target's exact output).
	data, statErr := os.ReadFile(lp)
	require.NoError(t, statErr, "collapse failure log should be retained after replay")
	assert.Contains(t, string(data), "lint: undefined symbol foo")
}

// captureLog points the process logger at the pretty display for the duration of fn and
// returns what it rendered.
func captureLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(prettyHandler(&buf, slog.LevelInfo)))
	defer slog.SetDefault(prev)

	fn()
	return buf.String()
}

// silentCache builds a Cache in silent mode with a log dir under t.TempDir.
func silentCache(t *testing.T) *Cache {
	t.Helper()
	c := &Cache{dir: t.TempDir(), log: slog.Default(), logLevel: slog.LevelError, silent: true}
	return c
}

func TestCaptureRunSilentBubblesNotices(t *testing.T) {
	c := silentCache(t)
	var buf bytes.Buffer
	c.log = slog.New(prettyHandler(&buf, slog.LevelError))
	lp := c.logPath("svc/api", "deadbeef")

	out := testkit.CaptureStderr(t, func() {
		_, _, err := c.captureRun(withResolver(context.Background()), lp, "svc/api", "test", func(ctx context.Context) error {
			stdout, _ := spawn.OutputWriters(ctx)
			fmt.Fprintln(stdout, "compiling...")
			fmt.Fprintln(stdout, "magus:notice: deployed api v1.2.3")
			return nil
		})
		require.NoError(t, err)
	})

	assert.Empty(t, out, "a notice is a record, not a raw stderr line")
	assert.Equal(t, "notice: svc/api: deployed api v1.2.3\n", buf.String())
	// Successful-run log is retained (replayable).
	_, statErr := os.Stat(lp)
	require.NoError(t, statErr)
}

func TestCaptureRunSilentBoundsFailureAndKeepsLog(t *testing.T) {
	c := silentCache(t)
	lp := c.logPath("svc/api", "cafef00d")
	want := errors.New("boom")

	out := testkit.CaptureStderr(t, func() {
		_, _, err := c.captureRun(withResolver(context.Background()), lp, "svc/api", "test", func(ctx context.Context) error {
			stdout, _ := spawn.OutputWriters(ctx)
			for i := 0; i < maxFailTailLines+10; i++ {
				fmt.Fprintf(stdout, "line %d\n", i)
			}
			return want
		})
		require.ErrorIs(t, err, want)
	})

	assert.Contains(t, out, "-- svc/api (failed) --")
	// Bounded AND diagnostic-focused: a plain tail of a test log is mostly
	// successful lines, so silent mode runs the same excerpt filter the default
	// display uses. The full-log path keeps everything it drops reachable.
	assert.Contains(t, out, "showing likely diagnostics; full log: "+lp)
	assert.Contains(t, out, fmt.Sprintf("line %d", maxFailTailLines+9)) // last line present
	assert.NotContains(t, out, "line 0\n")                              // earliest line trimmed
	// Failure log is retained in silent mode so the printed path resolves.
	_, statErr := os.Stat(lp)
	require.NoError(t, statErr)
}

// In quiet-but-not-silent mode the failure output is fully dumped to stderr; the
// log is now retained (not removed) so Run can persist it under a target-output ref.
func TestCaptureRunQuietRetainsFailureLog(t *testing.T) {
	c := &Cache{dir: t.TempDir(), log: slog.Default(), logLevel: slog.LevelError}
	lp := c.logPath("svc/api", "0badf00d")
	want := errors.New("boom")

	_ = testkit.CaptureStderr(t, func() {
		_, _, err := c.captureRun(withResolver(context.Background()), lp, "svc/api", "test", func(ctx context.Context) error {
			stdout, _ := spawn.OutputWriters(ctx)
			fmt.Fprintln(stdout, "line 0")
			return want
		})
		require.ErrorIs(t, err, want)
	})

	data, statErr := os.ReadFile(lp)
	require.NoError(t, statErr, "quiet-mode failure log should be retained for the output store")
	assert.Contains(t, string(data), "line 0")
}

func TestCaptureRunSilentPassNoNoticeIsSilent(t *testing.T) {
	c := silentCache(t)
	lp := c.logPath("svc/api", "feedface")

	out := testkit.CaptureStderr(t, func() {
		_, _, err := c.captureRun(withResolver(context.Background()), lp, "svc/api", "test", func(ctx context.Context) error {
			stdout, _ := spawn.OutputWriters(ctx)
			fmt.Fprintln(stdout, "all good, nothing to report")
			return nil
		})
		require.NoError(t, err)
	})

	assert.Empty(t, out, "a passing run with no notice lines should print nothing")
}

// atomicStoreMax stores v into dst iff it is greater than the current value.
func atomicStoreMax(dst *atomic.Int32, v int32) {
	for {
		cur := dst.Load()
		if v <= cur || dst.CompareAndSwap(cur, v) {
			return
		}
	}
}

// saturationTimeout bounds the rendezvous below. Reached only when the limiter refuses
// the concurrency the test is asserting, so it is a failure path and its cost is paid
// only by a run that was going to fail anyway.
const saturationTimeout = time.Second

// hintCache opens a mutable cache whose one source file holds body.
func hintCache(t *testing.T, body string) (Step, *Cache) {
	t.Helper()
	root, _, c := newMutableCache(t)
	writeMain(t, root, body)
	return makeStep(root), c
}

// TestRunHintsUnchangedFailureOnce covers the whole contract of the unchanged-inputs
// warning: silent on the run that fails, spoken on the next run with the same key,
// silent again after that, and never in place of executing the step. A failure is not a
// replayable cache result, so every one of these runs calls fn.
func TestRunHintsUnchangedFailureOnce(t *testing.T) {
	step, c := hintCache(t, "package main // hint once")
	boom := errors.New("linker segfaulted")
	calls := 0
	fn := func(_ context.Context) error {
		calls++
		return boom
	}

	first := captureLog(t, func() {
		_, err := c.Run(withResolver(context.Background()), step, fn)
		require.ErrorIs(t, err, boom)
	})
	assert.NotContains(t, first, "inputs unchanged", "nothing was recorded yet to point at")

	var second Result
	out := captureLog(t, func() {
		var err error
		second, err = c.Run(withResolver(context.Background()), step, fn)
		require.ErrorIs(t, err, boom)
	})
	assert.Contains(t, out, "hint: inputs unchanged since out")
	assert.Contains(t, out, boom.Error(), "the line names why the recorded run failed")
	assert.Contains(t, out, "magus query output out", "the line names how to read it")
	assert.Equal(t, 2, calls, "the hint advises; it never replaces the run")
	// The id the report layer projects into the result record's `hint` field, so a
	// consumer counts uptake by id rather than by matching the wording above.
	assert.Equal(t, HintUnchangedFailure, second.HintID)

	var thirdRes Result
	third := captureLog(t, func() {
		var err error
		thirdRes, err = c.Run(withResolver(context.Background()), step, fn)
		require.ErrorIs(t, err, boom)
	})
	assert.NotContains(t, third, "inputs unchanged", "once per key, not once per run")
	assert.Empty(t, thirdRes.HintID, "no line printed, so no id to count")
	assert.Equal(t, 3, calls)
}

// A step whose recorded failure only restates a dependency's gets no unchanged-inputs
// line: the dependency's own key speaks for that failure, and a cascade of composites
// would otherwise print one line per step for one cause.
func TestRunHintsUnchangedFailureOnlyForItsOwnFailure(t *testing.T) {
	const root = "[MGS4007] .:types-generate modified its declared sources a.md\n  see: https://example/MGS4007/"
	for name, tc := range map[string]struct {
		err  string
		hint bool
	}{
		"its own coded failure":           {root, true},
		"a restated dependency failure":   {"ctx.needs: types-generate: " + root, false},
		"a restatement two hops down":     {"ctx.needs: job-generate: ctx.needs: types-generate: " + root, false},
		"its own failure beside a needed": {"ctx.needs: types-generate: " + root + "\nmockery exited 1", true},
	} {
		t.Run(name, func(t *testing.T) {
			step, c := hintCache(t, "package main // "+name)
			boom := errors.New(tc.err)
			fn := func(context.Context) error { return boom }
			_, err := c.Run(withResolver(context.Background()), step, fn)
			require.ErrorIs(t, err, boom)

			var res Result
			out := captureLog(t, func() {
				res, err = c.Run(withResolver(context.Background()), step, fn)
				require.ErrorIs(t, err, boom)
			})
			if tc.hint {
				assert.Contains(t, out, "inputs unchanged since")
				assert.Equal(t, HintUnchangedFailure, res.HintID)
				return
			}
			assert.NotContains(t, out, "inputs unchanged")
			assert.Empty(t, res.HintID)
		})
	}
}

// TestRunEnvironmentalFailureRerunsToAPass pins that a failure never becomes the key's
// verdict. The step fails once for a reason outside its inputs (a tool lock held by a
// parallel process), then passes with the key unchanged: the second run executes, its
// pass is the result, and only that pass is replayed afterwards. The hint names the
// failed attempt, which still resolves to the failure once the pass is recorded.
func TestRunEnvironmentalFailureRerunsToAPass(t *testing.T) {
	step, c := hintCache(t, "package main // environmental failure")
	lockHeld := errors.New("parallel golangci-lint is running")
	calls := 0
	fn := func(_ context.Context) error {
		calls++
		if calls == 1 {
			return lockHeld
		}
		return nil
	}

	failed, err := c.Run(withResolver(context.Background()), step, fn)
	require.ErrorIs(t, err, lockHeld)
	require.NotEmpty(t, failed.Ref)

	var passed Result
	out := captureLog(t, func() {
		passed, err = c.Run(withResolver(context.Background()), step, fn)
	})
	require.NoError(t, err)
	assert.Equal(t, 2, calls, "a recorded failure is never replayed")
	assert.False(t, passed.Hit)
	assert.Equal(t, failed.Hash, passed.Hash, "the key did not move")
	assert.Equal(t, HintUnchangedFailure, passed.HintID)
	assert.Contains(t, out, "running it again")

	attempts, err := c.outputs.Attempts(failed.Ref)
	require.NoError(t, err)
	require.Len(t, attempts, 2)
	var failedAttempt string
	for _, a := range attempts {
		if a.Failed {
			failedAttempt = a.Attempt
		}
	}
	require.NotEmpty(t, failedAttempt)
	assert.Contains(t, out, fmt.Sprintf("inputs unchanged since %s,", failedAttempt))
	assert.Contains(t, out, hint.QueryOutput.With(failedAttempt))

	_, named, err := c.outputs.ByRef(failedAttempt)
	require.NoError(t, err)
	assert.True(t, named.Failed, "the named attempt still shows the failure")
	_, newest, err := c.outputs.ByRef(failed.Ref)
	require.NoError(t, err)
	assert.False(t, newest.Failed, "the step ref moved to the pass")

	replayed, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err)
	assert.True(t, replayed.Hit, "the pass is the entry")
	assert.Equal(t, 2, calls)
}

// TestRunDeterministicFailureNeverReplays pins the other half: a failure that recurs
// executes every time and returns the step's own error each time, never a cached one.
func TestRunDeterministicFailureNeverReplays(t *testing.T) {
	step, c := hintCache(t, "package main // deterministic failure")
	exit7 := errors.New("proc.exec sh: exit 7")
	calls := 0
	fn := func(_ context.Context) error {
		calls++
		return exit7
	}

	for i := range 3 {
		res, err := c.Run(withResolver(context.Background()), step, fn)
		require.ErrorIs(t, err, exit7, "run %d", i+1)
		assert.False(t, res.Hit, "run %d", i+1)
	}
	assert.Equal(t, 3, calls)
}

// TestHitLeavesAForeignOutputAlone pins the proto drift gate's repeat failure (harness
// gap 8): proto lint inherits the project's gen/**, which proto generate declares. Its
// entry recorded the stale generated tree it found, and every later hit wrote that copy
// over the regenerated one just ahead of the drift check. A foreign output is neither
// recorded nor replayed, including from an entry written before the step carved it out.
func TestHitLeavesAForeignOutputAlone(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	own := touchOut(t, root)
	generated := filepath.Join(root, "test", "pkg", "gen", "x.pb.go")
	require.NoError(t, os.MkdirAll(filepath.Dir(generated), 0o755))
	require.NoError(t, os.WriteFile(generated, []byte("stale"), 0o644))

	read := func(path string) string {
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(b)
	}

	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt", "test/pkg/gen/**")
	calls := 0
	fn := func(_ context.Context) error {
		calls++
		return os.WriteFile(own, []byte("lint report"), 0o644)
	}

	// The entry an older binary wrote: it recorded the stale generated file as its own.
	_, err := c.Run(withResolver(t.Context()), step, fn)
	require.NoError(t, err, "Run(miss)")
	require.NoError(t, os.WriteFile(generated, []byte("regenerated"), 0o644))
	require.NoError(t, os.Remove(own))

	step.ForeignOutputs = types.MustParseGlobs("test/pkg/gen/**")
	res, err := c.Run(withResolver(t.Context()), step, fn)
	require.NoError(t, err, "Run(hit)")
	require.True(t, res.Hit, "ForeignOutputs is unhashed, so the key and its entry stay")
	assert.Equal(t, 1, calls)
	assert.Equal(t, "regenerated", read(generated), "a hit must not restore another target's output")
	assert.Equal(t, "lint report", read(own), "the step's own output still replays")
	assert.NotContains(t, res.Outputs, generated)

	// A fresh entry never records the foreign file at all.
	require.NoError(t, c.Delete(withResolver(t.Context()), step.ProjectPath))
	_, err = c.Run(withResolver(t.Context()), step, fn)
	require.NoError(t, err, "Run(miss after delete)")
	require.NoError(t, os.WriteFile(generated, []byte("edited"), 0o644))
	_, err = c.Run(withResolver(t.Context()), step, fn)
	require.NoError(t, err, "Run(hit)")
	assert.Equal(t, "edited", read(generated))
}

// TestRunNoHintWhenInputsChanged verifies the warning is about the KEY: an edited source
// hashes to a different one, which has no recorded failure to report.
func TestRunNoHintWhenInputsChanged(t *testing.T) {
	step, c := hintCache(t, "package main // hint moved inputs")
	boom := errors.New("compile error")
	fn := func(_ context.Context) error { return boom }

	_, err := c.Run(withResolver(context.Background()), step, fn)
	require.ErrorIs(t, err, boom)

	writeMain(t, step.WorkspaceRoot, "package main // hint moved inputs, edited")
	var res Result
	out := captureLog(t, func() {
		res, err = c.Run(withResolver(context.Background()), step, fn)
		require.ErrorIs(t, err, boom)
	})
	assert.NotContains(t, out, "inputs unchanged")
	assert.Empty(t, res.HintID)
}

// TestRunNoHintAfterSuccess verifies a passing step's recorded descriptor is never
// reported as a failure. SkipReplay forces the second run down the miss path, so the
// stored descriptor is actually consulted rather than the run ending at a cache hit.
func TestRunNoHintAfterSuccess(t *testing.T) {
	step, c := hintCache(t, "package main // hint after success")
	fn := func(_ context.Context) error { return nil }

	_, err := c.Run(withResolver(context.Background()), step, fn)
	require.NoError(t, err)

	step.SkipReplay = true
	var res Result
	out := captureLog(t, func() {
		res, err = c.Run(withResolver(context.Background()), step, fn)
		require.NoError(t, err)
	})
	assert.False(t, res.Hit, "SkipReplay must take the miss path for this to test anything")
	assert.NotContains(t, out, "inputs unchanged")
	assert.Empty(t, res.HintID)
}

// ceilingKey stands in for any value a parent target puts on the context it dispatches
// with; the shared step must still see it.
type ceilingKey struct{}

// TestSharedStepSurvivesTheDeadlineOfTheParentThatAskedFirst is the 2026-09-10 stall in
// miniature. Two parents need one composed step; the step is dispatched once, on the
// context of whichever parent got there first, and that parent declared a timeout. When
// the ceiling expired the shared step died under it, and every sibling waiting on the one
// execution failed with a deadline that was never theirs.
//
// Deterministic, with no sleep on the assertion path: the step's body blocks until the
// timed parent's context is DONE, so by the time it checks its own context the ceiling has
// certainly fired. It must still be live.
func TestSharedStepSurvivesTheDeadlineOfTheParentThatAskedFirst(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main\nfunc main() {}\n")
	s := makeStep(root)
	s.Target = "generate"
	s.NoCache = true

	scheduled := WithSharedStepBase(withResolver(t.Context()))
	timed, cancel := context.WithTimeout(scheduled, 20*time.Millisecond)
	defer cancel()
	timed = context.WithValue(timed, ceilingKey{}, "security")

	var (
		sawValue any
		sawErr   error
	)
	_, err := c.RunAside(SharedStepContext(timed), s, func(stepCtx context.Context) error {
		<-timed.Done() // the parent's ceiling has now expired
		sawValue = stepCtx.Value(ceilingKey{})
		sawErr = stepCtx.Err()
		return nil
	}, WithLimiter(NewLimiter(2)))

	require.NoError(t, err, "the shared step outlives one parent's ceiling")
	require.NoError(t, sawErr, "the parent's expired ceiling is not the step's cancellation")
	assert.Equal(t, "security", sawValue, "the step still reads the dispatching parent's values")

	_, hasDeadline := SharedStepContext(timed).Deadline()
	assert.False(t, hasDeadline, "the parent's ceiling is not reported as the shared step's own")
}

// TestSharedStepStillDiesWithTheScheduledUnit pins the other half: dropping the
// dispatching parent's deadline must not make a composed step unkillable. Ctrl-C, the
// stall watchdog and the ceiling of the unit the user actually scheduled all sit above the
// base, so all three still reach it.
func TestSharedStepStillDiesWithTheScheduledUnit(t *testing.T) {
	scheduled, abort := context.WithCancel(withResolver(context.Background()))
	defer abort()
	parent, cancel := context.WithTimeout(WithSharedStepBase(scheduled), time.Hour)
	defer cancel()

	shared := SharedStepContext(parent)
	require.NoError(t, shared.Err())

	abort()
	assert.True(t, errors.Is(shared.Err(), context.Canceled), "the scheduled unit's abort reaches the shared step")
	select {
	case <-shared.Done():
	default:
		t.Fatal("the shared step's Done never closed on the scheduled unit's abort")
	}
}

// TestSharedStepContextIsAPassThroughOutsideAScheduledTarget keeps the seam honest for the
// entry points that establish no base (a bare Cache.Run in a test, an embedder calling in):
// with nothing above the caller to borrow a cancellation from, inventing one would make
// such a step unkillable.
func TestSharedStepContextIsAPassThroughOutsideAScheduledTarget(t *testing.T) {
	parent, cancel := context.WithCancel(withResolver(context.Background()))
	defer cancel()

	shared := SharedStepContext(parent)
	cancel()
	assert.True(t, errors.Is(shared.Err(), context.Canceled), "with no base the caller still cancels the step")
}

// A declared remote write with no backend to write is refused at Open, whether none was
// wired or the wired one did not start.
func TestBuildTiersRefusesARequiredWriteWithoutABackend(t *testing.T) {
	_, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"), WithRemoteWrite(true))
	assert.EqualError(t, err, "magus/cache: remote writes are required but no remote backend is wired, "+
		"wire one with magus\\cache.remote in the magusfile, or set cache.remote.write.enabled false")

	startErr := errors.New("ACTIONS_RUNTIME_TOKEN is unset")
	_, err = Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"),
		WithRemoteUnavailable("github", startErr), WithRemoteWrite(true))
	require.ErrorIs(t, err, startErr)
	assert.EqualError(t, err, "magus/cache: remote writes are required but the backend is down, "+
		"fix it or set cache.remote.write.enabled false to run local-only: remote github unavailable: ACTIONS_RUNTIME_TOKEN is unset")
}

// Undeclared or declared false, a backend that did not start leaves the cache local-only,
// and the header names why.
func TestBuildTiersUnstartedBackendRunsLocalOnly(t *testing.T) {
	off := false
	for name, write := range map[string]*bool{"undeclared": nil, "declared false": &off} {
		t.Run(name, func(t *testing.T) {
			opts := []Option{WithRemoteUnavailable("github", errors.New("ACTIONS_RUNTIME_TOKEN is unset"))}
			if write != nil {
				opts = append(opts, WithRemoteWrite(*write))
			}
			c, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"), opts...)
			require.NoError(t, err)
			assert.Nil(t, c.remote)
			assert.Equal(t, []tier{c.local}, c.tiers)
			tierDesc, mode, _ := c.Description()
			assert.Equal(t, "local (remote github unavailable: ACTIONS_RUNTIME_TOKEN is unset)", tierDesc)
			assert.Equal(t, "read+write", mode)
		})
	}
}

// A step's BeforeKey targets run after its upstreams and before its key, and one that
// fails fails that step alone: its body never runs, its dependents are held back, and a
// peer with nothing to do with it still runs.
func TestRunAllBeforeKeyRunsAfterUpstreamsAndFailsOnlyItsStep(t *testing.T) {
	root, c := openCache(t)
	up := depStep(root, "up")
	failing := depStep(root, "failing")
	failing.DependsOn = []string{"up"}
	failing.BeforeKey = []types.TargetRef{{Project: "gen", Target: "broken"}}
	after := depStep(root, "after")
	after.DependsOn = []string{"failing"}
	after.BeforeKey = []types.TargetRef{{Project: "gen", Target: "after-member"}}
	peer := depStep(root, "peer")
	peer.BeforeKey = []types.TargetRef{{Project: "gen", Target: "peer-member"}}
	steps := []Step{up, failing, after, peer}

	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	runTarget := func(_ context.Context, ref types.TargetRef) error {
		note("before-key:" + ref.Target)
		if ref.Target == "broken" {
			return errors.New("skip_cache member failed")
		}
		return nil
	}
	_, err := c.RunAll(withResolver(t.Context()), steps, func(_ context.Context, s Step) error {
		note("run:" + s.ProjectPath)
		return nil
	}, WithTargetRunner(runTarget))

	require.ErrorContains(t, err, "skip_cache member failed")
	assert.Less(t, slices.Index(order, "run:up"), slices.Index(order, "before-key:broken"), "a step's BeforeKey waits for its upstreams")
	assert.NotContains(t, order, "run:failing", "a failed hook fails its step")
	assert.NotContains(t, order, "before-key:after-member", "and holds back its dependents")
	assert.Contains(t, order, "before-key:peer-member", "an unrelated step still runs its own")
	assert.Contains(t, order, "run:peer", "an unrelated step still runs")
}

func TestMain(m *testing.M) { testkit.Main(m, "CACHETEST_*") }

// discardLogger is a slog.Logger that drops all output, keeping benchmark
// results clean.
var discardLogger = slog.New(slog.DiscardHandler)

// openBenchCache opens a cache at dir and a discarding logger so benchmark
// output is not polluted with log lines.
func openBenchCache(b *testing.B, dir string, mutable bool) *Cache {
	b.Helper()
	c, err := Open(b.Context(), dir, WithLocalWrite(mutable), WithLogger(discardLogger))
	if err != nil {
		b.Fatalf("cache.Open: %v", err)
	}
	return c
}

// writeBenchProject writes a minimal Go source file for project under root
// and returns the path of the declared output file the build fn must create.
func writeBenchProject(b *testing.B, root, project string) (outPath string) {
	b.Helper()
	src := filepath.Join(root, project, "main.go")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	return filepath.Join(project, "out.bin")
}

// benchStep returns a Step for a project in root with one declared output.
func benchStep(root, project, outRel string) Step {
	return Step{
		ProjectPath:   project,
		Sources:       types.MustParseGlobs(project + "/*.go"),
		Outputs:       types.MustParseGlobs(outRel),
		WorkspaceRoot: root,
		Target:        "build",
	}
}

// buildFunction returns a fn that creates the declared output file at
// <root>/<outRel>, simulating a build step with negligible CPU cost.
func buildFunction(root, outRel string) func(context.Context) error {
	return func(_ context.Context) error {
		abs := filepath.Join(root, outRel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err
		}
		return os.WriteFile(abs, []byte("binary"), 0o755)
	}
}

// BenchmarkCacheMiss measures the full miss path: step hashing, fn execution,
// output snapshotting, and manifest writing. A fresh cache dir per iteration
// ensures every Run is a miss.
func BenchmarkCacheMiss(b *testing.B) {
	root := b.TempDir()
	outRel := writeBenchProject(b, root, "pkg")
	step := benchStep(root, "pkg", outRel)
	fn := buildFunction(root, outRel)
	ctx := withResolver(context.Background())

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cdir := filepath.Join(b.TempDir(), ".magus-cache")
		c := openBenchCache(b, cdir, true)
		if _, err := c.Run(ctx, step, fn); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkCacheHit measures the hot replay path: step hashing, manifest
// lookup, and output extraction from the content-addressed store.
// The cache is pre-populated once before the loop so every b.N iteration
// is a guaranteed hit — the build fn is never called.
func BenchmarkCacheHit(b *testing.B) {
	root := b.TempDir()
	cdir := filepath.Join(b.TempDir(), ".magus")
	outRel := writeBenchProject(b, root, "pkg")
	step := benchStep(root, "pkg", outRel)
	fn := buildFunction(root, outRel)
	ctx := withResolver(context.Background())

	warm := openBenchCache(b, cdir, true)
	if _, err := warm.Run(ctx, step, fn); err != nil {
		b.Fatalf("warm run: %v", err)
	}

	c := openBenchCache(b, cdir, true)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r, err := c.Run(ctx, step, fn)
		if err != nil {
			b.Fatal(err)
		}
		if !r.Hit {
			b.Fatal("expected cache hit; got miss")
		}
	}
}

// BenchmarkRunAll measures concurrent fan-out across 8 projects at varying
// concurrency levels. The cache is pre-populated so each iteration is pure
// replay + goroutine scheduling — no build work touches the CPU.
//
// Run with:
//
//	go test -bench=BenchmarkRunAll -benchtime=5s ./magus/cache/
func BenchmarkRunAll(b *testing.B) {
	const n = 8
	for _, concurrency := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("concurrency=%d", concurrency), func(b *testing.B) {
			root := b.TempDir()
			cdir := filepath.Join(b.TempDir(), ".magus")

			steps := make([]Step, n)
			fns := make([]func(context.Context) error, n)
			for i := range steps {
				p := fmt.Sprintf("svc-%d", i+1)
				outRel := writeBenchProject(b, root, p)
				steps[i] = benchStep(root, p, outRel)
				fns[i] = buildFunction(root, outRel)
			}

			ctx := withResolver(context.Background())

			// Pre-populate the cache so RunAll replays on every b.N iteration.
			warm := openBenchCache(b, cdir, true)
			for i, s := range steps {
				s := s
				fn := fns[i]
				if _, err := warm.Run(ctx, s, fn); err != nil {
					b.Fatalf("warm run %s: %v", s.ProjectPath, err)
				}
			}

			c := openBenchCache(b, cdir, true)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := c.RunAll(ctx, steps, func(_ context.Context, s Step) error {
					// fn not called on hit; this closure is only needed for the
					// RunAll signature. The warm cache ensures it is never invoked.
					return nil
				}, WithLimiter(NewLimiter(concurrency))); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// writeBenchProjectFiles writes nFiles Go source files for project under root and
// returns the declared output path. Many files per project spread hashes across
// many of the 256 mtime shards, so a multi-project cold build shares shards across
// steps — the case where per-step mtime flushing rewrites accumulating shards.
func writeBenchProjectFiles(b *testing.B, root, project string, nFiles int) (outRel string) {
	b.Helper()
	dir := filepath.Join(root, project)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < nFiles; i++ {
		src := filepath.Join(dir, fmt.Sprintf("f%03d.go", i))
		body := fmt.Sprintf("package p\n\nvar V%d = %d\n", i, i)
		if err := os.WriteFile(src, []byte(body), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	return filepath.Join(project, "out.bin")
}

// BenchmarkRunAllColdMtime measures a cold (cache-empty) fan-out build over a
// multi-file, multi-project workspace — the path where the mtime store is
// re-populated and persisted. It is the benchmark behind moving the mtime flush
// from per-step (inside hashStep) to once-per-RunAll: with per-step flush each
// completing step rewrites every shard it shares with earlier steps, so the bytes
// written to the shard files grow super-linearly in the project count.
func BenchmarkRunAllColdMtime(b *testing.B) {
	const (
		nProjects = 24
		nFiles    = 64
	)
	root := b.TempDir()
	steps := make([]Step, nProjects)
	fns := make([]func(context.Context) error, nProjects)
	for i := range steps {
		p := fmt.Sprintf("svc-%02d", i)
		outRel := writeBenchProjectFiles(b, root, p, nFiles)
		steps[i] = benchStep(root, p, outRel)
		fns[i] = buildFunction(root, outRel)
	}
	ctx := withResolver(context.Background())

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Fresh cache dir per iteration: every Run is a miss, so all source files
		// are hashed and the mtime shards are dirtied and flushed.
		cdir := filepath.Join(b.TempDir(), ".magus")
		c := openBenchCache(b, cdir, true)
		if _, err := c.RunAll(ctx, steps, func(ctx context.Context, s Step) error {
			return fns[indexOfStep(steps, s.ProjectPath)](ctx)
		}, WithLimiter(NewLimiter(8))); err != nil {
			b.Fatal(err)
		}
	}
}

func indexOfStep(steps []Step, project string) int {
	for i := range steps {
		if steps[i].ProjectPath == project {
			return i
		}
	}
	return 0
}

// ExampleCache_Run shows the minimal round-trip: a miss on the first call runs
// the work; a second call for the same step replays it as a hit without running.
//
// The cache's own progress logging is raised to Error level so only the example's
// own prints reach stdout, keeping the output deterministic (the real CLI logs
// "[cache] miss/hit (<duration>)" lines, whose durations vary run to run).
func ExampleCache_Run() {
	// A fresh, private store so the first run is always a cold miss regardless of
	// any earlier run or example. t.TempDir is unavailable in an Example, so this
	// manages its own temp dir.
	dir, err := os.MkdirTemp("", "magus-cache-example-run")
	if err != nil {
		fmt.Println("setup:", err)
		return
	}
	defer os.RemoveAll(dir)

	c, err := Open(withResolver(context.Background()), dir, WithLog("text", slog.LevelError))
	if err != nil {
		fmt.Println("open:", err)
		return
	}

	step := Step{
		ProjectPath:   "api",
		WorkspaceRoot: ".",
		Target:        "build",
	}

	ran := 0
	fn := func(_ context.Context) error {
		ran++
		return nil
	}

	// First run: cold miss → fn is called.
	r1, err := c.Run(withResolver(context.Background()), step, fn)
	if err != nil {
		fmt.Println("run1:", err)
		return
	}
	fmt.Println("run1 hit:", r1.Hit)

	// Second run on the same store: hit → fn is skipped.
	r2, err := c.Run(withResolver(context.Background()), step, fn)
	if err != nil {
		fmt.Println("run2:", err)
		return
	}
	fmt.Println("run2 hit:", r2.Hit)
	fmt.Println("fn ran:", ran, "time(s)")

	// Output:
	// run1 hit: false
	// run2 hit: true
	// fn ran: 1 time(s)
}

// ExampleCache_RunAll shows fan-out across multiple steps with bounded
// concurrency and per-result callbacks. RunAll schedules its steps concurrently,
// so the order callbacks fire in is not deterministic; the example collects the
// outcomes and sorts them before printing.
func ExampleCache_RunAll() {
	dir, err := os.MkdirTemp("", "magus-cache-example-runall")
	if err != nil {
		fmt.Println("setup:", err)
		return
	}
	defer os.RemoveAll(dir)

	c, err := Open(withResolver(context.Background()), dir, WithLog("text", slog.LevelError))
	if err != nil {
		fmt.Println("open:", err)
		return
	}

	steps := []Step{
		{ProjectPath: "api", WorkspaceRoot: ".", Target: "test"},
		{ProjectPath: "web", WorkspaceRoot: ".", Target: "test"},
	}

	var mu sync.Mutex
	var missed []string
	results, err := c.RunAll(
		withResolver(context.Background()), steps,
		func(_ context.Context, _ Step) error { return nil },
		WithLimiter(NewLimiter(4)),
		OnResult(func(_ *Step, r *Result, err error) {
			if err != nil || r.Hit {
				return
			}
			mu.Lock()
			missed = append(missed, r.ProjectPath)
			mu.Unlock()
		}),
	)
	if err != nil {
		fmt.Println("runall:", err)
		return
	}

	sort.Strings(missed)
	fmt.Println("results:", len(results))
	fmt.Println("missed:", missed)

	// Output:
	// results: 2
	// missed: [api web]
}

// TestExportDoesNotBlockANestedRun is the deadlock a writer-preferring lock made: an
// outer run holds the read lock while it waits on a run nested inside it, an Export
// queues for the write lock, and the nested run's read lock waits behind the Export.
// The nested run must start, and the Export must finish once both runs are done.
func TestExportDoesNotBlockANestedRun(t *testing.T) {
	_, _, c := newMutableCache(t)

	c.exportMu.RLock() // the outer run
	exported := make(chan error, 1)
	go func() { exported <- c.Export(withResolver(t.Context()), io.Discard) }()
	time.Sleep(3 * exportLockPoll) // the Export is now waiting

	nested := make(chan struct{})
	go func() {
		c.exportMu.RLock()
		acquired := true
		c.exportMu.RUnlock()
		if !acquired {
			t.Error("nested run did not acquire the read lock")
		}
		close(nested)
	}()
	select {
	case <-nested:
	case <-time.After(2 * time.Second):
		t.Fatal("a nested run's read lock waited behind a pending Export")
	}

	c.exportMu.RUnlock()
	select {
	case err := <-exported:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Export did not finish once no run held the cache")
	}
}

// FailedNeedsRecordSuite pins that a composed target's failure record lists every
// ctx.needs member that failed, and that the unchanged-inputs hint names each.
type FailedNeedsRecordSuite struct{ suite.Suite }

func TestFailedNeedsRecordSuite(t *testing.T) { suite.Run(t, new(FailedNeedsRecordSuite)) }

func twoFailedMembers() error {
	lint := WrapNeedFailure(errors.New("lint findings"), NeedMember{Target: "lint-go", Ref: "outdddddddddddd"})
	build := WrapNeedFailure(errors.New("build broke"), NeedMember{Target: "go-build", Ref: "outeeeeeeeeeeee"})
	return fmt.Errorf("ctx.needs: %w", errors.Join(lint, build))
}

func (s *FailedNeedsRecordSuite) TestTheRecordListsEveryFailedMember() {
	step, c := hintCache(s.T(), "package main // failed needs")

	res, err := c.Run(withResolver(context.Background()), step, func(context.Context) error { return twoFailedMembers() })
	s.Require().Error(err)
	s.Require().NotEmpty(res.Ref)

	_, d, err := c.outputs.ByRef(res.Ref)
	s.Require().NoError(err)
	s.Equal(OutputDescriptor{
		Failed: true,
		ErrMsg: "ctx.needs: lint findings\nbuild broke",
		FailedNeeds: []types.FailedNeed{
			{Target: "lint-go", Ref: "outdddddddddddd"},
			{Target: "go-build", Ref: "outeeeeeeeeeeee"},
		},
	}, OutputDescriptor{Failed: d.Failed, ErrMsg: d.ErrMsg, FailedNeeds: d.FailedNeeds},
		"the error text is not rewritten; the members ride beside it")
}

func (s *FailedNeedsRecordSuite) TestAnOrdinaryFailureRecordsNoMember() {
	step, c := hintCache(s.T(), "package main // ordinary failure")

	res, err := c.Run(withResolver(context.Background()), step, func(context.Context) error { return errors.New("boom") })
	s.Require().Error(err)

	_, d, err := c.outputs.ByRef(res.Ref)
	s.Require().NoError(err)
	s.Empty(d.FailedNeeds)
}

// The hint points at the members that hold the findings, not at the composed target's
// own output, which only restates them.
func (s *FailedNeedsRecordSuite) TestTheUnchangedFailureHintNamesEachMember() {
	step, c := hintCache(s.T(), "package main // hint failed needs")
	fn := func(context.Context) error { return twoFailedMembers() }

	_, err := c.Run(withResolver(context.Background()), step, fn)
	s.Require().Error(err)

	out := captureLog(s.T(), func() {
		_, err = c.Run(withResolver(context.Background()), step, fn)
		s.Require().Error(err)
	})
	s.Contains(out, "inputs unchanged since out")
	s.Contains(out, "magus query output outdddddddddddd (lint-go)")
	s.Contains(out, "magus query output outeeeeeeeeeeee (go-build)")
	s.Contains(out, "the ctx.needs members that failed")
}

func (s *FailedNeedsRecordSuite) TestTheHintNamesALoneMemberAsBefore() {
	step, c := hintCache(s.T(), "package main // hint failed need")
	member := WrapNeedFailure(errors.New("lint findings\nmore"), NeedMember{Target: "lint-go", Ref: "outeeeeeeeeeeee"})
	fn := func(context.Context) error { return member }

	_, err := c.Run(withResolver(context.Background()), step, fn)
	s.Require().Error(err)

	out := captureLog(s.T(), func() {
		_, err = c.Run(withResolver(context.Background()), step, fn)
		s.Require().Error(err)
	})
	s.Contains(out, "magus query output outeeeeeeeeeeee (lint-go, the ctx.needs member that failed)")
}

// A member that ran inline has no output of its own. The hint names it beside the
// composer's attempt, the one output that holds its failure.
func (s *FailedNeedsRecordSuite) TestTheHintNamesAMemberWithNoOutput() {
	step, c := hintCache(s.T(), "package main // hint inline needs")
	fn := func(context.Context) error {
		return fmt.Errorf("ctx.needs: %w", errors.Join(
			WrapNeedFailure(errors.New("tsc exited 2"), NeedMember{Target: "console:typecheck"}),
			WrapNeedFailure(errors.New("vet found 1 issue"), NeedMember{Target: "vet"}),
			WrapNeedFailure(errors.New("build broke"), NeedMember{Target: "go-build", Ref: "outeeeeeeeeeeee"}),
		))
	}

	res, err := c.Run(withResolver(context.Background()), step, fn)
	s.Require().Error(err)
	_, d, err := c.outputs.ByRef(res.Ref)
	s.Require().NoError(err)
	s.Equal([]types.FailedNeed{{Target: "console:typecheck"}, {Target: "vet"}, {Target: "go-build", Ref: "outeeeeeeeeeeee"}}, d.FailedNeeds)

	out := captureLog(s.T(), func() {
		_, err = c.Run(withResolver(context.Background()), step, fn)
		s.Require().Error(err)
	})
	s.Contains(out, "magus query output outeeeeeeeeeeee (go-build)")
	s.Contains(out, fmt.Sprintf("magus query output %s (console:typecheck, vet, run inline with no output of its own)", d.Attempt))
	s.Contains(out, "the ctx.needs members that failed")
}

// A run whose moved inputs are all declared updates is current at the tree it left, so it
// records that tree's key. Any other moved input, a failure, or no move records none.
func TestARunRecordsItsSettledKeyOnlyWhenEveryMovedInputIsADeclaredUpdate(t *testing.T) {
	recorded := func(t *testing.T, step Step, fn func(context.Context) error, opts ...Option) (OutputDescriptor, *Cache) {
		t.Helper()
		_, _, c := newMutableCache(t, opts...)
		res, _ := c.Run(withResolver(t.Context()), step, fn)
		require.NotEmpty(t, res.Ref)
		d, err := c.outputs.DescriptorByRef(res.Ref)
		require.NoError(t, err)
		return d, c
	}

	root := t.TempDir()
	writeMain(t, root, "package main // recieve")
	step := makeStep(root)
	step.Updates = types.MustParseGlobs("test/pkg/*.go")
	d, c := recorded(t, step, rewriteMain(t, root, "package main // receive"))
	left, err := c.hashStep(t.Context(), &step)
	require.NoError(t, err)
	assert.False(t, d.Failed)
	assert.Equal(t, left, d.SettledKey, "the key the rewritten tree hashes to")
	assert.NotEqual(t, d.Key, d.SettledKey)

	d, _ = recorded(t, step, func(context.Context) error { return nil })
	assert.Empty(t, d.SettledKey, "a run that moved nothing is current at its own key")

	writeMain(t, root, "package main // recieve")
	d, _ = recorded(t, step, func(context.Context) error {
		writeMain(t, root, "package main // receive")
		return assert.AnError
	})
	assert.True(t, d.Failed)
	assert.Empty(t, d.SettledKey, "a failed run settles nothing")

	writeMain(t, root, "package main // recieve")
	d, _ = recorded(t, makeStep(root), rewriteMain(t, root, "package main // receive"), WithClaims(claiming("test/pkg/*.go")))
	assert.False(t, d.Failed, "a moved declared output passes MGS4007")
	assert.Empty(t, d.SettledKey, "an input that moved and is no declared update leaves no settled key")
}
