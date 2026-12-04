package magus

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/broker"
	"github.com/egladman/magus/internal/buildinfo"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/ci/forecast"
	"github.com/egladman/magus/internal/ci/volatility"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/file/diff"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/observability"
	"github.com/egladman/magus/internal/proc/spawn"
	"github.com/egladman/magus/internal/report"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/apiversion"
	"github.com/egladman/magus/libs/clikit/output"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/libs/testkit/register"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// A target declared `advisory` that fails inside a composite printed [fail] on its own
// row while the composite passed, so the gate reader met two answers and had to work out
// which one was the run's. The row now carries the status once.
func TestStageRowSaysAdvisoryForAMemberTheCompositeCarriesOnPast(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithTarget("security",
		Advisory("a vulnerability report is not a build failure")))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	p := m.Get(".")
	require.NotNil(t, p, "the fixture project must resolve")
	require.True(t, p.TargetPolicies["security"].Advisory, "the fixture declares an advisory target")

	var out bytes.Buffer
	sink, err := NewSink(output.Text, io.Discard, &out)
	require.NoError(t, err, "NewSink")

	obs := stageObserver{out: sink, label: "fixture", policies: targetPolicies(p)}
	ctx := withSecrets(t.Context())
	obs.TargetEnd(ctx, "security", time.Second, errors.New("govulncheck: exit 1"))
	obs.TargetEnd(ctx, "test", time.Second, errors.New("go test: exit 1"))

	assert.Contains(t, out.String(), "[advisory] fixture security")
	assert.Contains(t, out.String(), "[fail] fixture test",
		"a member nothing declared advisory still fails the row it is on")
}

func TestDiagEventFromError(t *testing.T) {
	// A coded DiagnosticError yields an event tagged with the target identity.
	de := types.DiagnosticErrorf(types.ExecDenied, "exec denied: /bin/x")
	ev, ok := diagEventFromError("pkg/foo", "build", de)
	assert.True(t, ok)
	assert.Equal(t, types.DiagnosticEvent{Code: types.ExecDenied, Message: de.Msg, Unit: "pkg/foo:build", URL: types.CodeURL(types.ExecDenied)}, ev)

	// A wrapped diagnostic error is still recognized (errors.As unwraps).
	wrapped := fmt.Errorf("run failed: %w", de)
	ev, ok = diagEventFromError("pkg/foo", "", wrapped)
	assert.True(t, ok)
	assert.Equal(t, "pkg/foo", ev.Unit, "no target -> project-scoped unit")

	// A nil or plain error is not a diagnostic event.
	_, ok = diagEventFromError("pkg/foo", "build", nil)
	assert.False(t, ok)
	_, ok = diagEventFromError("pkg/foo", "build", errors.New("boom"))
	assert.False(t, ok)
}

func TestTargetHandler_NormalizesVariantSpellings(t *testing.T) {
	// The drift gate no longer keys off the target NAME: every target is eligible, and
	// the policy plus its declared outputs decide. Normalization still matters: a policy
	// is looked up by canonical name, so a variant invocation has to resolve to it or the
	// target silently runs ungated.
	for _, in := range []string{"preflight", "Preflight", "PREFLIGHT"} {
		parsed, err := types.ParseTarget(in)
		require.NoErrorf(t, err, "ParseTarget(%q)", in)
		assert.Equalf(t, "preflight", parsed.Name, "ParseTarget(%q).Name", in)
	}
	for _, in := range []string{"generate", "Generate", "GENERATE"} {
		parsed, err := types.ParseTarget(in)
		require.NoErrorf(t, err, "ParseTarget(%q)", in)
		assert.Equalf(t, "generate", parsed.Name, "ParseTarget(%q).Name", in)
	}

	var m *Magus
	h := m.targetHandler("generate")
	assert.NotNil(t, h)
}

// A freshened step takes its own args, not the files lint forwarded.
func TestRunKeyedStepDropsTheCallersArgs(t *testing.T) {
	var seen []string
	spellName := register.Spell(t, "zzz-keyed-step-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(ctx context.Context, _ spells.InvokeRequest) (any, error) {
			seen = project.ExtraArgs(ctx)
			return nil, nil
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), w.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	p := m.Get(".")
	require.NotNil(t, p)
	step, err := m.targetStep(t.Context(), p, "build", nil, nil)
	require.NoError(t, err)

	r := &composedRunner{m: m, runs: cache.NewTargetRuns()}
	ctx := project.WithExtraArgs(t.Context(), []string{"console/cmd/magus/notes.go"})
	require.NoError(t, r.runKeyedStep(ctx, p, step))

	assert.Empty(t, seen, "the caller's files stop at the caller")
}

func TestForcesNoCache(t *testing.T) {
	assert.False(t, forcesNoCache(run{}), "neither Race nor RaceReplay set")
	assert.True(t, forcesNoCache(run{Race: true}), "Race alone")
	assert.True(t, forcesNoCache(run{RaceReplay: true}), "RaceReplay alone")
	assert.True(t, forcesNoCache(run{Race: true, RaceReplay: true}), "both set")
	assert.True(t, forcesNoCache(run{narrowing: &project.OpNarrowing{Op: "go-test"}}), "a narrowed op")
}

// TestRun_RaceReexecutesCachedTarget guards the A2 fix end to end: a target
// that's already a cache hit must still genuinely re-execute under --race
// (magus.WithRace), not replay; otherwise the race detector observes nothing.
func TestRun_RaceReexecutesCachedTarget(t *testing.T) {
	var calls atomic.Int32
	spellName := register.Spell(t, "zzz-race-test-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			calls.Add(1)
			return nil, nil
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	ctx := context.Background()
	targets := []types.Target{{Path: ".", Name: "build"}}

	require.NoError(t, m.Run(ctx, targets), "first run")
	assert.Equal(t, int32(1), calls.Load(), "first run: expected one real execution")

	require.NoError(t, m.Run(ctx, targets), "second run (should hit cache)")
	assert.Equal(t, int32(1), calls.Load(), "second run: cache hit must not re-execute")

	require.NoError(t, m.Run(ctx, targets, WithRace()), "third run (--race)")
	assert.Equal(t, int32(2), calls.Load(), "--race run: a cached target must still genuinely re-execute")
}

// TestRun_MachineRefusalReachesTheReport pins the -o jsonl half of a machine refusal: a
// run whose only step the budget refused must still say so on the report stream, as a
// failed target result and as an MGS3009 diagnostic, both naming the holder.
func TestRun_MachineRefusalReachesTheReport(t *testing.T) {
	t.Setenv("MAGUS_LEVEL", "")
	t.Setenv("MAGUS_BUDGET_WAIT", "0")
	spellName := register.Spell(t, "zzz-machine-refusal-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			t.Error("a refused target must not run")
			return nil, nil
		}),
	)

	// A real broker, and a second client holding the whole host: the refusal crosses the
	// wire exactly as it does between two worktrees.
	addr := serveBroker(t)

	const holderPID = 4242
	other, err := broker.Dial(t.Context(), addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	held, err := other.Request(t.Context(), budget.Claim{
		Project: ".", Target: "ci", Slots: 4, PID: holderPID, Dir: "/elsewhere/checkout",
	})
	require.NoError(t, err)
	require.True(t, held.Granted, "the fixture's holder must own the budget")

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithBroker(broker.NewClient(addr)), WithBrokerPolicy(types.BrokerBestEffort), WithSpawnRule(tier.Ceiling))

	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	var stream, notices bytes.Buffer
	sink, err := NewSink(output.JSONL, &stream, &notices)
	require.NoError(t, err)
	err = m.Run(t.Context(), []types.Target{{Path: ".", Name: "build"}}, WithSink(sink))
	require.NoError(t, sink.Close(), "flush the stream before reading it")
	require.ErrorIs(t, err, types.MachineBudgetExhausted)
	var stated interface{ ExitCode() int }
	require.ErrorAs(t, err, &stated, "the CLI and the server read the exit status off the error")
	assert.Equal(t, cache.ExitCodeMachineBusy, stated.ExitCode())

	holder := fmt.Sprintf("held by pid %d (root) ci, in /elsewhere/checkout", holderPID)
	var result report.TargetResult
	var diag report.DiagnosticEmitted
	for line := range bytes.Lines(stream.Bytes()) {
		var head struct {
			Type string `json:"type"`
		}
		require.NoError(t, codecjson.Unmarshal(line, &head))
		switch head.Type {
		case report.TypeTargetResult:
			require.NoError(t, codecjson.Unmarshal(line, &result))
		case report.TypeDiagnosticEmitted:
			require.NoError(t, codecjson.Unmarshal(line, &diag))
		}
	}
	assert.Equal(t, "failed", result.Status, "stream:\n%s", stream.String())
	assert.Contains(t, result.Error, holder)
	assert.Equal(t, report.DiagnosticEmitted{
		Unit:    ".:build",
		Code:    string(types.MachineBudgetExhausted),
		Message: diag.Message, // the text is checked for the holder below
	}, diag, "stream:\n%s", stream.String())
	assert.Contains(t, diag.Message, holder)
}

// serveBroker serves a broker with room for 4 slots until the test ends, and returns its
// address.
func serveBroker(t *testing.T) string {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "brk")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	addr := "unix://" + filepath.Join(sockDir, broker.SocketName)
	ln, err := broker.Listen(t.Context(), addr)
	require.NoError(t, err)
	serveCtx, stopServe := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- broker.Serve(serveCtx, ln, broker.WithCapacity(10_000, 4)) }()
	t.Cleanup(func() { stopServe(); <-served })
	return addr
}

// killedRunArg, followed by a broker's address, makes the test binary the run
// TestRun_AKilledRunTakesItsStepGroups kills (see runAStepUntilKilled). An argument
// rather than a variable, because TestMain clears the environment it does not keep.
const killedRunArg = "killed-run-broker"

// A run killed mid-step runs no release, and the process group its step started is
// orphaned with it: the broker ends the group when the run's connection closes. Groups
// that outlived their runs forked for days and stalled the host on 2026-10-15.
func TestRun_AKilledRunTakesItsStepGroups(t *testing.T) {
	if args := flag.Args(); len(args) == 2 && args[0] == killedRunArg {
		os.Exit(runAStepUntilKilled(t, args[1]))
	}
	require.Empty(t, flag.Args(), "a run started with arguments it does not take must not start another")
	if runtime.GOOS == "windows" {
		t.Skip("windows starts a step's group unwatched")
	}
	addr := serveBroker(t)

	run := exec.Command(os.Args[0], "-test.run=^TestRun_AKilledRunTakesItsStepGroups$", killedRunArg, addr)
	run.Env = append(os.Environ(), "MAGUS_LEVEL=")
	var stderr bytes.Buffer
	run.Stderr = &stderr
	out, err := run.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, run.Start())
	t.Cleanup(func() { _ = run.Process.Kill(); _ = run.Wait() })

	stdout := bufio.NewReader(out)
	line, _ := stdout.ReadString('\n')
	pgid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		rest, _ := io.ReadAll(stdout)
		t.Fatalf("the run printed no group:\n%s%s\nstderr:\n%s", line, rest, &stderr)
	}
	t.Cleanup(func() { _ = broker.SignalGroup(pgid, true) })
	require.True(t, groupAlive(pgid), "the step's group runs while its run does")

	require.NoError(t, run.Process.Kill())
	_ = run.Wait()
	assert.Eventually(t, func() bool { return !groupAlive(pgid) }, 15*time.Second, 50*time.Millisecond,
		"the step's group ends with the run that started it")
}

