package e2e

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/egladman/magus"
	"github.com/egladman/magus/libs/clikit/output"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// writeProject creates root/name/magusfile.buzz with body. No magus.project
// call is written: a bare magusfile that defines targets is expected to run via
// the auto-bound magusfile spell.
func writeProject(t *testing.T, root, name, body string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), []byte(body), 0o644))
	return dir
}

// TestRunMultipleTargetsRunsAllProjectTargetPairs is a behavioural baseline:
// running two custom targets across two projects must execute all four
// (project,target) pairs. It guards the scheduler against dropping or
// collapsing work as the run engine evolves.
func TestRunMultipleTargetsRunsAllProjectTargetPairs(t *testing.T) {
	root := t.TempDir()
	body := `
import "magus";
import "fs";
export fun alpha(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["ran-alpha"]);
    fs\writeFile("ran-alpha", "1");
}
export fun beta(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["ran-beta"]);
    fs\writeFile("ran-beta", "1");
}
`
	for _, name := range []string{"svc-a", "svc-b"} {
		writeProject(t, root, name, body)
	}

	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	alpha, err := m.ExpandPath(types.Target{Name: "alpha"})
	require.NoError(t, err, "ExpandPath alpha")
	beta, err := m.ExpandPath(types.Target{Name: "beta"})
	require.NoError(t, err, "ExpandPath beta")
	require.NoError(t, m.Run(ctx, append(alpha, beta...)), "Run")

	for _, svc := range []string{"svc-a", "svc-b"} {
		for _, tgt := range []string{"alpha", "beta"} {
			p := filepath.Join(root, svc, "ran-"+tgt)
			_, err := os.Stat(p)
			require.NoErrorf(t, err, "expected %s:%s to have run (missing %s)", svc, tgt, p)
		}
	}
}

// A workspace opened at a bare directory has no marker, so the guard once
// fell back to the cwd's workspace. This one keeps `build svc` for a person.
func TestRunIsNeverJudgedByTheWorkspaceInTheCwd(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "magus.yaml"), nil, 0o644))
	writeProject(t, cwd, "svc", `
import "magus";
magus\project({"targets": {"build": {"needs_approval": "a test run that needs approval"}}});
export fun build(ctx: magus\Context, args: [str]) > void {}
`)
	t.Chdir(cwd)

	root := t.TempDir()
	writeProject(t, root, "svc", "import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void !> any {}\n")
	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	targets, err := m.ExpandPath(types.Target{Name: "build"})
	require.NoError(t, err, "ExpandPath")
	require.NoError(t, m.Run(ctx, targets), "Run")
}

