package bindings

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/interp/engine"
	_ "github.com/egladman/magus/internal/interp/engine/buzz"
	"github.com/egladman/magus/internal/interp/script"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/parsecache"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/internal/spell"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestMain(m *testing.M) {
	// os.execute under a policy starts its child as this binary re-run as the launcher.
	sandbox.MaybeLaunch()
	// magusfile-api-generate rewrites the API lock through this variable.
	testkit.Main(m, "UPDATE_MAGUS_API_LOCK")
}

func TestBuzzEngine_Registered(t *testing.T) {
	e := engine.Lookup("buzz")
	require.NotNil(t, e, "buzz engine not registered after package import")
}

func TestBuzzEngine_NewSession(t *testing.T) {
	e := engine.Lookup("buzz")
	if e == nil {
		t.Skip("buzz engine not registered")
	}
	s, err := e.NewSession(context.Background())
	require.NoError(t, err)
	defer s.Close()

	require.NoError(t, s.DoString(t.Context(), `var x: int = 1;`))
}

func TestBuzzEngine_GetSetGlobal(t *testing.T) {
	e := engine.Lookup("buzz")
	if e == nil {
		t.Skip("buzz engine not registered")
	}
	s, err := e.NewSession(context.Background())
	require.NoError(t, err)
	defer s.Close()

	s.SetGlobal("msg", engine.StringValue("hi"))
	v := s.GetGlobal("msg")
	require.NotNil(t, v)
	require.False(t, v.IsNil(), "GetGlobal returned nil after SetGlobal")
	got, ok := v.AsString()
	assert.True(t, ok)
	assert.Equal(t, "hi", got)
}

// dialect identifies a source language; engines that share one reuse its source.
type dialect int

const (
	dialectBuzz dialect = iota
)

// enginesUnderTest lists the registered engine IDs to benchmark, paired with
// the dialect each one executes. An engine absent from the build is skipped at
// run time.
var enginesUnderTest = []struct {
	id      string
	dialect dialect
}{
	{"buzz", dialectBuzz},
}

// src is a workload's source: an optional setup executed once, and the hot
// chunk that is compiled once and invoked b.N times.
type src struct{ setup, hot string }

type workload struct {
	name string
	src  map[dialect]src
}

// workloads mirror the per-engine benchmarks in the buzz suite so results line
// up across engines.
var workloads = []workload{
	{
		name: "Fib", // recursive fib(30): call/return, int arithmetic, branching
		src: map[dialect]src{
			dialectBuzz: {setup: "fun fib(n) int { if (n <= 1) { return n; } return fib(n - 1) + fib(n - 2); }", hot: "fib(30);"},
		},
	},
	{
		name: "LoopSum", // tight while-loop summing 1e6 ints
		src: map[dialect]src{
			dialectBuzz: {hot: "var sum = 0; var i = 0; while (i < 1000000) { sum = sum + i; i = i + 1; }"},
		},
	},
	{
		name: "ForeachList", // iterate a 1000-element list
		src: map[dialect]src{
			dialectBuzz: {setup: "var items = mut []; var i = 0; while (i < 1000) { items.append(i); i = i + 1; }", hot: "var sum = 0; foreach (x in items) { sum = sum + x; }"},
		},
	},
	{
		name: "ForeachMap", // iterate a 10-entry map
		src: map[dialect]src{
			dialectBuzz: {setup: `final m = {"a":1,"b":2,"c":3,"d":4,"e":5,"f":6,"g":7,"h":8,"i":9,"j":10};`, hot: "var sum = 0; foreach (k, v in m) { sum = sum + v; }"},
		},
	},
	{
		name: "StringInterp", // build an interpolated string 100x
		src: map[dialect]src{
			dialectBuzz: {hot: `var s = ""; var i = 0; while (i < 100) { s = "item {i} of 100"; i = i + 1; }`},
		},
	},
	{
		name: "Call", // overhead of one trivial function call
		src: map[dialect]src{
			dialectBuzz: {setup: "fun add(a, b) int { return a + b; }", hot: "add(1, 2);"},
		},
	},
}

// BenchmarkEngines runs every workload through every available engine,
// producing results named engine.Engines/<workload>/<engine>.
func BenchmarkEngines(b *testing.B) {
	for _, w := range workloads {
		b.Run(w.name, func(b *testing.B) {
			for _, e := range enginesUnderTest {
				b.Run(e.id, func(b *testing.B) {
					eng := engine.Lookup(e.id)
					if eng == nil {
						b.Skipf("engine %q not built into this binary", e.id)
					}
					prog, ok := w.src[e.dialect]
					if !ok {
						b.Skipf("no source for %s in this dialect", w.name)
					}
					benchSource(b, eng, prog)
				})
			}
		})
	}
}