// runAStepUntilKilled runs one step that starts a group whose leader waits on a
// background sleep, and prints the group's id once the step's claim holds it. The test
// kills it first; otherwise the sleep ends within 30 seconds and the run with it.
func runAStepUntilKilled(t *testing.T, addr string) int {
	spellName := register.Spell(t, "zzz-killed-run-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(ctx context.Context, _ spells.InvokeRequest) (any, error) {
			// Watching inside the step's own watch, so the print comes after the claim's hold.
			ctx = spawn.WithGroupWatch(ctx, func(pgid int, _ string) func() {
				fmt.Println(pgid)
				return func() {}
			})
			_, err := spawn.Exec(ctx, "sh", []string{"-c", "sleep 30 & wait"}, spawn.ExecOptions{Quiet: true})
			return nil, err
		}),
	)
	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), w.Root(), WithWorkspaceRegistry(reg), WithBroker(broker.NewClient(addr)),
		WithBrokerPolicy(types.BrokerRequired), WithSpawnRule(tier.Ceiling))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := m.Run(context.Background(), []types.Target{{Path: ".", Name: "build"}}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// groupAlive reports whether any process is left in group pgid.
func groupAlive(pgid int) bool {
	return exec.Command("sh", "-c", `kill -0 "-$1" 2>/dev/null`, "sh", strconv.Itoa(pgid)).Run() == nil
}

// TestRun_NoCacheReexecutesAndRefreshesEntry guards the A7 fix: magus run
// --no-cache (WithNoCache) forces a cached target to re-execute, and, unlike
// --race, the rebuild refreshes the entry, so a subsequent ordinary run hits
// the refreshed result instead of missing or replaying something stale.
func TestRun_NoCacheReexecutesAndRefreshesEntry(t *testing.T) {
	var calls atomic.Int32
	spellName := register.Spell(t, "zzz-no-cache-test-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			calls.Add(1)
			return nil, nil
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	ctx := context.Background()
	targets := []types.Target{{Path: ".", Name: "build"}}

	require.NoError(t, m.Run(ctx, targets), "first run")
	assert.Equal(t, int32(1), calls.Load(), "first run: expected one real execution")

	require.NoError(t, m.Run(ctx, targets, WithCache(false)), "second run (--no-cache)")
	assert.Equal(t, int32(2), calls.Load(), "--no-cache run: a cached target must still genuinely re-execute")

	require.NoError(t, m.Run(ctx, targets), "third run (ordinary)")
	assert.Equal(t, int32(2), calls.Load(), "ordinary run must hit the entry --no-cache refreshed, not re-execute")
}

// TestRunAffected_NoCacheReexecutes guards magus affected --no-cache
// specifically: RunAffected (not just Run) must also honor WithNoCache. There
// is no VCS in this temp workspace, so ExpandAffected falls back to "all
// projects" (types.ErrAffectedFallback) rather than erroring, the same
// documented safety net a real no-VCS or disabled-VCS workspace gets.
func TestRunAffected_NoCacheReexecutes(t *testing.T) {
	var calls atomic.Int32
	spellName := register.Spell(t, "zzz-affected-no-cache-test-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			calls.Add(1)
			return nil, nil
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	ctx := context.Background()

	require.NoError(t, m.RunAffected(ctx, "build"), "first affected run")
	assert.Equal(t, int32(1), calls.Load(), "first run: expected one real execution")

	require.NoError(t, m.RunAffected(ctx, "build"), "second affected run (should hit cache)")
	assert.Equal(t, int32(1), calls.Load(), "second run: cache hit must not re-execute")

	require.NoError(t, m.RunAffected(ctx, "build", WithCache(false)), "third affected run (--no-cache)")
	assert.Equal(t, int32(2), calls.Load(), "affected --no-cache must still genuinely re-execute a cached target")

	require.NoError(t, m.RunAffected(ctx, "build"), "fourth affected run (ordinary)")
	assert.Equal(t, int32(2), calls.Load(), "ordinary run must hit the entry --no-cache refreshed, not re-execute")
}

// TestInputsOutputsColocation guards F1 end to end: magus.inputs/outputs declared
// in a target body populate that target's per-target cache footprint (step.Sources /
// step.Outputs), joined to the project path, without leaking to a sibling target.
func TestInputsOutputsColocation(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
magus\project({"outputs": ["legacy/**"]});
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles(["src/**", "tsconfig.json"]);
    ctx.writesFiles(["dist/**"]);
}
export fun test(ctx: magus\Context, args: [str]) > void {}
`
	w.Magusfile(mf)

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	p := m.Get(".")
	require.NotNil(t, p, "root project")

	buildStep := m.buildStep(p, "build")
	assert.Subset(t, buildStep.Sources, []types.Glob{{Pattern: "src/**"}, {Pattern: "tsconfig.json"}},
		"build's declared inputs must be in its cache-key sources")
	assert.NotContains(t, buildStep.Sources, types.Glob{Pattern: "**/*.go"},
		"explicit inputs narrow the project-wide source baseline")
	assert.Contains(t, buildStep.Outputs, types.Glob{Pattern: "dist/**"},
		"build's declared output must be in its snapshot/replay set")
	assert.NotContains(t, buildStep.Outputs, types.Glob{Pattern: "legacy/**"},
		"explicit outputs narrow the project-wide replay baseline")

	testStep := m.buildStep(p, "test")
	assert.NotContains(t, testStep.Sources, types.Glob{Pattern: "src/**"},
		"a sibling target must not inherit build's per-target inputs")
	assert.NotContains(t, testStep.Outputs, types.Glob{Pattern: "dist/**"},
		"a sibling target must not inherit build's per-target outputs")
}

// TestFootprintAlwaysKeysOnTheDefiningMagusfile pins the one thing a declared footprint may
// never narrow away: the file the target is written in.
//
// A footprint REPLACES the project baseline, so the natural reading of "the body states the
// rest" is that the body states ALL of it. If the magusfile fell out with the baseline, a
// target would keep replaying its previous answer after its own logic was rewritten, and the
// author would be looking at code that had not run. Nothing else in the workspace would say
// so. buildStep seeds the footprint with the magusfile globs for exactly that reason, and
// this asserts the seed rather than trusting the comment there.
func TestFootprintAlwaysKeysOnTheDefiningMagusfile(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	// A footprint naming one unrelated file: the narrowest a target can declare.
	const mf = `import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles(["src/**"]);
}
`
	w.Magusfile(mf)

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	p := m.Get(".")
	require.NotNil(t, p, "root project")

	assert.Contains(t, m.buildStep(p, "build").Sources, types.Glob{Pattern: "magusfile.buzz"},
		"a target that declares its inputs must still key on the magusfile defining it, "+
			"or editing the target body cannot invalidate its cache")
}

// A composer's key must move when the artifact of a composed skip_cache target
// does; see types.ChainSkipCacheOutputs for why.
func TestComposerKeysOnAComposedSkipCacheTargetsOutput(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
export fun index_generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["MAGUS.md"]);
}
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.needs(index_generate);
}
export fun lint(ctx: magus\Context, args: [str]) > void {
    ctx.needs(generate);
}
export fun test(ctx: magus\Context, args: [str]) > void {}
`
	w.Magusfile(mf)

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	p := m.Get(".")
	require.NotNil(t, p, "root project")
	// The policy is set here rather than in the fixture's magus.project() table, so the
	// test reads one fact from the magusfile at a time: the chain and the writesFiles
	// footprint are static, and come from it.
	p.TargetPolicies = map[string]types.Target{"index-generate": {SkipCache: true}}

	magusMD := types.Glob{Pattern: "MAGUS.md"}
	assert.Contains(t, m.buildStep(p, "lint").Sources, magusMD,
		"lint composes index-generate two hops down; a stale MAGUS.md must move its key")
	assert.NotContains(t, m.buildStep(p, "index-generate").Sources, magusMD,
		"the skip_cache target's own step never replays, so keying it on its own output says nothing")
	assert.NotContains(t, m.buildStep(p, "test").Sources, magusMD,
		"a target composing nothing must not inherit another target's artifact")
}

// A composed target's editsExistingSource must reach the composer's
// Step.Updates, or MGS4007 blames the composer for the constituent's declared
// write: `generate` accused of modifying the CHANGELOG.md that changelog-generate
// declares and maintains.
func TestComposerInheritsAComposedTargetsUpdates(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
export fun changelog_generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["CHANGELOG.md"], editsExistingSource: true);
}
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.needs(ctx.glob("*-generate"));
}
export fun test(ctx: magus\Context, args: [str]) > void {}
`
	w.Magusfile(mf)

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	p := m.Get(".")
	require.NotNil(t, p, "root project")

	changelog := types.Glob{Pattern: "CHANGELOG.md"}
	assert.Contains(t, m.buildStep(p, "generate").Updates, changelog,
		"the composer runs the edit inside its own window, so the declaration covers it")
	assert.Contains(t, m.buildStep(p, "changelog-generate").Updates, changelog,
		"the declaring target keeps its own declaration")
	assert.NotContains(t, m.buildStep(p, "test").Updates, "CHANGELOG.md",
		"a target composing nothing must not inherit another target's declared write")
}

// Cross-project rooting and cycle termination, which the same-project fixture
// above cannot reach.
func TestChainSkipCacheOutputsCrossProjectAndCycle(t *testing.T) {
	lib := &types.Project{
		Path:           "libs/gb",
		TargetPolicies: map[string]types.Target{"index-generate": {SkipCache: true}},
		TargetOutputs:  map[string][]types.OutputRef{"index-generate": {{Glob: "MAGUS.md"}}},
	}
	root := &types.Project{
		Path:         ".",
		TargetChains: map[string][]types.ChainStep{"ci": {{Project: "libs/gb", Target: "index-generate"}}},
	}
	lookup := func(path string) *types.Project {
		if path == lib.Path {
			return lib
		}
		return nil
	}
	assert.Equal(t, types.MustParseGlobs("libs/gb/MAGUS.md"), types.ChainSkipCacheOutputs(root, "ci", lookup),
		"a cross-project step's output is rooted at the project that declares it")
	assert.Equal(t, []types.ChainStep{{Project: "libs/gb", Target: "index-generate"}},
		types.ChainSkipCacheSteps(root, "ci", lookup),
		"a gate the caller has to run carries the project that owns it")

	looped := &types.Project{
		Path:           ".",
		TargetPolicies: map[string]types.Target{"b": {SkipCache: true}},
		TargetOutputs:  map[string][]types.OutputRef{"b": {{Glob: "out.txt"}}},
		TargetChains:   map[string][]types.ChainStep{"a": {{Target: "b"}}, "b": {{Target: "a"}}},
	}
	assert.Equal(t, types.MustParseGlobs("out.txt"), types.ChainSkipCacheOutputs(looped, "a", nil))
	assert.Equal(t, []types.ChainStep{{Project: ".", Target: "b"}},
		types.ChainSkipCacheSteps(looped, "a", nil))
}

// The two walks split where they treat a nested skip_cache target differently.
// Running `generate` runs the `index-generate` inside it, so only the covering one is
// a gate to invoke, while the key needs the inner one's artifact because that is where
// the bytes a stale replay would miss actually live.
func TestChainSkipCacheStepsDropsAGateItsCallerAlreadyCovers(t *testing.T) {
	p := &types.Project{
		Path: ".",
		TargetPolicies: map[string]types.Target{
			"generate":       {SkipCache: true},
			"index-generate": {SkipCache: true},
		},
		TargetOutputs: map[string][]types.OutputRef{"index-generate": {{Glob: "MAGUS.md"}}},
		TargetChains: map[string][]types.ChainStep{
			"lint":     {{Target: "generate"}},
			"generate": {{Target: "index-generate"}},
		},
	}
	assert.Equal(t, []types.ChainStep{{Project: ".", Target: "generate"}},
		types.ChainSkipCacheSteps(p, "lint", nil),
		"descending past generate would run index-generate a second time")
	assert.Equal(t, types.MustParseGlobs("MAGUS.md"), types.ChainSkipCacheOutputs(p, "lint", nil),
		"the artifact lives on the inner target, so keying stops at neither")
}

// Root `ci` reaches `generate` through `lint` and again through `security`, and
// `security` is a gate in its own right. Emitting both runs `generate` once on its own
// and once more inside security's body.
func TestChainSkipCacheStepsDropsAGateUnderAnotherGate(t *testing.T) {
	policies := map[string]types.Target{"generate": {SkipCache: true}, "security": {SkipCache: true}}
	outputs := map[string][]types.OutputRef{"generate": {{Glob: "MAGUS.md"}}}

	p := &types.Project{
		Path:           ".",
		TargetPolicies: policies,
		TargetOutputs:  outputs,
		TargetChains: map[string][]types.ChainStep{
			"ci":       {{Target: "lint"}, {Target: "security"}},
			"lint":     {{Target: "generate"}},
			"security": {{Target: "generate"}},
		},
	}
	assert.Equal(t, []types.ChainStep{{Project: ".", Target: "security"}},
		types.ChainSkipCacheSteps(p, "ci", nil),
		"security runs generate itself, so running both runs generate twice")

	noSecurity := &types.Project{
		Path:           ".",
		TargetPolicies: policies,
		TargetOutputs:  outputs,
		TargetChains: map[string][]types.ChainStep{
			"ci":   {{Target: "lint"}},
			"lint": {{Target: "generate"}},
		},
	}
	assert.Equal(t, []types.ChainStep{{Project: ".", Target: "generate"}},
		types.ChainSkipCacheSteps(noSecurity, "ci", nil),
		"with nothing above it, generate is the gate to run")
}

// A skip_cache target that maintains nothing is not a gate. image-build opts out
// because it pushes a signed digest per invocation, and a composer that replays has
// no artifact of its to validate, so running it would buy a side effect and an eight
// minute docker build for no verdict.
func TestChainSkipCacheStepsSkipsATargetThatMaintainsNoArtifact(t *testing.T) {
	p := &types.Project{
		Path: ".",
		TargetPolicies: map[string]types.Target{
			"image-build":    {SkipCache: true},
			"index-generate": {SkipCache: true},
		},
		TargetOutputs: map[string][]types.OutputRef{"index-generate": {{Glob: "MAGUS.md"}}},
		TargetChains:  map[string][]types.ChainStep{"ci": {{Target: "image-build"}, {Target: "index-generate"}}},
	}
	assert.Equal(t, []types.ChainStep{{Project: ".", Target: "index-generate"}},
		types.ChainSkipCacheSteps(p, "ci", nil))
}

// The acceptance behavior skip_cache promises: a target the magusfile says always
// runs must run even when the target that composes it replays. Counted through a
// spell invoker, following TestRun_RaceReexecutesCachedTarget.
func TestRun_CachedComposerStillRunsItsSkipCacheGate(t *testing.T) {
	var composer, gate atomic.Int32
	spellName := register.Spell(t, "zzz-gate-test-spell",
		spells.WithTargets("composer", "gate"),
		spells.WithInvoker(func(_ context.Context, req spells.InvokeRequest) (any, error) {
			switch req.Target {
			case "composer":
				composer.Add(1)
			case "gate":
				gate.Add(1)
			}
			return nil, nil
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	p := m.Get(".")
	require.NotNil(t, p, "root project")
	// The policy and the chain are set on the loaded project, not stated in a magusfile,
	// so the test pins the gate rule over exactly this table.
	p.TargetPolicies = map[string]types.Target{"gate": {SkipCache: true}}
	p.TargetChains = map[string][]types.ChainStep{"composer": {{Target: "gate"}}}
	// The artifact is what makes it a gate rather than a side effect to leave alone.
	p.TargetOutputs = map[string][]types.OutputRef{"gate": {{Glob: "GATE.md"}}}

	ctx := context.Background()
	targets := []types.Target{{Path: ".", Name: "composer"}}

	require.NoError(t, m.Run(ctx, targets), "first run")
	assert.Equal(t, int32(1), composer.Load(), "first run: the composer executes")
	assert.Equal(t, int32(1), gate.Load(),
		"a miss runs the skip_cache member before the key, and the body's TargetRuns skips it")

	require.NoError(t, m.Run(ctx, targets), "second run")
	assert.Equal(t, int32(1), composer.Load(), "second run: the composer replays")
	assert.Equal(t, int32(2), gate.Load(), "a replayed composer must still run its gate")

	require.NoError(t, m.Run(ctx, targets, WithCache(false)), "third run (--no-cache)")
	assert.Equal(t, int32(2), composer.Load(), "--no-cache re-executes the composer")
	assert.Equal(t, int32(3), gate.Load(),
		"--no-cache still stores the entry, so the skip_cache member still runs before its key")
}

// The first run after a change must be stored. The composer's key holds its skip_cache
// member's artifact, so a member left for the body to run rewrote a key input mid-run and
// the run was refused a cache entry; every change then cost two full executions.
func TestRun_FirstRunAfterAChangeIsStoredWhenASkipCacheMemberRewritesItsArtifact(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	artifact := filepath.Join(root, "GATE.md")
	var composer atomic.Int32
	spellName := register.Spell(t, "zzz-gate-first-run-spell",
		spells.WithTargets("composer", "gate"),
		spells.WithInvoker(func(_ context.Context, req spells.InvokeRequest) (any, error) {
			if req.Target == "composer" {
				composer.Add(1)
			}
			// Both write it, as a composer whose chain runs the gate does.
			return nil, os.WriteFile(artifact, []byte("fresh\n"), 0o644)
		}),
	)
	require.NoError(t, os.WriteFile(artifact, []byte("stale\n"), 0o644))

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	p := m.Get(".")
	require.NotNil(t, p, "root project")
	p.TargetPolicies = map[string]types.Target{"gate": {SkipCache: true}}
	p.TargetChains = map[string][]types.ChainStep{"composer": {{Target: "gate"}}}
	p.TargetOutputs = map[string][]types.OutputRef{"gate": {{Glob: "GATE.md"}}}

	targets := []types.Target{{Path: ".", Name: "composer"}}
	require.NoError(t, m.Run(context.Background(), targets), "first run")
	require.NoError(t, m.Run(context.Background(), targets), "second run")
	assert.Equal(t, int32(1), composer.Load(), "the first run was stored, so the second replays")
}

// TestCheckOnlyTargetNeverReplaysAGeneratedTreeItDoesNotOwn reproduces harness gap 8.
// proto's lint inherits the project's gen/**, which generate declares. lint ran beside a
// drift-failing generate and recorded the stale tree; after `generate:rw` and a commit,
// each `affected ci` replayed lint first, which wrote the stale tree back, and generate's
// drift check failed again on the same key until a run happened to miss lint.
func TestCheckOnlyTargetNeverReplaysAGeneratedTreeItDoesNotOwn(t *testing.T) {
	var lint atomic.Int32
	spellName := register.Spell(t, "zzz-foreign-output-spell",
		spells.WithTargets("lint", "generate"),
		spells.WithInvoker(func(_ context.Context, req spells.InvokeRequest) (any, error) {
			if req.Target == "lint" {
				lint.Add(1)
			}
			return nil, nil
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	generated := w.Write("gen/api.pb.go", "stale\n")

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	p := m.Get(".")
	require.NotNil(t, p, "root project")
	p.Outputs = []types.Glob{{Pattern: "gen/**"}}
	p.TargetOutputs = map[string][]types.OutputRef{"generate": {{Glob: "gen/**"}}}

	assert.Empty(t, m.buildStep(p, "lint").ForeignOutputs,
		"a spell op run on its own may be the one writing what its spell provides")
	// proto's lint is a magusfile export wrapping buf-lint; only the export is carved.
	p.MagusfileTargets = append(p.MagusfileTargets, "lint", "generate")
	assert.Equal(t, []types.Glob{{Pattern: "gen/**"}}, m.buildStep(p, "lint").ForeignOutputs)
	assert.Empty(t, m.buildStep(p, "generate").ForeignOutputs, "a target never treats its own declaration as foreign")

	targets := []types.Target{{Path: ".", Name: "lint"}}
	require.NoError(t, m.Run(context.Background(), targets), "first lint")
	require.NoError(t, os.WriteFile(generated, []byte("regenerated\n"), 0o644))
	require.NoError(t, m.Run(context.Background(), targets), "second lint")

	assert.Equal(t, int32(1), lint.Load(), "the second lint replays")
	got, err := os.ReadFile(generated)
	require.NoError(t, err)
	assert.Equal(t, "regenerated\n", string(got), "lint's hit wrote its stale copy of generate's output")
}

// TestComposerKeepsTheOutputsOfWhatItComposes: a composer inherits the baseline the same
// way, but the targets it runs with ctx.needs write inside its window, so their outputs
// stay its own to record and restore.
func TestComposerKeepsTheOutputsOfWhatItComposes(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/**"]);
}
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.needs(generate);
}
export fun lint(ctx: magus\Context, args: [str]) > void {}
`
	w.Magusfile(mf)
	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	p := m.Get(".")
	require.NotNil(t, p, "root project")
	p.Outputs = []types.Glob{{Pattern: "gen/**"}, {Pattern: "dist/**"}}

	assert.Empty(t, m.buildStep(p, "build").ForeignOutputs)
	assert.Equal(t, []types.Glob{{Pattern: "gen/**"}}, m.buildStep(p, "lint").ForeignOutputs,
		"only the overlapping declaration is foreign; dist/** stays lint's")

	// A chain step in a project that does not resolve could be a writer this step runs, so
	// a chain walked in part carves out nothing.
	p.TargetChains["lint"] = []types.ChainStep{{Project: "missing", Target: "generate"}}
	assert.Empty(t, m.buildStep(p, "lint").ForeignOutputs)
}

// TestStepKeysOnTheBinaryOnlyWhenItsBodyAsksIt pins harness gap 8b: docs content-generate
// renders the rules pages from magus\describe.rule(), the running binary's catalog, so a
// binary rebuilt with new rules left the entry keyed on unchanged sources replaying the
// old pages. A target reaching magus\describe or a nested magus, directly, through a
// helper, or through an imported module's function, keys on the binary's catalogs;
// nothing else does, and no key carries the build itself.
func TestStepKeysOnTheBinaryOnlyWhenItsBodyAsksIt(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
import "./lib/index" as index;
import "fs";
export fun rules_generate(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["rules.md"]);
    final rules = magus\describe.rule();
    fs\writeFile("rules.md", "{rules.len()}");
}
export fun index_generate(ctx: magus\Context, args: [str]) > void !> any {
    index\render(".");
}
export fun nested(ctx: magus\Context, args: [str]) > void !> any {
    helper();
}
fun helper() > void !> any {
    magus\run(["build"]);
}
export fun build(ctx: magus\Context, args: [str]) > void !> any {
    index\plain();
    fs\writeFile("out.txt", "built");
}
`
	const lib = `namespace index;
import "magus";
import "fs";
export fun render(project: str) > void !> any {
    fs\writeFile("MAGUS.md", magus\describe.graphMarkdown([project]));
}
export fun plain() > void {}
`
	w.Magusfile(mf)
	w.Write("lib/index.buzz", lib)
	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	p := m.Get(".")
	require.NotNil(t, p, "root project")

	catalogs := answerCatalogs()
	require.NotEmpty(t, catalogs)
	for _, target := range []string{"rules-generate", "index-generate", "nested"} {
		assert.Equal(t, catalogs, m.buildStep(p, target).Catalogs, target)
		_, lines, err := m.ComputeTargetKey(context.Background(), ".", target, nil)
		require.NoError(t, err, target)
		assert.Contains(t, lines, "catalogs:"+catalogs, "describe target --cache must mint the key a run does: %s", target)
		// A rebuild moves the build and nothing else here, so the build must not key it.
		for _, line := range lines {
			assert.NotContains(t, line, buildinfo.Build(), "a rebuilt binary with unchanged catalogs replays: %s", target)
		}
	}
	assert.Empty(t, m.buildStep(p, "build").Catalogs, "a target that never asks the binary keeps its key when the catalogs change")
	_, lines, err := m.ComputeTargetKey(context.Background(), ".", "build", nil)
	require.NoError(t, err)
	assert.NotContains(t, lines, "catalogs:"+catalogs)
}

// TestDriftGateVerifiesItsOutputsOnlyWithoutWrite: a target that declares outputs and
// branches on rw is a drift gate when run without rw, so its hit must find its outputs as
// the entry recorded them (cache.Step.VerifyOutputs). Under rw it writes them, and a
// build that never reads rw keeps restoring its outputs on a hit.
func TestDriftGateVerifiesItsOutputsOnlyWithoutWrite(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/**"]);
    if (ctx.hasCharm("rw")) { return; }
}
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["dist/**"]);
}
export fun lint(ctx: magus\Context, args: [str]) > void {
    if (ctx.hasCharm("rw")) { return; }
}
`
	w.Magusfile(mf)
	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	p := m.Get(".")
	require.NotNil(t, p, "root project")

	keyed := func(target string, charms ...string) cache.Step {
		step := m.buildStep(p, target)
		applyRunKeying(&step, p, config.SpellsConfig{}, nil, nil, charms)
		return step
	}
	assert.True(t, keyed("generate").VerifyOutputs, "the check form compares its outputs")
	assert.False(t, keyed("generate", types.CharmReadWrite).VerifyOutputs, "the rw form writes them")
	assert.False(t, keyed("build").VerifyOutputs, "a build that never reads rw restores its outputs")
	assert.False(t, keyed("lint").VerifyOutputs, "a target declaring no outputs has none to verify")
}

// TestDriftGateDetectionIgnoresWhichFileDeclaresWhat: the rw branch may sit in an earlier
// file than the outputs it guards, and the target is still a drift gate.
func TestDriftGateDetectionIgnoresWhichFileDeclaresWhat(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Write("magusfiles/a.buzz", `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    if (ctx.hasCharm("rw")) { return; }
}
`)
	w.Write("magusfiles/b.buzz", `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/**"]);
}
`)
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	p := m.Get(".")
	require.NotNil(t, p, "root project")

	step := m.buildStep(p, "generate")
	applyRunKeying(&step, p, config.SpellsConfig{}, nil, nil, nil)
	assert.True(t, step.VerifyOutputs)
}

// TestWriteGrantKeysOnlyAStepThatReadsIt pins the charm half of keying only what changes
// behavior: a default rw run of a check-only target shares the entry a ci run (rw
// stripped) mints, while a target that branches on rw, edits in place, or composes one
// that does keeps the two apart.
func TestWriteGrantKeysOnlyAStepThatReadsIt(t *testing.T) {
	w := testkit.NewWorkspace(t)
	const mf = `import "magus";
export fun check(ctx: magus\Context, args: [str]) > void {}
export fun gen(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/**"]);
    if (ctx.hasCharm("rw")) { return; }
}
export fun tidy(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["*.txt"], editsExistingSource: true);
}
export fun outer(ctx: magus\Context, args: [str]) > void {
    ctx.needs(gen);
}
export fun built(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["dist/**"]);
}
`
	w.Magusfile(mf)
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	key := func(target string, charms ...string) string {
		k, _, err := m.ComputeTargetKey(context.Background(), ".", target, charms)
		require.NoError(t, err, target)
		return k
	}
	for _, target := range []string{"check", "built"} {
		assert.Equal(t, key(target), key(target, types.CharmReadWrite), "%s never reads rw", target)
		assert.Equal(t, key(target), key(target, types.CharmUpdate), "%s never reads update", target)
		assert.Equal(t, key(target), key(target, types.CharmCD), "%s never reads cd", target)
	}
	for _, target := range []string{"gen", "tidy", "outer"} {
		assert.NotEqual(t, key(target), key(target, types.CharmReadWrite), "%s reads rw", target)
	}
}

// TestCharmKeysOnlyAGeneratorThatReadsIt: generate:gha replays plain
// generate's entry for a generator whose chain never reads gha. One that
// reads it in its body, a same-file helper or a needed target keys on it.
func TestCharmKeysOnlyAGeneratorThatReadsIt(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile(`import "magus";
export fun plain(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/plain.txt"]);
}
export fun reports(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/reports.txt"]);
    if (ctx.hasCharm("gha")) { return; }
}
fun summarize(ctx: magus\Context) > void {
    if (ctx.hasCharm("gha")) { return; }
}
export fun helped(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/helped.txt"]);
    summarize(ctx);
}
export fun composed(ctx: magus\Context, args: [str]) > void {
    ctx.needs(reports);
}
`)
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	key := func(target string, charms ...string) string {
		k, _, err := m.ComputeTargetKey(context.Background(), ".", target, charms)
		require.NoError(t, err, target)
		return k
	}
	assert.Equal(t, key("plain"), key("plain", types.CharmGHA), "plain never reads gha")
	assert.Equal(t, key("plain"), key("plain", types.CharmGHA, types.CharmReadWrite),
		"plain reads neither charm")
	assert.NotEqual(t, key("reports"), key("reports", types.CharmGHA), "reports branches on gha")
	assert.NotEqual(t, key("helped"), key("helped", types.CharmGHA), "helped reads gha in a helper")
	assert.NotEqual(t, key("composed"), key("composed", types.CharmGHA), "composed needs a reader")
}

