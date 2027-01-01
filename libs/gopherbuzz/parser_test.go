package buzz

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/token"
	"github.com/egladman/magus/libs/gopherbuzz/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestParse_ValidProgram(t *testing.T) {
	parseOK := func(t *testing.T, src string) {
		t.Helper()
		prog, err := ParseEmbedded(src)
		require.NoErrorf(t, err, "ParseEmbedded(%q): unexpected error", src)
		require.NotNil(t, prog, "Parse returned nil program without error")
	}

	t.Run("empty", func(t *testing.T) { parseOK(t, "") })
	t.Run("literal", func(t *testing.T) { parseOK(t, `var x: int = 42;`) })
	t.Run("function", func(t *testing.T) { parseOK(t, `fun add(a: int, b: int) > int { return a + b; }`) })
	t.Run("if statement", func(t *testing.T) { parseOK(t, `if (true) { var x: int = 1; }`) })
}

// A `::<T>` generic call argument must be captured on the CallExpr so the
// checker can use it as the call's result type (upstream Buzz semantics).
func TestParse_GenericCallTypeArg(t *testing.T) {
	prog, err := ParseEmbedded(`final x = b.readZAt::<double>(at: 0);`)
	require.NoError(t, err)
	decl, ok := prog.Stmts[0].(*ast.DeclStmt)
	require.Truef(t, ok, "stmt 0 is %T, want *ast.DeclStmt", prog.Stmts[0])
	call, ok := decl.Value.(*ast.CallExpr)
	require.Truef(t, ok, "decl value is %T, want *ast.CallExpr", decl.Value)
	assert.Equal(t, "double", call.TypeArg, "CallExpr.TypeArg")
}

func TestParse_GenericObjectInstanceKeepsItsArguments(t *testing.T) {
	prog, err := ParseEmbedded(`final r: Result::<[int], str> = Result::<[int], str>{}; final b = r is Result::<[int], str>;`)
	require.NoError(t, err)
	decl, ok := prog.Stmts[0].(*ast.DeclStmt)
	require.Truef(t, ok, "stmt 0 is %T, want *ast.DeclStmt", prog.Stmts[0])
	assert.Equal(t, "Result::<[int],str>", decl.TypeAnnot)
	lit, ok := decl.Value.(*ast.ObjectLit)
	require.Truef(t, ok, "decl value is %T, want *ast.ObjectLit", decl.Value)
	assert.Equal(t, "[int],str", lit.TypeArgs)
	is, ok := prog.Stmts[1].(*ast.DeclStmt).Value.(*ast.IsExpr)
	require.True(t, ok)
	assert.Equal(t, "Result", is.TypeName, "the VM erases type arguments, so `is` tests the bare name")
}

func TestParse_NamespacedErrorSet(t *testing.T) {
	prog, err := ParseEmbedded(`fun fetch() > void !> io\ReadError, net\Timeout {}`)
	require.NoError(t, err)
	assert.Equal(t, `io\ReadError,net\Timeout`, prog.Stmts[0].(*ast.FunDecl).ErrAnnot)
}

func TestParse_RejectDefaultGenericParameter(t *testing.T) {
	for _, src := range []string{`fun id::<T = int>(v: T) > T { return v; }`, `object Box::<T = int> { value: T, }`} {
		_, err := ParseEmbedded(src)
		assert.ErrorContains(t, err, "expected")
	}
}

func TestParse_InvalidSyntax(t *testing.T) {
	t.Run("incomplete function", func(t *testing.T) {
		_, err := ParseEmbedded(`fun (`)
		assert.Error(t, err)
	})
	t.Run("missing type", func(t *testing.T) {
		_, err := ParseEmbedded(`var x: = ;`)
		assert.Error(t, err)
	})
	// Upstream E20, "Enum must have at least one case." (Parser.zig).
	t.Run("empty enum", func(t *testing.T) {
		for _, src := range []string{`enum Nothing {}`, `enum<str> Nothing {}`} {
			_, err := ParseEmbedded(src)
			assert.ErrorContains(t, err, "enum Nothing must have at least one case", src)
		}
	})
}

// TestNumericLiteralEval covers the non-decimal integer literals and underscore
// separators the lexer accepts (matching upstream Buzz: 0x/0b prefixes and _
// separators, no 0o/exponent/uppercase). Each source snippet must evaluate to
// the expected int64.
func TestNumericLiteralEval(t *testing.T) {
	ctx := context.Background()
	cases := map[string]int64{
		"return 0x1a;":       26,
		"return 0xFF_FF;":    65535,
		"return 0b1010;":     10,
		"return 1_000_000;":  1000000,
		"return 0xDEADBEEF;": 3735928559,
	}
	for src, want := range cases {
		sess := NewSession(ctx, WithEmbedded())
		v, err := sess.Eval(ctx, src)
		if err != nil {
			t.Errorf("%q: eval err: %v", src, err)
			continue
		}
		if got := v.String(); got != strconv.FormatInt(want, 10) {
			t.Errorf("%q: got %s, want %d", src, got, want)
		}
	}
}