// TestRunToolchainChangeRebuilds is the R1 proof: a project's cached build is
// replayed when nothing changes, but a change in the spell's probed toolchain
// version (with identical sources) produces a miss and re-runs. The fake spell
// has no sources, so the only key input that varies here is ToolVersions.
func TestRunToolchainChangeRebuilds(t *testing.T) {
	t.Setenv("MAGUS_CACHE_TOOL_VERSION", "project")

	root := t.TempDir()
	projDir := filepath.Join(root, "svc")
	require.NoError(t, os.MkdirAll(projDir, 0o755))
	versionFile := filepath.Join(projDir, "VERSION")
	require.NoError(t, os.WriteFile(versionFile, []byte("v1"), 0o644))

	fake := spells.NewSpell(
		"faketool",
		spells.WithInvoker(func(_ context.Context, req spells.InvokeRequest) (any, error) {
			// Outside the project, so it is no undeclared write (MGS4011).
			f, err := os.OpenFile(filepath.Join(req.Dir, "..", "count"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			_, err = f.WriteString("x")
			return nil, err
		}),
		spells.WithTools(map[string]spells.Tool{"tool": {Probe: spells.Command{Bin: "tool", Args: []string{"--version"}}}}),
		spells.WithVersionProber(func(_ context.Context, _ spells.Command, dir string) (string, error) {
			return readFile(t, filepath.Join(dir, "VERSION")), nil
		}),
	)
	project.DefaultSpellRegistry().RegisterSpell(fake)
	t.Cleanup(func() { project.DefaultSpellRegistry().UnregisterSpell("faketool") })

	// Register the project explicitly via a magusfile instead of marker-based auto-detection.
	require.NoError(t, os.WriteFile(filepath.Join(projDir, "magusfile.buzz"), []byte(
		`import "magus";`+"\n"+
			`import "magus/spell/faketool";`+"\n"+
			`magus\project("svc", {"spells": [faketool]});`+"\n",
	), 0o644))

	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	targets, err := m.ExpandPath(types.Target{Name: "build"})
	require.NoError(t, err, "ExpandPath")
	count := func() int { return len(readFile(t, filepath.Join(root, "count"))) }

	// Run 1: cache miss → the spell runs once.
	require.NoError(t, m.Run(ctx, targets), "run 1")
	require.Equal(t, 1, count(), "after run 1")

	// Run 2: identical inputs → cache hit → the spell is skipped.
	require.NoError(t, m.Run(ctx, targets), "run 2")
	require.Equal(t, 1, count(), "after run 2 (expected cache hit)")

	// Toolchain upgrade: the probe now returns a new version → key changes →
	// miss → the spell runs again.
	require.NoError(t, os.WriteFile(versionFile, []byte("v2"), 0o644))
	require.NoError(t, m.Run(ctx, targets), "run 3")
	require.Equal(t, 2, count(), "after run 3 (toolchain change → expected miss)")
}

// TestMagusfileTargetsRunWithoutBeingDeclared is the contract that replaced the
// old double-bind guard: a magusfile declares no spell at all and its own targets
// still run, exactly once. Binding the magusfile driver is magus's job: it is
// what makes the file runnable, not a toolchain the author opts into.
func TestMagusfileTargetsRunWithoutBeingDeclared(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "svc")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	src := `import "magus";
import "os";
import "proc";
magus\project("svc", {});
export fun hit(ctx: magus\Context, args: [str]) > void !> any {
    final c = proc\shell("printf x >> ../count");
    proc\exec(c.bin, c.args, "", proc\ExecOptions{});
}
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), []byte(src), 0o644))

	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	targets, err := m.ExpandPath(types.Target{Name: "hit"})
	require.NoError(t, err, "ExpandPath")
	require.NoError(t, m.Run(ctx, targets), "Run")
	assert.Equal(t, 1, len(readFile(t, filepath.Join(root, "count"))), "target ran more than once (double-bind regression)")
}

// TestDeclaringMagusfileAsASpellIsRejected pins the migration. Declaring it was a
// no-op that still taught every reader magusfile was a toolchain adapter, so it
// now fails with MGS1017 and the fix rather than being silently ignored.
//
// The import is the case a real magusfile hits: the `"spells": [magusfile]` entry
// can only be written with the handle in scope, and the handle only comes from
// this import, so the import check is what fires. The list check behind it stays
// as the backstop for a locally-defined spell that names itself "magusfile".
func TestDeclaringMagusfileAsASpellIsRejected(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "svc")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	src := `import "magus";
import "magus/spell/magusfile";
magus\project("svc", {"spells": [magusfile]});
export fun hit(ctx: magus\Context, args: [str]) > void {}
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "magusfile.buzz"), []byte(src), 0o644))

	_, err := magus.Open(context.Background(), root, magus.WithSpawnRule(tier.Ceiling))
	require.Error(t, err, "declaring the magusfile driver must fail")
	assert.Contains(t, err.Error(), string(types.MagusfileIsNotASpell))
	assert.Contains(t, err.Error(), "magusfile is not a spell")
	assert.Contains(t, err.Error(), "delete the", "the error must carry the fix")
}

// TestBuiltinSpellVersionProbeIsDataDriven proves the version probe is wired
// from each spell's Teal-declared version_cmd (via spells.json), not a Go table:
// "go" declares version_cmd and gets a probe; "json" declares none and gets no
// probe (so it never touches the cache key).
func TestBuiltinSpellVersionProbeIsDataDriven(t *testing.T) {
	goSpell, ok := project.DefaultSpellRegistry().Lookup("go")
	require.True(t, ok, "go spell not registered")
	assert.True(t, goSpell.HasVersionProbe(), "go spell has no version probe; mgs_getTools is not wired")

	jsonSpell, ok := project.DefaultSpellRegistry().Lookup("json")
	if ok {
		assert.False(t, jsonSpell.HasVersionProbe(), "json spell unexpectedly has a version probe (it declares no tools)")
	}
}