// TestInputsDynamicArgIsLoadError guards the loud-rejection contract: a
// magus.inputs/outputs call with a non-literal (computed) argument is a hard load
// error, because a computed footprint is invisible to the static cache read.
func TestInputsDynamicArgIsLoadError(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    final extra = "gen/**";
    ctx.readsFiles([extra]);
}
`
	w.Magusfile(mf)

	_, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.Error(t, err, "Open must reject a computed magus.inputs argument")
	assert.Contains(t, err.Error(), "literal arguments", "error should explain the literal requirement")
	assert.Contains(t, err.Error(), "build", "error should name the offending target")
}

// TestComputedExecOverrideLoadsForALibraryCaller is the negative control for the test
// above, and the regression guard for a bug only a library caller saw: the same
// rejection scoped on a per-target skip_cache policy passes on the CLI path (where
// magus.project() has been evaluated and policies are loaded) and fails everywhere else,
// because an unevaluated project reads as cacheable. A computed ctx.withEnv is the shape
// that tripped it: it must load, with or without the interpreter linked in.
func TestComputedExecOverrideLoadsForALibraryCaller(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const mf = `import "magus";
import "magus/spell/go";
export fun build(ctx: magus\Context, args: [str]) > void !> any {
    final env = mut {"GOOS": "linux"};
    go["go-build"](ctx.withEnv(env), {});
}
`
	w.Magusfile(mf)

	_, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "a computed ctx.withEnv must not be a load error")
}

func TestDiagCollectorCollects(t *testing.T) {
	d := &diagCollector{} // nil report writer: Record must still collect
	d.Record(types.DiagnosticEvent{Unit: "a:build", Code: types.ExecDenied})
	d.Record(types.DiagnosticEvent{Unit: "b:test", Code: types.RaceDetected})

	snap := d.snapshot()
	assert.Len(t, snap, 2)
	// snapshot is a copy: mutating it must not affect the collector.
	snap[0].Unit = "mutated"
	assert.Equal(t, "a:build", d.snapshot()[0].Unit)
}

// TestWithTargetDeadlineIsOffByDefault pins the default: a zero timeout must
// not wrap the context at all. A deadline set near a legitimate target's
// runtime fails builds that were fine, so opting in is the user's call.
func TestWithTargetDeadlineIsOffByDefault(t *testing.T) {
	t.Parallel()
	m := &Magus{}

	ctx, cancel := m.withTargetDeadline(t.Context(), types.Target{})
	defer cancel()

	_, ok := ctx.Deadline()
	assert.False(t, ok, "no timeout configured means no deadline")
	require.NoError(t, ctx.Err())
}

// assertDeadlineBudget asserts ctx's deadline encodes exactly want, given instants
// taken either side of the call that produced it. The deadline is stamped now+want
// for a now somewhere in [before, after], so the pair brackets it whatever the
// scheduler does; comparing against a single time.Now() would instead be asserting
// how promptly this goroutine got scheduled.
func assertDeadlineBudget(t *testing.T, ctx context.Context, before, after time.Time, want time.Duration) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	require.True(t, ok, "a configured timeout must set a deadline")
	assert.WithinRange(t, deadline, before.Add(want), after.Add(want))
}

func TestWithTargetDeadlineBoundsATarget(t *testing.T) {
	t.Parallel()
	m := &Magus{cfg: config.Config{TargetTimeout: 50 * time.Millisecond}}

	before := time.Now()
	ctx, cancel := m.withTargetDeadline(t.Context(), types.Target{})
	after := time.Now()
	defer cancel()

	assertDeadlineBudget(t, ctx, before, after, 50*time.Millisecond)

	<-ctx.Done()
	assert.ErrorIs(t, ctx.Err(), context.DeadlineExceeded,
		"a target that outruns its budget is cancelled, which the VM samples on loop back edges")
}

// TestWithTargetDeadlineCancelReleasesTheTimer guards the leak: every handler
// defers the returned cancel, and the no-timeout path must return a callable
// one rather than nil.
func TestWithTargetDeadlineCancelReleasesTheTimer(t *testing.T) {
	t.Parallel()
	for _, timeout := range []time.Duration{0, time.Minute} {
		m := &Magus{cfg: config.Config{TargetTimeout: timeout}}
		_, cancel := m.withTargetDeadline(t.Context(), types.Target{})
		require.NotNil(t, cancel)
		assert.NotPanics(t, func() { cancel() })
		assert.NotPanics(t, func() { cancel() }, "cancel is idempotent")
	}
}

// A target's own ceiling bounds it with no workspace-wide timeout configured, which
// is the ordinary case: target_timeout is off by default and a per-target ceiling is
// opted into one target at a time.
func TestWithTargetDeadlineHonorsTheTargetsOwnCeiling(t *testing.T) {
	t.Parallel()
	m := &Magus{}

	before := time.Now()
	ctx, cancel := m.withTargetDeadline(t.Context(), types.Target{Timeout: "50ms"})
	after := time.Now()
	defer cancel()

	assertDeadlineBudget(t, ctx, before, after, 50*time.Millisecond)
}

// The TIGHTER of the two wins in both directions. A workspace-wide runaway guard and
// a target that declares its own budget are answering different questions, and
// letting either override the other would silently widen one of them.
func TestWithTargetDeadlineTakesTheTighterOfTheTwo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		workspace time.Duration
		declared  string
		want      time.Duration
	}{
		{"target is tighter", time.Hour, "50ms", 50 * time.Millisecond},
		{"workspace is tighter", 50 * time.Millisecond, "1h", 50 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Magus{cfg: config.Config{TargetTimeout: tc.workspace}}
			before := time.Now()
			ctx, cancel := m.withTargetDeadline(t.Context(), types.Target{Timeout: tc.declared})
			after := time.Now()
			defer cancel()

			assertDeadlineBudget(t, ctx, before, after, tc.want)
		})
	}
}

// gateDrift answers for a drift-gated target, so the distinction that matters is
// "no VCS to check against" (a legitimate pass) versus "the check could not run"
// (which must not be reported as clean). These pin that split; collapsing them is
// how the gate previously failed open.
// gateDriftFixture builds the minimum Magus the gate needs: it resolves the VCS from
// the WORKSPACE ROOT (not the project dir), so the root is what a test has to set.
func gateDriftFixture(t *testing.T) (*Magus, *types.Project) {
	t.Helper()
	dir := t.TempDir()
	return &Magus{ws: &types.Workspace{Root: dir}}, &types.Project{Path: ".", Dir: dir}
}

// driftingFixture is gateDriftFixture plus a declared output the target actually moves.
// The VCS is only consulted once something drifted (there is nothing to attribute
// otherwise), so a test about the VCS half has to produce drift first or it never gets
// there.
func driftingFixture(t *testing.T) (*Magus, *types.Project, func() error) {
	t.Helper()
	m, p := gateDriftFixture(t)
	p.Outputs = types.MustParseGlobs("out.txt")
	path := filepath.Join(p.Dir, "out.txt")
	require.NoError(t, os.WriteFile(path, []byte("before"), 0o644))
	return m, p, func() error { return os.WriteFile(path, []byte("after"), 0o644) }
}

// TestDeclaresOutputFollowsTheChain pins the libs/* shape: generate declares nothing and
// composes an index-generate that writes MAGUS.md. Asking only about generate's own refs
// left it ungated, so CI regenerated a stale index without rw and passed.
func TestDeclaresOutputFollowsTheChain(t *testing.T) {
	t.Parallel()
	p := &types.Project{
		Path: "libs/a",
		TargetChains: map[string][]types.ChainStep{
			"generate": {{Target: "preflight"}, {Target: "index-generate", CallIndex: 1}},
			"ci":       {{Target: "lint"}},
		},
		TargetOutputs: map[string][]types.OutputRef{"index-generate": {{Glob: "MAGUS.md"}}},
	}

	assert.True(t, declaresOutput(p, "generate"), "a composed writer makes its composer write")
	assert.True(t, declaresOutput(p, "index-generate"))
	assert.False(t, declaresOutput(p, "ci"), "a chain that reaches no writer declares nothing")
	assert.True(t, declaresOutput(&types.Project{Outputs: types.MustParseGlobs("gen/**")}, "ci"),
		"project-wide outputs cover every target")
}

func TestGateDriftSkipsWhenVCSDisabled(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "false")
	m, p := gateDriftFixture(t)

	ran := false
	err := m.gateDrift(t.Context(), p, "generate", types.DriftFail, func() error { ran = true; return nil })

	require.NoError(t, err, "no VCS means nothing to diff against, so the check does not apply")
	require.True(t, ran, "the target still runs; only the drift check is skipped")
}

// An unversioned tree is the "container build, extracted tarball" case the gate promises to
// no-op on. It is NOT reached through a nil driver: Resolve falls back to git and reports
// VCSSourceDefault, so testing res.VCS alone leaves the promised no-op unreachable and the
// gate hard-fails with "git could not report working-tree status" on a directory that was
// never a repository.
func TestGateDriftSkipsWhenNothingClaimsTheRoot(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "")
	t.Setenv("MAGUS_VCS_NAME", "")
	m, p := gateDriftFixture(t)

	ran := false
	err := m.gateDrift(t.Context(), p, "generate", types.DriftFail, func() error { ran = true; return nil })

	require.NoError(t, err, "an unversioned tree has nothing to diff against; the gate must not fail")
	require.True(t, ran)
}

func TestGateDriftErrorsOnUnresolvableVCS(t *testing.T) {
	t.Setenv("MAGUS_VCS_NAME", "nosuchvcs")
	m, p, drift := driftingFixture(t)

	err := m.gateDrift(t.Context(), p, "generate", types.DriftFail, drift)

	require.Error(t, err, "an unknown MAGUS_VCS_NAME is misconfiguration, not an absent VCS")
	require.Contains(t, err.Error(), "drift-gated",
		"the message must name the guarantee that could not be honored, not just the VCS failure")
}

// An UNTRACKED output cannot be stale: a bundle, a dist/ tree, anything the build rewrites
// every run has no committed form to disagree with. This was the gate's first false
// positive when it became default-on: `console:ci` failed on its own gen/sw.js, which is
// gitignored and rewritten by design.
//
// The temp dir here is not a repository, so no backend claims it and the gate returns
// before the tracked-file question. That is the same no-op an unversioned tree gets, which
// is what makes an artifact-only project safe by construction rather than by policy.
func TestGateDriftIgnoresUntrackedOutput(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "")
	t.Setenv("MAGUS_VCS_NAME", "")
	m, p, drift := driftingFixture(t)

	require.NoError(t, m.gateDrift(t.Context(), p, "build", types.DriftFail, drift),
		"an output with no committed form behind it is a build artifact, not drift")
}

// Nothing moved, so there is nothing to attribute and no reason to consult the VCS at all.
// This is the half hashing bought: detection no longer depends on the VCS, so a broken one
// cannot fail a run whose outputs are all exactly where they were.
func TestGateDriftIgnoresBrokenVCSWhenNothingMoved(t *testing.T) {
	t.Setenv("MAGUS_VCS_NAME", "nosuchvcs")
	m, p := gateDriftFixture(t)
	p.Outputs = types.MustParseGlobs("out.txt")
	require.NoError(t, os.WriteFile(filepath.Join(p.Dir, "out.txt"), []byte("stable"), 0o644))

	err := m.gateDrift(t.Context(), p, "generate", types.DriftFail, func() error { return nil })

	require.NoError(t, err, "unmoved bytes are not drift, whatever the VCS is doing")
}

func TestGateDriftPropagatesTargetError(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "false")
	m, p := gateDriftFixture(t)

	want := errors.New("target blew up")
	err := m.gateDrift(t.Context(), p, "generate", types.DriftFail, func() error { return want })

	require.ErrorIs(t, err, want, "the target's own failure is returned before any drift check")
}

// TestCurrentRevisionNoVCS pins CurrentRevision's no-VCS behavior directly: a disabled
// VCS yields ("", false), never an error: the caller (executeStages) always has a
// value to stamp onto every step, and "unknown" is the correct answer, not a failure.
func TestCurrentRevisionNoVCS(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "false")

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	_, revision, dirty := m.CurrentRevision(t.Context())
	assert.Empty(t, revision)
	assert.False(t, dirty)
}

// TestCurrentRevisionWithVCS pins the success path CurrentRevisionNoVCS does not
// reach: a real git repo yields meta.ID/meta.IsDirty verbatim as (revision, dirty).
func TestCurrentRevisionWithVCS(t *testing.T) {
	repo := testkit.NewRepository(t, nil)
	root := repo.Root()
	writeCommit(t, repo, "magusfile.buzz", "")
	// Open creates the .magus cache dir as a side effect; untracked, it would
	// otherwise read as an uncommitted change unrelated to anything this test
	// does. Ignore it before the "clean tree" assertion below.
	writeCommit(t, repo, ".gitignore", ".magus/\n")
	head := repo.Head()

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	_, revision, dirty := m.CurrentRevision(t.Context())
	assert.Equal(t, head, revision, "CurrentRevision must pass meta.ID through verbatim")
	assert.False(t, dirty, "a freshly committed tree is clean")

	repo.Magusfile("x")
	_, revision, dirty = m.CurrentRevision(t.Context())
	assert.Equal(t, head, revision, "an uncommitted edit does not move HEAD")
	assert.True(t, dirty, "an uncommitted edit must report dirty")
}

// TestRun_NoVCSLeavesRevisionEmpty drives the real Run path (executeStages -> recordOutput)
// in a workspace with VCS disabled: the persisted descriptor's Revision must be empty and
// Dirty false, and recording it must raise nothing: a missing revision is "unknown", the
// same silent no-op verifyReadOnly's VCS resolution already treats it as.
func TestRun_NoVCSLeavesRevisionEmpty(t *testing.T) {
	t.Setenv("MAGUS_VCS_ENABLED", "false")

	spellName := register.Spell(t, "zzz-no-vcs-revision-test-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			return nil, nil
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	ctx := context.Background()
	targets := []types.Target{{Path: ".", Name: "build"}}
	require.NoError(t, m.Run(ctx, targets))

	key, _, err := m.ComputeTargetKey(ctx, ".", "build", nil)
	require.NoError(t, err, "ComputeTargetKey")
	desc, err := m.OutputDescriptorByRef(ctx, cache.PortableRef(key))
	require.NoError(t, err, "OutputDescriptorByRef")
	assert.Empty(t, desc.Revision, "no VCS: revision is unknown, not an error")
	assert.False(t, desc.Dirty)
}

func TestDryRunShowsEffectiveTestCharms(t *testing.T) {
	var traced, executed [][]string
	spellName := register.Spell(t, "zzz-dry-run-charms-spell",
		spells.WithTargets("test"),
		spells.WithTargetCharms(map[string][]string{"test": {types.CharmIntegration, types.CharmE2E}}),
		spells.WithInvoker(func(ctx context.Context, _ spells.InvokeRequest) (any, error) {
			if types.Tracing(ctx) {
				traced = append(traced, types.CharmsFromContext(ctx))
			} else {
				executed = append(executed, types.CharmsFromContext(ctx))
			}
			return nil, nil
		}),
	)
	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(t.Context(), w.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })

	targets := []types.Target{{Path: ".", Name: "test"}}
	for _, tc := range []struct {
		name   string
		charms []string
		want   []string
	}{
		{name: "plain"},
		{name: "integration", charms: []string{"integration"}, want: []string{"integration"}},
		{name: "e2e", charms: []string{"E2E"}, want: []string{"e2e"}},
		{name: "combined", charms: []string{"integration", "E2E"}, want: []string{"integration", "e2e"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			traced, executed = nil, nil
			require.NoError(t, m.Run(t.Context(), targets, WithCharms(tc.charms...), WithDryRun()))
			require.NoError(t, m.Run(t.Context(), targets, WithCharms(tc.charms...), WithCache(false)))
			require.Equal(t, [][]string{tc.want}, executed)
			assert.Equal(t, executed, traced)
		})
	}
}

func TestRun_WritesEachDegradedCauseItMetOnce(t *testing.T) {
	spellName := register.Spell(t, "zzz-degraded-run-record-spell",
		spells.WithTargets("build", "test"),
		spells.WithInvoker(func(ctx context.Context, _ spells.InvokeRequest) (any, error) {
			types.NoteDegraded(ctx, slog.New(slog.DiscardHandler), types.CapacityNotArbitrated, "no broker answered")
			return nil, nil
		}),
	)
	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(t.Context(), w.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	require.NoError(t, m.Run(t.Context(), []types.Target{{Path: ".", Name: "build"}, {Path: ".", Name: "test"}}))

	raw, err := os.ReadFile(filepath.Join(m.CacheDir(), "degraded.jsonl"))
	require.NoError(t, err)
	var recs []types.DegradedRecord
	var codes []types.DiagnosticCode
	for line := range strings.Lines(string(raw)) {
		var rec types.DegradedRecord
		require.NoError(t, codecjson.Unmarshal([]byte(line), &rec))
		recs = append(recs, rec)
		if rec.Code != types.CapacityNotArbitrated && rec.Code != "" {
			continue
		}
		codes = append(codes, rec.Code)
	}
	assert.Equal(t, []types.DiagnosticCode{"", types.CapacityNotArbitrated}, codes, "the run's line, then the cause once: %v", recs)
	assert.NotEmpty(t, recs[0].Run)
}

func TestRun_WritesItsDegradedRecordWithCacheWritesOff(t *testing.T) {
	spellName := register.Spell(t, "zzz-degraded-run-record-immutable-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) { return nil, nil }),
	)
	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(t.Context(), w.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	no := false
	m.cfg.Cache.Write.Enabled = &no

	require.NoError(t, m.Run(t.Context(), []types.Target{{Path: ".", Name: "build"}}))
	assert.FileExists(t, filepath.Join(m.CacheDir(), "degraded.jsonl"),
		"the advice reads a stage with no record as one that never recorded, so cache writes off still write it")
}

// The affected fallback selects EVERY project when the VCS cannot produce a changed-file
// set. That is the safe direction, but it silently turns an incremental run into a full
// build, so RunAffected announces it. ExpandAffected has always returned the signal;
// every one of its five callers discarded it, which is the gap this pins.
func TestExpandAffectedSignalsFallbackWithoutVCS(t *testing.T) {
	root := mkGlobalWS(t, "build")

	m, err := Open(t.Context(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)

	targets, source, fellBack, err := m.ExpandAffected(t.Context(), "build", "")

	require.NoError(t, err, "an uncomputable diff is a fallback, not a failure")
	require.True(t, fellBack, "a workspace with no VCS cannot diff, so every project is selected")
	require.NotEmpty(t, targets, "the fallback selects everything rather than nothing")
	require.NotEmpty(t, source, "source carries the reason, which is what the warning shows the user")
}

func TestRunOptions(t *testing.T) {
	var r run
	WithDryRun()(&r)
	assert.True(t, r.DryRun, "WithDryRun: DryRun = false, want true")
	WithCharms("write", "debug")(&r)
	assert.Equal(t, []string{"write", "debug"}, r.Charms)
	WithBaseRef("main")(&r)
	assert.Equal(t, "main", r.BaseRef)
	WithSpellFilter("go")(&r)
	assert.Equal(t, "go", r.Spell)
	WithVolatilityRetry(false)(&r)
	assert.False(t, r.VolatilityRetry, "WithVolatilityRetry(false): VolatilityRetry = true, want false")
	WithCache(false)(&r)
	assert.False(t, r.Cache, "WithCache(false): Cache = true, want false")
}

type magusSuite struct{ suite.Suite }

func TestMagusSuite(t *testing.T) { suite.Run(t, new(magusSuite)) }

func (s *magusSuite) TestApplyRunOptionsDefaultsToCachingAndRetry() {
	r := applyRunOptions(nil)
	s.True(r.Cache)
	s.True(r.VolatilityRetry)
}

func TestWithWrite_SetsWriteCharm(t *testing.T) {
	var r run
	WithWrite()(&r)
	assert.Equal(t, []string{"rw"}, r.Charms)
}

// TestOutputWatchDirsSpansOwnerRoots pins the reason outputWatchDirs returns directories
// instead of globs: one target's outputs can now land in two different project roots, so
// a cross-project glob must resolve against the OWNER's dir. Resolving it against the
// writer's would watch a path that does not exist, and the previous behavior (dropping
// it) left the one file two projects can both write as the only output the race,
// overlap, replay, and missing-dependency checks never looked at.
func TestOutputWatchDirsSpansOwnerRoots(t *testing.T) {
	m, _ := writeCrossOutputWorkspace(t)
	producer := m.Get("producer")
	require.NotNil(t, producer)

	dirs := outputWatchDirs(m.ws, producer, "build")

	assert.Equal(t, []string{filepath.Join(m.Root(), "site")}, dirs,
		"the watched dir is the OWNER's tree, not the declaring project's")
}

// TestRedactError masks a secret in a run error's message while keeping the chain
// intact. The CLI's last line on any failure is `slog.Error(err.Error())` with no
// context, so the log handler's redaction cannot reach it: a magusfile that throws an
// interpolated credential would print it verbatim as the final thing a user sees. This
// is the one seam where a run error stops being magus's and becomes the caller's text.
func TestRedactError(t *testing.T) {
	m := &Magus{resolver: testkit.EnvResolver(t)}
	ctx := secrets.WithResolver(t.Context(), m.resolver)
	t.Setenv("MAGUS_TEST_RUNERR_TOKEN", "ghp_thrown_from_a_magusfile")
	_, err := m.resolver.Read(ctx, "MAGUS_TEST_RUNERR_TOKEN")
	require.NoError(t, err)

	t.Run("masks the message", func(t *testing.T) {
		got := m.redactError(errors.New("auth failed: ghp_thrown_from_a_magusfile"))
		assert.NotContains(t, got.Error(), "ghp_thrown_from_a_magusfile")
		assert.Contains(t, got.Error(), "***")
	})

	t.Run("preserves the chain so errors.As still classifies it", func(t *testing.T) {
		// mapExitCode relies on errors.As to recognise ExitError; a redaction that broke
		// unwrapping would silently turn every exit code into 1.
		wrapped := fmt.Errorf("target failed with ghp_thrown_from_a_magusfile: %w",
			types.ExitError{Code: 42})
		got := m.redactError(wrapped)
		assert.NotContains(t, got.Error(), "ghp_thrown_from_a_magusfile")

		var exitErr types.ExitError
		require.True(t, errors.As(got, &exitErr), "the chain must survive redaction")
		assert.Equal(t, 42, exitErr.Code)
	})

	t.Run("returns the original error untouched when nothing matched", func(t *testing.T) {
		orig := errors.New("ordinary failure")
		assert.Same(t, orig, m.redactError(orig))
	})

	t.Run("nil in, nil out", func(t *testing.T) {
		require.NoError(t, m.redactError(nil))
	})
}

// TestRunCIAnchorIgnoresSpellCIOpOnMagusfileProject pins the existing rule as
// unchanged: for a magusfile project the magusfile is the definition, so a bound
// spell's ci op must NOT satisfy the anchor: only counting it for provided
// projects, which have no magusfile to shadow.
func TestRunCIAnchorIgnoresSpellCIOpOnMagusfileProject(t *testing.T) {
	root := makeWorkspaceRoot(t, "magusfile.buzz")
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(register.Spell(t, "ci-capable", spells.WithTargets("ci"))))

	ctx := context.Background()
	m, err := Open(ctx, root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	err = m.RunCI(ctx, []types.Target{{Path: ".", Name: "ci"}})
	assert.True(t, errors.Is(err, types.NoCITarget),
		"a spell ci op must not satisfy the anchor for a magusfile project, got: %v", err)
}

// recordedOutputOverlap decodes one report.OutputOverlapDetected JSONL line. The
// wire format splices schema/type and the event's own fields into one flat object
// (see envelope.writeJSONL), not a nested "body".
type recordedOutputOverlap struct {
	Type        string   `json:"type"`
	ProjectA    string   `json:"project_a"`
	ProjectB    string   `json:"project_b"`
	Target      string   `json:"target"`
	Overlapping []string `json:"overlapping"`
}

func recordOutputOverlapEvents(t *testing.T, steps []cache.Step) []recordedOutputOverlap {
	t.Helper()
	var buf bytes.Buffer
	sink, err := NewSink(output.JSONL, &buf, io.Discard)
	require.NoError(t, err)
	checkOutputOverlap(t.Context(), steps, sink)
	require.NoError(t, sink.Close())

	var out []recordedOutputOverlap
	dec := codecjson.NewDecoder(&buf)
	for {
		var ev recordedOutputOverlap
		err := dec.Decode(&ev)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if ev.Type == report.TypeOutputOverlapDetected {
			out = append(out, ev)
		}
	}
	return out
}

// TestCheckOutputOverlap_UsesStepTargetNotScopeLabel is P1-B's regression test for
// checkOutputOverlap: the function used to take the whole invocation's scope label
// (e.g. "3 projects") as its "target" parameter and stamp that into MGS4002 reports,
// even though every cache.Step already carries its own real Target. Pre-fix, calling
// checkOutputOverlap(steps, "3 projects", w) recorded Target: "3 projects", never
// "build", which is what this test now asserts.
func TestCheckOutputOverlap_UsesStepTargetNotScopeLabel(t *testing.T) {
	steps := []cache.Step{
		{ProjectPath: "a", Target: "build", Outputs: types.MustParseGlobs("dist/**")},
		{ProjectPath: "b", Target: "build", Outputs: types.MustParseGlobs("dist/**")},
	}

	evs := recordOutputOverlapEvents(t, steps)

	require.Len(t, evs, 1)
	// The target is the steps' real one, not an invocation-wide scope label.
	assert.Equal(t, recordedOutputOverlap{
		Type:        report.TypeOutputOverlapDetected,
		ProjectA:    "a",
		ProjectB:    "b",
		Target:      "build",
		Overlapping: []string{"dist/**"},
	}, evs[0])
}

// TestCheckOutputOverlap_DifferingTargetsReportsBoth covers the case that made a
// single blanket "target" parameter actively wrong: one executeStages call can cover
// several target stages (runResolved groups a multi-target request into one call), so
// two overlapping steps can legitimately belong to different targets. Neither target
// alone is "the" target; both must be visible in the report.
func TestCheckOutputOverlap_DifferingTargetsReportsBoth(t *testing.T) {
	steps := []cache.Step{
		{ProjectPath: "a", Target: "build", Outputs: types.MustParseGlobs("dist/**")},
		{ProjectPath: "b", Target: "test", Outputs: types.MustParseGlobs("dist/**")},
	}

	evs := recordOutputOverlapEvents(t, steps)

	require.Len(t, evs, 1)
	assert.Equal(t, "build,test", evs[0].Target)
}

// recordedMissingDependency decodes one report.MissingDependency JSONL line (see the
// flat-envelope note on recordedOutputOverlap).
type recordedMissingDependency struct {
	Type     string `json:"type"`
	Consumer string `json:"consumer"`
	Producer string `json:"producer"`
	Path     string `json:"path"`
	Target   string `json:"target"`
}

// TestCheckMissingDependencies_ReportsScopeLabelAsTarget covers the other half of
// P1-B: unlike checkOutputOverlap, no per-write target exists here (written comes from
// race.Runtime.WrittenPaths, which is keyed by project only), so the fix renamed the
// parameter from "target" to "scope" and documented why, rather than fabricating a
// target value. This pins that the report's Target field still carries the scope
// label (the value genuinely available), so a caller reading it is not left with an
// empty field.
func TestCheckMissingDependencies_ReportsScopeLabelAsTarget(t *testing.T) {
	consumer := &types.Project{Path: "consumer", Dir: "/ws/consumer", Sources: types.MustParseGlobs("**/*.go")}
	written := map[string][]string{"producer": {"/ws/consumer/generated.go"}}

	var buf bytes.Buffer
	sink, err := NewSink(output.JSONL, &buf, io.Discard)
	require.NoError(t, err)
	checkMissingDependencies(t.Context(), []*types.Project{consumer}, map[string]*types.Project{}, written, "3 projects", sink)
	require.NoError(t, sink.Close())

	var evs []recordedMissingDependency
	dec := codecjson.NewDecoder(&buf)
	for {
		var ev recordedMissingDependency
		err := dec.Decode(&ev)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if ev.Type == report.TypeMissingDependency {
			evs = append(evs, ev)
		}
	}

	require.Len(t, evs, 1)
	// The scope label is the best available identifier and must still reach the report.
	assert.Equal(t, recordedMissingDependency{
		Type:     report.TypeMissingDependency,
		Consumer: "consumer",
		Producer: "producer",
		Path:     "/ws/consumer/generated.go",
		Target:   "3 projects",
	}, evs[0])
}

// key mirrors how probeTools records a version, so the tests exercise the real lookup
// rather than a convenient stand-in.
func key(project, spell, tool string) string {
	return fmt.Sprintf("%s\x00%s\x00%s", project, spell, tool)
}

func projectWith(path string, bounds map[string]spells.VersionBounds, sp *spells.Spell) *types.Project {
	return &types.Project{Path: path, Dir: "/tmp/" + path, ToolBounds: bounds, ResolvedSpells: []*spells.Spell{sp}}
}

func tsSpell(tool string, supported spells.VersionBounds) *spells.Spell {
	return spells.NewSpell("typescript", spells.WithTools(map[string]spells.Tool{
		tool: {Probe: spells.Command{Bin: tool, Args: []string{"--version"}}, Supported: supported},
	}))
}

// The gate has to fire for a project whose targets never dispatch a spell op, which is
// the whole reason it moved out of op dispatch: every TypeScript project here runs its
// own pnpm scripts, so the op-level check could never reach them.
func TestToolWindowFailsWithoutAnyOpDispatch(t *testing.T) {
	p := projectWith("libs/textsearch", map[string]spells.VersionBounds{"node": {Min: "22", Below: "25"}}, tsSpell("node", spells.VersionBounds{}))
	err := checkToolWindows([]*types.Project{p}, map[string]string{key("libs/textsearch", "typescript", "node"): "v26.5.0"})
	require.Error(t, err)
	assert.ErrorIs(t, err, types.ToolTooNew)
	assert.Contains(t, err.Error(), "node v26.5.0 is newer than the supported range (below 25)")
}

// The spell's requirement and the project's policy intersect, narrower winning, so a
// version inside one but outside the other still fails.
func TestToolWindowIntersectsSpellAndProject(t *testing.T) {
	p := projectWith(".", map[string]spells.VersionBounds{"go": {Min: "1.26"}}, spells.NewSpell("go", spells.WithTools(map[string]spells.Tool{
		"go": {Probe: spells.Command{Bin: "go"}, Supported: spells.VersionBounds{Min: "1.21"}},
	})))
	// 1.24 satisfies the spell's 1.21 floor but not the project's 1.26 one.
	err := checkToolWindows([]*types.Project{p}, map[string]string{key(".", "go", "go"): "v1.24.0"})
	require.Error(t, err)
	assert.ErrorIs(t, err, types.ToolTooOld)

	require.NoError(t, checkToolWindows([]*types.Project{p}, map[string]string{key(".", "go", "go"): "v1.26.5"}))
}

// Every violation is reported, not just the first: a toolchain mismatch usually has more
// than one tool to fix, and one-per-rebuild is the experience this replaces.
func TestToolWindowReportsEveryViolation(t *testing.T) {
	a := projectWith("console", map[string]spells.VersionBounds{"node": {Below: "25"}}, tsSpell("node", spells.VersionBounds{}))
	b := projectWith("docs", map[string]spells.VersionBounds{"node": {Below: "25"}}, tsSpell("node", spells.VersionBounds{}))
	err := checkToolWindows([]*types.Project{a, b}, map[string]string{
		key("console", "typescript", "node"): "v26.5.0",
		key("docs", "typescript", "node"):    "v26.5.0",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "console:")
	assert.Contains(t, err.Error(), "docs:")
}

// A batch with one violation of each kind must not let the project NAMES decide the code.
// The code was previously recovered by sniffing the sorted messages for "older than", so
// it turned on which project label sorted first: an alphabetical accident.
func TestToolWindowCodeDoesNotTurnOnProjectOrder(t *testing.T) {
	old := projectWith("zz", map[string]spells.VersionBounds{"node": {Min: "22"}}, tsSpell("node", spells.VersionBounds{}))
	recent := projectWith("aa", map[string]spells.VersionBounds{"node": {Below: "25"}}, tsSpell("node", spells.VersionBounds{}))
	versions := map[string]string{
		key("zz", "typescript", "node"): "v18.0.0",
		key("aa", "typescript", "node"): "v26.5.0",
	}

	// "aa" sorts first and is the too-NEW one, so a code read off the sorted messages
	// would say MGS3006 while the too-old violation sits in the same payload.
	err := checkToolWindows([]*types.Project{old, recent}, versions)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "older than the supported range (min 22)")
	assert.Contains(t, err.Error(), "newer than the supported range (below 25)")
	assert.ErrorIs(t, err, types.ToolTooOld, "one error carries one code, and too-old wins a mixed batch")

	// Reversing the projects must change nothing. One error, one code, and neither the
	// iteration order nor the alphabet gets a say in which.
	flipped := checkToolWindows([]*types.Project{recent, old}, versions)
	require.Error(t, flipped)
	assert.Equal(t, err.Error(), flipped.Error())
}

// An unread version is never a violation. That covers an absent binary, output carrying
// no version, and probing switched off entirely: magus must not fail on a comparison it
// could not make.
func TestToolWindowSkipsUnreadVersions(t *testing.T) {
	p := projectWith("console", map[string]spells.VersionBounds{"node": {Min: "99"}}, tsSpell("node", spells.VersionBounds{}))
	require.NoError(t, checkToolWindows([]*types.Project{p}, map[string]string{}))
}

// A tool nobody constrained is never probed against anything.
func TestToolWindowIgnoresUnconstrainedTools(t *testing.T) {
	p := projectWith("console", nil, tsSpell("node", spells.VersionBounds{}))
	require.NoError(t, checkToolWindows([]*types.Project{p}, map[string]string{key("console", "typescript", "node"): "v26.5.0"}))
}

// probedSpell is tsSpell with the version prober injected, so these tests exercise the
// real probeTools path without forking anything. The counter is what proves each probe runs once,
// which is the only reason probeTools threads two outputs out of one pass.
func probedSpell(name, tool string, key spells.VersionKey, out func(dir string) (string, error), calls *int) *spells.Spell {
	return spells.NewSpell(name,
		spells.WithTools(map[string]spells.Tool{
			tool: {Probe: spells.Command{Bin: tool, Args: []string{"--version"}}, Key: key},
		}),
		spells.WithVersionProber(func(_ context.Context, _ spells.Command, dir string) (string, error) {
			*calls++
			return out(dir)
		}),
	)
}

// An observation-only tool must contribute NOTHING here. probeTools feeds the unscoped
// channel: its result keys every target in the project, while an observation is scoped to
// the targets whose ops drive the binary (observationsForTarget below covers that half).
//
// Guarded by one line in probeTools, and deleting that line restores the 2026-09-20
// defect exactly: `govulncheck -version` prints the vulnerability database's publication
// date, so every release of that database invalidated every build, test and lint entry in
// every Go project. Nothing else in this file fails if the line goes.
func TestProbeToolsLeavesAnObservationOnlyToolOutOfTheVersionKey(t *testing.T) {
	sp := spells.NewSpell("go", spells.WithTools(map[string]spells.Tool{
		"govulncheck": {Observe: spells.Command{Bin: "govulncheck", Args: []string{"-version"}}},
	}))
	p := &types.Project{Path: ".", Dir: "/tmp/root", ResolvedSpells: []*spells.Spell{sp}}

	full := map[string]string{}
	got, err := (&Magus{}).probeTools(t.Context(), []*types.Project{p}, full)
	require.NoError(t, err)

	assert.Empty(t, got, "no version line for a tool that declares no version probe")
	assert.Empty(t, full, "and nothing for the window gate, which has no reading to compare")
}

// The cache key wants a narrowed token and the window gate wants the whole version. Both
// come out of one probe, and the two must not disagree about what was read.
func TestProbeToolsRecordsTheKeyTokenAndTheFullVersion(t *testing.T) {
	calls := 0
	sp := probedSpell("typescript", "node", spells.VersionKey{}, func(string) (string, error) { return "v22.14.0", nil }, &calls)
	p := &types.Project{Path: "console", Dir: "/tmp/console", ResolvedSpells: []*spells.Spell{sp}}

	full := map[string]string{}
	got, err := (&Magus{}).probeTools(t.Context(), []*types.Project{p}, full)
	require.NoError(t, err)

	assert.Equal(t, 1, calls)
	assert.Equal(t, map[string]string{key("console", "typescript", "node"): "v22.14.0"}, full)
	require.Contains(t, got, "console")
	assert.Equal(t, []string{"typescript:node:v22.14.0"}, got["console"], "the default key narrows nothing; the gate reads the same probe")
}

// An absent tool records UNPROBED for the cache key and NOTHING for the gate. Those
// have to differ: a key must change so a later successful probe misses, while the gate
// must not invent a version and fail a build over a comparison it could not make.
func TestProbeToolsLeavesAnAbsentToolOutOfTheGate(t *testing.T) {
	calls := 0
	sp := probedSpell("typescript", "node", spells.VersionKey{}, func(string) (string, error) {
		return "", types.WrapDiagnostic(types.ToolNotOnPath, exec.ErrNotFound, "%q is not on PATH", "node")
	}, &calls)
	p := &types.Project{
		Path: "console", Dir: "/tmp/console",
		ToolBounds:     map[string]spells.VersionBounds{"node": {Min: "22"}},
		ResolvedSpells: []*spells.Spell{sp},
	}

	full := map[string]string{}
	got, err := (&Magus{}).probeTools(t.Context(), []*types.Project{p}, full)
	require.NoError(t, err)

	assert.Equal(t, []string{"typescript:node:UNPROBED"}, got["console"])
	assert.Empty(t, full)
	require.NoError(t, checkToolWindows([]*types.Project{p}, full), "an absent tool is not a version violation")
}

// A tool that is there and still cannot say which build it is gets no key at all. Its
// ops can pass, and a constant in their key would replay those passes across an upgrade.
func TestProbeToolsRefusesAPresentToolThatCannotBeProbed(t *testing.T) {
	calls := 0
	sp := probedSpell("go", "golangci-lint", spells.VersionKey{}, func(string) (string, error) {
		return "", errors.New("version probe golangci-lint [--version] in /tmp/api: exit status 3: panic: runtime error")
	}, &calls)
	ok := probedSpell("typescript", "node", spells.VersionKey{}, func(string) (string, error) { return "v22.14.0", nil }, new(int))
	bad := &types.Project{Path: "api", Dir: "/tmp/api", ResolvedSpells: []*spells.Spell{sp}}
	good := &types.Project{Path: "console", Dir: "/tmp/console", ResolvedSpells: []*spells.Spell{ok}}

	got, err := (&Magus{}).probeTools(t.Context(), []*types.Project{bad, good}, nil)

	require.ErrorIs(t, err, types.ToolUnprobeable)
	assert.Contains(t, err.Error(), "go:golangci-lint reports no version in /tmp/api")
	assert.Contains(t, err.Error(), "panic: runtime error", "the tool's own words reach the person")
	assert.Equal(t, "No cache key could tell the tool's upgrades apart.", types.DiagnosticRationale(err))
	assert.Contains(t, err.Error(), "run install /", "names the step a fresh checkout is usually missing")
	assert.Nil(t, got, "no key lines at all, so no caller can mint a key that leaves the tool out")

	calls = 0
	lines, failed := (&Magus{}).toolVersionsEach(t.Context(), []*types.Project{bad, good})
	assert.Equal(t, map[string][]string{"console": {"typescript:node:v22.14.0"}}, lines, "a reader keeps every other project")
	require.Contains(t, failed, "api")
	assert.ErrorIs(t, failed["api"], types.ToolUnprobeable)
	assert.Equal(t, 1, calls, "the per-project pass replays the probes instead of probing again")
}

// Output carrying no version is the same contract as a failed probe for the gate's
// purposes: nothing to compare, so nothing to fail. It differs for the cache key, which
// still has to record what it saw.
func TestProbeToolsLeavesUnparsableOutputOutOfTheGate(t *testing.T) {
	calls := 0
	sp := probedSpell("typescript", "node", spells.VersionKey{}, func(string) (string, error) { return "nightly", nil }, &calls)
	p := &types.Project{Path: "console", Dir: "/tmp/console", ResolvedSpells: []*spells.Spell{sp}}

	full := map[string]string{}
	_, err := (&Magus{}).probeTools(t.Context(), []*types.Project{p}, full)
	require.NoError(t, err)
	assert.Empty(t, full)
}

// Probes are kept per (spell, dir, tool), so two projects in one directory cost one spawn.
// Without it the gate would multiply forks by the number of projects sharing a tree.
func TestProbeToolsRunsOnceAcrossProjectsSharingADir(t *testing.T) {
	calls := 0
	sp := probedSpell("go", "go", spells.VersionKey{}, func(string) (string, error) { return "go1.26.5", nil }, &calls)
	a := &types.Project{Path: "a", Dir: "/tmp/same", ResolvedSpells: []*spells.Spell{sp}}
	b := &types.Project{Path: "b", Dir: "/tmp/same", ResolvedSpells: []*spells.Spell{sp}}

	full := map[string]string{}
	_, err := (&Magus{}).probeTools(t.Context(), []*types.Project{a, b}, full)
	require.NoError(t, err)

	assert.Equal(t, 1, calls, "one spawn for the shared (spell, dir, tool)")
	// Both projects still get their own gate entry, or the second would go unchecked.
	assert.Equal(t, "v1.26.5", full[key("a", "go", "go")])
	assert.Equal(t, "v1.26.5", full[key("b", "go", "go")])
}

// A declared constant token is the documented way to key a tool without spawning. It must
// stay out of the gate: the author typed it to invalidate a cache, and it is not a reading
// of anything installed.
func TestProbeToolsDoesNotGateOnADeclaredConstant(t *testing.T) {
	sp := spells.NewSpell("typescript", spells.WithTools(map[string]spells.Tool{
		"node": {Key: spells.VersionKey{Const: "pinned-1"}},
	}))
	p := &types.Project{Path: "console", Dir: "/tmp/console", ResolvedSpells: []*spells.Spell{sp}}
	full := map[string]string{}
	got, err := (&Magus{}).probeTools(t.Context(), []*types.Project{p}, full)
	require.NoError(t, err)
	assert.Equal(t, []string{"typescript:node:pinned-1"}, got["console"], "the constant still keys the cache")
	assert.Empty(t, full, "but it is not a reading of anything installed, so the gate never sees it")
}

// MAGUS_CACHE_TOOL_VERSION=off short-circuits the probe pass, and the window gate reads
// what that pass records, so switching off tool-version CACHE KEYING also switches off
// the version gate. Pinned because it is not obvious from either name, and because a gate
// that can be disabled by a cache knob should at least be disabled on purpose.
func TestProbeToolsOffAlsoDisablesTheWindowGate(t *testing.T) {
	calls := 0
	sp := probedSpell("typescript", "node", spells.VersionKey{}, func(string) (string, error) { return "v26.5.0", nil }, &calls)
	p := &types.Project{
		Path: "console", Dir: "/tmp/console",
		ToolBounds:     map[string]spells.VersionBounds{"node": {Below: "25"}},
		ResolvedSpells: []*spells.Spell{sp},
	}

	full := map[string]string{}
	got, err := (&Magus{getenv: envGetter([]string{"MAGUS_CACHE_TOOL_VERSION=off"})}).probeTools(t.Context(), []*types.Project{p}, full)
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.Equal(t, 0, calls)
	require.NoError(t, checkToolWindows([]*types.Project{p}, full))
}

// mode=workspace probes once at the root instead of per project dir. The gate still keys
// by project path, so a per-project window is enforced against the root's reading.
func TestProbeToolsWorkspaceModeProbesTheRootDir(t *testing.T) {
	var seen []string
	calls := 0
	sp := probedSpell("typescript", "node", spells.VersionKey{}, func(dir string) (string, error) {
		seen = append(seen, dir)
		return "v26.5.0", nil
	}, &calls)
	p := &types.Project{
		Path: "console", Dir: "/tmp/console",
		ToolBounds:     map[string]spells.VersionBounds{"node": {Below: "25"}},
		ResolvedSpells: []*spells.Spell{sp},
	}

	m := &Magus{ws: &types.Workspace{Root: "/tmp/root"}, getenv: envGetter([]string{"MAGUS_CACHE_TOOL_VERSION=workspace"})}
	full := map[string]string{}
	_, err := m.probeTools(t.Context(), []*types.Project{p}, full)
	require.NoError(t, err)

	assert.Equal(t, []string{"/tmp/root"}, seen)
	assert.ErrorIs(t, checkToolWindows([]*types.Project{p}, full), types.ToolTooNew)
}

// toolVersionsByProject is probeTools with the gate output discarded. A nil map must not
// panic on the write path, which is the only thing separating the two.
func TestToolVersionsByProjectTakesTheNilGateMap(t *testing.T) {
	calls := 0
	sp := probedSpell("typescript", "node", spells.VersionKey{}, func(string) (string, error) { return "v22.14.0", nil }, &calls)
	p := &types.Project{Path: "console", Dir: "/tmp/console", ResolvedSpells: []*spells.Spell{sp}}
	got, err := (&Magus{}).toolVersionsByProject(t.Context(), []*types.Project{p})
	require.NoError(t, err)
	assert.Equal(t, []string{"typescript:node:v22.14.0"}, got["console"])
}

// A workspace target runs another project's generate, so that project's output is written inside
// this step's window. MGS4007 reports a target that rewrote its own SOURCES; a file some project
// declares as an output is generated by definition and is not that.
//
// The case that found this: the root declares **/*.md through the markdown spell, which sweeps in
// every nested project's generated MAGUS.md. Root ci ran a nested generate, the nested project's
// own output changed, and the root reported it as an undeclared source mutation.
func TestOwnedOutputsSpanEveryProjectNotJustTheRunningOne(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	const rootMF = `import "magus";
magus\project({"sources": ["**/*.md"]});
export fun ci(ctx: magus\Context, args: [str]) > void {}
`
	const leafMF = `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["INDEX.md"]);
}
`
	w.Magusfile(rootMF)
	w.Write("leaf/magusfile.buzz", leafMF)

	m, err := Open(context.Background(), root, WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	rootProject := m.Get(".")
	require.NotNil(t, rootProject, "root project")

	step := m.buildStep(rootProject, "ci")

	assert.Contains(t, step.OwnedOutputs, types.Glob{Pattern: "leaf/INDEX.md"},
		"the root step must exempt a nested project's declared output, or running its generate reports MGS4007")
}

// TestRun_RetryOnVolatileIsPerTargetNotPerRun is the regression this policy was
// promoted to fix, and the reason it needed fixing before it could be declared.
//
// The run used to collapse every selected target's policy to one bool (the first
// project that declared ANY policy for a target won) and store it on the volatility
// Runtime, which then short-circuited on it without ever asking which pair it was
// deciding for. Opting `flaky` in therefore made `steady` retryable too, so a real
// regression in a sibling got a second attempt nobody asked to give it and the run
// came back green. Both targets fail here; exactly one may run twice.
func TestRun_RetryOnVolatileIsPerTargetNotPerRun(t *testing.T) {
	var flaky, steady atomic.Int32
	spellName := register.Spell(t, "zzz-retry-granularity-spell",
		spells.WithTargets("flaky", "steady"),
		spells.WithInvoker(func(_ context.Context, req spells.InvokeRequest) (any, error) {
			switch req.Target {
			case "flaky":
				flaky.Add(1)
			case "steady":
				steady.Add(1)
			}
			return nil, errors.New("boom")
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".",
		WithSpell(spellName),
		WithTarget("flaky", RetryOnVolatile("a fixture that races its own teardown")),
	)
	// An empty history means every eligible failure retries on the bootstrap rule,
	// so the Wilson score plays no part and the only thing under test is the gate.
	cfg := config.Defaults()
	cfg.HistoryPath = filepath.Join(root, "history.json")
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(cfg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	err = m.Run(context.Background(), []types.Target{
		{Path: ".", Name: "flaky"},
		{Path: ".", Name: "steady"},
	})
	require.Error(t, err, "both targets fail, so the run must fail whatever the retries did")

	assert.Equal(t, int32(2), flaky.Load(), "the opted-in target retries once")
	assert.Equal(t, int32(1), steady.Load(),
		"a sibling that never opted in must not inherit the retry from a target that did")
}

// syncBuffer collects log output from the worker goroutines a run fans out over.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestRun_RetryIsAudibleOffCI pins the retry saying so on every host.
//
// Its only two reports used to be a CI annotation, which needs a live annotator and is
// Nop everywhere else, and a report record, which needs --report. So locally a target
// failed, silently reran, passed, and the run went green with the first attempt's output
// collapsed: the unnoticed volatile target the annotation exists to prevent, unnoticed.
func TestRun_RetryIsAudibleOffCI(t *testing.T) {
	var calls atomic.Int32
	spellName := register.Spell(t, "zzz-retry-audible-spell",
		spells.WithTargets("flaky"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			if calls.Add(1) == 1 {
				return nil, errors.New("boom")
			}
			return nil, nil
		}),
	)

	var logged syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".",
		WithSpell(spellName),
		WithTarget("flaky", RetryOnVolatile("a fixture that races its own teardown")),
	)
	cfg := config.Defaults()
	cfg.HistoryPath = filepath.Join(root, "history.json")
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(cfg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	require.NoError(t, m.Run(context.Background(), []types.Target{{Path: ".", Name: "flaky"}}),
		"the retry passes, so the run is green - which is exactly why it has to be said out loud")
	require.Equal(t, int32(2), calls.Load(), "the target ran twice")

	got := logged.String()
	assert.Contains(t, got, "volatile target retried")
	assert.Contains(t, got, fmt.Sprintf("target=%s/flaky", spellName), "the line must name the pair, not just the project")
	assert.Contains(t, got, "status=retried_volatile")
	assert.Contains(t, got, "reason=bootstrap")
}

// A run beside a history store an older magus left behind says so as an error, naming the
// file and saying to preserve it, and says what the run does without its history. Silent,
// every claim fell back to its declaration and no outcome was recorded.
func TestRun_UnreadableHistoryIsSaid(t *testing.T) {
	spellName := register.Spell(t, "zzz-unreadable-history-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) { return nil, nil }),
	)

	var logged syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	stateDir := t.TempDir()
	old := filepath.Join(stateDir, "v1.json")
	require.NoError(t, os.WriteFile(old, []byte("{}"), 0o644))

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	cfg := config.Defaults()
	cfg.HistoryPath = filepath.Join(stateDir, "history.jsonl")
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(cfg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	require.NoError(t, m.Run(context.Background(), []types.Target{{Path: ".", Name: "build"}}))

	got := logged.String()
	assert.Equal(t, 1, strings.Count(got, "run history is unreadable"), "said once, however many readers wait on it")
	assert.Contains(t, got, "sizes claims from declarations and records no history")
	assert.Contains(t, got, "preserve it")
	assert.Contains(t, got, old)
	assert.Contains(t, got, string(types.LegacyStorePresent))
}

// TestRun_NonRetryableFailureRecordsNotRetried pins the record a target opted into
// retry_on_volatile leaves when its failure is typed non-retryable.
func TestRun_NonRetryableFailureRecordsNotRetried(t *testing.T) {
	var calls atomic.Int32
	spellName := register.Spell(t, "zzz-not-retried-spell",
		spells.WithTargets("refused"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			calls.Add(1)
			return nil, types.NonRetryable(errors.New("hook is not a command"), job.RetryAfterConfig, "edit the hook")
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".",
		WithSpell(spellName),
		WithTarget("refused", RetryOnVolatile("a fixture that races its own teardown")),
	)
	cfg := config.Defaults()
	cfg.HistoryPath = filepath.Join(root, "history.json")
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(cfg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	var stream, notices bytes.Buffer
	sink, err := NewSink(output.JSONL, &stream, &notices)
	require.NoError(t, err)
	err = m.Run(t.Context(), []types.Target{{Path: ".", Name: "refused"}}, WithSink(sink))
	require.NoError(t, sink.Close(), "flush the stream before reading it")
	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load(), "a non-retryable failure runs once")

	var got []report.VolatilityCall
	for line := range bytes.Lines(stream.Bytes()) {
		var head struct {
			Type string `json:"type"`
		}
		require.NoError(t, codecjson.Unmarshal(line, &head))
		if head.Type == report.TypeVolatility {
			var v report.VolatilityCall
			require.NoError(t, codecjson.Unmarshal(line, &v))
			got = append(got, v)
		}
	}
	require.Len(t, got, 1, "stream:\n%s", stream.String())
	wantCall := got[0]
	wantCall.Project, wantCall.Target, wantCall.Status = ".", spellName+"/refused", "not_retried"
	wantCall.Attempts, wantCall.RetryReason = 1, "non_retryable"
	assert.Equal(t, wantCall, got[0])
}

// TestRun_MemoryClaimFollowsTheRunsShape pins both ends of shape-sized claims: a narrowed
// run sizes its claim from the measured peaks of narrowed runs, whatever their args,
// capped by the full runs' peak, and records its own outcome under its own args hash for
// the next run to read.
func TestRun_MemoryClaimFollowsTheRunsShape(t *testing.T) {
	spellName := register.Spell(t, "zzz-shaped-claim-spell",
		spells.WithTargets("work"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) { return nil, nil }),
	)

	var logged syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	args := []string{"-run", "X"}
	shape := forecast.NewShape([]string{types.CharmReadWrite}, args)
	run := func(peakMB int64, args ...string) forecast.Outcome {
		s := forecast.NewShape([]string{types.CharmReadWrite}, args)
		return forecast.Outcome{Result: forecast.OutcomePass, MaxRSSBytes: peakMB << 20, Charms: s.Charms, ArgsHash: s.ArgsHash}
	}
	seeded := forecast.History{Version: forecast.HistoryVersion, Projects: map[string]map[string]forecast.Stats{
		".": {spellName + "/work": {RecentOutcomes: []forecast.Outcome{
			run(12, "-run", "A"), run(12, "-run", "B"), run(12, "-run", "C"),
			run(10), run(10), run(10),
		}}},
	}}
	historyPath := filepath.Join(root, "history.json")
	require.NoError(t, forecast.UpdateHistory(t.Context(), historyPath, func(h *forecast.History) error {
		*h = seeded
		return nil
	}))

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName), WithTarget("work", workspace.MemoryMB(64)))
	cfg := config.Defaults()
	cfg.HistoryPath = historyPath
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(cfg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	require.NoError(t, m.Run(context.Background(), []types.Target{{Path: ".", Name: "work"}},
		WithCharms(types.CharmReadWrite), WithExtraArgs(args)))
	assert.Contains(t, logged.String(), "memory_mb=10 sizing=\"measured over 3 runs; work: no memory curve for this shape (0 of 3 runs); claimed the 10 MiB peak\"",
		"the 10MB full-run peak, not the 12MB narrowed one, under the 64MB declared")

	var got forecast.History
	require.NoError(t, got.Load(context.Background(), historyPath))
	outcomes := got.Projects["."][spellName+"/work"].RecentOutcomes
	require.Len(t, outcomes, 7)
	assert.Equal(t, shape.Charms, outcomes[6].Charms)
	assert.Equal(t, shape.ArgsHash, outcomes[6].ArgsHash)
}

// TestRun_OutcomeRecordsTheTargetsCPUTime pins that the CPU time every exec under a
// target reports lands on that target's outcome, and that a target which executed
// nothing, as a cache replay executes nothing, records none.
func TestRun_OutcomeRecordsTheTargetsCPUTime(t *testing.T) {
	spellName := register.Spell(t, "zzz-cpu-time-spell",
		spells.WithTargets("spent", "replayed"),
		spells.WithInvoker(func(ctx context.Context, req spells.InvokeRequest) (any, error) {
			if req.Target == "spent" {
				types.RecordCPUMs(ctx, 1_200)
				types.RecordCPUMs(ctx, 300)
			}
			return nil, nil
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	historyPath := filepath.Join(root, "history.json")

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName), WithTarget("spent"), WithTarget("replayed"))
	cfg := config.Defaults()
	cfg.HistoryPath = historyPath
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(cfg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	require.NoError(t, m.Run(context.Background(), []types.Target{{Path: ".", Name: "spent"}, {Path: ".", Name: "replayed"}}))

	var got forecast.History
	require.NoError(t, got.Load(context.Background(), historyPath))
	spent := got.Projects["."][spellName+"/spent"].RecentOutcomes
	require.Len(t, spent, 1)
	assert.Equal(t, int64(1_500), spent[0].CPUMs, "the sum of every exec's CPU time")
	replayed := got.Projects["."][spellName+"/replayed"].RecentOutcomes
	require.Len(t, replayed, 1)
	assert.Zero(t, replayed[0].CPUMs)
}

// TestUndeclaredScopeEvent pins the scope event MGS1028 rides to the console: which
// targets produce one, that a project is reported once however many targets it
// contributed, and the input/not-input split the notification tier keys on.
func TestUndeclaredScopeEvent(t *testing.T) {
	tests := []struct {
		name    string
		targets []types.Target
		want    []journal.UndeclaredSeed
	}{
		{
			name:    "nothing undeclared emits nothing",
			targets: []types.Target{{Path: "api", Name: "build", Files: []string{"api/main.go"}}},
		},
		{
			name: "an input-looking file is split out",
			targets: []types.Target{{
				Path: ".", Name: "ci",
				Files:      []string{".golangci.yml", "LICENSE"},
				Undeclared: []string{".golangci.yml", "LICENSE"},
			}},
			want: []journal.UndeclaredSeed{{
				Project: ".",
				Files:   []string{".golangci.yml", "LICENSE"},
				Inputs:  []string{".golangci.yml"},
			}},
		},
		{
			name: "no file reads as an input, so Inputs stays empty",
			targets: []types.Target{{
				Path: "docs", Name: "lint", Undeclared: []string{"docs/NOTES.txt"},
			}},
			want: []journal.UndeclaredSeed{{Project: "docs", Files: []string{"docs/NOTES.txt"}}},
		},
		{
			name: "one project contributing several targets is reported once, in path order",
			targets: []types.Target{
				{Path: "web", Name: "build", Undeclared: []string{"web/.prettierrc"}},
				{Path: "web", Name: "test", Undeclared: []string{"web/.prettierrc"}},
				{Path: ".", Name: "build", Undeclared: []string{"mise.toml"}},
			},
			want: []journal.UndeclaredSeed{
				{Project: ".", Files: []string{"mise.toml"}, Inputs: []string{"mise.toml"}},
				{Project: "web", Files: []string{"web/.prettierrc"}, Inputs: []string{"web/.prettierrc"}},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := undeclaredScopeEvent(tc.targets)
			if tc.want == nil {
				assert.False(t, ok)
				assert.Equal(t, journal.Scope{}, got)
				return
			}
			assert.True(t, ok)
			assert.Equal(t, journal.Scope{Undeclared: tc.want}, got)
		})
	}
}

// TestObservationsForTarget covers the scoping that makes a probed observation
// affordable. A version probe keys every target in every project binding the spell,
// which is fine for a value that moves when someone upgrades a toolchain. A
// vulnerability database moves every few hours, so the same treatment would cost the
// project's whole cache on a clock: only the targets that actually drive the binary may
// carry it.
func TestObservationsForTarget(t *testing.T) {
	sp := spells.NewSpell("docker", spells.WithOps(map[string]spells.Op{
		"trivy-image":  {Command: spells.Command{Bin: "trivy", Args: []string{"image", "--skip-db-update"}}},
		"docker-build": {Command: spells.Command{Bin: "docker", Args: []string{"build"}}},
	}))
	p := &types.Project{
		Path:           ".",
		ResolvedSpells: []*spells.Spell{sp},
		TargetSpellOps: map[string][]types.TargetSpellUse{
			"image-scan":  {{Spell: "docker", Ops: []string{"trivy-image"}}},
			"image-build": {{Spell: "docker", Ops: []string{"docker-build"}}},
		},
	}
	probed := map[string]string{"docker:trivy": "db 2026-09-10"}

	assert.Equal(t, []string{"docker:trivy:db 2026-09-10"}, observationsForTarget(p, "image-scan", probed),
		"the target driving trivy carries the database it read")
	assert.Empty(t, observationsForTarget(p, "image-build", probed),
		"a target that drives a different binary must not pay for trivy's database")
	assert.Empty(t, observationsForTarget(p, "test", probed),
		"a target that names no spell op carries no observation")
	assert.Empty(t, observationsForTarget(p, "image-scan", nil),
		"no probe, no line: the key is unchanged for a spell that declares none")
}

// TestApplyRunKeyingCarriesObservations pins the two halves of the obs: class landing in
// one place. buildStep puts the target's ctx.observes lines on the step and the run
// scheduler adds the probed ones, so an assignment here would silently drop whichever
// arrived first, and the key would lose an input with nothing to notice.
func TestApplyRunKeyingCarriesObservations(t *testing.T) {
	step := cache.Step{Target: "go-build", Observations: []string{"schema-rev=a1b2c3"}}
	applyRunKeying(&step, &types.Project{Path: "."}, config.SpellsConfig{}, []string{"go:go:1.25"}, []string{"docker:trivy:db 2026-09-10"}, []string{"rw"})

	assert.Equal(t, cache.Step{
		Target:       "go-build",
		Observations: []string{"schema-rev=a1b2c3", "docker:trivy:db 2026-09-10"},
		ToolVersions: []string{"go:go:1.25"},
		Charms:       []string{"rw"},
	}, step)
}

// The one place an indexer op sheds the spell's tool versions is applyRunKeying itself, so
// no caller that mints the indexer's key can forget to: the run, `describe target --cache`
// and the freshness probe all hand it the project's versions as they would any target's.
func TestApplyRunKeyingDropsToolVersionsForAnIndexerOp(t *testing.T) {
	sp := spells.NewSpell("buzz", spells.WithSymbolIndexer(&spells.SymbolIndexer{
		Format: spells.SymbolFormatSCIP, Op: "scip-buzz", Command: spells.Command{Bin: "scip-buzz"},
	}))
	p := &types.Project{Path: ".", ResolvedSpells: []*spells.Spell{sp}}
	optedIn := config.SpellsConfig{SymbolIndexers: []string{"buzz"}}

	indexer := cache.Step{Target: "scip-buzz"}
	applyRunKeying(&indexer, p, optedIn, []string{"buzz:buzz:1.0"}, nil, nil)
	assert.Empty(t, indexer.ToolVersions)

	other := cache.Step{Target: "build"}
	applyRunKeying(&other, p, optedIn, []string{"buzz:buzz:1.0"}, nil, nil)
	assert.Equal(t, []string{"buzz:buzz:1.0"}, other.ToolVersions)
}

// An external SCIP indexer the workspace has not opted in is no index at all: its op keys
// like any other target, so nothing builds, keys or reports it.
func (s *magusSuite) TestAnIndexerNotOptedInIsAnOrdinaryOp() {
	sp := spells.NewSpell("typescript", spells.WithSymbolIndexer(&spells.SymbolIndexer{
		Format: spells.SymbolFormatSCIP, Command: spells.Command{Bin: "scip-typescript"},
	}))
	p := &types.Project{Path: ".", ResolvedSpells: []*spells.Spell{sp}}

	s.Empty(projectIndexes(p, config.SpellsConfig{}))
	s.False(indexesSymbols(p, spells.DefaultSymbolIndexOp, config.SpellsConfig{}))
	optedIn := config.SpellsConfig{SymbolIndexers: []string{"typescript"}}
	s.Len(projectIndexes(p, optedIn), 1)
	s.True(indexesSymbols(p, spells.DefaultSymbolIndexOp, optedIn))
}

// TestTargetDrivenEnvKeys pins the two ways an op's EnvKeys reach a target's key: composed
// inside a magusfile body under another target name (TargetSpellOps, same as
// targetDrivenBins), and a bare op dispatched straight off its own name with no magusfile
// body to extract from at all: what a plain `magus run go-vet` and the `go::go-vet`
// spell filter both do.
func TestTargetDrivenEnvKeys(t *testing.T) {
	sp := spells.NewSpell("go", spells.WithOps(map[string]spells.Op{
		"go-vet":   {Command: spells.Command{Bin: "go", Args: []string{"vet"}, EnvKeys: []string{"GOOS", "GOARCH"}}},
		"go-clean": {Command: spells.Command{Bin: "go", Args: []string{"clean"}}},
	}))
	p := &types.Project{
		Path:           ".",
		ResolvedSpells: []*spells.Spell{sp},
		TargetSpellOps: map[string][]types.TargetSpellUse{
			"lint": {{Spell: "go", Ops: []string{"go-vet"}}},
		},
	}

	assert.Equal(t, []string{"GOOS", "GOARCH"}, targetDrivenEnvKeys(p, "lint"),
		"a magusfile body composing go-vet under another name carries its EnvKeys")
	assert.Equal(t, []string{"GOOS", "GOARCH"}, targetDrivenEnvKeys(p, "go-vet"),
		"a bare op dispatched off its own name carries its EnvKeys with no magusfile body to extract from")
	assert.Empty(t, targetDrivenEnvKeys(p, "go-clean"),
		"an op that declares no EnvKeys keys on nothing extra")
	assert.Empty(t, targetDrivenEnvKeys(p, "test"),
		"a target that names no spell op and matches no op's own name carries nothing")
}

// TestComputeTargetKeyFoldsOpDeclaredEnvKeys is the regression pin for the GOOS/GOARCH
// cross-platform cache bug: an op that declares EnvKeys must key differently under a
// different value of that variable even though nothing else about the run changed and no
// magusfile body declared ctx.envInputs itself. Before targetDrivenEnvKeys, GOOS never
// reached the key for a bare op-as-target, so `GOOS=windows magus run go::go-vet` and a
// plain `magus run go::go-vet` shared one cache entry and a failure from one replayed onto
// the other.
func TestComputeTargetKeyFoldsOpDeclaredEnvKeys(t *testing.T) {
	spellName := register.Spell(t, "zzz-platform-spell", spells.WithOps(map[string]spells.Op{
		"build": {Command: spells.Command{Bin: "true", EnvKeys: []string{"GOOS"}}},
	}), spells.WithTargets("build"))

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	ctx := context.Background()

	t.Setenv("GOOS", "linux")
	linuxKey, _, err := m.ComputeTargetKey(ctx, ".", "build", nil)
	require.NoError(t, err, "ComputeTargetKey (GOOS=linux)")

	t.Setenv("GOOS", "windows")
	windowsKey, _, err := m.ComputeTargetKey(ctx, ".", "build", nil)
	require.NoError(t, err, "ComputeTargetKey (GOOS=windows)")

	assert.NotEqual(t, linuxKey, windowsKey,
		"an op declaring EnvKeys=[GOOS] must key differently for different GOOS, or a failing cross-platform run replays onto a same-platform one")
}

// A retired charm name no selected target declares fails the run; any other undeclared
// charm only warns, and a target declaring the old name for itself keeps it.
func TestCheckUndeclaredCharms(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	require.ErrorIs(t, checkUndeclaredCharms(ctx, []string{"relock"}, map[string]struct{}{}), types.CharmRenamed)
	require.NoError(t, checkUndeclaredCharms(ctx, []string{"relock"}, map[string]struct{}{"relock": {}}))
	require.NoError(t, checkUndeclaredCharms(ctx, []string{"typo", types.CharmUpdate}, map[string]struct{}{}))
}

// TestCharmsForCI: both write-granting charms come off a ci run. rw so a
// check-only target stays check-only, and update so ci verifies the pinned upstream
// state rather than refreshing it against today's registry.
func TestCharmsForCI(t *testing.T) {
	assert.Equal(t, []string{"race", "coverage"},
		CharmsForCI([]string{"race", types.CharmReadWrite, "coverage", types.CharmUpdate}))
	assert.Empty(t, CharmsForCI([]string{types.CharmReadWrite}))
	assert.Nil(t, CharmsForCI(nil))

	// A non-canonical spelling strips too, and it has to be tested from the OUTSIDE: a ci
	// run receives whatever spelling the caller passed, and CharmsForCI is the last place
	// that can canonicalize it before the charm survives into a gate that must not write.
	assert.Equal(t, []string{"race"}, CharmsForCI([]string{"race", "UPDATE"}))

	// The input is not mutated: the caller's RunOptions keep the charms it set.
	given := []string{types.CharmReadWrite, "race"}
	CharmsForCI(given)
	assert.Equal(t, []string{types.CharmReadWrite, "race"}, given)
}

// A parent's un-rooted output glob matched a nested project's generated file, so the
// parent's cache entry snapshotted it and every hit restored it: stale bytes over the
// child's own output, reported as MGS3001 against the parent's composer. Nothing in the
// child ran, which is why the dispatch set never had anything to mark.
func TestReplayLeavesNestedProjectOutputsAlone(t *testing.T) {
	spellName := register.Spell(t, "zzz-nested-output-spell",
		spells.WithTargets("gen"),
		spells.WithInvoker(func(_ context.Context, req spells.InvokeRequest) (any, error) {
			return nil, os.WriteFile(filepath.Join(req.Dir, "gen", "own.txt"), []byte("parent"), 0o644)
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "gen"), 0o755))
	childOut := w.Write("leaf/gen/child.txt", "child v1")
	w.Write("leaf/magusfile.buzz", "")

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName), WithOutputs("**/gen/*.txt"))
	reg.RegisterProject("leaf")
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	require.NotNil(t, m.Get("leaf"), "the nested project must resolve")

	gen := []types.Target{{Path: ".", Name: "gen"}}
	require.NoError(t, m.Run(context.Background(), gen, WithWrite()), "first run records the entry")

	// The child regenerates its own output between the parent's runs.
	require.NoError(t, os.WriteFile(childOut, []byte("child v2, regenerated"), 0o644))
	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(childOut, later, later))

	require.NoError(t, m.Run(context.Background(), gen, WithWrite()),
		"a hit on the parent must not restore a file the nested project owns")
	got, err := os.ReadFile(childOut)
	require.NoError(t, err)
	assert.Equal(t, "child v2, regenerated", string(got), "the child's own bytes survive the parent's replay")
}

// A directly selected step that hits the cache never enters runTarget, so no audit window
// was open while its replay wrote. The glob here is rooted in the nested project, so the
// boundary keeps the record, and the replay overwrites the child's own bytes.
func TestDirectHitReplayIntoANestedProjectIsAudited(t *testing.T) {
	spellName := register.Spell(t, "zzz-direct-hit-audit-spell",
		spells.WithTargets("gen"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) { return nil, nil }),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	childOut := w.Write("leaf/gen/child.txt", "child v1")
	w.Write("leaf/magusfile.buzz", "")

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName), WithOutputs("leaf/gen/*.txt"))
	reg.RegisterProject("leaf")
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	gen := []types.Target{{Path: ".", Name: "gen"}}
	require.NoError(t, m.Run(context.Background(), gen, WithWrite()), "the miss writes nothing, so it passes")

	require.NoError(t, os.WriteFile(childOut, []byte("child v2, regenerated"), 0o644))
	err = m.Run(context.Background(), gen, WithWrite())
	require.ErrorIs(t, err, types.DescendantBoundaryCrossed, "the hit's replay wrote into leaf")
	assert.Contains(t, err.Error(), `wrote into descendant project "leaf"`)
	assert.Contains(t, err.Error(), "cache replay")
}

// runCancelledLint runs the root's lint target with write enabled, where lint calls
// invoke and then cancels the run. leaf, a nested project, holds src/app.ts.
func runCancelledLint(t *testing.T, spellName string, invoke func(spells.InvokeRequest) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	spellName = register.Spell(t, spellName,
		spells.WithTargets("lint"),
		spells.WithInvoker(func(ctx context.Context, req spells.InvokeRequest) (any, error) {
			if err := invoke(req); err != nil {
				return nil, err
			}
			cancel()
			return nil, ctx.Err()
		}),
	)

	w := testkit.NewWorkspace(t)
	w.Magusfile("")
	root := w.Root()
	w.Write("leaf/magusfile.buzz", "")
	w.Write("leaf/src/app.ts", "x")

	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	reg.RegisterProject("leaf")
	m, err := Open(t.Context(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })
	p := m.Get(".")
	require.NotNil(t, p)

	ctx = types.WithCharms(types.WithWorkspace(ctx, m), []string{types.CharmReadWrite})
	return m.runTarget(ctx, p, "lint")
}

// boundaryMessages returns the message of every MGS3001 error in err's tree.
func boundaryMessages(err error) []string {
	var out []string
	var walk func(error)
	walk = func(err error) {
		if de, ok := err.(*types.DiagnosticError); ok && de.Code == types.DescendantBoundaryCrossed { //nolint:errorlint // one node at a time; As would stop at the first match
			out = append(out, de.Msg)
		}
		switch u := err.(type) { //nolint:errorlint // walks the tree itself, one node at a time
		case interface{ Unwrap() error }:
			if next := u.Unwrap(); next != nil {
				walk(next)
			}
		case interface{ Unwrap() []error }:
			for _, next := range u.Unwrap() {
				walk(next)
			}
		}
	}
	walk(err)
	return out
}

// Ctrl-C during `magus run lint-rules .` reported MGS3001 against lint-rules, listing
// every console file as removed: the audit's re-walk stopped at the cancellation, and an
// unfinished listing read as deletions. lint here writes nothing at all.
func TestCancelledTargetThatWroteNothingReturnsOnlyItsCancellation(t *testing.T) {
	err := runCancelledLint(t, "zzz-cancelled-quiet-spell", func(spells.InvokeRequest) error { return nil })
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, types.DescendantBoundaryCrossed)
}

// The same cancellation after a real write into leaf still reports the write, and only it.
func TestCancelledTargetStillReportsItsWriteIntoADescendant(t *testing.T) {
	err := runCancelledLint(t, "zzz-cancelled-writer-spell", func(req spells.InvokeRequest) error {
		return os.WriteFile(filepath.Join(req.Dir, "leaf", "src", "gen.ts"), []byte("y"), 0o644)
	})
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, types.DescendantBoundaryCrossed)
	want := `project "." target "lint" wrote into descendant project "leaf": added=[src/gen.ts]` +
		"\n" + `hint: move this work to "leaf" or exclude that path from the parent target`
	assert.Equal(t, []string{want}, boundaryMessages(err))
}

// The drift gate and the race replay hash a target's outputs through outputGlobsByRoot,
// and must claim what the cache snapshot claims: nothing inside a nested project that
// the glob is not rooted in.
func TestOutputGlobsByRootStopsAtNestedProjects(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	for _, rel := range []string{"magusfile.buzz", "leaf/magusfile.buzz", "gen/own.txt", "leaf/gen/child.txt"} {
		w.Write(rel, "// "+rel)
	}
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithOutputs("**/gen/*.txt"))
	reg.RegisterProject("leaf")
	m, err := Open(context.Background(), root, WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	snap, err := diff.HashContent(context.Background(), outputGlobsByRoot(m.ws, m.Get("."), "gen"))
	require.NoError(t, err)

	var got []string
	for path := range snap {
		got = append(got, path)
	}
	assert.Equal(t, []string{filepath.Join(m.Root(), "gen", "own.txt")}, got)
}

// TestInvokeSpellHandsItsCostToTheStep pins that what a target's processes cost reaches
// the cache step's collector, which the session record reads, though the collector the
// outcome reads sits between them.
func TestInvokeSpellHandsItsCostToTheStep(t *testing.T) {
	s := spells.NewSpell("zzz-cost-hand-over", spells.WithTargets("spent"),
		spells.WithInvoker(func(ctx context.Context, _ spells.InvokeRequest) (any, error) {
			types.RecordPeakRSS(ctx, 4096)
			types.RecordCPUMs(ctx, 700)
			return nil, nil
		}))
	rt := volatility.NewRuntime(nil, "", volatility.Config{}, nil, false)
	step := types.WithExecCost(volatility.WithRuntime(t.Context(), rt))

	require.NoError(t, invokeSpell(step, &types.Project{Path: ".", Dir: t.TempDir()}, "spent", s))

	assert.Equal(t, int64(4096), types.PeakRSS(step))
	assert.Equal(t, int64(700), types.CPUMs(step))
}

func TestAttemptEvaluationSuite(t *testing.T) { suite.Run(t, new(attemptEvaluationSuite)) }

// attemptEvaluationSuite pins what an attempt's evaluation holds while it runs and that
// each of the three Invoke sites ends it.
type attemptEvaluationSuite struct {
	suite.Suite
	mu      sync.Mutex
	holders []*types.EvalOnce
}

func (s *attemptEvaluationSuite) SetupTest() { s.holders = nil }

const graphReadingMagusfile = `import "magus";
export fun alone(ctx: magus\Context, args: [str]) > void !> any { magus\graph().stats(); }
export fun composed(ctx: magus\Context, args: [str]) > void !> any { magus\graph().stats(); ctx.needs(member); }
export fun member(ctx: magus\Context, args: [str]) > void !> any { magus\graph().stats(); }
`

// recordHolder notes the evaluation the context carries. A build outside any evaluation,
// which the run makes for its own planning, carries none and is not an attempt's.
func (s *attemptEvaluationSuite) recordHolder(ctx context.Context) {
	h := types.EvalOnceFromContext(ctx)
	if h == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holders = append(s.holders, h)
}

func (s *attemptEvaluationSuite) distinctHolders() []*types.EvalOnce {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*types.EvalOnce
	for _, h := range s.holders {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// openGraphReader opens a workspace of graphReadingMagusfile whose warm graph builder
// records the evaluation of every build it is asked for.
func (s *attemptEvaluationSuite) openGraphReader() *Magus {
	repo := testkit.NewRepository(s.T(), map[string]string{
		".gitignore":     ".magus/\n",
		"magusfile.buzz": graphReadingMagusfile,
	})
	m, err := Open(context.Background(), repo.Root(), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err, "Open")
	s.T().Cleanup(func() { _ = m.Close() })
	warm := m.warmKnowledgeGraph()
	build := warm.rebuild
	warm.rebuild = func(ctx context.Context, refresh bool) (*knowledge.Graph, error) {
		s.recordHolder(ctx)
		return build(ctx, refresh)
	}
	return m
}

func (s *attemptEvaluationSuite) run(m *Magus, target string) {
	s.T().Helper()
	s.Require().NoError(m.Run(context.Background(), []types.Target{{Path: ".", Name: target}}))
}

func (s *attemptEvaluationSuite) builds() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.holders)
}

func (s *attemptEvaluationSuite) TestNeedsChildReadsItsCallersGraph() {
	m := s.openGraphReader()
	s.run(m, "alone")
	alone := s.builds()
	s.Positive(alone, "the body read the graph")

	s.run(m, "composed")
	s.Equal(2*alone, s.builds(), "a ctx.needs child reads its caller's graph, so composed builds as often as alone")
}

func (s *attemptEvaluationSuite) TestAttemptKeepsNoGraphOnceItReturns() {
	m := s.openGraphReader()
	s.run(m, "composed")

	// The attempt's own evaluation, and the one opening magus\graph() builds its symbol
	// index digest on.
	holders := s.distinctHolders()
	s.Require().Len(holders, 2)
	for _, h := range holders {
		v, err := h.Do("magus:knowledge-graph", func() (any, error) { return "sentinel", nil })
		s.Require().NoError(err)
		s.Equal("sentinel", v, "the ended evaluation computes instead of returning a graph")
	}
}

func (s *attemptEvaluationSuite) TestHealthyRunSaysNothingAboutAnEndedEvaluation() {
	m := s.openGraphReader()
	logged := testkit.CaptureLog(s.T(), slog.LevelDebug, func() { s.run(m, "composed") })
	s.NotContains(logged, "evaluation already ended")
}

func (s *attemptEvaluationSuite) TestARetryGetsItsOwnEvaluation() {
	var calls atomic.Int32
	spellName := register.Spell(s.T(), "zzz-attempt-evaluation-retry",
		spells.WithTargets("flaky"),
		spells.WithInvoker(func(ctx context.Context, _ spells.InvokeRequest) (any, error) {
			s.recordHolder(ctx)
			if calls.Add(1) == 1 {
				return nil, errors.New("boom")
			}
			return nil, nil
		}),
	)
	w := testkit.NewWorkspace(s.T())
	w.Magusfile("")
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".",
		WithSpell(spellName),
		WithTarget("flaky", RetryOnVolatile("a fixture that fails its first call")),
	)
	cfg := config.Defaults()
	cfg.HistoryPath = filepath.Join(w.Root(), "history.json")
	m, err := Open(context.Background(), w.Root(), WithWorkspaceRegistry(reg), workspace.WithLoadedConfig(cfg), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err, "Open")
	s.T().Cleanup(func() { _ = m.Close() })

	s.run(m, "flaky")

	s.Equal(int32(2), calls.Load(), "the first call fails and is retried")
	holders := s.distinctHolders()
	s.Require().Len(holders, 2, "each attempt has its own evaluation")
	for _, h := range holders {
		s.True(h.Ended())
	}
}

func (s *attemptEvaluationSuite) invokeOnce(ctx context.Context) {
	s.T().Helper()
	sp := spells.NewSpell("zzz-attempt-evaluation-site", spells.WithTargets("work"),
		spells.WithInvoker(func(ctx context.Context, _ spells.InvokeRequest) (any, error) {
			s.recordHolder(ctx)
			return nil, nil
		}))
	s.Require().NoError(invokeSpell(ctx, &types.Project{Path: ".", Dir: s.T().TempDir()}, "work", sp))
}

func (s *attemptEvaluationSuite) TestTheRuntimeSiteEndsItsEvaluation() {
	rt := volatility.NewRuntime(nil, "", volatility.Config{}, nil, false)
	s.invokeOnce(volatility.WithRuntime(s.T().Context(), rt))

	holders := s.distinctHolders()
	s.Require().Len(holders, 1)
	s.True(holders[0].Ended())
}

func (s *attemptEvaluationSuite) TestTheSiteWithoutARuntimeEndsItsEvaluation() {
	s.invokeOnce(s.T().Context())

	holders := s.distinctHolders()
	s.Require().Len(holders, 1)
	s.True(holders[0].Ended())
}

type countingObserver struct {
	builds atomic.Int32
}

func (o *countingObserver) Observe(e types.GraphEvent) {
	if e.Op == types.GraphOpBuild {
		o.builds.Add(1)
	}
}

// ExampleMagus_Run runs a target that a spell registered in Go contributes; a magusfile
// target does not run outside the magus module. WithSession names the session the guard
// judges the run under. WithObserver sees the graph builds this run makes and no other's.
func ExampleMagus_Run() {
	tb, ws := newExample(map[string]string{"magusfile.buzz": ""})
	defer tb.close()

	spell := register.Spell(tb, "example-build",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			fmt.Println("build ran")
			return nil, nil
		}),
	)
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spell))

	m, err := Open(context.Background(), ws.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	if err != nil {
		fmt.Println("open:", err)
		return
	}
	defer m.Close()

	obs := &countingObserver{}
	err = m.Run(context.Background(), []types.Target{{Path: ".", Name: "build"}},
		WithSession("example"), WithObserver(obs))
	var denied *verdict.DeniedError
	switch {
	case errors.As(err, &denied):
		fmt.Println("denied:", denied.Judgment.Reason)
	case err != nil:
		fmt.Println("run:", err)
	}
	fmt.Println("graph built under the run:", obs.builds.Load() > 0)
	// Output:
	// build ran
	// graph built under the run: false
}

// A graph build starts one sub-run per project, each loading the same history. The
// verdict on a history a newer magus wrote is said once, and every wait still returns
// the typed error. A numeric version is set aside rather than refused, so the test
// writes a newer api_version.
func TestLoadHistorySaysAnUnsupportedVersionOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(`{"workspace":{"api_version":"magus.forecast-history/v1alpha99"}}`+"\n"), 0o644))

	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	m := &Magus{}
	m.cfg.Volatility.Enabled = true
	m.cfg.HistoryPath = path

	for range 3 {
		_, err := m.loadHistory(t.Context())()
		var skew *forecast.UnsupportedVersionError
		require.ErrorAs(t, err, &skew)
		require.ErrorIs(t, err, types.StoreRecordsNewer)
		assert.Equal(t, apiversion.APIVersion("magus.forecast-history/v1alpha99"), skew.Have)
	}
	assert.Equal(t, 1, strings.Count(logs.String(), "run history is unreadable"))
	assert.Contains(t, logs.String(), string(types.StoreRecordsNewer))
	assert.Contains(t, logs.String(), "magus.forecast-history/v1alpha99")
	assert.Contains(t, logs.String(), "left alone")
}

// The network-free targets of the distroless image example run as written: the
// rootfs stage, then the image over it, then a replay from the cache.
func TestImageExampleDistrolessRootfsRuns(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("std", "examples", "image", "distroless.buzz"))
	require.NoError(t, err)
	w := testkit.NewWorkspace(t)
	w.Magusfile(string(src))
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	ctx := context.Background()
	targets := []types.Target{{Path: ".", Name: "image-rootfs"}}
	require.NoError(t, m.Run(ctx, targets))
	index, err := os.ReadFile(w.Path("out", "image", "rootfs", "index.json"))
	require.NoError(t, err)
	assert.Contains(t, string(index), "application/vnd.oci.image.manifest.v1+json")

	require.NoError(t, m.Run(ctx, targets), "a second run replays from the cache")
	again, err := os.ReadFile(w.Path("out", "image", "rootfs", "index.json"))
	require.NoError(t, err)
	assert.Equal(t, index, again, "the layout is byte-identical")
}

// The single-project multi-stage shape the image examples teach: image needs build and
// keys on build's SOURCES, never build's output (that trips MGS4010); without the
// sources an edit replays a stale image. uuid makes each real execution visible.
func TestStageInOneProjectCachesAndRekeysOnItsSource(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Write("src/app.txt", "one")
	w.Magusfile(`import "magus";