// TestStandaloneExport covers upstream's `export name;` form, where a declaration is
// written plainly and exported by a separate statement: the shape upstream's own
// tests/utils/testing.buzz uses.
//
// It used to parse and then VANISH. `export` parses the statement that follows and
// sets IsExported on it, but a bare name parses as an expression statement, matched
// none of the declaration cases, and fell through with the export silently dropped:
// the name stayed invisible to importers and nothing said why. That is the failure
// this pins: a silently-ignored export is worse than an unsupported one.
func TestStandaloneExport(t *testing.T) {
	// The declaration may come BEFORE the export statement...
	prog, err := ParseEmbedded("object Foo { n: int = 1 }\nexport Foo;\n")
	require.NoError(t, err)
	requireExported(t, prog, "Foo")

	// ...or after it, which is why resolution waits until the file is fully parsed.
	prog, err = ParseEmbedded("export Bar;\nfun Bar() > int { return 1; }\n")
	require.NoError(t, err)
	requireExported(t, prog, "Bar")

	// Naming something that does not exist is an error, not a no-op.
	_, err = ParseEmbedded("export Missing;\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no declaration named Missing")

	// `export X as Y;` re-exports a value under a new name. It DESUGARS to
	// `export final Y = X`, so the declaration export path carries it and no runtime
	// machinery is needed. Upstream's tests/utils/testing.buzz uses this form, and
	// tests/behavior/run-file.buzz carries one too.
	prog, err = ParseEmbedded("import \"std\";\nexport std\\assert as assert;\n")
	require.NoError(t, err)
	requireExportedDecl(t, prog, "assert")

	// The modifier form is untouched.
	prog, err = ParseEmbedded("export fun Baz() > int { return 1; }\n")
	require.NoError(t, err)
	requireExported(t, prog, "Baz")
}

func requireExported(t *testing.T, prog *ast.Program, name string) {
	t.Helper()
	for _, st := range prog.Stmts {
		switch d := st.(type) {
		case *ast.FunDecl:
			if d.Name == name {
				assert.True(t, d.IsExported, "fun %s must be exported", name)
				return
			}
		case *ast.ObjectDecl:
			if d.Name == name {
				assert.True(t, d.IsExported, "object %s must be exported", name)
				return
			}
		}
	}
	t.Fatalf("no declaration named %s in the parsed program", name)
}

// requireExportedDecl asserts a `final`/`var` declaration of the given name is exported.
func requireExportedDecl(t *testing.T, prog *ast.Program, name string) {
	t.Helper()
	for _, st := range prog.Stmts {
		if d, ok := st.(*ast.DeclStmt); ok && d.Name == name {
			assert.True(t, d.IsExported, "decl %s must be exported", name)
			return
		}
	}
	t.Fatalf("no declaration named %s in the parsed program", name)
}

// padded appends comment lines until src passes minCachedSource, so the cache keeps
// it. Comments produce no tokens, so the program is unchanged.
func padded(src string) string {
	for len(src) < minCachedSource {
		src += "\n// padding to reach the cache's minimum source size"
	}
	return src + "\n"
}

func entrySize(t *testing.T, src string) int {
	t.Helper()
	toks, err := token.Tokenize(src)
	require.NoError(t, err)
	return len(src) + len(toks)*tokenSize
}

// TestParseCache_SharedAcrossSessions proves the second session READS the first
// one's entry rather than re-lexing: the entry is swapped for another program's
// tokens, and only a session that reads the cache runs that program.
func TestParseCache_SharedAcrossSessions(t *testing.T) {
	ctx := context.Background()
	src := padded("var answer = 42;")
	c := NewParseCache(1 << 20)

	first := NewSession(ctx, WithEmbedded(), WithParseCache(c))
	require.NoError(t, first.Exec(ctx, src))
	assert.Equal(t, int64(42), first.GetGlobal("answer").AsInt())
	require.Equal(t, []parseKey{{src: src}}, slices.Collect(maps.Keys(c.tokens)))
	assert.Equal(t, entrySize(t, src), c.bytes)

	swapped, err := token.Tokenize("var answer = 7;")
	require.NoError(t, err)
	c.tokens[parseKey{src: src}] = swapped

	second := NewSession(ctx, WithEmbedded(), WithParseCache(c))
	require.NoError(t, second.Exec(ctx, src))
	assert.Equal(t, int64(7), second.GetGlobal("answer").AsInt(), "a session given the cache must read its entry")

	child := second.NewChild()
	require.NoError(t, child.Exec(ctx, src))
	assert.Equal(t, int64(7), child.GetGlobal("answer").AsInt(), "a child session must inherit the cache")

	uncached := NewSession(ctx, WithEmbedded())
	require.NoError(t, uncached.Exec(ctx, src))
	assert.Equal(t, int64(42), uncached.GetGlobal("answer").AsInt(), "a session without the option must not see any cache")
}

// TestParseCache_ParsingLeavesCachedTokensIntact pins the property that makes sharing
// safe: nothing downstream of the lexer writes to the token slice or to a token's
// interpolation parts, so what one session parses is what the next one reads.
func TestParseCache_ParsingLeavesCachedTokensIntact(t *testing.T) {
	ctx := context.Background()
	src := padded(`namespace demo\tokens;
/// greet renders a greeting.
fun greet(name: str) > str {
	return "hello {name}, from {"nested {name}"}";
}
var msg = greet("buzz");`)
	c := NewParseCache(1 << 20)
	toks, err := c.tokenize(nil, src)
	require.NoError(t, err)
	want := make([]token.Token, len(toks))
	for i, tok := range toks {
		tok.Parts = slices.Clone(tok.Parts)
		want[i] = tok
	}

	for range 2 {
		s := NewSession(ctx, WithEmbedded(), WithParseCache(c))
		require.NoError(t, s.Exec(ctx, src))
		assert.Empty(t, s.Diagnostics(src))
	}

	got := c.tokens[parseKey{src: src}]
	assert.Equal(t, want, got)
	assert.Same(t, &toks[0], &got[0], "the entry must be the one first cached, not a replacement")
}

