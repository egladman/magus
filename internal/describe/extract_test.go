package describe

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func nodeByName(nodes []types.TargetGraphNode, name string) (types.TargetGraphNode, bool) {
	for _, n := range nodes {
		if n.Name == name {
			return n, true
		}
	}
	return types.TargetGraphNode{}, false
}

func TestBuild(t *testing.T) {
	src := `import "magus";

// ── section divider ───────────────────────────────────────
// foo does a thing. This second sentence is dropped.
export fun foo_bar(ctx: magus\Context, args: [str]) > void {
    ctx.needs(baz);
    // ctx.needs(baz) — a mention in a comment must not count
}

// separated by a blank line, so it must NOT attach

export fun baz(ctx: magus\Context, args: [str]) > void { magus\doctor([]); }

export fun gen_all(ctx: magus\Context, args: [str]) > void {
    ctx.needs(ctx.glob("*-gen"));
}

export fun a_gen(ctx: magus\Context, args: [str]) > void { go["x"](); }
`
	g := Extract(src)

	foo, ok := nodeByName(g, "foo-bar")
	require.True(t, ok, "missing foo-bar; got %v", g)
	// The comment mention of ctx.needs(baz) adds no second edge.
	wantFoo := types.TargetGraphNode{
		Name:         "foo-bar",
		Declared:     "foo_bar",
		Doc:          "foo does a thing.",
		Dependencies: []string{"baz"},
		Chain:        types.Needs("baz"),
	}
	assert.Equal(t, wantFoo, foo)

	baz, _ := nodeByName(g, "baz")
	assert.Empty(t, baz.Doc, "blank line breaks contiguity")

	genAll, _ := nodeByName(g, "gen-all")
	assert.Equal(t, []string{"a-gen"}, genAll.Dependencies, "*-gen glob")
}

// TestCharms checks that a target's charm reads are extracted: the magus.hasCharm
// names (including the built-in "rw"), sorted and deduped, while a has_charm
// mention in a comment or string does not count.
func TestCharms(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    if (ctx.hasCharm("container")) { ctx.needs(image_build); }
    else { ctx.needs(go_build); }
}
export fun fmt(ctx: magus\Context, args: [str]) > void {
    if (ctx.hasCharm("rw")) { go["go-fmt"](); }
    // ctx.hasCharm("ignored") in a comment must not count
}
export fun plain(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	build, _ := nodeByName(g, "build")
	assert.Equal(t, []string{"container"}, build.Charms)
	fmtNode, _ := nodeByName(g, "fmt")
	assert.Equal(t, []string{"rw"}, fmtNode.Charms, `has_charm("rw"), comment mention ignored`)
	plain, _ := nodeByName(g, "plain")
	assert.Empty(t, plain.Charms)
}

// TestCtxFormCharms checks that a ctx-form target's ctx.hasCharm reads are extracted
// too, so the static charm inventory (the doctor's charm/target-collision and
// has_charm-typo checks) sees them; the receiver is ctx, not magus, but the charm
// name is a real read all the same.
func TestCtxFormCharms(t *testing.T) {
	g := Extract(`import "magus";
export fun release(ctx: magus\Context, args: [str]) > void {
    if (ctx.hasCharm("cd")) { ctx.writesFiles(["dist/pkg.tar.gz"]); }
}
`)
	release, _ := nodeByName(g, "release")
	assert.Equal(t, []string{"cd"}, release.Charms, "ctx.hasCharm names are extracted statically")
}

// TestHasCharmBothReceivers pins that has_charm is read through BOTH receivers: the
// still-live magus.hasCharm global query and the ctx.hasCharm form. Unlike
// needs/inputs/outputs (ctx-only now), has_charm keeps its global, so a target reading
// either must contribute the same charm to the static inventory, or the doctor charm
// checks and the MAGUS.md listing would silently miss a magus.hasCharm read.
func TestHasCharmBothReceivers(t *testing.T) {
	viaCtx := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void { if (ctx.hasCharm("container")) {} }
`)
	viaMagus := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void { if (magus\hasCharm("container")) {} }
`)
	c, _ := nodeByName(viaCtx, "build")
	m, _ := nodeByName(viaMagus, "build")
	assert.Equal(t, []string{"container"}, c.Charms, "ctx.hasCharm read is extracted")
	assert.Equal(t, c.Charms, m.Charms, "magus.hasCharm must yield the identical charm inventory")
}

// TestCtxFormCharmBranchSeesBothArms is the regression guard for the reason the graph
// is read statically rather than by running the body: a target whose dependency is
// gated on a charm declares a DIFFERENT edge per branch. The static read sees BOTH
// (image-build AND go-build); a run/discovery under one charm configuration would see
// only the arm it took, silently dropping the other edge from the graph and the
// affected set.
func TestCtxFormCharmBranchSeesBothArms(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    if (ctx.hasCharm("container")) {
        ctx.needs(image_build);
    } else {
        ctx.needs(go_build);
    }
}
export fun image_build(ctx: magus\Context, args: [str]) > void {}
export fun go_build(ctx: magus\Context, args: [str]) > void {}
`)
	build, ok := nodeByName(g, "build")
	require.True(t, ok, "build node present")
	assert.ElementsMatch(t, []string{"image-build", "go-build"}, build.Dependencies,
		"both arms of the ctx.hasCharm branch must be edges, not just the arm a run would take")
}

// TestInputsOutputs pins the per-target cache-footprint extraction: magus.inputs /
// magus.outputs string-literal globs are collected per target, a mention in a comment
// is ignored, and a target that declares neither carries empty sets.
func TestInputsOutputs(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles(["src/**", "tsconfig.json"]);
    ctx.writesFiles(["dist/**"]);
    // ctx.readsFiles(["ignored"]) in a comment must not count
}
export fun test(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles(["src/**"]);
}
export fun plain(ctx: magus\Context, args: [str]) > void { }
`)
	build, _ := nodeByName(g, "build")
	// A bare-literal glob is a same-project input: empty Project (meaning "this target's
	// own project", filled at resolution), Rel the glob.
	wantBuild := types.TargetGraphNode{
		Name:       "build",
		ReadsFiles: []types.InputRef{{Glob: "src/**"}, {Glob: "tsconfig.json"}},
		// Same shape on the outputs side, in the type that carries the OPPOSITE edge: an
		// empty Project means "this target's own project", filled at resolution.
		WritesFiles: []types.OutputRef{{Glob: "dist/**"}},
	}
	assert.Equal(t, wantBuild, build)
	testNode, _ := nodeByName(g, "test")
	assert.Equal(t, []types.InputRef{{Glob: "src/**"}}, testNode.ReadsFiles)
	assert.Empty(t, testNode.WritesFiles)
	plain, _ := nodeByName(g, "plain")
	assert.Empty(t, plain.ReadsFiles)
	assert.Empty(t, plain.WritesFiles)
}