import "fs";
import "uuid";
export fun build(ctx: magus\Context, args: [str]) > void !> any {
    ctx.readsFiles(["src/**"]);
    ctx.writesFiles(["out/bin/app"]);
    fs\mkdirAll("out/bin");
    fs\writeFile("out/bin/app", content: "{fs\readFile("src/app.txt")}:{uuid\v4()}");
}
export fun image(ctx: magus\Context, args: [str]) > void !> any {
    ctx.needs(build);
    ctx.readsFiles(["src/**"]);
    ctx.writesFiles(["out/image/**"]);
    fs\mkdirAll("out/image");
    fs\writeFile("out/image/layer", content: "{fs\readFile("out/bin/app")}|{uuid\v4()}");
}
`)
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	ctx := context.Background()
	targets := []types.Target{{Path: ".", Name: "image"}}
	read := func() string {
		data, err := os.ReadFile(w.Path("out", "image", "layer"))
		require.NoError(t, err)
		return string(data)
	}

	require.NoError(t, m.Run(ctx, targets), "first run")
	first := read()
	assert.True(t, strings.HasPrefix(first, "one:"), "the image placed what build wrote: %q", first)

	require.NoError(t, m.Run(ctx, targets), "second run")
	assert.Equal(t, first, read(), "an unchanged source replays the image from the cache")

	w.Write("src/app.txt", "two")
	require.NoError(t, m.Run(ctx, targets), "run after a source edit")
	third := read()
	assert.True(t, strings.HasPrefix(third, "two:"), "the edit reran build, then the image: %q", third)
	assert.NotEqual(t, first, third)
}

// TestComposerOutcomeCountsOnlyItsBody answers ADR 0031's open question:
// whose peak holds what a cacheable composer's inline member runs. The
// composer runs nothing itself, so any peak on it is the member's.
func TestComposerOutcomeCountsOnlyItsBody(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile(`import "magus";
import "proc";
export fun member(ctx: magus\Context, args: [str]) > void !> any {
    final c = proc\shell("sleep 0.5");
    proc\exec(c.bin, c.args, "", null);
}
export fun composer(ctx: magus\Context, args: [str]) > void !> any {
    ctx.needs(member);
}
`)
	historyPath := filepath.Join(w.Root(), "history.json")
	cfg := config.Defaults()
	cfg.HistoryPath = historyPath
	m, err := Open(context.Background(), w.Root(), workspace.WithLoadedConfig(cfg), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	require.NoError(t, m.Run(context.Background(), []types.Target{{Path: ".", Name: "composer"}}, WithCache(false)))

	var got forecast.History
	require.NoError(t, got.Load(context.Background(), historyPath))
	composer := got.Projects["."][types.MagusfileSpellName+"/composer"].RecentOutcomes
	require.Len(t, composer, 1)
	assert.Zero(t, composer[0].MaxRSSBytes, "the member's process is not the composer's")
	assert.Zero(t, composer[0].Curve, "nor are its samples")
	member := got.Projects["."][types.MagusfileSpellName+"/member"].RecentOutcomes
	require.Len(t, member, 1, "the member records its own run")
	assert.Positive(t, member[0].MaxRSSBytes)
}

// TestInlineMemberAlsoABatchStepRunsOnce pins that a member named on the
// command line beside its composer runs once: inline in the composer's body
// or as its own step, never both.
func TestInlineMemberAlsoABatchStepRunsOnce(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile(`import "magus";
import "proc";
export fun conventions(ctx: magus\Context, args: [str]) > void !> any {
    final c = proc\shell("printf x >> conventions.ran");
    proc\exec(c.bin, c.args, "", null);
}
export fun lint(ctx: magus\Context, args: [str]) > void !> any {
    ctx.needs(conventions);
}
`)
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	require.NoError(t, m.Run(context.Background(),
		[]types.Target{{Path: ".", Name: "lint"}, {Path: ".", Name: "conventions"}}, WithCache(false)))

	ran, err := os.ReadFile(w.Path("conventions.ran"))
	require.NoError(t, err)
	assert.Equal(t, "x", string(ran), "conventions ran once")
}

// TestCrossProjectNeedOfACacheableComposerRuns pins that a cacheable
// composer's cross-project member runs rather than waiting on itself. Both
// CrossDispatch and the remote interceptor took it once in one TargetRuns.
func TestCrossProjectNeedOfACacheableComposerRuns(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Write("leaf/magusfile.buzz", `import "magus";
import "proc";
export fun build(ctx: magus\Context, args: [str]) > void !> any {
    final c = proc\shell("printf x >> build.ran");
    proc\exec(c.bin, c.args, "", null);
}
`)
	w.Magusfile(`import "magus";