func TestParseCache_ParseMethodsMatchThePackageFunctions(t *testing.T) {
	// Top-level control flow: strict rejects it, embedded accepts it.
	src := padded("if (true) { var x = 1; }")
	c := NewParseCache(1 << 20)

	_, wantErr := Parse(src)
	require.Error(t, wantErr)
	_, err := c.Parse(src)
	require.Error(t, err)
	assert.Equal(t, wantErr.Error(), err.Error())

	want, err := ParseEmbedded(src)
	require.NoError(t, err)
	got, err := c.ParseEmbedded(src)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Len(t, c.tokens, 1, "both modes lex through the one entry")

	var none *ParseCache
	got, err = none.ParseEmbedded(src)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestParseCache_StartsOverAtTheBound(t *testing.T) {
	a, b := padded("var a = 1;"), padded("var b = 2;")
	c := NewParseCache(entrySize(t, a) + entrySize(t, b) - 1)

	_, err := c.tokenize(nil, a)
	require.NoError(t, err)
	_, err = c.tokenize(nil, b)
	require.NoError(t, err)

	assert.Equal(t, []parseKey{{src: b}}, slices.Collect(maps.Keys(c.tokens)))
	assert.Equal(t, entrySize(t, b), c.bytes)
}

func TestParseCache_RetainsNothingItCannotHold(t *testing.T) {
	src := padded("var x = 1;")
	for name, c := range map[string]*ParseCache{
		"entry larger than the bound": NewParseCache(entrySize(t, src) - 1),
		"zero bound":                  NewParseCache(0),
		"negative bound":              NewParseCache(-1),
	} {
		t.Run(name, func(t *testing.T) {
			toks, err := c.tokenize(nil, src)
			require.NoError(t, err)
			assert.NotEmpty(t, toks)
			assert.Empty(t, c.tokens)
			assert.Zero(t, c.bytes)
		})
	}
}

func TestParseCache_SkipsShortAndUnlexableSources(t *testing.T) {
	c := NewParseCache(1 << 20)

	_, err := c.tokenize(nil, "var x = 1;")
	require.NoError(t, err)
	_, err = c.tokenize(nil, padded(`var s = "unterminated`))
	require.Error(t, err)

	assert.Empty(t, c.tokens)
}

func TestParseCache_NilLexesAfresh(t *testing.T) {
	var c *ParseCache
	src := padded("var x = 1;")

	a, err := c.tokenize(nil, src)
	require.NoError(t, err)
	b, err := c.tokenize(nil, src)
	require.NoError(t, err)

	assert.Equal(t, a, b)
	assert.NotSame(t, &a[0], &b[0])
}

// TestParseCache_ConcurrentSessions is meant for -race. The tight bound holds any one
// entry but never two, so sessions evict each other's entries while they read.
func TestParseCache_ConcurrentSessions(t *testing.T) {
	ctx := context.Background()
	srcs := []string{
		padded("var a = 1;"),
		padded(`namespace conc\b;` + "\nvar b = 2;"),
		padded(`fun c() > int { return 3; }`),
		padded(`var d = "{1 + 2}";`),
	}
	largest := 0
	for _, src := range srcs {
		largest = max(largest, entrySize(t, src))
	}
	for name, c := range map[string]*ParseCache{
		"roomy": NewParseCache(1 << 20),
		"tight": NewParseCache(largest * 3 / 2),
	} {
		t.Run(name, func(t *testing.T) {
			var wg sync.WaitGroup
			for range 16 {
				wg.Go(func() {
					for _, src := range srcs {
						s := NewSession(ctx, WithEmbedded(), WithParseCache(c))
						if err := s.Exec(ctx, src); err != nil {
							t.Error(err)
						}
					}
				})
			}
			wg.Wait()
			c.mu.RLock()
			defer c.mu.RUnlock()
			assert.LessOrEqual(t, c.bytes, c.maxBytes)
		})
	}
}

// TestSession_DeclaredNamespace checks the namespace a file declares, which upstream
// Buzz requires to be the first statement. Comments, doc comments and blank lines are
// not statements, and the lexer emits no token for them.
func TestSession_DeclaredNamespace(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want []string
	}{
		{"first statement", "namespace a\\b;\nvar x = 1;", []string{"a", "b"}},
		{"after a line comment", "// header\n// more header\nnamespace a\\b;\nvar x = 1;", []string{"a", "b"}},
		{"after a doc comment", "/// module doc\nnamespace a\\b;\nvar x = 1;", []string{"a", "b"}},
		{"after a block comment", "/* license\n   text */\nnamespace a;\nvar x = 1;", []string{"a"}},
		{"after blank lines", "\n\n\nnamespace a;\nvar x = 1;", []string{"a"}},
		{"after an empty statement", ";\nnamespace a;\nvar x = 1;", []string{"a"}},
		{"after a standalone export", "export f;\nnamespace a;\nfun f() > void {}", []string{"a"}},
		{"with a parse error later in the file", "namespace a;\nvar = ;", []string{"a"}},
		{"after another statement", "import \"std\";\nnamespace a;", nil},
		{"none", "var x = 1;", nil},
		{"malformed", "namespace ;", nil},
		{"empty", "", nil},
	}
	ctx := context.Background()
	for _, tc := range cases {
		for _, src := range []string{tc.src, padded(tc.src)} {
			for mode, opts := range map[string][]Option{
				"strict":          nil,
				"embedded":        {WithEmbedded()},
				"strict cached":   {WithParseCache(NewParseCache(1 << 20))},
				"embedded cached": {WithEmbedded(), WithParseCache(NewParseCache(1 << 20))},
			} {
				t.Run(fmt.Sprintf("%s/%s", tc.name, mode), func(t *testing.T) {
					s := NewSession(ctx, opts...)
					assert.Equal(t, tc.want, s.declaredNamespace(src), "source %q", src)
				})
			}
		}
	}
}