// benchSource opens a session, runs setup once, compiles the hot chunk once,
// then times repeated invocation of the compiled chunk.
func benchSource(b *testing.B, eng engine.Engine, prog src) {
	b.Helper()
	sess, err := eng.NewSession(context.Background())
	if err != nil {
		b.Fatalf("new session: %v", err)
	}
	defer func() { _ = sess.Close() }()
	if prog.setup != "" {
		if err := sess.DoString(b.Context(), prog.setup); err != nil {
			b.Fatalf("setup: %v", err)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := sess.DoString(b.Context(), prog.hot); err != nil {
			b.Fatalf("call: %v", err)
		}
	}
}

func TestInstallClientWithholdsCmdAndPry(t *testing.T) {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	t.Cleanup(func() { _ = sess.Close() })

	require.NoError(t, InstallClient(ctx, sess, io.Discard))
	mod, ok := sess.NativeModule("magus")
	require.True(t, ok)
	for _, name := range []string{"cmd", "pry"} {
		_, ok = mod.MapGet(name)
		assert.False(t, ok, "magus\\%s is in the client module", name)
	}
	describe, ok := mod.MapGet("describe")
	require.True(t, ok, "the typed members stay")
	_, ok = describe.MapGet("file")
	assert.True(t, ok, "magus\\describe.file is in the client module")
}

// The client refuses every stdlib module it does not provide by name, so a script
// importing one hears why instead of reading a missing-file error.
func TestClientDeniedImportPathsCoverTheWithheldStdlib(t *testing.T) {
	denied := ClientDeniedImportPaths()
	provide, withheld := PureStdlib()
	for _, name := range withheld {
		assert.Contains(t, denied, name)
	}
	for _, module := range provide {
		assert.NotContains(t, denied, module.Name)
	}
	for _, name := range []string{"debug", "gc", "assert", "test", "fs", "ffi"} {
		assert.Contains(t, denied, name)
	}
}

// apiLockPath is the committed snapshot of everything a magusfile can call on the
// magus namespace, one dotted member per line, sorted.
var apiLockPath = filepath.Join("testdata", "magus-api.lock")

// magusAPINames flattens the magusfile-mode magus namespace to dotted member
// names, two levels deep: the top-level members plus the members of each namespace
// member (project, cache, ci, secret, workspace). Two levels is what the removal
// history needs (`magus.project.register` and `magus.target.literal` were both
// nested), and going deeper would snapshot returned data rather than the API.
func magusAPINames(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	t.Cleanup(func() { _ = sess.Close() })

	magus := buildMagus(ctx, sess, interp.NewHostCallObserver(ctx), false, magusfileMode)
	require.True(t, magus.IsMap(), "the magus module is a map")

	var out []string
	for _, k := range magus.MapKeys() {
		out = append(out, k)
		v, ok := magus.MapGet(k)
		if !ok || !v.IsMap() {
			continue
		}
		for _, sub := range v.MapKeys() {
			out = append(out, fmt.Sprintf("%s.%s", k, sub))
		}
	}
	sort.Strings(out)
	return out
}

// TestMagusAPILocked is the gate the MGS1025 table cannot provide for itself.
//
// removedMagusfileAPI (internal/interp/runtime.go) is hand-maintained, so it only ever
// describes removals someone remembered to write down. Deleting a binding is otherwise
// silent in both directions: Buzz reads a missing member as null, so the magusfiles that
// still call it keep loading and fail later with "null is not callable", and no test
// anywhere notices the API got smaller.
//
// This makes the API a committed artifact. A removed member fails here, naming the
// member and the table that has to describe it; an added one fails too, which is the
// cheap price of the snapshot and is settled by regenerating.
func TestMagusAPILocked(t *testing.T) {
	got := magusAPINames(t)

	if os.Getenv("UPDATE_MAGUS_API_LOCK") != "" {
		require.NoError(t, os.MkdirAll(filepath.Dir(apiLockPath), 0o755))
		require.NoError(t, os.WriteFile(apiLockPath, []byte(strings.Join(got, "\n")+"\n"), 0o644))
		t.Logf("wrote %s (%d members)", apiLockPath, len(got))
		return
	}

	data, err := os.ReadFile(apiLockPath)
	require.NoError(t, err, "the API lock must be committed; regenerate with UPDATE_MAGUS_API_LOCK=1 go test ./internal/interp/bindings/")
	want := strings.Fields(strings.TrimSpace(string(data)))

	gotSet := map[string]bool{}
	for _, n := range got {
		gotSet[n] = true
	}
	for _, n := range want {
		assert.Truef(t, gotSet[n],
			"magus.%s was REMOVED from the magusfile API.\n"+
				"A magusfile still calling it loads fine and fails at run time with "+
				"\"null is not callable\".\n"+
				"Add it to removedMagusfileAPI in internal/interp/runtime.go so it is "+
				"rejected at load with MGS1025, document it in "+
				"docs/reference/codes/magusfile/MGS1025.md, then regenerate this lock with "+
				"UPDATE_MAGUS_API_LOCK=1 go test ./internal/interp/bindings/", n)
	}

	wantSet := map[string]bool{}
	for _, n := range want {
		wantSet[n] = true
	}
	for _, n := range got {
		assert.Truef(t, wantSet[n],
			"magus.%s was ADDED to the magusfile API; regenerate the lock with "+
				"UPDATE_MAGUS_API_LOCK=1 go test ./internal/interp/bindings/", n)
	}
}

// TestMagusAPIIsDeclared closes the drift class that let magus\review exist for
// months with no declaration, no doc page and no MCP link back to it.
//
// The API lock above pins WHAT is bound, so a removal is loud. It says nothing
// about whether the descriptor knows: a member MapSet here and absent from std.Magus
// still binds, still runs, and is simply invisible to the checker, to
// docs/reference/buzz/magus.md, and to everything generated from the descriptor.
// This asserts the two agree, so a member bound outside the descriptor cannot ship.
//
// The comparison is on the BUZZ name, which is what a caller types: the descriptor
// declares snake_case and the bound API exposes camelCase.
func TestMagusAPIIsDeclared(t *testing.T) {
	declared := map[string]bool{}
	for _, m := range append(std.Magus.Methods, std.Magus.ObjectExterns()...) {
		declared[std.BuzzMethodName(m)] = true
	}
	for _, namespace := range std.Magus.Namespaces {
		declared[namespace.Name] = true
		// A nested member is declared under its namespace: magus\review.provider is
		// the shape that went missing when only the namespace names were compared.
		for _, m := range namespace.Methods {
			declared[fmt.Sprintf("%s.%s", namespace.Name, std.BuzzMethodName(m))] = true
		}
	}
	// The magus.Context builder and the target registry are not members of this
	// namespace; log is assembled here from the descriptor's log namespace.
	for _, name := range magusAPINames(t) {
		assert.Truef(t, declared[name],
			"magus\\%s is bound at run time but absent from the std.Magus descriptor, "+
				"so it has no checker declaration, no reference doc page, and nothing "+
				"generated from the descriptor can name it. Declare it in std/magus.go "+
				"(Extern: true when the runtime binds it, as the namespaces do).", name)
	}
}

// TestRemovedAPIIsActuallyRemoved keeps the table honest in the other direction: an
// entry naming a member that still exists would reject a magusfile for calling
// something that works.
func TestRemovedAPIIsActuallyRemoved(t *testing.T) {
	live := map[string]bool{}
	for _, n := range magusAPINames(t) {
		live[n] = true
	}
	for _, name := range interp.RemovedAPINames() {
		assert.Falsef(t, live[name],
			"removedMagusfileAPI lists magus.%s, but the magus namespace still binds it; "+
				"MGS1025 would reject a magusfile for calling something that works", name)
	}
}

// Host-implemented versus Buzz-implemented, measured side by side to decide which side a
// than covering a file, and this one deliberately spans two implementations of the same thing.
// These benchmarks answer one question: for the same computation, is it faster as
// a Go host method reached across the binding boundary, or as Buzz source running
// on the VM?
//
// collapseWs is the comparison because BOTH already exist and agree on semantics:
// std.StringsCollapseWs (Go, via strings.Fields) and the hand-rolled version in
// docs/lib/text.buzz. Nothing had to be written twice to measure it.
//
// The shape to read for, rather than a single number: a host call pays a FIXED
// marshalling cost per call and then runs the body at Go speed, while a Buzz
// implementation pays nothing at a boundary and runs the body on the VM. So the
// answer has to move with input size, and one measurement at one size would be
// the misleading version.
//
// callsPerExec is large enough that parse+compile of the surrounding chunk is
// noise rather than the thing being timed.
const callsPerExec = 20000

// buzzCollapseWs is docs/lib/text.buzz's implementation, verbatim in behaviour:
// fold every whitespace run to one space and trim.
const buzzCollapseWs = `
fun collapseWsBuzz(s: str) > str {
    final flat = s.split("\n").join(" ").split("\t").join(" ").split("\r").join(" ");
    var parts = mut [];
    foreach (p in flat.split(" ")) {
        if (p != "") { parts.append(p); }
    }
    return parts.join(" ").trim();
}
`

// benchInput builds an input with whitespace runs to collapse. words controls the
// size; the shape (a run of spaces between each word) is what both
// implementations actually walk.
func benchInput(words int) string {
	var b strings.Builder
	for i := 0; i < words; i++ {
		b.WriteString("word   ")
	}
	return b.String()
}

// runCollapseBench executes body callsPerExec times per iteration and reports the
// per-CALL cost, so host and Buzz numbers are directly comparable.
func runCollapseBench(b *testing.B, prelude, call string, words int) {
	b.Helper()
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	b.Cleanup(func() { _ = sess.Close() })
	RegisterModules(ctx, sess)

	src := fmt.Sprintf(`
import "strings";
%s
final input = "%s";
var sink = "";
var i = 0;
while (i < %d) {
    sink = %s;
    i = i + 1;
}
`, prelude, benchInput(words), callsPerExec, call)

	// Compile and run once outside the timer: a failure here is a broken
	// benchmark, not a slow one, and it must not be reported as a result.
	if err := sess.Exec(ctx, src); err != nil {
		b.Fatalf("warmup: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := sess.Exec(ctx, src); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*callsPerExec), "ns/call")
}

func BenchmarkCollapseWsHostShort(b *testing.B) {
	runCollapseBench(b, "", `strings\collapseWs(input)`, 3)
}

func BenchmarkCollapseWsBuzzShort(b *testing.B) {
	runCollapseBench(b, buzzCollapseWs, `collapseWsBuzz(input)`, 3)
}

func BenchmarkCollapseWsHostMedium(b *testing.B) {
	runCollapseBench(b, "", `strings\collapseWs(input)`, 50)
}

func BenchmarkCollapseWsBuzzMedium(b *testing.B) {
	runCollapseBench(b, buzzCollapseWs, `collapseWsBuzz(input)`, 50)
}

func BenchmarkCollapseWsHostLong(b *testing.B) {
	runCollapseBench(b, "", `strings\collapseWs(input)`, 400)
}

func BenchmarkCollapseWsBuzzLong(b *testing.B) {
	runCollapseBench(b, buzzCollapseWs, `collapseWsBuzz(input)`, 400)
}

// The boundary cost with the body removed: strings\upperFirst on a 1-character
// string is about the cheapest host method there is, so what this measures is
// almost entirely the cost of crossing into Go and back. Its Buzz counterpart
// does the same trivial work with no crossing at all.
func BenchmarkBoundaryOnlyHost(b *testing.B) {
	runCollapseBench(b, "", `strings\upperFirst("a")`, 1)
}

func BenchmarkBoundaryOnlyBuzz(b *testing.B) {
	runCollapseBench(b, `
fun upperFirstBuzz(s: str) > str {
    if (s == "") { return s; }
    return s.sub(0, len: 1).upper() + s.sub(1);
}
`, `upperFirstBuzz("a")`, 1)
}

// auditMode is how a .buzz file is loaded, and so how the audit checks it.
type auditMode int

const (
	// auditScript is a file `magus buzz` runs, or a module one imports: strict, with
	// the script host.
	auditScript auditMode = iota
	// auditModule is a module nothing in the workspace imports, run and tested with
	// `magus buzz --embedded`: embedded, with the script host.
	auditModule
	// auditMagusfile is a magusfile, or a module a magusfile imports: embedded, with
	// the magusfile host and its spell imports.
	auditMagusfile
	// auditSpell is a spell, or a module a spell imports: embedded, with the host a
	// spell is compiled under.
	auditSpell
	// auditDecls is a module's declaration source, registered with SetModuleDecls:
	// embedded, with the spell host so a bundle that imports magus/spell resolves.
	auditDecls
)

func (m auditMode) String() string {
	switch m {
	case auditScript:
		return "script"
	case auditModule:
		return "module"
	case auditMagusfile:
		return "magusfile"
	case auditSpell:
		return "spell"
	case auditDecls:
		return "decls"
	}
	return "unknown"
}

// auditFile is one check: a file, or a declaration bundle, and the directories its
// imports resolve against.
type auditFile struct {
	path string
	src  string
	mode auditMode
	dirs []string
}

// auditSkipDirs are trees whose .buzz files no magus host loads: testdata holds
// fixtures that are wrong on purpose, and benchmarks/upstream is upstream Buzz's own
// benchmark set, run by upstream Buzz.
// .claude/tmp is agent scratch the lint walk prunes too.
var auditSkipDirs = []string{".git", "node_modules", "testdata", filepath.Join("libs", "gopherbuzz", "benchmarks", "upstream"), filepath.Join(".claude", "tmp")}

// auditBundles are the declaration bundles assembled from generated mirrors. A
// mirror alone references types its bundle declares before it, so each is checked as
// the bundle the session registers, never file by file.
var auditBundles = map[string]string{
	spell.SpellModulePath: spell.SpellModuleSource,
	spell.LintModulePath:  spell.LintModuleSource,
}

// auditBundled are the directories whose files reach a session only through a bundle
// or through the host that embeds them.
var auditBundled = []string{
	filepath.Join("internal", "spell", "gen", "types"),
	// TestGitHubProviderBuzzTests loads the queue spell and its record types together.
	filepath.Join("internal", "queue", "provider", "gen", "types"),
	filepath.Join("libs", "spell", "github", "queue"),
	// plugin.buzz imports a module only the opencode runtime session
	// provides; that package's tests check it there.
	filepath.Join("internal", "interp", "bindings", "opencode"),
	// The demo scripts import a module only pine's own session provides;
	// that package's tests run capture.buzz there. gen holds copies.
	filepath.Join("libs", "pine", "demo"),
	filepath.Join("libs", "pine", "gen"),
	// The workload gen files import paths rooted at libs/gopherbuzz, which
	// the audit has no per-project root to resolve; its benchmarks run them.
	filepath.Join("libs", "gopherbuzz", "benchmarks", "buzzgen", "workloads"),
}

type bindingsSuite struct {
	suite.Suite
}

func TestBindings(t *testing.T) {
	suite.Run(t, new(bindingsSuite))
}

// TestBuzzAudit type-checks every .buzz file in the workspace with the in-tree checker
// and the full host modules, each in the mode it is loaded in, and fails on any
// diagnostic, warnings included. A file loaded more than one way is checked each way.
func (s *bindingsSuite) TestBuzzAudit() {
	t := s.T()
	if testing.Short() {
		t.Skip("type-checks every .buzz file in the workspace")
	}
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	s.Require().NoError(err)
	checks := auditFiles(t, root)
	s.Require().NotEmpty(checks, "no .buzz files under the workspace root %s", root)
	// A module's diagnostic is reported by its own check and by every importer's, so
	// each is kept once, under the file it names.
	byFile := map[string][]string{}
	seen := map[string]bool{}
	for _, c := range checks {
		for _, d := range auditCheck(t, root, c) {
			line := fmt.Sprintf("%s: %s", c.mode, d)
			if !seen[line] {
				seen[line] = true
				byFile[d.File] = append(byFile[d.File], line)
			}
		}
	}
	for _, file := range slices.Sorted(maps.Keys(byFile)) {
		s.Empty(byFile[file], "%s: Buzz diagnostics", file)
	}
	t.Logf("%d checks, %d files with diagnostics", len(checks), len(byFile))
}

// auditFiles walks root for .buzz files and gives each the mode it is loaded in. A
// magusfile, a spell and a script each load embedded or strict, and so does every
// file their imports reach; a module nothing reaches is run with --embedded.
func auditFiles(t *testing.T, root string) []auditFile {
	t.Helper()
	var all []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			if slices.Contains(auditSkipDirs, d.Name()) || slices.Contains(auditSkipDirs, rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".buzz") {
			return nil
		}
		if slices.ContainsFunc(auditBundled, func(dir string) bool { return strings.HasPrefix(rel, dir+string(filepath.Separator)) }) {
			return nil
		}
		all = append(all, path)
		return nil
	})
	require.NoError(t, err)

	var out []auditFile
	reached := map[string]bool{}
	type walked struct {
		path string
		mode auditMode
	}
	done := map[walked]bool{}
	var walk func(path string, mode auditMode, dirs []string)
	walk = func(path string, mode auditMode, dirs []string) {
		reached[path] = true
		if done[walked{path, mode}] {
			return
		}
		done[walked{path, mode}] = true
		src := auditRead(t, path)
		// An import resolves from the importing file's own directory first,
		// so a module's siblings import each other by bare name.
		search := append([]string{filepath.Dir(path)}, dirs...)
		out = append(out, auditFile{path: path, src: src, mode: mode, dirs: search})
		for _, imp := range auditImports(src) {
			if dep := auditResolve(imp, search, mode); dep != "" {
				walk(dep, mode, dirs)
			}
		}
	}
	for _, path := range all {
		src := auditRead(t, path)
		switch {
		case strings.Contains(src, spell.NameFunc):
			walk(path, auditSpell, []string{filepath.Dir(path)})
		case auditIsMagusfile(root, path, src):
			walk(path, auditMagusfile, auditProjectDirs(root, path))
		case strings.Contains(src, "fun main("):
			walk(path, auditScript, []string{filepath.Dir(path), root})
		}
	}
	for _, path := range all {
		if !reached[path] {
			out = append(out, auditFile{path: path, src: auditRead(t, path), mode: auditModule, dirs: auditAncestors(root, path)})
		}
	}
	for module, src := range auditBundles {
		out = append(out, auditFile{path: fmt.Sprintf("<%s>", module), src: src, mode: auditDecls})
	}
	return out
}

func auditRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// auditIsMagusfile reports whether path is read as a magusfile: by its name, by its
// magusfiles/ directory, as a std example (a magusfile target body), or because it
// imports a spell, as a magusfile or a target definition does.
func auditIsMagusfile(root, path, src string) bool {
	base := filepath.Base(path)
	rel, _ := filepath.Rel(root, path)
	return base == "magusfile.buzz" || strings.HasPrefix(base, "magusfile.") ||
		filepath.Base(filepath.Dir(path)) == "magusfiles" ||
		strings.HasPrefix(rel, filepath.Join("std", "examples")+string(filepath.Separator)) ||
		strings.Contains(src, `import "magus/spell/`)
}

// auditProjectDirs is the import search the workspace loader gives the magusfile at
// path: its project, then the workspace root.
func auditProjectDirs(root, path string) []string {
	dir := filepath.Dir(path)
	if filepath.Base(dir) == "magusfiles" {
		dir = filepath.Dir(dir)
	}
	if dir == root {
		return []string{dir}
	}
	return []string{dir, root}
}

// auditAncestors lists the directories a generated module's imports resolve
// against: its own and each one above it, up to root.
func auditAncestors(root, path string) []string {
	var dirs []string
	for dir := filepath.Dir(path); len(dir) > len(root); dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
	}
	return append(dirs, root)
}