// TestFootprintListForm pins the one call shape: a list of literal paths, then an
// optional literal editsExistingSource. Calls accumulate per target, and the flag routes
// a call's paths to the edited set rather than the produced one.
func TestFootprintListForm(t *testing.T) {
	g := Extract(`import "magus";
import "project/site";
export fun format(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles(["src/**", site.file("theme.css")]);
    ctx.writesFiles(["report.json"]);
    ctx.writesFiles(["go.mod", "go.sum"], editsExistingSource: true);
    ctx.writesFiles(["gen/**"], editsExistingSource: false);
}
`)
	format, _ := nodeByName(g, "format")
	assert.Equal(t, types.TargetGraphNode{
		Name:                  "format",
		ReadsFiles:            []types.InputRef{{Glob: "src/**"}, {Project: "site", Glob: "theme.css"}},
		WritesFiles:           []types.OutputRef{{Glob: "report.json"}, {Glob: "gen/**"}},
		ModifiesExistingFiles: []types.UpdateRef{{Glob: "go.mod"}, {Glob: "go.sum"}},
	}, format)
}

// TestFootprintRefusesTheRemovedForms: the variadic string form and
// ctx.modifiesExistingFiles are gone, and each refusal names the call that replaces it.
func TestFootprintRefusesTheRemovedForms(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{
			name: "variadic writesFiles",
			body: `ctx.writesFiles("gen/**", "dist/**");`,
			want: `ctx.writesFiles takes a list of paths: write ctx.writesFiles(["gen/**", ...])`,
		},
		{
			name: "variadic readsFiles",
			body: `ctx.readsFiles("src/**");`,
			want: `ctx.readsFiles takes a list of paths: write ctx.readsFiles(["src/**", ...])`,
		},
		{
			name: "modifiesExistingFiles",
			body: `ctx.modifiesExistingFiles("go.mod");`,
			want: `ctx.modifiesExistingFiles was removed: write ctx.writesFiles([...], editsExistingSource: true)`,
		},
		{
			name: "flag on readsFiles",
			body: `ctx.readsFiles(["src/**"], editsExistingSource: true);`,
			want: `ctx.readsFiles takes one list of paths and no editsExistingSource`,
		},
		{
			name: "unknown label",
			body: `ctx.writesFiles(["go.mod"], edits: true);`,
			want: `ctx.writesFiles: unknown argument edits: the flag is editsExistingSource`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := Extract(fmt.Sprintf("import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void {\n    %s\n}\n", tc.body))
			build, _ := nodeByName(g, "build")
			require.EqualError(t, build.FootprintErr, tc.want)
		})
	}
}

// TestGlobsMayOverlap pins what MGS1053 compares: exact literals, a literal against a
// pattern with its exclusions, and patterns whose segments provably diverge.
func TestGlobsMayOverlap(t *testing.T) {
	glob := func(pattern string, except ...string) types.Glob {
		return types.Glob{Pattern: pattern, Except: except}
	}
	cases := []struct {
		a, b types.Glob
		want bool
	}{
		{glob("go.mod"), glob("go.mod"), true},
		{glob("go.mod"), glob("go.sum"), false},
		{glob("gen/x.go"), glob("**/*.go"), true},
		{glob("gen/x.go"), glob("**/*.go", "gen/**"), false},
		{glob("gen/**"), glob("gen/*.go"), true},
		{glob("gen/**"), glob("*.mod"), false},
		{glob("gen/*.go"), glob("docs/*.go"), false},
		{glob("**/*.go"), glob("gen/**"), true},
		{glob("**/*.go", "gen/**"), glob("gen/**"), false},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, GlobsMayOverlap(tc.a, tc.b), "%v vs %v", tc.a, tc.b)
		assert.Equal(t, tc.want, GlobsMayOverlap(tc.b, tc.a), "%v vs %v", tc.b, tc.a)
	}
}

// TestFootprintComputedListOrFlagIsDynamic: a list or flag the static read cannot see
// is refused at load like any computed footprint argument.
func TestFootprintComputedListOrFlagIsDynamic(t *testing.T) {
	for _, body := range []string{
		`final paths = ["gen/**"]; ctx.writesFiles([paths]);`,
		`final extra = "gen/**"; ctx.writesFiles(["dist/**", extra]);`,
		`final edits = true; ctx.writesFiles(["go.mod"], editsExistingSource: edits);`,
	} {
		g := Extract(fmt.Sprintf("import \"magus\";\nexport fun build(ctx: magus\\Context, args: [str]) > void {\n    %s\n}\n", body))
		build, _ := nodeByName(g, "build")
		assert.True(t, build.DynamicIO, "%s must flag DynamicIO", body)
	}
}

// TestFootprintExclusionsStayWithTheirCall pins the one meaning of "!": every exclusion
// in a call narrows every glob of that call, in any order, and none of another call's.
// Deduplicating the flat list across calls folded the second call's exclusion onto the
// first call's glob, so a/x.go read as excluded though the first call declared it.
func TestFootprintExclusionsStayWithTheirCall(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["a/x.go"]);
    ctx.writesFiles(["!a/x.go", "a/*.go"]);
}
`)
	build, _ := nodeByName(g, "build")
	assert.Equal(t, []types.OutputRef{
		{Glob: "a/x.go"},
		{Glob: "a/*.go", Except: []string{"a/x.go"}},
	}, build.WritesFiles)
	require.NoError(t, build.FootprintErr)
}

// TestFootprintExclusionNarrowsOnlyItsOwnProject: a cross-project exclusion is checked
// against the globs the call declares in THAT project, so one with none there is refused
// even though the call declares globs of its own.
func TestFootprintExclusionNarrowsOnlyItsOwnProject(t *testing.T) {
	g := Extract(`import "magus";