// TestSession_DeclaredNamespace_AfterACommentBindsTheImport runs the case end to end:
// an imported module whose namespace follows a license header is reachable under it.
func TestSession_DeclaredNamespace_AfterACommentBindsTheImport(t *testing.T) {
	ctx := context.Background()
	s := NewSession(ctx, WithEmbedded(), WithParseCache(NewParseCache(1<<20)))
	s.SetModuleDecls("lib/util", padded("// SPDX-License-Identifier: MIT\n/// util helpers\nnamespace lib\\util;\nexport fun one() > int { return 1; }"))

	require.NoError(t, s.Exec(ctx, "import \"lib/util\";\nvar got = lib\\util\\one();"))
	assert.Equal(t, int64(1), s.GetGlobal("got").AsInt())
}

// TestInspectKitchenSink drives ast.Inspect over a REAL parse of a program using
// most statement and expression forms, then asserts the node census: which
// kinds were visited and that traversal reached inside each construct. The
// hand-built trees in ast/walk_test.go verify the visitor mechanics; this pins
// the traversal switch against what the parser actually produces, so a node
// kind whose children Inspect forgets to descend into shows up as a missing
// census entry rather than as a silently shallower walk.
func TestInspectKitchenSink(t *testing.T) {
	src := `
fun helper(n: int) > int {
	if (n > 1) { return n * 2; } else { return 0 - n; }
}

object Point {
	x: int,
	y: int,
	fun sum(this: Point) > int { return this.x + this.y; }
}

enum Color { red, green }

fun main() > void {
	var total = 0;
	final list = [1, 2, 3];
	final m = {"k": 1};
	while (total < 10) { total = total + 1; }
	do { total = total - 1; } until (total < 5)
	foreach (x in 1..3) { total = total + x; }
	foreach (item in list) { total = total + item; }
	final p = Point{ x = 1, y = 2 };
	total = total + p.sum() + m["k"] + list[0];
	final anon = fun (a: int) > int { return a + 1; };
	total = anon(total);
	final interp = "total is {total}";
	final cond = total > 0 and total < 1000 or false;
	if (cond) { total = helper(total); }
	if (!cond) { total = 0; }
	helper(total);
	final safe = helper(1) catch 0;
	try {
		throw "boom";
	} catch (e: str) {
		total = total + 1;
	}
}
`
	prog, err := ParseEmbedded(src)
	require.NoError(t, err, "parse")

	census := map[string]int{}
	for _, decl := range prog.Stmts {
		ast.Inspect(decl, func(n ast.Node) bool {
			census[fmt.Sprintf("%T", n)]++
			return true
		})
	}

	// Every construct the source spells must have been VISITED, and the counts
	// for the unambiguous ones must be exact: an off-by-one there means Inspect
	// double-visited or skipped a nesting level.
	wantExact := map[string]int{
		"*ast.FunDecl":     3, // helper, main, and Point.sum
		"*ast.ObjectDecl":  1,
		"*ast.WhileStmt":   1,
		"*ast.DoStmt":      1,
		"*ast.ForEachStmt": 2,
		"*ast.TryStmt":     1,
		"*ast.ThrowStmt":   1,
		"*ast.FunExpr":     1, // the anonymous fun
		"*ast.RangeExpr":   1, // 1..3
		"*ast.InterpExpr":  1, // "total is {total}"
		"*ast.ObjectLit":   1, // Point{...}
		"*ast.MapExpr":     1,
	}
	for kind, want := range wantExact {
		require.Equalf(t, want, census[kind], "census[%s]", kind)
	}

	// Present with parser-dependent counts: assert reached, not how many times.
	wantPresent := []string{
		"*ast.IfStmt", "*ast.ReturnStmt", "*ast.DeclStmt", "*ast.AssignStmt",
		"*ast.ExprStmt", "*ast.BlockStmt", "*ast.BinaryExpr", "*ast.UnaryExpr",
		"*ast.CallExpr", "*ast.MemberExpr", "*ast.IndexExpr", "*ast.ListExpr",
		"*ast.CatchExpr",
	}
	for _, kind := range wantPresent {
		require.Containsf(t, census, kind, "Inspect never visited a %s; either the "+
			"source no longer produces one or the traversal does not descend to it", kind)
	}

	// The early-stop contract on a real tree: stopping at every FunDecl must
	// suppress everything nested inside function bodies.
	stopped := map[string]int{}
	for _, decl := range prog.Stmts {
		ast.Inspect(decl, func(n ast.Node) bool {
			stopped[fmt.Sprintf("%T", n)]++
			_, isFun := n.(*ast.FunDecl)
			return !isFun
		})
	}
	require.Zero(t, stopped["*ast.WhileStmt"], "returning false at FunDecl must prune its body")
	require.Equal(t, 3, stopped["*ast.FunDecl"], "the pruned nodes themselves are still visited")
}