var auditImportLine = regexp.MustCompile(`(?m)^\s*import\s+"([^"]+)"`)

func auditImports(src string) []string {
	var out []string
	for _, m := range auditImportLine.FindAllStringSubmatch(src, -1) {
		out = append(out, m[1])
	}
	return out
}

// auditTemplates are the module layouts every host searches (magusSearchPaths,
// spellSearchPaths, the script include dirs).
var auditTemplates = []string{"?.buzz", filepath.Join("?", "main.buzz"), filepath.Join("?", "src", "main.buzz"), filepath.Join("?", "src", "?.buzz")}

// auditResolve finds the file an import names, or "" for a module no file backs.
// A magusfile also searches magusfiles/ and the spells/<name>/spell.buzz layout.
func auditResolve(imp string, dirs []string, mode auditMode) string {
	templates := auditTemplates
	if mode == auditMagusfile {
		templates = append(slices.Clone(templates), filepath.Join("magusfiles", "?.buzz"), filepath.Join("?", "spell.buzz"))
	}
	for _, dir := range dirs {
		for _, tmpl := range templates {
			candidate := filepath.Join(dir, strings.ReplaceAll(tmpl, "?", imp))
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate
			}
		}
	}
	return ""
}

// auditWorkspace answers Root for the import resolvers, which bound their search by
// it. A check calls no other method, and one that did would panic.
type auditWorkspace struct {
	types.WorkspaceRepository
	root string
}