import "project/site";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/**", site.file("gen/*.html"), site.file("!gen/hand.html")]);
}
export fun bad(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["gen/**", site.file("!gen/hand.html")]);
}
`)
	build, _ := nodeByName(g, "build")
	assert.Equal(t, []types.OutputRef{
		{Glob: "gen/**"},
		{Project: "site", Glob: "gen/*.html", Except: []string{"gen/hand.html"}},
	}, build.WritesFiles)
	require.NoError(t, build.FootprintErr)

	bad, _ := nodeByName(g, "bad")
	require.EqualError(t, bad.FootprintErr, `ctx.writesFiles: files of "site": exclusion "!gen/hand.html" has no glob to narrow`)
}

// TestReadsWritesDynamic pins the loud-rejection signal: a ctx.readsFiles/writesFiles
// argument that is not a string literal sets DynamicIO (the load path turns that into
// an error), while any literal args in the same call are still collected.
func TestReadsWritesDynamic(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    final extra = "gen/**";
    ctx.readsFiles(["src/**", extra]);
}
`)
	build, _ := nodeByName(g, "build")
	assert.True(t, build.DynamicIO, "a computed ctx.readsFiles argument must flag DynamicIO")
	assert.False(t, build.DynamicExec, "a footprint declaration is not an execution override")
	assert.Equal(t, []types.InputRef{{Glob: "src/**"}}, build.ReadsFiles, "literal args are still collected")
}

// TestExecOverrideDynamic pins the other half of the split: a computed ctx.withEnv /
// ctx.withCwd sets DynamicExec, NOT DynamicIO, so the load path lets it through. The two
// flags have to stay apart because the load path cannot tell the cases apart any other
// way; see describe.flagDynamic.
func TestExecOverrideDynamic(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    final env = mut {"GOOS": "linux"};
    final dir = "sub";
    go["go-build"](ctx.withEnv(env), {});
    go["go-test"](ctx.withCwd(dir), {});
}
`)
	build, _ := nodeByName(g, "build")
	assert.True(t, build.DynamicExec, "a computed ctx.withEnv/withCwd argument must flag DynamicExec")
	assert.False(t, build.DynamicIO, "an execution override must not trip the footprint rejection")
	assert.Empty(t, build.ExecOverrides, "a computed override contributes nothing to the key")
}

// TestExecOverrideAliasedIsDynamicExec covers the other route into the flag: a
// declaration member reached through an alias rather than the target's own ctx is
// invisible to the static read, and classifies by the member's name exactly as a computed
// argument does.
func TestExecOverrideAliasedIsDynamicExec(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    final e = ctx.withEnv({"K": "V"});
    go["go-build"](e.withCwd("sub"), {});
}
`)
	build, _ := nodeByName(g, "build")
	assert.True(t, build.DynamicExec, "an aliased withCwd must flag DynamicExec")
	assert.False(t, build.DynamicIO, "an aliased execution override is not a footprint error")
}

// TestObservesExtraction pins the static read of ctx.observes: literal (key, value)
// pairs are canonicalized for the key, and anything the read cannot pair is a load
// error rather than a silently dropped observation. Dropping one is the failure the
// declaration exists to prevent: the target would key as though the external fact
// were not there and replay a stale answer, which is exactly what it was reaching
// past skip_cache to avoid.
func TestObservesExtraction(t *testing.T) {
	g := Extract(`import "magus";
export fun scan(ctx: magus\Context, args: [str]) > void {
    ctx.observes("trivy-db", "2026-08-15");
    ctx.observes("schema-rev", "a1b2c3");
}
`)
	scan, ok := nodeByName(g, "scan")
	require.True(t, ok, "scan must extract")
	assert.Equal(t, []string{"trivy-db=2026-08-15", "schema-rev=a1b2c3"}, scan.Observations,
		"accumulated in declaration order, canonicalized as key=value")
	assert.False(t, scan.DynamicIO, "two literals are fully attributable")

	// A probe cannot reach the key: the key is minted before the body runs, so a
	// computed value would be an observation magus never sees.
	computed := Extract(`import "magus";
export fun scan(ctx: magus\Context, args: [str]) > void {
    ctx.observes("trivy-db", probe());
}
`)
	c, _ := nodeByName(computed, "scan")
	assert.True(t, c.DynamicIO, "a computed observation value must be rejected at load, not dropped")

	// An unpaired key contributes nothing to the key while reading, in the source,
	// like a target that declared its dependence on something.
	odd := Extract(`import "magus";
export fun scan(ctx: magus\Context, args: [str]) > void {
    ctx.observes("trivy-db", "2026-08-15", "schema-rev");
}
`)
	o, _ := nodeByName(odd, "scan")
	assert.True(t, o.DynamicIO, "an unpaired observation key must be rejected, not silently ignored")
	assert.Empty(t, o.Observations, "an odd list is unreadable whole: pairing the leading literals would invent an observation from a call magus just said it cannot read")

	// "a=b=c" is both a=b -> c and a -> b=c, so a key carrying the separator is
	// rejected at declaration rather than hashed as whichever half a splitter picks.
	ambiguous := Extract(`import "magus";
export fun scan(ctx: magus\Context, args: [str]) > void {
    ctx.observes("schema-rev", "a1b2c3");
    ctx.observes("trivy-db=stable", "2026-08-15");
}
`)
	a, _ := nodeByName(ambiguous, "scan")
	assert.True(t, a.DynamicIO, "an observation key containing = must be rejected")
	assert.Equal(t, []string{"schema-rev=a1b2c3"}, a.Observations,
		"the rejected call records nothing; an earlier readable one keeps what it recorded")
}

// TestUnreachedIO pins orphan detection: a ctx.readsFiles/writesFiles reached from a target
// body (directly or via a bare-call helper) is NOT flagged, while one in an
// unreferenced helper or used as a value IS; it would never enter a cache key.
func TestUnreachedIO(t *testing.T) {
	orphans := UnreachedIO(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles(["src/**"]);
    helper();
}
fun helper() > void { ctx.writesFiles(["dist/**"]); }
fun orphan() > void { ctx.readsFiles(["gen/**"]); }
export fun test(ctx: magus\Context, args: [str]) > void {
    final f = ctx.readsFiles;
    f("late/**");
}
`)
	// build's direct inputs and helper's outputs (bare-called) are reached -> not orphans.
	// orphan()'s inputs (never called) and test's `ctx.readsFiles` value reference are.
	require.Len(t, orphans, 2)
	kinds := map[string]string{} // fn -> kind
	for _, o := range orphans {
		kinds[o.Fn] = o.Kind
	}
	assert.Equal(t, "readsFiles", kinds["orphan"], "ctx.readsFiles in an uncalled helper is orphaned")
	assert.Equal(t, "readsFiles", kinds["test"], "ctx.readsFiles used as a value is orphaned")
}

func TestRemovedContextMethods(t *testing.T) {
	removed := RemovedContextMethods(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.inputs("src/**");
    ctx.outputs("dist/**");
    ctx.updates("CHANGELOG.md");
}`)
	require.Equal(t, []RemovedContextMethod{
		{Name: "inputs", Replacement: "readsFiles", Line: 3},
		{Name: "outputs", Replacement: "writesFiles", Line: 4},
		{Name: "updates", Replacement: "modifiesExistingFiles", Line: 5},
	}, removed)
}

// TestSpellOps pins the per-target spell extraction: bracket (`go["go-test"]`) and
// dotted (`md.prettier(`) op calls are captured and grouped by spell, in call
// order, but only for handles a spell import brought into scope — a host call
// (proc.exec) or a call on a non-spell identifier is dropped.
func TestSpellOps(t *testing.T) {
	g := Extract(`import "magus";
import "magus/spell/go";
import "magus/spell/md";
import "os";
import "proc";
export fun format(ctx: magus\Context, args: [str]) > void { go["go-fmt"](); }
export fun lint(ctx: magus\Context, args: [str]) > void {
    ctx.needs(format);
    go["golangci-lint"](); go["go-vet"](); go["golangci-lint"](); md.markdownlint();
}
export fun scan(ctx: magus\Context, args: [str]) > void { proc\exec("trivy", []); other["x"](); }
`)
	lint, _ := nodeByName(g, "lint")
	want := types.TargetGraphNode{
		Name: "lint",
		Spells: []types.TargetSpellUse{
			{Spell: "go", Ops: []string{"golangci-lint", "go-vet"}}, // grouped, deduped, call order
			{Spell: "md", Ops: []string{"markdownlint"}},
		},
		// The identifier edge resolves to the exported target.
		Dependencies: []string{"format"},
		Chain:        types.Needs("format"),
	}
	assert.Equal(t, want, lint)
	// scan only calls a host module and an unknown identifier: no spell ops.
	scan, _ := nodeByName(g, "scan")
	assert.Empty(t, scan.Spells, "proc.exec is host, other[] is not a spell")
}

// TestSpellOpsThroughHelper pins helper-following: a target that factors its spell
// ops, charms, and dependency edges into a same-file helper (image_build →
// build_variant → docker[...]/cosign[...]) keeps them attributed instead of
// silently dropping them. The helper is a plain (non-exported) fun, so it is not a
// node of its own; its work belongs to every target that calls it. A recursive
// helper must not loop (cycle guard), and a helper's own spell ops only attribute
// to callers, never leak between sibling targets.
func TestSpellOpsThroughHelper(t *testing.T) {
	g := Extract(`import "magus";
import "magus/spell/docker";
import "magus/spell/cosign";

fun build_variant(tag: str) > void {
    if (ctx.hasCharm("sign")) { cosign["cosign-sign"](); }
    docker["docker-buildx"]();
    self_loop();
}
fun self_loop() > void { self_loop(); }

export fun image_build(ctx: magus\Context, args: [str]) > void {
    ctx.needs(preflight);
    build_variant("latest");
}
export fun preflight(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	img, ok := nodeByName(g, "image-build")
	require.True(t, ok, "missing image-build; got %v", g)
	// The spell ops and the charm are reached through the helper.
	wantImg := types.TargetGraphNode{
		Name:     "image-build",
		Declared: "image_build",
		Spells: []types.TargetSpellUse{
			{Spell: "cosign", Ops: []string{"cosign-sign"}},
			{Spell: "docker", Ops: []string{"docker-buildx"}},
		},
		Charms:       []string{"sign"},
		Dependencies: []string{"preflight"},
		Chain:        types.Needs("preflight"),
	}
	assert.Equal(t, wantImg, img)
	// The helper's ops belong only to callers; a sibling that never calls it stays clean.
	pf, _ := nodeByName(g, "preflight")
	assert.Empty(t, pf.Spells, "helper ops must not leak between siblings")
}

// TestSpellOpsIgnoresStringLiterals pins that a call-form token appearing as free
// text inside a string literal — an echo/help/error message — does not register a
// phantom spell op. Only the op string of a real bracket call is read.
func TestSpellOpsIgnoresStringLiterals(t *testing.T) {
	g := Extract(`import "magus";
import "magus/spell/go";
export fun help(ctx: magus\Context, args: [str]) > void {
    proc\exec("echo", ["run go.fmt() then go[\"go-test\"]() yourself"]);
    go["go-build"]();
}
`)
	help, _ := nodeByName(g, "help")
	// The only real call is go["go-build"](); the go.fmt()/go["go-test"] mentions
	// live inside the echo string and must be ignored.
	want := []types.TargetSpellUse{{Spell: "go", Ops: []string{"go-build"}}}
	assert.Equal(t, want, help.Spells, "string-literal mentions must not count")
}

// TestSpellOpsResolvesAliasToSpellName pins that Spell is the spell's name, not the
// handle an aliased import binds, for both the dotted and the bracket call form.
func TestSpellOpsResolvesAliasToSpellName(t *testing.T) {
	g := Extract(`import "magus";
import "magus/spell/go" as golang;
export fun check(ctx: magus\Context, args: [str]) > void { golang["go-vet"](); golang.gofmt(); }
`)
	check, _ := nodeByName(g, "check")
	want := []types.TargetSpellUse{{Spell: "go", Ops: []string{"go-vet", "gofmt"}}}
	assert.Equal(t, want, check.Spells)
	assert.False(t, check.DynamicSpell, "both calls are readable")
}

// TestSpellOpsFlagsUnreadableCalls pins that a spell op call the static walk cannot name
// sets DynamicSpell, and that a readable body leaves it clear.
func TestSpellOpsFlagsUnreadableCalls(t *testing.T) {
	g := Extract(`import "magus";
import "magus/spell/go";
fun run(h: any) > void { h["go-vet"](); }
export fun computed(ctx: magus\Context, args: [str]) > void { final op = "go-vet"; go[op](); }
export fun passed(ctx: magus\Context, args: [str]) > void { run(go); }
export fun stored(ctx: magus\Context, args: [str]) > void { final g = go; g["go-vet"](); }
export fun readable(ctx: magus\Context, args: [str]) > void { go["go-vet"](); }
`)
	computed, _ := nodeByName(g, "computed")
	passed, _ := nodeByName(g, "passed")
	stored, _ := nodeByName(g, "stored")
	readable, _ := nodeByName(g, "readable")
	assert.True(t, computed.DynamicSpell, "a computed bracket")
	assert.True(t, passed.DynamicSpell, "a handle passed to a helper")
	assert.True(t, stored.DynamicSpell, "a handle stored in a variable")
	assert.False(t, readable.DynamicSpell, "a literal bracket")
}

// TestDispatchOnly pins the static proof a target does nothing but call spell ops with
// its own context: any other statement, argument, callee or helper call withholds it,
// since the engine schedules a dispatch-only target as the ops themselves.
func TestDispatchOnly(t *testing.T) {
	g := Extract(`import "magus";
import "magus/spell/typescript";
import "magus/spell/md";
fun helper(ctx: magus\Context) > void { typescript["pnpm-install"](ctx); }
export fun install(ctx: magus\Context, args: [str]) > void !> any { typescript["pnpm-install"](ctx); }
export fun both(c: magus\Context, args: [str]) > void { typescript["pnpm-install"](c); md.markdownlint(c); }
export fun extra(ctx: magus\Context, args: [str]) > void { typescript["pnpm-install"](ctx); ctx.needs(install); }
export fun viaHelper(ctx: magus\Context, args: [str]) > void { helper(ctx); }
export fun noArg(ctx: magus\Context, args: [str]) > void { typescript["pnpm-install"](); }
export fun otherArg(ctx: magus\Context, args: [str]) > void { typescript["pnpm-install"](args); }
export fun computed(ctx: magus\Context, args: [str]) > void { typescript[args[0]](ctx); }
export fun notSpell(ctx: magus\Context, args: [str]) > void { other["x"](ctx); }
export fun empty(ctx: magus\Context, args: [str]) > void {}
`)
	want := map[string]bool{
		"install": true, "both": true,
		"extra": false, "via-helper": false, "no-arg": false, "other-arg": false,
		"computed": false, "not-spell": false, "empty": false,
	}
	got := map[string]bool{}
	for _, n := range g {
		got[n.Name] = n.DispatchOnly
	}
	assert.Equal(t, want, got)
}

// TestForwardsArgs pins which bodies pass `--` args to their spell ops.
// ctx.needs clears them only for the dependencies it runs.
func TestForwardsArgs(t *testing.T) {
	g := Extract(`import "magus";
import "magus/spell/go";
export fun build(ctx: magus\Context, args: [str]) > void { go["go-build"](ctx); }
export fun dispatch(ctx: magus\Context, args: [str]) > void { go["go-test"](ctx); }
export fun needsFirst(ctx: magus\Context, args: [str]) > void { ctx.needs(build); go["go-test"](ctx); }
export fun needsOnly(ctx: magus\Context, args: [str]) > void { ctx.needs(build); }
export fun otherCtx(c: magus\Context, args: [str]) > void { ctx.needs(build); go["go-test"](c); }
export fun withEnv(ctx: magus\Context, args: [str]) > void { go["go-test"](ctx.withEnv({"A": "1"})); }
`)
	got := map[string]bool{}
	for _, n := range g {
		got[n.Name] = n.ForwardsArgs
	}
	assert.True(t, got["dispatch"], "a dispatch-only body")
	assert.True(t, got["needs-first"], "ctx.needs beside the dispatch")
	assert.False(t, got["needs-only"], "no spell op to reach")
	assert.False(t, got["other-ctx"], "needs on a name that is not the target's context")
	assert.False(t, got["with-env"], "a derived context")
}

// TestNameNormalization pins the fix for the node-vs-edge name mismatch: node
// names and dependency identifiers must both be normalized the way the run path
// registers targets (kebab-case), so a camelCase function and a hyphenated
// node reconcile.
func TestNameNormalization(t *testing.T) {
	g := Extract(`import "magus";
export fun goBuild(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun ci(ctx: magus\Context, args: [str]) > void { ctx.needs(goBuild); }
`)
	_, ok := nodeByName(g, "go-build")
	require.True(t, ok, "camelCase goBuild should normalize to go-build; got %v", g)
	ci, _ := nodeByName(g, "ci")
	assert.Equal(t, []string{"go-build"}, ci.Dependencies, "dep name normalized to match node")
}

// TestBraceInString guards that a `}` inside a string literal does not truncate the
// AST body and drop the magus.needs edge that follows it.
func TestBraceInString(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    proc\exec("sh", ["-c", "echo }"]);
    ctx.needs(fmt);
}
export fun fmt(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	build, _ := nodeByName(g, "build")
	assert.Equal(t, []string{"fmt"}, build.Dependencies, "brace in string must not truncate body")
}

// TestTrailingComment guards that a magus.needs handle in a trailing inline comment
// is prose, not an edge.
func TestTrailingComment(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.needs(real); // ctx.needs(fake)
}
export fun real(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	build, _ := nodeByName(g, "build")
	assert.Equal(t, []string{"real"}, build.Dependencies, "trailing comment ignored")
}

// TestNeedsGlobMultiPattern guards multi-pattern glob: every pattern in a
// single magus.glob call must be honored, not just the first.
//
// Sorted, not pattern order. The static extractor, the dry-run tracer, and the runtime
// dispatch now share one matcher (types.MatchTargetPatterns), and runtime has always
// sorted: it iterates a Go map, so anything else would vary between runs. Describing
// edges in a different order than they dispatch is the drift this consolidation removes.
func TestNeedsGlobMultiPattern(t *testing.T) {
	g := Extract(`import "magus";
export fun all(ctx: magus\Context, args: [str]) > void {
    ctx.needs(ctx.glob("*-gen", "check-*"));
}
export fun docs_gen(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun check_lint(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	all, _ := nodeByName(g, "all")
	want := []string{"check-lint", "docs-gen"}
	assert.Equal(t, want, all.Dependencies, "both glob patterns honored")
}

// TestNeedsGlobNegation proves the static graph honors "!" the same way dispatch does: an
// excluded target must not appear as an edge, or `magus describe`/`magus graph` would show
// a dependency that never runs.
func TestNeedsGlobNegation(t *testing.T) {
	g := Extract(`import "magus";
export fun all(ctx: magus\Context, args: [str]) > void {
    ctx.needs(ctx.glob("*-gen", "!skip-gen"));
}
export fun docs_gen(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun skip_gen(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	all, _ := nodeByName(g, "all")
	assert.Equal(t, []string{"docs-gen"}, all.Dependencies, "negated target is not an edge")
}

// TestNeedsHandles guards magus.needs / magus.glob edges: an identifier naming
// an exported target is an exact dep, glob patterns resolve against sibling
// target names (a starless pattern is suffix shorthand), a multi-pattern glob
// yields every match, and a handle in a trailing comment is prose, not an edge.
func TestNeedsHandles(t *testing.T) {
	g := Extract(`import "magus";
export fun build(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun a_gen(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun b_gen(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun test(ctx: magus\Context, args: [str]) > void {
    ctx.needs(build);
    ctx.needs(ctx.glob("*-gen", "b-*"));
    // ctx.needs(ignored) in a comment must not count
}
`)
	test, ok := nodeByName(g, "test")
	require.True(t, ok, "missing test; got %v", g)
	want := []string{"build", "a-gen", "b-gen"}
	assert.Equal(t, want, test.Dependencies, "identifier exact + glob patterns; comment ignored")
}

// TestChainIsSourceOrdered pins the fact the whole chain exists for: the order
// is the order the body writes, ACROSS ctx.needs calls, and a glob step expands in
// place. Dependencies happens to agree here; Chain is what promises it.
func TestChainIsSourceOrdered(t *testing.T) {
	g := Extract(`import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun lint(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun build(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun test(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun ci(ctx: magus\Context, args: [str]) > void {
    ctx.needs(generate, lint);
    ctx.needs(build, test);
}
`)
	ci, ok := nodeByName(g, "ci")
	require.True(t, ok, "missing ci; got %v", g)
	assert.Equal(t, []types.ChainStep{
		{Target: "generate"}, {Target: "lint"}, {Target: "build", CallIndex: 1}, {Target: "test", CallIndex: 1},
	}, ci.Chain, "the second call carries its index")
}

// TestChainCallIndexKeepsTheFirstMention: a target named twice runs once, when the
// earlier call reaches it, so the later mention neither duplicates the step nor moves it.
func TestChainCallIndexKeepsTheFirstMention(t *testing.T) {
	g := Extract(`import "magus";
export fun format(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun conventions(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun lint(ctx: magus\Context, args: [str]) > void {
    ctx.needs(format);
    ctx.needs(conventions, format);
}
`)
	l, ok := nodeByName(g, "lint")
	require.True(t, ok, "missing lint; got %v", g)
	assert.Equal(t, []types.ChainStep{{Target: "format"}, {Target: "conventions", CallIndex: 1}}, l.Chain)
}

// TestChainInterleavesCrossSteps: a chain that mixes local and cross-project steps keeps
// them in ONE list in written order. Dependencies and CrossDependencies split them by
// locality, so neither can answer this on its own, the reason Chain is built from the
// argument list rather than folded from those two afterwards.
func TestChainInterleavesCrossSteps(t *testing.T) {
	g := Extract(`import "magus";
import "project/../lib";
export fun format(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun conventions(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun lint(ctx: magus\Context, args: [str]) > void {
    ctx.needs(format);
    ctx.needs(lib.lint);
    ctx.needs(conventions);
}
`)
	l, ok := nodeByName(g, "lint")
	require.True(t, ok, "missing lint; got %v", g)
	assert.Equal(t, []types.ChainStep{
		{Target: "format"},
		{Project: "../lib", Target: "lint", CallIndex: 1}, // raw import path; the caller resolves it
		{Target: "conventions", CallIndex: 2},
	}, l.Chain)
}

// TestChainReadsArgsArms: a ctx.needs in an arm of an args.len() test runs only for
// invocations that take that arm; one outside any such test, or under a condition the
// read does not evaluate, runs either way.
func TestChainReadsArgsArms(t *testing.T) {
	g := Extract(`import "magus";
export fun gen(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun fmt(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun rules(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun vet(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun both(ctx: magus\Context, args: [str]) > void { go["x"](); }
export fun lint(ctx: magus\Context, paths: [str]) > void {
    if (paths.len() == 0) {
        ctx.needs(gen, both);
    } else {
        ctx.needs(fmt, both);
    }
    if (0 < paths.len()) {
        ctx.needs(rules);
    }
    if (ctx.hasCharm("rw")) {
        ctx.needs(vet);
    }
}
`)
	l, ok := nodeByName(g, "lint")
	require.True(t, ok, "missing lint; got %v", g)
	without, with := false, true
	assert.Equal(t, []types.ChainStep{
		{Target: "gen", WhenArgs: &without},
		{Target: "both"},
		{Target: "fmt", CallIndex: 1, WhenArgs: &with},
		{Target: "rules", CallIndex: 2, WhenArgs: &with},
		{Target: "vet", CallIndex: 3},
	}, l.Chain, "both arms name both, so it runs either way")
}

// TestChainArgsArmReachesAHelper: a helper has no args to test, so the ctx.needs calls it
// makes take the arm the target called it from.
func TestChainArgsArmReachesAHelper(t *testing.T) {
	g := Extract(`import "magus";
export fun gen(ctx: magus\Context, args: [str]) > void { go["x"](); }
fun prepare(ctx: magus\Context) > void { ctx.needs(gen); }
export fun lint(ctx: magus\Context, args: [str]) > void {
    if (!(args.len() != 0)) {
        prepare(ctx);
    }
}
`)
	l, ok := nodeByName(g, "lint")
	require.True(t, ok, "missing lint; got %v", g)
	without := false
	assert.Equal(t, []types.ChainStep{{Target: "gen", WhenArgs: &without}}, l.Chain)
}

// TestChainEmptyForALeafTarget: a target that composes nothing has no chain, so
// `magus describe` prints no line rather than an empty one.
func TestChainEmptyForALeafTarget(t *testing.T) {
	g := Extract(`import "magus";
import "project/../lib";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles([lib.file("go.mod")]);
    go["go-build"]();
}
`)
	b, ok := nodeByName(g, "build")
	require.True(t, ok, "missing build; got %v", g)
	assert.Empty(t, b.Chain, "a spell call is not a composition, and lib.file is not a step")
}

func TestExternalCrossDependencies(t *testing.T) {
	g := Extract(`import "magus";
import "project/../gopherbuzz";
export fun build_playground(ctx: magus\Context, args: [str]) > void {
    ctx.needs(preflight);
    ctx.needs(gopherbuzz.build);
    // gopherbuzz.ignored in a comment must not count
}
export fun preflight(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	bp, ok := nodeByName(g, "build-playground")
	require.True(t, ok, "missing build-playground; got %v", g)
	// The cross-project edge is a CrossDependency (project + target), not a same-project
	// dependency; the project path is left raw for the caller to resolve.
	want := types.TargetGraphNode{
		Name:     "build-playground",
		Declared: "build_playground",
		// External is not a same-project dep.
		Dependencies:      []string{"preflight"},
		CrossDependencies: []types.CrossTargetRef{{Project: "../gopherbuzz", Target: "build"}},
		Chain:             types.Needs("preflight").Needs("../gopherbuzz:build"),
	}
	assert.Equal(t, want, bp)
}

// TestDependencyTokensInStringLiterals ensures dependency-edge tokens that appear
// inside string literals (not code) are ignored — they must not register phantom
// edges, which for an external edge would pollute the affected set.
func TestDependencyTokensInStringLiterals(t *testing.T) {
	g := Extract(`import "magus";
import "project/../api";
export fun build(ctx: magus\Context, args: [str]) > void {
    magus\log.info("run ctx.needs(setup) and api.compile first");
    go["go-build"]();
}
export fun setup(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	b, ok := nodeByName(g, "build")
	require.True(t, ok, "missing build; got %v", g)
	assert.Empty(t, b.Dependencies, "the identifier handle is inside a string literal")
	assert.Empty(t, b.CrossDependencies, "the cross-project ref is inside a string literal")
}

// TestCrossFileInputs: ctx.readsFiles([<alias>.file("lit")]) and a sibling bare string
// literal land on the SAME Inputs list in one shape: the literal a same-project input
// (empty Project), the alias.file a cross-project input (raw dep path + rel); the
// recognized cross-file arg does NOT trip DynamicIO, and the .file member mints no
// phantom cross-dependency. Same-project entries come first (arg order), cross after.
func TestCrossFileInputs(t *testing.T) {
	g := Extract(`import "magus";
import "project/../lib";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles([lib.file("go.mod"), "src/**/*.go"]);
    go["go-build"]();
}
`)
	b, ok := nodeByName(g, "build")
	require.True(t, ok, "missing build; got %v", g)
	assert.Equal(t, []types.InputRef{
		{Glob: "src/**/*.go"},               // same-project literal: empty Project (self)
		{Project: "../lib", Glob: "go.mod"}, // cross-project: raw dep path for the caller to resolve
	}, b.ReadsFiles, "a literal and an alias.file input share one representation")
	assert.False(t, b.DynamicIO, "a recognized alias.file(lit) arg must not trip DynamicIO")
	assert.Empty(t, b.CrossDependencies, "the reserved .file member mints no phantom cross-dependency")
}

// TestCrossFileInputsDynamic: a computed (non-literal) rel in alias.file(...) is invisible
// to the static read, so it trips DynamicIO exactly like any other non-literal io arg.
func TestCrossFileInputsDynamic(t *testing.T) {
	g := Extract(`import "magus";