// BenchmarkParse measures lexer + parser throughput on a realistic magusfile.
func BenchmarkParse(b *testing.B) {
	src := `
import "host";
fun helper(x: int) > int {
    return x * x + 1;
}
object Config {
    name: str = "default",
    count: int = 0,
    fun describe() > str {
        return "Config({this.name}, {this.count})";
    }
}
enum Status { Ok, Err, Unknown }
host\project.register(".");
export fun build(_args: [str]) > void {}
export fun test(_args: [str]) > void {}
`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseEmbedded(src); err != nil {
			b.Fatal(err)
		}
	}
}

// benchModule is a spell-shaped module: doc comment blocks, a detached license
// header, interpolated strings and nested calls, repeated to the size of the
// larger spells magus ships.
func benchModule(repeat int) string {
	const unit = `
// Package-level settings for the build.
// They are read once per session and never mutated,
// so every target sees the same values.
object Settings{n} {
    name: str = "default",
    count: int = 0,

    // describe renders a one-line summary.
    fun describe() > str {
        return "Settings({this.name}, {this.count}) at {host\env\get("HOME")}";
    }
}

// Section: helpers.

/* squared returns x*x+1; it exists for the benchmark only. */
fun squared{n}(x: int) > int {
    return x * x + 1; // trailing comment is not a doc
}

export fun build{n}(args: [str]) > void {
    final res = proc\run(["go", "build", "-o", "bin/{args[0]}", "./..."], cwd: ".", env: {"CGO_ENABLED": "0"});
    if (res.code != 0) {
        throw "build failed: {res.stderr} ({res.code})";
    }
}
`
	var sb strings.Builder
	sb.WriteString("// Copyright header, detached by the blank line below.\n\nimport \"host\";\n")
	for i := range repeat {
		sb.WriteString(strings.ReplaceAll(unit, "{n}", strconv.Itoa(i)))
	}
	return sb.String()
}

// BenchmarkTokenize measures the lexer alone on a module the size of a large spell.
func BenchmarkTokenize(b *testing.B) {
	src := benchModule(30)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := token.Tokenize(src); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkParseCacheMiss measures a first parse through a ParseCache: the lex,
// the copy the cache retains, and the parse, as every module costs once per process.
func BenchmarkParseCacheMiss(b *testing.B) {
	src := benchModule(30)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := NewParseCache(64 << 20).ParseEmbedded(src); err != nil {
			b.Fatal(err)
		}
	}
}

// quoteScanner adds a test-only form, q"..."q, whose content may hold `"` and `}`.
func quoteScanner(t testing.TB) *token.Scanner {
	t.Helper()
	sc, err := token.NewScanner(token.LiteralScanner{
		Name:   "quote",
		Prefix: 'q',
		Scan: func(src string) (string, int, error) {
			if !strings.HasPrefix(src, `q"`) {
				return "", 0, nil
			}
			end := strings.Index(src[2:], `"q`)
			if end < 0 {
				return "", 0, errors.New("unterminated quote literal")
			}
			return src[2 : 2+end], end + 4, nil
		},
	})
	require.NoError(t, err)
	return sc
}

// BenchmarkTokenizeWithScanner is BenchmarkTokenize with a literal registered
// that the module never uses, so it measures the hook's cost alone.
func BenchmarkTokenizeWithScanner(b *testing.B) {
	sc := quoteScanner(b)
	src := benchModule(30)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := sc.Tokenize(src); err != nil {
			b.Fatal(err)
		}
	}
}

type parserScannerSuite struct {
	suite.Suite
	quote *token.Scanner
}

func TestParserScannerSuite(t *testing.T) { suite.Run(t, new(parserScannerSuite)) }

func (s *parserScannerSuite) SetupTest() { s.quote = quoteScanner(s.T()) }

func (s *parserScannerSuite) stringValue(prog *ast.Program) string {
	s.Require().Len(prog.Stmts, 1)
	decl, ok := prog.Stmts[0].(*ast.DeclStmt)
	s.Require().True(ok, "%T", prog.Stmts[0])
	lit, ok := decl.Value.(*ast.StringLit)
	s.Require().True(ok, "%T", decl.Value)
	return lit.Val
}

func (s *parserScannerSuite) TestRawStringAfterABoundNameIsRefused() {
	src := "final r = 1;\nfinal a = r\"x\";"
	_, err := ParseEmbedded(src)
	s.EqualError(err, "buzz: line 2:12: expected ';' after statement, got string literal")
	_, err = Parse(src)
	s.EqualError(err, "buzz: line 2:12: expected ';' after statement, got string literal")
	_, err = ParseEmbedded("final r = 1;\nr\"x\";")
	s.EqualError(err, "buzz: line 2:2: expected ';' after statement, got string literal")
}