import "project/leaf";
magus\project({"depends_on": ["leaf"]});
export fun lint(ctx: magus\Context, args: [str]) > void !> any {
    ctx.needs(leaf\build);
}
`)
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	t.Cleanup(func() { _ = m.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.NoError(t, m.Run(ctx, []types.Target{{Path: ".", Name: "lint"}}))

	ran, err := os.ReadFile(w.Path("leaf/build.ran"))
	require.NoError(t, err)
	assert.Equal(t, "x", string(ran), "the cross-project member ran once")
}

// TestRunOnceWaitEndedByContextNamesTheTarget pins that a wait on a run
// another path reached first names that target when ctx ends it.
func TestRunOnceWaitEndedByContextNamesTheTarget(t *testing.T) {
	runs := cache.NewTargetRuns()
	ref := types.TargetRef{Project: "leaf", Target: "build"}
	_, first := runs.TryRun(ref)
	require.True(t, first)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := runOnce(ctx, runs, ref, func() error { return nil })

	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "waiting on "+ref.Ref())
}

type targetResultsSuite struct {
	suite.Suite
	calls atomic.Int32
	fail  error
	m     *Magus
}

func TestTargetResultsSuite(t *testing.T) { suite.Run(t, new(targetResultsSuite)) }

func (s *targetResultsSuite) SetupTest() {
	s.calls.Store(0)
	s.fail = nil
	spellName := register.Spell(s.T(), "zzz-target-results-spell",
		spells.WithTargets("build"),
		spells.WithInvoker(func(context.Context, spells.InvokeRequest) (any, error) {
			s.calls.Add(1)
			return nil, s.fail
		}),
	)
	w := testkit.NewWorkspace(s.T())
	w.Magusfile("")
	reg := NewWorkspaceRegistry()
	reg.RegisterProject(".", WithSpell(spellName))
	m, err := Open(context.Background(), w.Root(), WithWorkspaceRegistry(reg), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = m.Close() })
	s.m = m
}

func (s *targetResultsSuite) run() ([]types.TargetResult, error) {
	var got []types.TargetResult
	err := s.m.Run(context.Background(), []types.Target{{Path: ".", Name: "build"}},
		WithTargetResults(func(r types.TargetResult) { got = append(got, r) }))
	return got, err
}

func (s *targetResultsSuite) TestAPassingTargetReportsOKWithItsRef() {
	got, err := s.run()
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	r := got[0]
	s.NotEmpty(r.Ref)
	s.NotEmpty(r.Hash)
	r.Ref, r.Hash, r.Duration = "", "", 0
	s.Equal(types.TargetResult{Project: ".", Target: "build", Status: types.TargetOK}, r)
}

func (s *targetResultsSuite) TestAReplayReportsACacheHit() {
	_, err := s.run()
	s.Require().NoError(err)
	got, err := s.run()
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.True(got[0].CacheHit)
	s.Equal(types.TargetOK, got[0].Status)
	s.Equal(int32(1), s.calls.Load())
}

func (s *targetResultsSuite) TestAFailureKeepsItsErrorAndRemedy() {
	refused := errors.New("refused on purpose")
	s.fail = fmt.Errorf("check: %w", refused)
	got, err := s.run()
	s.Require().Error(err)
	s.Require().Len(got, 1)
	s.Equal(types.TargetFailed, got[0].Status)
	s.ErrorIs(got[0].Err, refused)
	s.NotEmpty(got[0].Next)
}

// neededKeySuite pins ADR 0032 section 7: a target's key carries the key of
// every target it needs through ctx.needs. The fixture is the agents guide's
// test: it reads only *.ts and needs a generator and a skip_cache binary build.
type neededKeySuite struct {
	suite.Suite
	w *testkit.Workspace
	m *Magus
}

func TestNeededKeySuite(t *testing.T) { suite.Run(t, new(neededKeySuite)) }

func (s *neededKeySuite) SetupTest() {
	s.w = testkit.NewWorkspace(s.T())
	s.w.WriteTree(map[string]string{
		"magusfile.buzz": `import "magus";