import "project/../lib";
export fun build(ctx: magus\Context, args: [str]) > void {
    ctx.readsFiles([lib.file(args[0])]);
    go["go-build"]();
}
`)
	b, ok := nodeByName(g, "build")
	require.True(t, ok, "missing build; got %v", g)
	assert.True(t, b.DynamicIO, "a computed rel is invisible to the static read and must trip DynamicIO")
	assert.Empty(t, b.ReadsFiles, "a non-literal rel contributes no input")
}

func TestCycle(t *testing.T) {
	acyclic := Extract(`import "magus";
export fun a(ctx: magus\Context, args: [str]) > void { ctx.needs(b); }
export fun b(ctx: magus\Context, args: [str]) > void { ctx.needs(c); }
export fun c(ctx: magus\Context, args: [str]) > void { go["x"](); }
`)
	assert.Nil(t, Cycle(acyclic), "acyclic graph reported cycle")

	cyclic := Extract(`import "magus";
export fun a(ctx: magus\Context, args: [str]) > void { ctx.needs(b); }
export fun b(ctx: magus\Context, args: [str]) > void { ctx.needs(c); }
export fun c(ctx: magus\Context, args: [str]) > void { ctx.needs(a); }
`)
	c := Cycle(cyclic)
	require.NotNil(t, c, "cyclic graph reported no cycle")
	assert.Equal(t, c[0], c[len(c)-1], "cycle should start and end at the same node")
}

// TestCycleAcrossNormalization is the regression for the silent-pass bug: a real
// cycle written with mixed casing must still be detected once both sides are
// normalized.
func TestCycleAcrossNormalization(t *testing.T) {
	g := Extract(`import "magus";