func (w auditWorkspace) Root() string { return w.root }

// auditCheck builds the session c's mode loads it in and returns its diagnostics,
// each with File set relative to root.
func auditCheck(t *testing.T, root string, c auditFile) []buzz.Diagnostic {
	t.Helper()
	ctx := types.WithWorkspace(context.Background(), auditWorkspace{root: root})
	// The cache every magus session lexes through: without it each check lexes the
	// host modules and every import afresh.
	lex := buzz.WithParseCache(parsecache.Shared())
	var sess *buzz.Session
	switch c.mode {
	case auditMagusfile:
		ctx = interp.WithSource(ctx, &interp.Source{Dir: c.dirs[0], Files: []string{c.path}, Engine: "buzz"})
		sess = buzz.NewSession(ctx, lex, buzz.WithEmbedded(), buzz.WithSearchPaths(auditSearchPaths(c.dirs, true)...))
		sess.SetIncludeDirs(nil)
		registerAllBuzz(ctx, sess, map[string]vm.Callable{}, map[string]vm.Value{}, true)
	case auditSpell, auditDecls:
		sess = buzz.NewSession(ctx, lex, buzz.WithEmbedded(), buzz.WithSearchPaths(spellSearchPaths(c.dirs...)...))
		RegisterMagusNamespace(ctx, sess)
		registerMagusModules(ctx, sess)
	case auditScript, auditModule:
		opts := []buzz.Option{lex}
		if c.mode == auditModule {
			opts = append(opts, buzz.WithEmbedded())
		}
		sess = buzz.NewSession(ctx, opts...)
		// A module a script imports resolves its own imports beside itself first.
		dirs := append([]string{filepath.Dir(c.path)}, c.dirs...)
		sess.SetIncludeDirs(append(dirs, sess.IncludeDirs()...))
		RegisterModules(ctx, sess, WithScriptOutput(io.Discard))
		RegisterSpellDecls(sess)
		RegisterMagusNamespace(ctx, sess)
		DeclareMagusTypes(sess)
	}
	defer func() { _ = sess.Close() }()

	var diags []buzz.Diagnostic
	if c.mode == auditScript || c.mode == auditModule {
		sibling, err := script.LoadTestSibling(c.path, c.src)
		require.NoError(t, err)
		diags = sibling.Diagnostics(sess, c.src)
	} else {
		diags = sess.Diagnostics(c.src)
	}
	for i := range diags {
		file := diags[i].File
		if file == "" {
			file = c.path
		}
		if rel, err := filepath.Rel(root, file); err == nil && !strings.HasPrefix(rel, "..") {
			file = rel
		}
		diags[i].File = file
	}
	return diags
}