// TestRunWithJSONLSink verifies the public JSONL sink: an embedder passing a plain
// io.Writer receives JSONL run events without importing any internal package, once it
// closes the sink.
func TestRunWithJSONLSink(t *testing.T) {
	root := t.TempDir()
	writeProject(t, root, "svc", "import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void {}\n")

	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	targets, err := m.ExpandPath(types.Target{Name: "build"})
	require.NoError(t, err, "ExpandPath")
	var buf, notices bytes.Buffer
	sink, err := magus.NewSink(output.JSONL, &buf, &notices)
	require.NoError(t, err, "NewSink")
	require.NoError(t, m.Run(ctx, targets, magus.WithSink(sink)), "Run")
	require.NoError(t, sink.Close(), "Close")
	out := buf.String()
	require.NotEmpty(t, out, "the JSONL sink produced no output (writer not wired or not flushed)")
	assert.Contains(t, out, "svc", "report output missing project")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

// TestRunCIComposesMagusfileTarget verifies ci is an ordinary magusfile target:
// the magusfile defines `ci` and composes the pipeline with magus.needs, so
// running it executes the declared steps. magus no longer hardcodes the chain —
// it only forces read-only mode. Step ordering is the magusfile's concern (here
// test depends on build), so the recorded order is build-then-test.
func TestRunCIComposesMagusfileTarget(t *testing.T) {
	root := t.TempDir()
	body := `
import "magus";
import "os";
import "proc";
fun record(name: str) > void !> any {
    final c = proc\shell("printf '%s\n' " + name + " >> ../ci-order");
    proc\exec(c.bin, c.args, "", proc\ExecOptions{});
}
export fun build(ctx: magus\Context, args: [str]) > void !> any { record("build"); }
export fun test(ctx: magus\Context, args: [str]) > void !> any {
    ctx.needs(build);
    record("test");
}
export fun ci(ctx: magus\Context, args: [str]) > void {
    ctx.needs(test);
}
`
	writeProject(t, root, "svc", body)

	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	targets, err := m.ExpandPath(types.Target{Name: "ci"})
	require.NoError(t, err, "ExpandPath")
	require.NoError(t, m.RunCI(ctx, targets), "RunCI")

	got, err := os.ReadFile(filepath.Join(root, "ci-order"))
	require.NoError(t, err, "ci-order log not written")
	assert.Equal(t, "build\ntest\n", string(got), "CI step order")
}

// A skip_cache composer must still execute its body on every invocation, but
// its cacheable ctx.needs members should mint and replay their own entries. The
// second run reaches build again through ci; only a child cache hit keeps the
// side-effect log to one line.
func TestSkipCacheComposerCachesDynamicNeedsMember(t *testing.T) {
	root := t.TempDir()
	body := `
import "magus";
import "proc";
magus\project({"targets": {"ci": {"skip_cache": "test composer"}}});
fun record(name: str) > void !> any {
    final c = proc\shell("printf '%s\n' " + name + " >> cache-order");
    proc\exec(c.bin, c.args, "", proc\ExecOptions{});
}
export fun build(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["cache-order"]);
    record("build");
}
export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(build); }
`
	writeProject(t, root, "svc", body)

	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	targets, err := m.ExpandPath(types.Target{Name: "ci"})
	require.NoError(t, err, "ExpandPath")
	require.NoError(t, m.Run(ctx, targets), "first run")
	require.NoError(t, m.Run(ctx, targets), "second run")

	got, err := os.ReadFile(filepath.Join(root, "svc", "cache-order"))
	require.NoError(t, err, "cache-order log not written")
	assert.Equal(t, "build\n", string(got), "the cacheable member must replay on the second dynamic dispatch")
}

// A single ctx.needs call can fan out to several cacheable members. The
// uncached composer's scheduler lease is yielded once around that whole fan-out,
// not once by each member: a second RUnlock would panic before either target ran.
func TestSkipCacheComposerCachesConcurrentNeedsMembers(t *testing.T) {
	root := t.TempDir()
	body := `
import "magus";
import "proc";
magus\project({"targets": {"ci": {"skip_cache": "test composer"}}});
fun record(name: str) > void !> any {
    final c = proc\shell("sleep 0.05; printf '%s\n' " + name + " >> " + name + "-runs");
    proc\exec(c.bin, c.args, "", proc\ExecOptions{});
}
export fun a(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["a-runs"]);
    record("a");
}
export fun b(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["b-runs"]);
    record("b");
}
export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(a, b); }
`
	writeProject(t, root, "svc", body)

	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	targets, err := m.ExpandPath(types.Target{Name: "ci"})
	require.NoError(t, err, "ExpandPath")
	require.NoError(t, m.Run(ctx, targets), "first run")
	require.NoError(t, m.Run(ctx, targets), "second run")

	runs := make(map[string]string, 2)
	for _, name := range []string{"a", "b"} {
		got, err := os.ReadFile(filepath.Join(root, "svc", name+"-runs"))
		require.NoError(t, err, "%s-runs log not written", name)
		runs[name] = string(got)
	}
	assert.Equal(t, map[string]string{
		"a": "a\n",
		"b": "b\n",
	}, runs, "each concurrent member must replay from its own dynamic cache entry")
}

// A cacheable member reached through an uncached composer can itself compose a
// skip_cache target. It must run that target before checking the member's cache;
// otherwise the member can replay around a declaration that says it always runs.
// This is deliberately two levels deep: the top-level gate pass skips ci because
// ci is uncached, so only the dynamic cache boundary can repair build's replay.
func TestSkipCacheComposerRunsNestedSkipCacheGateBeforeMemberReplay(t *testing.T) {
	root := t.TempDir()
	body := `
import "magus";
import "proc";
magus\project({"targets": {
    "ci": {"skip_cache": "test composer"},
    "generate": {"skip_cache": "always regenerate"},
}});
fun record(name: str) > void !> any {
    final c = proc\shell("printf '%s\n' " + name + " >> ../generator-runs");
    proc\exec(c.bin, c.args, "", proc\ExecOptions{});
}
export fun generate(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["generated"]);
    final c = proc\shell("printf generated > generated");
    proc\exec(c.bin, c.args, "", proc\ExecOptions{});
    record("generate");
}
export fun build(ctx: magus\Context, args: [str]) > void !> any { ctx.needs(generate); }
export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(build); }
`
	writeProject(t, root, "svc", body)

	ctx := context.Background()
	m, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err, "Open")
	defer func() { _ = m.Close() }()

	targets, err := m.ExpandPath(types.Target{Name: "ci"})
	require.NoError(t, err, "ExpandPath")
	require.NoError(t, m.Run(ctx, targets), "first run")
	require.NoError(t, m.Run(ctx, targets), "second run")

	got, err := os.ReadFile(filepath.Join(root, "generator-runs"))
	require.NoError(t, err, "generator-runs log not written")
	assert.Equal(t, "generate\ngenerate\n", string(got), "the nested skip_cache gate must run again before build checks its cache")
}