export fun aB(ctx: magus\Context, args: [str]) > void { ctx.needs(bC); }
export fun bC(ctx: magus\Context, args: [str]) > void { ctx.needs(aB); }
`)
	assert.NotNil(t, Cycle(g), "mixed-case cycle aB→bC→aB not detected")
}

// TestDeclaredName checks the raw as-written target name is captured when the
// normalizer rewrites it, and left empty when the spelling already matches.
func TestDeclaredName(t *testing.T) {
	g := Extract(`import "magus";
export fun goBuild(ctx: magus\Context, args: [str]) > void {}
export fun build(ctx: magus\Context, args: [str]) > void {}
`)
	rewritten, _ := nodeByName(g, "go-build")
	assert.Equal(t, "goBuild", rewritten.Declared, "camelCase name captured as declared")
	plain, _ := nodeByName(g, "build")
	assert.Empty(t, plain.Declared, "a name the normalizer leaves alone has no declared_as")
}

// TestSecretRefsAreExtracted pins what `describe` can tell you about a target's
// credentials without running it: the REFERENCES it names, never values, which magus does
// not have at describe time and would not print if it did.
//
// It also pins the two limits. An endpoint takes an object, usually a `final` declared
// elsewhere, so its reference is not at the call site; the use is recorded, the name is
// not. And a read behind a helper the static walk cannot reach is invisible, which
// under-reports rather than over-reports.
func TestSecretRefsAreExtracted(t *testing.T) {
	g := Extract(`import "magus";