magus\project({
    "sources": ["**/*.go", "**/*.buzz"],
    "targets": {
        "go-build": {"skip_cache": "relinks the binary"},
        "index-generate": {"skip_cache": "is a drift gate"},
    },
});
export fun go_build(ctx: magus\Context, args: [str]) > void {}
export fun runtime_generate(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles(["runtime/*.go"]);
    ctx.writesFiles(["gen/runtime.txt"]);
}
export fun index_generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["MAGUS.md"]);
}
export fun lint(ctx: magus\Context, args: [str]) > void {
    ctx.needs(index_generate);
}
export fun narrow_lint(ctx: magus\Context, args: [str]) > void {
    ctx.needs(index_generate);
    ctx.readsFiles(["runtime/*.go"]);
}
`,
		"agents/magusfile.buzz": `import "magus";
import "project/.." as workspace;
magus\project({"sources": ["*.ts", "lib/*.buzz"]});
export fun test(ctx: magus\Context, args: [str]) > void {
    ctx.needs(workspace\runtime_generate, workspace\go_build);
    ctx.readsFiles(["*.ts"]);
}
`,
		"agents/plugin.test.ts": "test\n",
		"agents/lib/hook.buzz":  "// hook\n",
		"runtime/runtime.go":    "package runtime\n",
		"cmd/main.go":           "package main\n",
		"MAGUS.md":              "index\n",
		"notes.txt":             "notes\n",
	})
	m, err := Open(context.Background(), s.w.Root(), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err, "Open")
	s.T().Cleanup(func() { _ = m.Close() })
	s.m = m
}

func (s *neededKeySuite) key(project, target string) string {
	k, _, err := s.m.ComputeTargetKey(context.Background(), project, target, nil)
	s.Require().NoError(err, "%s:%s", project, target)
	return k
}

// moves reports whether writing body to rel moves project:target's key.
func (s *neededKeySuite) moves(project, target, rel, body string) bool {
	before := s.key(project, target)
	s.w.Write(rel, body)
	return before != s.key(project, target)
}

func (s *neededKeySuite) TestANeededTargetsInputChangeMisses() {
	s.True(s.moves("agents", "test", "runtime/runtime.go", "package runtime // edited\n"),
		"runtime-generate reads runtime/*.go, and test needs it")
}

func (s *neededKeySuite) TestAnUnrelatedChangeHits() {
	s.False(s.moves("agents", "test", "notes.txt", "notes, edited\n"),
		"no target test reaches reads notes.txt")
}

// The edit that replayed out106d79247eec: lib/hook.buzz reaches the binary
// go_build places, and the test runs that binary.
func (s *neededKeySuite) TestTheAgentsTestMissesWhenTheHookItRunsChanges() {
	s.True(s.moves("agents", "test", "agents/lib/hook.buzz", "// hook, edited\n"),
		"go-build keys on **/*.buzz, and test needs it")
}

func (s *neededKeySuite) TestTheAgentsTestMissesOnAGoChange() {
	s.True(s.moves("agents", "test", "cmd/main.go", "package main // edited\n"),
		"go-build keys on **/*.go, and test needs it")
}

func (s *neededKeySuite) TestANeededTargetsInputsJoinTheSources() {
	p := s.m.Get("agents")
	s.Require().NotNil(p)
	step := s.m.buildStep(p, "test")
	s.Subset(step.Sources, types.MustParseGlobs("**/*.go", "runtime/*.go"),
		"the needed targets' globs enter the composer's sources")
	s.False(step.NoCache, "every needed project resolves")
}

func (s *neededKeySuite) TestAComposedSkipCacheArtifactStillKeysTheComposer() {
	p := s.m.Get(".")
	s.Require().NotNil(p)
	step := s.m.buildStep(p, "lint")
	s.Contains(step.Sources, types.Glob{Pattern: "MAGUS.md"})
	s.Equal([]types.TargetRef{{Project: ".", Target: "index-generate"}}, step.BeforeKey,
		"the gate still runs before the key that reads its artifact")
}

func (s *neededKeySuite) TestADeclaredFootprintStillNarrowsASkipCacheArtifact() {
	p := s.m.Get(".")
	s.Require().NotNil(p)
	step := s.m.buildStep(p, "narrow-lint")
	s.NotContains(step.Sources, types.Glob{Pattern: "MAGUS.md"},
		"narrow-lint never opens MAGUS.md")
	s.Empty(step.BeforeKey, "a gate whose artifact is not read is not run first")
}

func (s *neededKeySuite) TestASkipCacheTargetsOwnStepStillNeverReplays() {
	p := s.m.Get(".")
	s.Require().NotNil(p)
	step := s.m.buildStep(p, "index-generate")
	s.True(step.NoCache)
	s.NotContains(step.Sources, types.Glob{Pattern: "MAGUS.md"},
		"its own output says nothing about its own run")
}

// productStepSuite pins that a run's undeclared-write check (MGS4011) skips
// the product path a relinking target declares, as it skips the relinked one.
type productStepSuite struct {
	suite.Suite
	m *Magus
}

func TestProductStepSuite(t *testing.T) {
	suite.Run(t, new(productStepSuite))
}

func (s *productStepSuite) SetupTest() {
	w := testkit.NewWorkspace(s.T())
	w.Magusfile(`import "magus";