func (s *bindingsSuite) TestAuditScriptSibling() {
	const prod = "namespace pair;\nfun local() > int { return 42; }"
	const test = "namespace pair;\ntest \"private\" { final _n: int = local(); }"
	for _, tc := range []struct {
		name, source, code, file, message string
	}{
		{"paired", prod, test, "", ""},
		{"standalone", "", "namespace pair;\ntest \"alone\" { local(); }", "pair_test.buzz", "local"},
		{"explicit import", prod, "namespace pair;\nimport \"./pair\";\ntest \"explicit\" { local(); }", "pair_test.buzz", "local"},
		{"invalid sibling", "namespace pair;\nfun local() > int { return missing; }", test, "pair.buzz", "missing"},
	} {
		s.Run(tc.name, func() {
			dir := s.T().TempDir()
			if tc.source != "" {
				s.Require().NoError(os.WriteFile(filepath.Join(dir, "pair.buzz"), []byte(tc.source), 0o600))
			}
			for _, mode := range []auditMode{auditScript, auditModule} {
				c := auditFile{path: filepath.Join(dir, "pair_test.buzz"), src: tc.code, mode: mode, dirs: []string{dir}}
				diags := auditCheck(s.T(), dir, c)
				if tc.file == "" {
					s.Empty(diags, mode.String())
					continue
				}
				s.Require().NotEmpty(diags, mode.String())
				s.Equal(tc.file, diags[0].File)
				s.Contains(diags[0].Msg, tc.message)
			}
		})
	}
}