func (s *parserScannerSuite) TestRawStringInACallIsRefused() {
	_, err := ParseEmbedded(`f(r"x");`)
	s.EqualError(err, "buzz: line 1:4: expected ')', got string literal")
}

func (s *parserScannerSuite) TestAStringOnTheNextLineStillEndsTheStatement() {
	_, err := ParseEmbedded("final a = 1\n\"x\";")
	s.NoError(err)
}

func (s *parserScannerSuite) TestParserLexesWithItsScanner() {
	src := `final a = q"x"q;`
	prog, err := Parser{Scanner: s.quote}.ParseEmbedded(src)
	s.Require().NoError(err)
	s.Equal("x", s.stringValue(prog))

	_, err = Parser{}.ParseEmbedded(src)
	s.EqualError(err, "buzz: line 1:12: expected ';' after statement, got string literal")
}

func (s *parserScannerSuite) TestInterpolationHoleLexesWithTheScanner() {
	prog, err := Parser{Scanner: s.quote}.ParseEmbedded(`final a = "<{q"}"q}>";`)
	s.Require().NoError(err)
	decl, ok := prog.Stmts[0].(*ast.DeclStmt)
	s.Require().True(ok)
	interp, ok := decl.Value.(*ast.InterpExpr)
	s.Require().True(ok, "%T", decl.Value)
	s.Require().Len(interp.Parts, 3)
	lit, ok := interp.Parts[1].Expr.(*ast.StringLit)
	s.Require().True(ok, "%T", interp.Parts[1].Expr)
	s.Equal("}", lit.Val)
}

func (s *parserScannerSuite) TestParseCacheKeepsAnEntryPerScanner() {
	c := NewParseCache(1 << 20)
	src := padded(`final a = q"x"q;`)
	host := Parser{Scanner: s.quote, Cache: c}
	plain := Parser{Cache: c}

	prog, err := host.ParseEmbedded(src)
	s.Require().NoError(err)
	s.Equal("x", s.stringValue(prog))
	_, err = plain.ParseEmbedded(src)
	s.Error(err, "a plain parse must not read the host's tokens")
	prog, err = host.ParseEmbedded(src)
	s.Require().NoError(err)
	s.Equal("x", s.stringValue(prog))

	s.ElementsMatch([]parseKey{{src: src}, {scanner: s.quote, src: src}}, slices.Collect(maps.Keys(c.tokens)))
}

// parseDepthCap is the ruled nesting cap. A construct built to it must parse,
// check and compile; one level more, Parse must refuse.
const parseDepthCap = 1024

type parseDepthSuite struct{ suite.Suite }

func TestParseDepthSuite(t *testing.T) { suite.Run(t, new(parseDepthSuite)) }

func (s *parseDepthSuite) pin(build func(depth int) string, construct string) {
	src := build(parseDepthCap)
	_, err := Parse(src)
	s.Require().NoError(err, "at the cap")
	_, err = NewSession(context.Background()).Compile(src)
	s.Require().NoError(err, "at the cap")

	s.refused(build(parseDepthCap+1), construct)
}

func (s *parseDepthSuite) refused(src, construct string) {
	_, err := Parse(src)
	s.Require().Error(err)
	s.Contains(err.Error(), fmt.Sprintf("expression nested too deeply (limit %d): %s", parseDepthCap, construct))
}

func (s *parseDepthSuite) TestFailingHoleErrorIsBounded() {
	for _, depth := range []int{token.MaxInterpDepth, 64} {
		src := declared(strings.Repeat(`"{`, depth) + "1 +" + strings.Repeat(`}"`, depth))
		_, err := Parse(src)
		s.Require().Error(err)
		s.Less(len(err.Error()), 4096, "depth %d", depth)
	}
}

func (s *parseDepthSuite) TestFailingHoleWrapsOnce() {
	depth := token.MaxInterpDepth
	_, err := Parse(declared(strings.Repeat(`"{`, depth) + "1 +" + strings.Repeat(`}"`, depth)))
	s.Require().Error(err)
	s.Equal(1, strings.Count(err.Error(), "bad interpolation"))
}

func (s *parseDepthSuite) TestBacktickBraceRunStaysLiteral() {
	prog, err := Parse("final _x = `a {b c} d`;")
	s.Require().NoError(err)
	decl, ok := prog.Stmts[0].(*ast.DeclStmt)
	s.Require().True(ok)
	interp, ok := decl.Value.(*ast.InterpExpr)
	s.Require().True(ok, "%T", decl.Value)
	var text strings.Builder
	for _, part := range interp.Parts {
		text.WriteString(part.Lit)
	}
	s.Equal("a {b c} d", text.String())
}

func (s *parseDepthSuite) interpolated(decls, str string) string {
	sess := newSession(context.Background())
	s.Require().NoError(sess.Exec(context.Background(), decls+"\nfinal text = "+str+";"))
	return sess.GetGlobal("text").AsString()
}