magus\project({"targets": {
    "link": {"relinks": "./tool", "product": {"path": "bin/tool", "target": "link-product"}},
}});
export fun link(ctx: magus\Context, args: [str]) > void {}
export fun link_product(ctx: magus\Context, args: [str]) > void {}
`)
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = m.Close() })
	s.m = m
}

func (s *productStepSuite) TestTheProductTargetMayWriteTheProductPath() {
	step := s.m.buildStep(s.m.Get("."), "link-product")
	s.Contains(step.WritePaths, filepath.Join(step.WorkspaceRoot, "bin", "tool"))
}

func (s *productStepSuite) TestTheRelinkingTargetStillMayWriteItsBinary() {
	step := s.m.buildStep(s.m.Get("."), "link")
	s.Contains(step.WritePaths, filepath.Join(step.WorkspaceRoot, "tool"))
}

func (s *productStepSuite) TestTheDeclarationReachesTheTargetPolicy() {
	want := types.Target{Relinks: "./tool", Product: "bin/tool", ProductTarget: "link-product"}
	s.Equal(want, s.m.Get(".").TargetPolicies["link"])
}

// ciRepairMagusfile names its targets so that no name matters. tidy edits
// a.txt in place and regen writes gen.txt. check reads rw with no write,
// broken never reads rw, stubborn's write never passes, fragile's fails.
const ciRepairMagusfile = `import "magus";
import "fs";