// auditSearchPaths is magusSearchPaths over dirs, without the remote spell view an
// audit has no lock for.
func auditSearchPaths(dirs []string, magusfiles bool) []string {
	templates := auditTemplates
	if magusfiles {
		templates = append(slices.Clone(templates), filepath.Join("magusfiles", "?.buzz"))
	}
	var out []string
	for _, d := range dirs {
		for _, tmpl := range templates {
			out = append(out, filepath.Join(d, tmpl))
		}
	}
	return out
}

// jobNamespaceWorkspace is the smallest workspace the job namespace needs: job rows
// are repository-scoped, while the cache directory is only retained for the legacy
// adoption path and resolving a returned attempt.
type jobNamespaceWorkspace struct {
	types.WorkspaceRepository
	cacheDir string
	root     string
}

func (w *jobNamespaceWorkspace) CacheDir() string { return w.cacheDir }
func (w *jobNamespaceWorkspace) Root() string     { return w.root }

func (w *jobNamespaceWorkspace) JobPlace() jobs.Location {
	return jobs.Location{CacheDir: w.cacheDir, Root: w.root, StateBase: w.cacheDir, Skew: func(string) error { return nil }}
}

// TestJobExitWithoutResultThroughBuzzScript exercises the actual parser -> VM ->
// direct-binding path. Buzz materializes an omitted optional map as {}, so testing the
// Go callable directly would miss the only call shape that matters to a script author.
func TestJobExitWithoutResultThroughBuzzScript(t *testing.T) {
	testkit.Isolate(t)
	workspace := &jobNamespaceWorkspace{cacheDir: t.TempDir(), root: t.TempDir()}
	ctx := types.WithWorkspace(t.Context(), workspace)
	sess := buzz.NewSession(ctx)
	t.Cleanup(func() { _ = sess.Close() })
	RegisterModules(ctx, sess)
	RegisterMagusNamespace(ctx, sess)
	DeclareMagusTypes(sess)

	require.NoError(t, sess.Exec(ctx, `
import "magus";

export fun abandon() > str !> any {
    magus\workspace().putJob("optional-exit", opts: {"agent": {"instructions": "exercise omitted result", "worker": {"type": "resumed"}}, "read_only": true});
    final row = magus\job("optional-exit").exit();
    return row.state.value;
}

export fun waitOnNoReturn() > void !> any {
    magus\job("optional-exit").wait();
}
`))
	fn, ok := sess.Exports()["abandon"]
	require.True(t, ok, "exported Buzz entrypoint is missing")

	got, err := sess.CallValue(ctx, fn, nil)
	require.NoError(t, err)
	assert.Equal(t, string(job.StateNoReturn), got.AsString())

	wait, ok := sess.Exports()["waitOnNoReturn"]
	require.True(t, ok, "exported Buzz wait entrypoint is missing")
	_, err = sess.CallValue(ctx, wait, nil)
	require.ErrorContains(t, err, "has filed no result")
}