func (s *parseDepthSuite) TestHoleOpeningWithAnIf() {
	str := `"a {if (n == 0) "zero" else "some"} b"`
	s.Equal("a zero b", s.interpolated("final n = 0;", str))
	s.Equal("a some b", s.interpolated("final n = 2;", str))
}

func (s *parseDepthSuite) TestHoleOpeningWithAnElseIfChain() {
	str := `"{if (n == 0) "zero" else if (n == 1) "one" else "many"}"`
	s.Equal("one", s.interpolated("final n = 1;", str))
	s.Equal("many", s.interpolated("final n = 2;", str))
}

func (s *parseDepthSuite) TestHoleOpeningWithABindingIf() {
	str := `"a {if (n -> v) v + 1 else 0} b"`
	s.Equal("a 3 b", s.interpolated("final n: int? = 2;", str))
	s.Equal("a 0 b", s.interpolated("final n: int? = null;", str))
	cast := `"a {if (n as v: int) v + 1 else 0} b"`
	s.Equal("a 3 b", s.interpolated("final n: any = 2;", cast))
	s.Equal("a 0 b", s.interpolated(`final n: any = "two";`, cast))
}

func (s *parseDepthSuite) TestInlineIfBindingNeedsAName() {
	_, err := Parse(declared(`if (x -> 1) 1 else 0`))
	s.ErrorContains(err, "expected identifier")
	_, err = Parse(declared(`if (x as [int]: int) 1 else 0`))
	s.ErrorContains(err, "expected an identifier before ':'")
}

func (s *parseDepthSuite) TestHoleOpeningWithAMatch() {
	str := `"{match (n) { 1 -> "one", else -> "many" }}"`
	s.Equal("one", s.interpolated("final n = 1;", str))
	s.Equal("many", s.interpolated("final n = 2;", str))
}

func (s *parseDepthSuite) TestBacktickHoleOpeningWithAnIf() {
	s.Equal("a zero b", s.interpolated("final n = 0;", "`a {if (n == 0) \"zero\" else \"some\"} b`"))
	s.Equal("a {if (n == 0) { b }} c", s.interpolated("final n = 0;", "`a {if (n == 0) { b }} c`"))
}

func (s *parseDepthSuite) TestHoleHoldsOneExpression() {
	_, err := Parse(declared(`"{1 2}"`))
	s.ErrorContains(err, "expected '}' after interpolated expression, got integer literal")
	_, err = Parse(declared(`"{1; 2}"`))
	s.ErrorContains(err, "expected '}' after interpolated expression, got ';'")
	_, err = Parse(declared(`"{if (true) 1 else 2 3}"`))
	s.ErrorContains(err, "expected '}' after interpolated expression, got integer literal")
	_, err = Parse(declared(`"{final x = 1}"`))
	s.ErrorContains(err, "bad interpolation")
}

func (s *parseDepthSuite) TestHoleRefusesABlockExpression() {
	const refusal = "block expressions are not allowed inside string interpolation"
	_, err := Parse(declared(`"{from { out 1; }}"`))
	s.ErrorContains(err, refusal)
	_, err = Parse(declared(`"{1 + from { out 1; }}"`))
	s.ErrorContains(err, refusal)
	_, err = Parse(declared("`{from { out 1; }}`"))
	s.ErrorContains(err, refusal, "a backtick string must not print the block as text")
	_, err = Parse(declared(`from { out "{1}"; }`))
	s.NoError(err)
}

func nested(open, leaf, closing string, depth int) string {
	return strings.Repeat(open, depth) + leaf + strings.Repeat(closing, depth)
}

func declared(expr string) string { return "final _x = " + expr + ";" }

// inMain puts body in a function, whose own block is depth 1.
func inMain(body string) string { return "fun main() > void {" + body + "}" }

func deepParens(d int) string { return declared(nested("(", "1", ")", d)) }

func (s *parseDepthSuite) TestParens() {
	s.pin(deepParens, "parenthesized expression")
}

func deepList(d int) string { return declared(nested("[", "1", "]", d)) }

func (s *parseDepthSuite) TestList() {
	s.pin(deepList, "list literal")
}

func deepMap(d int) string { return declared(nested("{1: ", "1", "}", d)) }

func (s *parseDepthSuite) TestMap() {
	s.pin(deepMap, "map literal")
}

func deepAnonymousObject(d int) string { return declared(nested(".{a = ", "1", "}", d)) }

func (s *parseDepthSuite) TestAnonymousObject() {
	s.pin(deepAnonymousObject, "anonymous object")
}

func deepObjectLiteral(d int) string {
	return "object Box { v: Box? }\n" + declared(nested("Box{v = ", "null", "}", d))
}

func (s *parseDepthSuite) TestObjectLiteral() {
	s.pin(deepObjectLiteral, "object literal")
}

func deepUnaryMinus(d int) string { return declared(strings.Repeat("- ", d) + "1") }

func (s *parseDepthSuite) TestUnaryMinus() {
	s.pin(deepUnaryMinus, "unary operator")
}

func deepUnaryNot(d int) string { return declared(strings.Repeat("! ", d) + "true") }

func (s *parseDepthSuite) TestUnaryNot() {
	s.pin(deepUnaryNot, "unary operator")
}

func deepIfExpression(d int) string { return declared(strings.Repeat("if (true) 1 else ", d) + "1") }