// TestNestedSDKRunKnowsItsAncestry is the regression for the CI break this package
// found: shard 0 refused svc-a alpha with MGS3009 because the SDK consumer could not
// name the invocation whose claim had filled the machine budget.
//
// The chain: the shard's own `magus` run claims the machine's memory, then execs `go
// test`, which runs THIS process, which drives magus in-process. Only the CLI and the
// server stamp invocation ancestry onto a context, so a library caller has none, and
// admission read the context alone, judged this process a nested magus that had lost
// its ancestry, and refused it against its own parent's claim.
//
// magus puts the ancestry on every op subprocess it starts (run.childEnv), so the
// variable is right here in the environment. This asserts the two travel TOGETHER,
// which is the invariant admission now relies on. It skips when run outside magus,
// where neither is set and there is nothing to be a descendant of.
func TestNestedSDKRunKnowsItsAncestry(t *testing.T) {
	if os.Getenv("MAGUS_LEVEL") == "" {
		t.Skip("not running under magus; there is no ancestry to inherit")
	}
	assert.NotEmpty(t, os.Getenv("MAGUS_INVOCATION_ANCESTORS"),
		"a magus-spawned process inherits MAGUS_LEVEL, so it must inherit the ancestry too;"+
			" without it every in-process SDK run is refused against its own parent's claim")
}