// session options and workspace.putJob take maps decoded at the binding. A bad key or value
// type raises there; a put's mistakes come back joined in one raise.
func TestOptionMapsStayStrictThroughBuzzScript(t *testing.T) {
	testkit.Isolate(t)
	workspace := &jobNamespaceWorkspace{cacheDir: t.TempDir(), root: t.TempDir()}
	ctx := types.WithWorkspace(t.Context(), workspace)
	sess := buzz.NewSession(ctx)
	t.Cleanup(func() { _ = sess.Close() })
	RegisterModules(ctx, sess)
	RegisterMagusNamespace(ctx, sess)
	DeclareMagusTypes(sess)
	require.NoError(t, sess.Exec(ctx, `
import "magus";

// any keeps invalid options at the runtime decoder boundary this test exercises.
export fun trailTypo() > void !> any {
    final opts: any = {"sinse": "6h"};
    magus\session(opts).trail();
}
export fun trailNumber() > void !> any {
    final opts: any = {"session": 3};
    magus\session(opts).trail();
}
export fun putMistakes() > void !> any { magus\workspace().putJob("w", opts: {"passsed": true, "state": "passed"}); }
`))
	for name, want := range map[string][]string{
		"trailTypo":   {`readOptions: ReadOptions has no member "sinse"`},
		"trailNumber": {`readOptions.session: want str, got int`},
		"putMistakes": {"no field of a job row is named passsed", "state must be one of"},
	} {
		fn, ok := sess.Exports()[name]
		require.True(t, ok, "exported Buzz entrypoint %s is missing", name)
		_, err := sess.CallValue(ctx, fn, nil)
		for _, w := range want {
			require.ErrorContains(t, err, w, name)
		}
	}
}