export fun reads(ctx: magus\Context, args: [str]) > void {
    final a = magus\secret.read("DOCKERHUB_TOKEN");
    final b = magus\secret.read("GHCR_TOKEN");
    final c = magus\secret.read("DOCKERHUB_TOKEN");   // deduped
    proc\exec("login", args: [a, b, c]);
}
export fun endpoints(ctx: magus\Context, args: [str]) > void {
    final base = magus\secret.endpoint(OPENAI);
    proc\exec("agent", args: [base]);
}
export fun computed(ctx: magus\Context, args: [str]) > void {
    final name = "DOCKERHUB" + "_TOKEN";
    final t = magus\secret.read(name);
    proc\exec("login", args: [t]);
}
export fun plain(ctx: magus\Context, args: [str]) > void { http\get("https://example.com/"); }
`)

	reads, ok := nodeByName(g, "reads")
	require.True(t, ok)
	assert.True(t, reads.ReadsSecrets)
	assert.Equal(t, []string{"DOCKERHUB_TOKEN", "GHCR_TOKEN"}, reads.SecretRefs,
		"literal references should be listed, sorted and deduped")

	// An endpoint's reference lives on an object declared elsewhere, so only the USE is
	// visible statically.
	endpoints, ok := nodeByName(g, "endpoints")
	require.True(t, ok)
	assert.True(t, endpoints.ReadsSecrets, "an endpoint use must still be recorded")
	assert.Empty(t, endpoints.SecretRefs)

	// A computed reference is not a literal; recording a guess would be worse than
	// recording nothing.
	computed, ok := nodeByName(g, "computed")
	require.True(t, ok)
	assert.True(t, computed.ReadsSecrets)
	assert.Empty(t, computed.SecretRefs)

	plain, ok := nodeByName(g, "plain")
	require.True(t, ok)
	assert.False(t, plain.ReadsSecrets)
	assert.Empty(t, plain.SecretRefs)
}

// TestReadsSecretsCoversEverySecretCall pins what MGS1026 can see.
//
// Recognizing only magus\secret.read left every other secret injector uncovered, so a
// target that granted a credential and then fetched with it was never flagged as
// uncacheable. That is a worse hazard than the one the check was built for: with a grant
// the magusfile never holds the value, so switching the ref from staging to production
// changes nothing the cache can see and the target replays its old output against a
// different credential, a wrong build, not a stale login.
func TestReadsSecretsCoversEverySecretCall(t *testing.T) {
	g := Extract(`import "magus";