func (s *parseDepthSuite) TestIfExpression() {
	s.pin(deepIfExpression, "if expression")
}

func deepMatch(d int) string { return declared(nested("match (1) { else -> ", "1", " }", d)) }

func (s *parseDepthSuite) TestMatch() {
	s.pin(deepMatch, "match")
}

func deepFunctionExpression(d int) string { return declared(strings.Repeat("fun () => ", d) + "1") }

func (s *parseDepthSuite) TestFunctionExpression() {
	s.pin(deepFunctionExpression, "function")
}

func deepBlock(d int) string { return inMain(nested("{", "", "}", d-1)) }

func (s *parseDepthSuite) TestBlock() {
	s.pin(deepBlock, "block")
}

// An if statement and its block are two levels, so an odd remainder is padded
// with one bare block.
func deepIfStatement(d int) string {
	ifs, pad := (d-1)/2, (d-1)%2
	return inMain(nested("if (true) {", nested("{", "", "}", pad), "}", ifs))
}

func (s *parseDepthSuite) TestIfStatement() {
	s.pin(deepIfStatement, "block")
}

func deepListType(d int) string { return "fun f(_x: " + nested("[", "int", "]", d) + ") > void {}" }

func (s *parseDepthSuite) TestListType() {
	s.pin(deepListType, "list type")
}

func deepMapType(d int) string { return "fun f(_x: " + nested("{str: ", "int", "}", d) + ") > void {}" }

func (s *parseDepthSuite) TestMapType() {
	s.pin(deepMapType, "map type")
}

func deepFunctionType(d int) string {
	return "fun f(_x: " + strings.Repeat("fun () > ", d) + "int) > void {}"
}

func (s *parseDepthSuite) TestFunctionType() {
	s.pin(deepFunctionType, "function type")
}

// A generic argument list is consumed token by token, not through skipType.
func (s *parseDepthSuite) TestTypeArgumentList() {
	s.refused(declared("f::<"+nested("[", "int", "]", parseDepthCap)+">()"), "type argument")
}

func deepOperatorChain(d int) string { return declared("1" + strings.Repeat(" + 1", d)) }

func (s *parseDepthSuite) TestOperatorChain() {
	s.pin(deepOperatorChain, "operator chain")
}

// Kind zero mutates the source itself. Other kinds mutate depth without
// having to preserve thousands of matching delimiters.
func FuzzFrontEnd(f *testing.F) {
	builders := []func(int) string{
		deepParens, deepList, deepMap, deepAnonymousObject, deepObjectLiteral,
		deepUnaryMinus, deepUnaryNot, deepIfExpression, deepMatch, deepFunctionExpression,
		deepBlock, deepIfStatement, deepListType, deepMapType, deepFunctionType, deepOperatorChain,
		func(d int) string { return inMain("final a: any = 1; " + declared(chain("a", "-", "a", d))) },
	}
	interp := func(leaf string) func(int) string {
		return func(d int) string { return declared(nested(`"{`, leaf, `}"`, d)) }
	}
	firstHole := len(builders)
	builders = append(builders, interp("1"), interp("1 +"))
	for i, build := range builders {
		limit := parseDepthCap
		if i >= firstHole {
			limit = token.MaxInterpDepth
		}
		for _, d := range []int{limit, limit + 1} {
			f.Add(uint8(0), uint16(0), build(d))
			f.Add(uint8(i+1), uint16(d), "")
		}
	}
	f.Fuzz(func(t *testing.T, kind uint8, depth uint16, src string) {
		if k := int(kind) % (len(builders) + 1); k != 0 {
			src = builders[k-1](max(1, int(depth)))
		}
		// Cost is bounded by work counted, never by a deadline, which a loaded
		// runner misses. A hang is left to go test's -timeout and the fuzz
		// worker's per-input timer.
		prog, err := Parse(src)
		if err != nil {
			return
		}
		nodes := 0
		for _, stmt := range prog.Stmts {
			ast.Inspect(stmt, func(ast.Node) bool {
				nodes++
				return true
			})
		}
		if nodes > 4*len(src) {
			t.Fatalf("%d nodes for %d source bytes", nodes, len(src))
		}
		c := &checker{
			types:    map[string]types.Type{},
			required: map[*types.ObjectType][]string{},
			base:     (*checkPrelude)(nil).sync(nil, nil),
		}
		errs, _ := c.checkProgram(prog, nil, nil)
		if c.inferCalls > 4*nodes {
			t.Fatalf("%d infer calls for %d nodes", c.inferCalls, nodes)
		}
		if len(errs) == 0 {
			_, _ = CompileWith(prog, CompileOptions{})
		}
	})
}

// The interpolation hole is parsed by its own parser, which starts at the depth
// of the string around it.
func (s *parseDepthSuite) TestInterpolationHoldingParens() {
	s.pin(func(d int) string {
		outer := d / 2
		return declared(nested("(", `"{`+nested("(", "1", ")", d-outer)+`}"`, ")", outer))
	}, "parenthesized expression")
}

// No hole reaches the cap alone; their parens together pass it.
func (s *parseDepthSuite) TestNestedInterpolationCountsAcrossHoles() {
	hole := func(inner string) string { return `"{` + nested("(", inner, ")", 342) + `}"` }
	s.refused(declared(hole(hole(hole("1")))), "parenthesized expression")
}