// magus\workspace().putJob writes a checkpoint, so it resolves one first.
// A made-up revision raises, a real abbreviated one is stored in full.
func TestJobPutResolvesItsCheckpointThroughBuzzScript(t *testing.T) {
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, nil)
	root, head := repo.Root(), repo.Head()

	workspace := &jobNamespaceWorkspace{cacheDir: t.TempDir(), root: root}
	ctx := types.WithWorkspace(t.Context(), workspace)
	sess := buzz.NewSession(ctx)
	t.Cleanup(func() { _ = sess.Close() })
	RegisterModules(ctx, sess)
	RegisterMagusNamespace(ctx, sess)
	DeclareMagusTypes(sess)
	require.NoError(t, sess.Exec(ctx, `
import "magus";

export fun put(id: str, checkpoint: str) > str !> any {
    final row = magus\workspace().putJob(id, opts: {"agent": {"instructions": "hold a checkpoint", "worker": {"type": "resumed"}}, "checkpoint": checkpoint, "read_only": true});
    return row.checkpoint;
}
`))
	put, ok := sess.Exports()["put"]
	require.True(t, ok, "exported Buzz entrypoint is missing")

	const madeUp = "34b41fd546ba8fa9c71a6a64e4ea0f3e93d5a7bc"
	_, err := sess.CallValue(ctx, put, []vm.Value{vm.StringValue("made-up"), vm.StringValue(madeUp)})
	require.ErrorContains(t, err, madeUp)
	require.ErrorContains(t, err, "`magus vcs checkpoint -o name`")

	got, err := sess.CallValue(ctx, put, []vm.Value{vm.StringValue("real"), vm.StringValue(head[:9])})
	require.NoError(t, err)
	assert.Equal(t, head, got.AsString())
}

// checkoutWorkspace is rooted at a real checkout, so a Change has a tree
// to record.
type checkoutWorkspace struct {
	jobNamespaceWorkspace
}

func (checkoutWorkspace) VCSOptions() types.VCSOptions { return types.VCSOptions{} }

// execMagusScript loads src over ws and returns a caller for its exports.
// The call carries ws too: host members read the call-time ctx.
func execMagusScript(t *testing.T, ws types.WorkspaceRepository, src string) func(export string, args ...vm.Value) (vm.Value, error) {
	t.Helper()
	ctx := types.WithWorkspace(t.Context(), ws)
	sess := buzz.NewSession(ctx)
	t.Cleanup(func() { _ = sess.Close() })
	RegisterModules(ctx, sess)
	RegisterMagusNamespace(ctx, sess)
	if err := DeclareMagusTypes(sess); err != nil {
		t.Fatal(err)
	}
	if err := sess.Exec(ctx, src); err != nil {
		t.Fatal(err)
	}
	return func(export string, args ...vm.Value) (vm.Value, error) {
		fn, ok := sess.Exports()[export]
		if !ok {
			t.Fatalf("export %q is missing", export)
		}
		return sess.CallValue(ctx, fn, args)
	}
}

const changeScript = `
import "magus";

export fun build() > magus\Change !> any {
    return magus\change();
}

export fun revision(c: magus\Change) > str !> any {
    return c.at.revision;
}

export fun mergeBase(c: magus\Change) > str !> any {
    return c.mergeBase();
}

export fun literal() > str !> any {
    return magus\Change{}.mergeBase();
}
`

type changeHandleSuite struct {
	suite.Suite
	root string
	call func(export string, args ...vm.Value) (vm.Value, error)
}

func TestChangeHandle(t *testing.T) { suite.Run(t, new(changeHandleSuite)) }

func (s *changeHandleSuite) SetupTest() {
	testkit.Isolate(s.T())
	repo := testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n"})
	s.root = repo.Root()
	ws := &checkoutWorkspace{jobNamespaceWorkspace{cacheDir: s.T().TempDir(), root: s.root}}
	s.call = execMagusScript(s.T(), ws, changeScript)
}

func (s *changeHandleSuite) build() vm.Value {
	c, err := s.call("build")
	s.Require().NoError(err)
	return c
}

func (s *changeHandleSuite) TestRecordsTheTreeItWasBuiltOn() {
	got, err := s.call("revision", s.build())
	s.Require().NoError(err)
	s.NotEmpty(got.AsString())
}

func (s *changeHandleSuite) TestRefusesOnceAPathMoved() {
	c := s.build()
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "a.txt"), []byte("moved\n"), 0o600))

	_, err := s.call("mergeBase", c)
	s.Require().ErrorContains(err, "the tree moved since magus\\change(...) built this Change: a.txt")
}

func (s *changeHandleSuite) TestRefusesALiteralWithNoTree() {
	_, err := s.call("literal")
	s.Require().ErrorContains(err, "records no tree, so build it with magus\\change(...)")
}

func TestTrailNamespaceShapesACommand(t *testing.T) {
	call := execMagusScript(t, &checkoutWorkspace{jobNamespaceWorkspace{root: "."}}, `
import "magus";

export fun shape() > str {
    return magus\guard.shape("grep -rn foo src");
}

export fun shapes() > int {
    return magus\guard.shapes("cd x && grep -rn foo src | head -5").len();
}
`)
	got, err := call("shape")
	require.NoError(t, err)
	assert.Equal(t, "grep -rn <arg>", got.AsString())

	n, err := call("shapes")
	require.NoError(t, err)
	assert.Equal(t, int64(3), n.AsInt())
}