export fun reads(ctx: magus\Context, args: [str]) > void {
    final tok = magus\secret.read("TOKEN");
    proc\exec("curl", args: ["-H", tok]);
}
export fun endpoints(ctx: magus\Context, args: [str]) > void {
    final base = magus\secret.endpoint(OPENAI);
    proc\exec("agent", args: [base]);
}
export fun plain(ctx: magus\Context, args: [str]) > void {
    // magus\secret.read("TOKEN") in a comment must not count
    http\get("https://example.com/");
}
export fun lookalike(ctx: magus\Context, args: [str]) > void {
    // a .read on something that is not the magus\secret namespace
    fs\read("file.txt");
    other\secret.read("TOKEN");
}
`)
	for _, name := range []string{"reads", "endpoints"} {
		n, ok := nodeByName(g, name)
		require.True(t, ok, "target %q missing", name)
		assert.True(t, n.ReadsSecrets, "target %q reaches for a credential and was not flagged", name)
	}
	for _, name := range []string{"plain", "lookalike"} {
		n, ok := nodeByName(g, name)
		require.True(t, ok, "target %q missing", name)
		assert.False(t, n.ReadsSecrets, "target %q was flagged without touching a credential", name)
	}
}

// TestWritesOutsideRWCharm pins the shape that shipped in this repo's own buzz-test target:
// the badge was written before the rw branch, so a run given no rw charm rewrote the file it
// was about to judge.
func TestWritesOutsideRWCharm(t *testing.T) {
	t.Run("a write before the rw branch is the finding", func(t *testing.T) {
		got := WritesOutsideRWCharm(`import "magus";