export fun tidy(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["a.txt"], editsExistingSource: true);
    if (ctx.hasCharm("rw")) {
        fs\writeFile("a.txt", "tidy\n");
        return;
    }
    if (fs\readFile("a.txt") != "tidy\n") {
        throw "a.txt is not tidy";
    }
}
export fun regen(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["gen.txt"]);
    fs\writeFile("gen.txt", fs\readFile("input.txt"));
}
export fun check(ctx: magus\Context, args: [str]) > void !> any {
    if (ctx.hasCharm("rw")) {
        fs\writeFile("b.txt", "rewritten\n");
        return;
    }
    throw "check failed";
}
export fun broken(ctx: magus\Context, args: [str]) > void !> any {
    throw "broken failed";
}
export fun stubborn(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["a.txt"], editsExistingSource: true);
    if (ctx.hasCharm("rw")) {
        fs\writeFile("a.txt", "stubborn\n");
        return;
    }
    throw "stubborn failed";
}
export fun fragile(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["a.txt"], editsExistingSource: true);
    if (ctx.hasCharm("rw")) {
        throw "the write arm failed";
    }
    throw "fragile failed";
}
`

const ciNeedsTidy = `export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(tidy); }
`

func TestCIRepairSuite(t *testing.T) { suite.Run(t, new(ciRepairSuite)) }

// ciRepairSuite pins a local ci under rw. It repairs a failing declared
// writer, verifies again, and fails until the repair is committed.
type ciRepairSuite struct{ suite.Suite }

// open commits a workspace whose ci is the given source, a.txt untidy.
func (s *ciRepairSuite) open(ci string, files map[string]string) (*Magus, *testkit.Repo) {
	tree := map[string]string{
		".gitignore":     ".magus/\n",
		"a.txt":          "messy\n",
		"input.txt":      "generated\n",
		"gen.txt":        "generated\n",
		"magusfile.buzz": ciRepairMagusfile + ci,
	}
	for k, v := range files {
		tree[k] = v
	}
	repo := testkit.NewRepository(s.T(), tree)
	m, err := Open(context.Background(), repo.Root(), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err, "Open")
	s.T().Cleanup(func() { _ = m.Close() })
	return m, repo
}

func (s *ciRepairSuite) ci(m *Magus, opts ...RunOption) error {
	return m.RunCI(context.Background(), []types.Target{{Path: ".", Name: "ci"}}, opts...)
}

func (s *ciRepairSuite) read(repo *testkit.Repo, rel string) string {
	b, err := os.ReadFile(repo.Path(rel))
	s.Require().NoError(err)
	return string(b)
}

func (s *ciRepairSuite) TestCleanTreeVerifiesOnceAndRepairsNothing() {
	m, repo := s.open(ciNeedsTidy, map[string]string{"a.txt": "tidy\n"})

	s.Require().NoError(s.ci(m, WithWrite()))
	s.Empty(repo.Git("status", "--porcelain"))
}

func (s *ciRepairSuite) TestFailingDeclaredWriterIsRunUnderReadWrite() {
	m, repo := s.open(ciNeedsTidy, nil)

	_ = s.ci(m, WithWrite())
	s.Equal("tidy\n", s.read(repo, "a.txt"))
}

func (s *ciRepairSuite) TestRepairIsFollowedByAnotherVerifyPass() {
	m, _ := s.open(ciNeedsTidy, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.NotContains(err.Error(), "a.txt is not tidy", "the second pass verified the repaired bytes")
}

func (s *ciRepairSuite) TestRepairedRunFailsAndNamesTheWritersAndFiles() {
	m, repo := s.open(ciNeedsTidy, nil)

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(err.Error(), "ci repaired 1 file through .:tidy: a.txt")
	s.Contains(err.Error(), "Commit them and run ci again")
	var repair *types.UncommittedRepairError
	s.Require().True(errors.As(err, &repair), "the record reads the files without parsing a message")
	sum := sha256.Sum256([]byte(s.read(repo, "a.txt")))
	s.Equal(&types.UncommittedRepairError{
		Writers:    []types.TargetRef{{Project: ".", Target: "tidy"}},
		Files:      []types.RepairedFile{{Path: "a.txt", Digest: hex.EncodeToString(sum[:])}},
		Diagnostic: repair.Diagnostic,
	}, repair)
}

func (s *ciRepairSuite) TestReaderOfReadWriteWithoutAWriteIsNotRepaired() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(check); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.Contains(err.Error(), "check failed")
	s.False(errors.Is(err, types.UncommittedRepair))
	s.NoFileExists(repo.Path("b.txt"), "check declares no write, so ci never runs it under rw")
}

func (s *ciRepairSuite) TestFailureWithNoDeclaredWriterAboveItIsNotRepaired() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(broken); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.Contains(err.Error(), "broken failed")
	s.Empty(repo.Git("status", "--porcelain"))
}

func (s *ciRepairSuite) TestWriterThatFailsAgainAfterItsRepairReturnsItsError() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(stubborn); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.Contains(err.Error(), ".:stubborn: it failed again after its write arm ran")
	s.Contains(err.Error(), "stubborn failed")
	s.Equal("stubborn\n", s.read(repo, "a.txt"))
}

// The branch moves input.txt past its base and leaves gen.txt behind, so
// the drift is this change's.
func (s *ciRepairSuite) TestStaleOutputIsRetriedOnceWithoutReadWrite() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(fresh); }
export fun fresh(ctx: magus\Context, args: [str]) > void !> any {
    ctx.readsFiles(["input.txt"]);
    ctx.writesFiles(["gen.txt"]);
    fs\writeFile("gen.txt", fs\readFile("input.txt"));
}
`, nil)
	s.T().Setenv("MAGUS_VCS_BASE_REF", repo.Head())
	repo.Commit("move the input", map[string]string{"input.txt": "fresh\n"})

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(err.Error(), "ci repaired 1 file through .:ci: gen.txt")
	s.NotContains(err.Error(), "left declared output stale", "the retry passed on the regenerated bytes")
	s.Equal("fresh\n", s.read(repo, "gen.txt"))
}

func (s *ciRepairSuite) TestBaseDriftThatOnlyWarnsDoesNotCloseTheRun() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(regen); }
`, map[string]string{"gen.txt": "stale\n"})

	s.Require().NoError(s.ci(m, WithWrite()), "no change of this branch explains gen.txt, so it is no repair")
	s.Equal("generated\n", s.read(repo, "gen.txt"))
}

func (s *ciRepairSuite) TestInlineMemberFailureIsFound() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(lint); }
export fun lint(ctx: magus\Context, args: [str]) > void { ctx.needs(tidy); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(err.Error(), "through .:tidy: a.txt", "the original failure is the one repaired")
	s.Equal("tidy\n", s.read(repo, "a.txt"))
}

func (s *ciRepairSuite) TestCrossProjectMemberFailureIsFound() {
	m, repo := s.open(`import "project/lib";
magus\project({"depends_on": ["lib"]});
export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(lib.tidy); }
`, map[string]string{
		"a.txt":              "tidy\n",
		"lib/magusfile.buzz": ciRepairMagusfile,
		"lib/a.txt":          "messy\n",
		"lib/input.txt":      "generated\n",
		"lib/gen.txt":        "generated\n",
	})

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(err.Error(), "through lib:tidy: lib/a.txt")
	s.Equal("tidy\n", s.read(repo, "lib/a.txt"))
}

func (s *ciRepairSuite) TestInlineMemberWithoutAWriteIsNotRepaired() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(lint); }
export fun lint(ctx: magus\Context, args: [str]) > void { ctx.needs(check); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.Contains(err.Error(), "check failed")
	s.NoFileExists(repo.Path("b.txt"))
}

func (s *ciRepairSuite) TestSeveralFailuresInOnePassAreEachDecided() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(tidy, broken); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.Contains(err.Error(), "broken failed", "a failure no repair clears is the answer")
	s.True(errors.Is(err, types.UncommittedRepair), "the writer beside it was repaired: %v", err)
	s.Equal("tidy\n", s.read(repo, "a.txt"))
}

func (s *ciRepairSuite) TestRepairRunThatFailsReturnsItsError() {
	m, _ := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(fragile); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.Contains(err.Error(), "repairing .:fragile under rw")
	s.Contains(err.Error(), "the write arm failed")
}

// gen.txt is stale on the base, so its regeneration only warns and is no
// repair of tidy's.
func (s *ciRepairSuite) TestFileChangedOutsideARepairedChainIsNotAttributed() {
	m, _ := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(tidy, regen); }
`, map[string]string{"gen.txt": "stale\n"})

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(err.Error(), "ci repaired 1 file through .:tidy: a.txt.")
	s.NotContains(err.Error(), "gen.txt")
}

func (s *ciRepairSuite) TestFailureAfterARepairNamesTheChangedFiles() {
	m, _ := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(stubborn); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(err.Error(), "through .:stubborn: a.txt")
}

// ciOuterInner is outer, a declared writer, over inner, which declares no
// write and passes only under rw.
const ciOuterInner = `export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(outer); }
export fun outer(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["a.txt"], editsExistingSource: true);
    ctx.needs(inner);
}
export fun inner(ctx: magus\Context, args: [str]) > void !> any {
    if (ctx.hasCharm("rw")) {
        fs\writeFile("a.txt", "tidy\n");
        return;
    }
    if (fs\readFile("a.txt") != "tidy\n") {
        throw "inner: a.txt is not tidy";
    }
}
`

// ciNotices runs ci under opts and returns the notices it printed and its
// error.
func (s *ciRepairSuite) ciNotices(m *Magus, opts ...RunOption) (string, error) {
	var stream, notices bytes.Buffer
	sink, err := NewSink(output.JSONL, &stream, &notices)
	s.Require().NoError(err)
	runErr := s.ci(m, append(opts, WithSink(sink))...)
	s.Require().NoError(sink.Close())
	return notices.String(), runErr
}

func (s *ciRepairSuite) TestFailureBeneathADeclaredWriterRepairsThatWriter() {
	m, _ := s.open(ciOuterInner, nil)

	notices, err := s.ciNotices(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(notices, "repairing .:outer under rw: .:inner failed beneath it")
	s.Contains(err.Error(), "through .:outer: a.txt")
}

func (s *ciRepairSuite) TestReadWriteReachesTheMembersOfARepair() {
	m, repo := s.open(ciOuterInner, nil)

	_ = s.ci(m, WithWrite())
	s.Equal("tidy\n", s.read(repo, "a.txt"), "inner ran under the rw its writer's repair carried")
}

func (s *ciRepairSuite) TestFailingDeclaredWriterSaysItFailedItsCheck() {
	m, _ := s.open(ciNeedsTidy, nil)

	notices, _ := s.ciNotices(m, WithWrite())
	s.Contains(notices, "repairing .:tidy under rw: it failed its check")
}

func (s *ciRepairSuite) TestFailureBeneathAWriterIsRepairedThoughItDoesNotReadReadWrite() {
	m, _ := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(outer); }
export fun outer(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["a.txt"], editsExistingSource: true);
    ctx.needs(broken);
}
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.Contains(err.Error(), "repairing .:outer under rw", "the writer runs once though it cannot help")
	s.Contains(err.Error(), "broken failed")
}

func (s *ciRepairSuite) TestNearestDeclaredWriterIsChosenOverAnOuterOne() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(big); }
export fun big(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["b.txt"], editsExistingSource: true);
    if (ctx.hasCharm("rw")) {
        fs\writeFile("b.txt", "big\n");
    }
    ctx.needs(tidy);
}
`, map[string]string{"b.txt": "b\n"})

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(err.Error(), "through .:tidy: a.txt.")
	s.Equal("b\n", s.read(repo, "b.txt"), "big holds tidy, so it is not the nearest")
}

func (s *ciRepairSuite) TestTwoWritersThatDoNotContainEachOtherAreBothRepaired() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(left, right); }
export fun left(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["a.txt"], editsExistingSource: true);
    ctx.needs(inner);
}
export fun right(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["c.txt"], editsExistingSource: true);
    if (ctx.hasCharm("rw")) {
        fs\writeFile("c.txt", "right\n");
    }
    ctx.needs(inner);
}
export fun inner(ctx: magus\Context, args: [str]) > void !> any {
    if (ctx.hasCharm("rw")) {
        fs\writeFile("a.txt", "tidy\n");
        return;
    }
    if (fs\readFile("a.txt") != "tidy\n") {
        throw "inner: a.txt is not tidy";
    }
}
`, map[string]string{"c.txt": "c\n"})

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Contains(err.Error(), "through .:left, .:right: a.txt, c.txt")
	s.Equal("right\n", s.read(repo, "c.txt"))
}

func (s *ciRepairSuite) TestAdvisoryFailureIsNotRepaired() {
	m, repo := s.open(`magus\project({"targets": {"tidy": {"advisory": "a style nit does not mean the change is wrong"}}});
export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(tidy, broken); }
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().Error(err)
	s.Contains(err.Error(), "broken failed")
	s.False(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Equal("messy\n", s.read(repo, "a.txt"), "ci carried on past tidy, so it is no failure to repair")
}

func (s *ciRepairSuite) TestFailureInsideACatchingComposerIsStillFound() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(wrap); }
export fun wrap(ctx: magus\Context, args: [str]) > void !> any {
    try {
        ctx.needs(tidy);
    } catch (err: any) {
        throw "wrap: {err}";
    }
}
`, nil)

	err := s.ci(m, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Equal("tidy\n", s.read(repo, "a.txt"), "the rethrown string lost the chain; the run's record kept it")
}

func (s *ciRepairSuite) TestRepairDoesNotInheritANarrowedSelection() {
	n := project.OpNarrowing{Op: "go-test", Bin: "go"}
	o := run{Cache: true, narrowing: &n, Charms: CharmsForCI([]string{types.CharmReadWrite})}

	s.Equal(run{Charms: []string{types.CharmReadWrite}}, repairRun(o, []string{types.CharmReadWrite, types.CharmUpdate}),
		"no narrowing, since it is less than the writer; no cache, since a replay writes nothing; never update")
}

// A ci run under rw makes several runs on one cache, so each footer must
// count its own run.
func (s *ciRepairSuite) TestFooterCountsItsOwnRunOnly() {
	m, _ := s.open(`export fun one(ctx: magus\Context, args: [str]) > void {}
export fun two(ctx: magus\Context, args: [str]) > void {}
`, nil)
	targets := []types.Target{{Path: ".", Name: "one"}, {Path: ".", Name: "two"}}
	var footers []map[string]any
	for range 2 {
		var stream bytes.Buffer
		sink, err := NewSink(output.JSONL, &stream, io.Discard)
		s.Require().NoError(err)
		s.Require().NoError(m.Run(context.Background(), targets, WithSink(sink)))
		s.Require().NoError(sink.Close())
		footers = append(footers, runSummaries(s.T(), stream.String())...)
	}

	s.Require().Len(footers, 2, "each run prints one footer")
	counted := func(f map[string]any) float64 {
		hits, _ := f["hits"].(float64)
		misses, _ := f["misses"].(float64)
		return hits + misses
	}
	s.InDelta(2.0, counted(footers[1]), 0, "the second run counted two targets, not four: %v", footers[1])
}

// runSummaries decodes each run.summary record of a JSONL stream.
func runSummaries(t *testing.T, stream string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(stream) {
		var rec map[string]any
		require.NoError(t, codecjson.Unmarshal([]byte(line), &rec), "line %q", line)
		if rec["type"] == "run.summary" {
			out = append(out, rec)
		}
	}
	return out
}

func (s *ciRepairSuite) TestRunWithoutReadWriteRepairsNothing() {
	m, repo := s.open(ciNeedsTidy, nil)

	err := s.ci(m)
	s.Require().Error(err)
	s.Contains(err.Error(), "a.txt is not tidy")
	s.Equal("messy\n", s.read(repo, "a.txt"))
}

func (s *ciRepairSuite) TestDryRunRepairsNothing() {
	m, repo := s.open(ciNeedsTidy, nil)

	_ = s.ci(m, WithWrite(), WithDryRun())
	s.Equal("messy\n", s.read(repo, "a.txt"))
}

func (s *ciRepairSuite) TestRunWithoutVersionControlRepairsNothingAndSaysSo() {
	s.T().Setenv("MAGUS_VCS_ENABLED", "")
	s.T().Setenv("MAGUS_VCS_NAME", "")
	w := testkit.NewWorkspace(s.T())
	w.Write("a.txt", "messy\n")
	w.Magusfile(ciRepairMagusfile + ciNeedsTidy)
	m, err := Open(context.Background(), w.Root(), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err, "Open")
	s.T().Cleanup(func() { _ = m.Close() })
	var stream, notices bytes.Buffer
	sink, err := NewSink(output.JSONL, &stream, &notices)
	s.Require().NoError(err)

	err = s.ci(m, WithWrite(), WithSink(sink))
	s.Require().NoError(sink.Close())
	s.Require().Error(err)
	s.Contains(err.Error(), "a.txt is not tidy")
	s.Contains(notices.String(), "rw is carried, but no version control claims")
	s.Contains(notices.String(), "so this ci run verifies only")
	b, readErr := os.ReadFile(w.Path("a.txt"))
	s.Require().NoError(readErr)
	s.Equal("messy\n", string(b))
}

func (s *ciRepairSuite) TestUpdateNeverReachesARepair() {
	m, repo := s.open(`export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(pinned); }
export fun pinned(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["a.txt"], editsExistingSource: true);
    if (ctx.hasCharm("update")) {
        fs\writeFile("a.txt", "refreshed\n");
        return;
    }
    if (ctx.hasCharm("rw")) {
        fs\writeFile("a.txt", "tidy\n");
        return;
    }
    if (fs\readFile("a.txt") != "tidy\n") {
        throw "a.txt is not tidy";
    }
}
`, nil)

	_ = s.ci(m, WithCharms(types.CharmReadWrite, types.CharmUpdate))
	s.Equal("tidy\n", s.read(repo, "a.txt"))
}

func (s *ciRepairSuite) TestRunAfterTheCommitRepairsNothing() {
	m, repo := s.open(ciNeedsTidy, nil)
	s.Require().Error(s.ci(m, WithWrite()))
	repo.Commit("tidy", nil)

	s.Require().NoError(s.ci(m, WithWrite()))
	s.Empty(repo.Git("status", "--porcelain"))
}

func (s *ciRepairSuite) TestInPlaceUpdateDeclaresAWrite() {
	p := &types.Project{TargetUpdates: map[string][]types.UpdateRef{"tidy": {{Glob: "*.go"}}}}
	s.True(declaresOwnWrite(p, "tidy"))
}

func (s *ciRepairSuite) TestOutputDeclaresAWrite() {
	p := &types.Project{TargetOutputs: map[string][]types.OutputRef{"regen": {{Glob: "gen/**"}}}}
	s.True(declaresOwnWrite(p, "regen"))
}

func (s *ciRepairSuite) TestTargetWithoutWritesFilesDeclaresNoWrite() {
	s.False(declaresOwnWrite(&types.Project{Outputs: types.MustParseGlobs("gen/**")}, "check"),
		"a project-wide output is no target's own declaration")
}

func (s *ciRepairSuite) TestWriteDeclaredByAMemberIsNotTheTargetsOwn() {
	p := &types.Project{
		TargetChains:  map[string][]types.ChainStep{"format": {{Target: "regen"}}},
		TargetOutputs: map[string][]types.OutputRef{"regen": {{Glob: "gen/**"}}},
	}
	s.False(declaresOwnWrite(p, "format"))
	s.True(declaresOutput(p, "format"), "the chain-walking neighbour still sees it")
}

// resolveCounter is a telemetry provider that counts the spell compiles a run makes,
// by spell name; every other method is observability.Nop's.
type resolveCounter struct {
	observability.Nop
	mu     sync.Mutex
	counts map[string]int
}

func (c *resolveCounter) Enabled() bool { return true }

func (c *resolveCounter) RecordBuzzSpellResolve(_ context.Context, r observability.BuzzSpellResolve) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	c.counts[r.Spell]++
}

func (c *resolveCounter) compiles(spell string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[spell]
}

var _ observability.Provider = (*resolveCounter)(nil)

func TestSpellCompiledOncePerRunSuite(t *testing.T) { suite.Run(t, new(spellCompiledOncePerRunSuite)) }

// spellCompiledOncePerRunSuite pins how often a run compiles a spell its magusfiles import.
type spellCompiledOncePerRunSuite struct{ suite.Suite }

func importedSpell(name string) string {
	return fmt.Sprintf("export fun mgs_getName() > str { return %q; }\n", name)
}

func (s *spellCompiledOncePerRunSuite) open(tree map[string]string) (*Magus, *resolveCounter) {
	tree[".gitignore"] = ".magus/\n"
	repo := testkit.NewRepository(s.T(), tree)
	counter := &resolveCounter{}
	m, err := Open(context.Background(), repo.Root(), workspace.WithTelemetryProvider(counter), WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err, "Open")
	s.T().Cleanup(func() { _ = m.Close() })
	return m, counter
}

func (s *spellCompiledOncePerRunSuite) TestRunCompilesAnImportedSpellOnce() {
	m, counter := s.open(map[string]string{
		"spells/compiledonce.buzz": importedSpell("compiledonce"),
		"magusfile.buzz": `import "magus";
import "spells/compiledonce";
export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(one, two); }
export fun one(ctx: magus\Context, args: [str]) > void {}
export fun two(ctx: magus\Context, args: [str]) > void {}
`,
	})

	s.Require().NoError(m.Run(context.Background(), []types.Target{{Path: ".", Name: "ci"}}))
	s.Equal(1, counter.compiles("compiledonce"))
}

func (s *spellCompiledOncePerRunSuite) TestRepairPassCompilesTheSpellAgain() {
	m, counter := s.open(map[string]string{
		"spells/repaircompiled.buzz": importedSpell("repaircompiled"),
		"a.txt":                      "messy\n",
		"magusfile.buzz": `import "spells/repaircompiled";
` + ciRepairMagusfile + ciNeedsTidy,
	})

	err := m.RunCI(context.Background(), []types.Target{{Path: ".", Name: "ci"}}, WithWrite())
	s.Require().True(errors.Is(err, types.UncommittedRepair), "got %v", err)
	s.Equal(3, counter.compiles("repaircompiled"), "verify, repair and verify again are three runs, each compiling the spell once")
}