export fun badge(ctx: magus\Context, args: [str]) > void {
    final wanted = render();
    fs\writeFile("assets/badge.svg", content: wanted);
    if (ctx.hasCharm("rw")) { return; }
    throw "stale";
}
`)
		require.Len(t, got, 1)
		assert.Equal(t, "badge", got[0].Fn)
	})

	t.Run("a write inside the rw branch is correct and silent", func(t *testing.T) {
		got := WritesOutsideRWCharm(`import "magus";
export fun badge(ctx: magus\Context, args: [str]) > void {
    final wanted = render();
    if (ctx.hasCharm("rw")) {
        fs\writeFile("assets/badge.svg", content: wanted);
        return;
    }
    throw "stale";
}
`)
		assert.Empty(t, got)
	})

	t.Run("a target with no rw branch is never reported", func(t *testing.T) {
		got := WritesOutsideRWCharm(`import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    fs\writeFile("gen/out.json", content: "{}");
}
`)
		assert.Empty(t, got, "a target that always writes is an ordinary generator, and never claimed to run two ways")
	})
}

// A remote spell binds under its path's last segment, the way an embedded one does,
// so the graph wires the target that uses it without an alias. A workspace spell
// binds by value too (checker.go's importBindsByValue), so it takes the same
// default; only a plain relative import (project/) is excluded, since that binds
// a project reference rather than a spell.
func TestSpellHandle(t *testing.T) {
	for _, tc := range []struct {
		path, alias, want string
		ok                bool
	}{
		{path: "magus/spell/go", want: "go", ok: true},
		{path: "magus/spell/go", alias: "golang", want: "golang", ok: true},
		{path: "ghcr.io/egladman/magus/spells/cursor", want: "cursor", ok: true},
		{path: "ghcr.io/egladman/magus/spells/claude-code", alias: "claude", want: "claude", ok: true},
		{path: "spells/cursor/harness", alias: "cursor", want: "cursor", ok: true},
		{path: "spells/cursor/harness", want: "harness", ok: true},
		{path: "project/libs/json", alias: "json"},
		{path: "ghcr.io/team/libs/widget"},
		{path: "ghcr.io/team/libs/widget", alias: "w"},
		{path: "spells/widget", want: "widget", ok: true},
	} {
		got, ok := spellHandle(&ast.ImportStmt{Path: tc.path, Alias: tc.alias}, map[string]bool{"widget": true, "w": true})
		assert.Equal(t, tc.ok, ok, tc.path)
		assert.Equal(t, tc.want, got, tc.path)
	}
}

// A registry import read with a backslash is a module library. Its calls are no
// spell ops, and a registry spell beside it keeps its op.
func TestRegistryModuleCallsAreNoSpellOps(t *testing.T) {
	g := Extract(`import "magus";
import "ghcr.io/team/libs/widget" as w;
import "ghcr.io/team/libs/gadget";
import "ghcr.io/team/spells/lint";
export fun check(ctx: magus\Context, args: [str]) > void { w\run(ctx); }
export fun build(ctx: magus\Context, args: [str]) > void { final p = gadget\Part{ size = 1 }; gadget.run(ctx); }
export fun vet(ctx: magus\Context, args: [str]) > void { lint.vet(ctx); }
`)
	check, _ := nodeByName(g, "check")
	assert.Empty(t, check.Spells, "w is read with a backslash: a module")
	build, _ := nodeByName(g, "build")
	assert.Empty(t, build.Spells, "gadget names a namespace in an object literal: a module")
	vet, _ := nodeByName(g, "vet")
	assert.Equal(t, []types.TargetSpellUse{{Spell: "lint", Ops: []string{"vet"}}}, vet.Spells)
}

// BenchmarkExtract measures the static parse of the real magusfile.buzz — the
// largest realistic input (every target the project ships). Extract runs once
// per `magus describe graph` / `magus run generate` invocation, so this benchmark
// exists to confirm it stays negligible against CLI-invocation cost, not because
// it sits on a hot loop. Re-run:
//
//	go test -bench=BenchmarkExtract -benchmem -count=10
func BenchmarkExtract(b *testing.B) {
	src, err := os.ReadFile(filepath.Join("..", "..", "magusfile.buzz"))
	if err != nil {
		b.Fatalf("read magusfile.buzz: %v", err)
	}
	s := string(src)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		nodes := Extract(s)
		if len(nodes) == 0 {
			b.Fatal("no nodes extracted")
		}
	}
}
