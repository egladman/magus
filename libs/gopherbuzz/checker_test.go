package buzz

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/diagnostics"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/types"
	vmpackage "github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func checkSource(src string) []typeError {
	prog, err := ParseEmbedded(src)
	if err != nil {
		return []typeError{{Line: 0, Col: 0, Msg: err.Error()}}
	}
	errs, _ := checkWithGlobals(prog, nil, nil, nil, nil, nil, nil, true)
	return errs
}

// checkOK asserts that Check reports no errors for src.
func checkOK(t *testing.T, src string) {
	t.Helper()
	errs := checkSource(src)
	assert.Emptyf(t, errs, "expected no errors, got:\n%s", fmtErrors(errs))
}

// checkError asserts that Check reports at least one error containing substr.
func checkError(t *testing.T, src, substr string) {
	t.Helper()
	errs := checkSource(src)
	if !assert.NotEmptyf(t, errs, "expected error containing %q, got none", substr) {
		return
	}
	for _, e := range errs {
		if strings.Contains(e.Msg, substr) {
			return
		}
	}
	t.Errorf("expected error containing %q, got:\n%s", substr, fmtErrors(errs))
}

func fmtErrors(errs []typeError) string {
	var sb strings.Builder
	for _, e := range errs {
		sb.WriteString(e.Error())
		sb.WriteByte('\n')
	}
	return sb.String()
}

func TestCheck_ValidProgram(t *testing.T) {
	checkOK(t, `
final x = 42;
final y = "hello";
final z = true;
final w = null;
`)
}

func TestCheck_UndefinedVar(t *testing.T) {
	checkError(t, `final x = undeclared;`, "undefined: undeclared")
}

func TestCheck_ConstReassign(t *testing.T) {
	checkError(t, `
final x = 1;
x = 2;
`, "cannot assign to final")
}

func TestCheck_VarReassign(t *testing.T) {
	checkOK(t, `
var x = 1;
x = 2;
`)
}

func TestCheck_TypeAnnotMismatch(t *testing.T) {
	checkError(t, `final x: int = "hello";`, "cannot assign str to int")
}

func TestCheck_TypeAnnotOK(t *testing.T) {
	checkOK(t, `final x: int = 42;`)
	checkOK(t, `final x: str = "hello";`)
	checkOK(t, `final x: bool = true;`)
}

// TestCheck_MapReturnType covers map-type return annotations, which require the
// parser to treat a '{' after the '>' arrow as a map type rather than the body.
func TestCheck_MapReturnType(t *testing.T) {
	checkOK(t, `fun f() > {str: int} { return {"a": 1}; }`)
	// A map of functions — github's mgs_listTargets shape.
	checkOK(t, `
fun op(p: {str: str}) > bool { return true; }
fun list() > {str: fun({str: str}) bool} { return {"op": op}; }
`)
	// Arrowless '{' is still the body (void return), not a map type.
	checkOK(t, `fun g() { final _x = 1; }`)
}

func TestCheck_FunctionArity(t *testing.T) {
	checkError(t, `
fun add(a: int, b: int) > int { return a + b; }
final r = add(1);
`, "wrong argument count: got 1, want 2")
}

func TestCheck_FunctionArityOK(t *testing.T) {
	checkOK(t, `
fun add(a: int, b: int) > int { return a + b; }
final r = add(1, 2);
`)
}

func TestCheck_ReturnTypeMismatch(t *testing.T) {
	checkError(t, `
fun greet() > int {
    return "hello";
}
`, "return type mismatch")
}

func TestCheck_ReturnTypeOK(t *testing.T) {
	checkOK(t, `
fun greet() > str {
    return "hello";
}
`)
}

// Empty typed-list literal `[<T>]` must infer `[T]`, not `[any]`, so a list
// accumulated with `+` and returned keeps its element type. Mirrors upstream
// Buzz.
func TestCheck_TypedEmptyListReturn(t *testing.T) {
	checkOK(t, `
fun build() > [str] {
    var res = [<str>];
    res = res + ["a"];
    return res;
}
`)
}

func TestCheck_TypedEmptyListElemMismatch(t *testing.T) {
	checkError(t, `
fun build() > [str] {
    var res = [<int>];
    return res;
}
`, "return type mismatch")
}

func TestCheck_ArithmeticTypes(t *testing.T) {
	checkOK(t, `final r = 1 + 2;`)
	checkOK(t, `final r = 1.5 + 2;`)
	checkOK(t, `final r = "a" + "b";`)
}

func TestCheck_ArithmeticInvalidType(t *testing.T) {
	checkError(t, `final r = true + 1;`, "invalid type bool in arithmetic")
}

func TestCheck_IfCondition(t *testing.T) {
	checkOK(t, `if (true) { }`)
	checkOK(t, `if (1 < 2) { }`)
}

func TestCheck_IfConditionInvalid(t *testing.T) {
	checkError(t, `if (42) { }`, "if condition must be bool")
}

func TestCheck_WhileConditionInvalid(t *testing.T) {
	checkError(t, `while ("yes") { }`, "while condition must be bool")
}

// TestCheck_UnhandledRaise covers BZZ1006's propagate-or-catch rule: a call to
// a !> function must be either propagated (the caller also declares !>) or
// caught (try/catch, or the inline `catch` form). Each shape below is checked
// both as an error and as its fixed-up, passing counterpart, so the test also
// pins that the fix actually works rather than just that the bare case fails.
func TestCheck_UnhandledRaise(t *testing.T) {
	checkError(t, `
fun risky() > int !> str { return 1; }
fun caller() > int {
    return risky();
}
`, "call may raise but is neither declared with !> nor caught")

	checkOK(t, `
fun risky() > int !> str { return 1; }
fun caller() > int !> str {
    return risky();
}
`)

	checkOK(t, `
fun risky() > int !> str { return 1; }
fun caller() > int {
    try {
        return risky();
    } catch (e: str) {
        return 0;
    }
}
`)

	checkOK(t, `
fun risky() > int !> str { return 1; }
fun caller() > int {
    return risky() catch 0;
}
`)

	// A call inside a catch clause's OWN body is not shielded by the try it sits
	// beside; it needs its own handling.
	checkError(t, `
fun risky() > int !> str { return 1; }
fun caller() > int {
    try {
        return 1;
    } catch (e: str) {
        return risky();
    }
}
`, "call may raise but is neither declared with !> nor caught")

	// Top-level code has no enclosing function to propagate through, so it must
	// catch.
	checkError(t, `
fun risky() > int !> str { return 1; }
final x = risky();
`, "call may raise but is neither declared with !> nor caught")

	checkOK(t, `
fun risky() > int !> str { return 1; }
var x = 0;
try {
    x = risky();
} catch (e: str) {
    x = 0;
}
`)
}

// TestCheck_UnhandledRaise_ObjectMethod pins that an object METHOD threads
// raiseDeclared the same way a free function does: checkObjectDecl has its own
// inline body-checking loop (it does not call checkFunDecl), which is exactly
// the kind of second code path that silently misses a state save/restore.
func TestCheck_UnhandledRaise_ObjectMethod(t *testing.T) {
	checkError(t, `
fun risky() > int !> str { return 1; }
object Foo {
    fun bar() > int {
        return risky();
    }
}
`, "call may raise but is neither declared with !> nor caught")

	checkOK(t, `
fun risky() > int !> str { return 1; }
object Foo {
    fun bar() > int !> str {
        return risky();
    }
}
`)
}

func TestCheck_ObjectDecl(t *testing.T) {
	checkOK(t, `
object Point {
    x: int = 0,
    y: int = 0,
    fun sum() > int {
        return this.x + this.y;
    }
}
`)
}

func TestCheck_ObjectLitUnknownField(t *testing.T) {
	checkError(t, `
object Point {
    x: int = 0,
    y: int = 0,
}
final p = Point{ x = 1, z = 2 };
`, `has no field "z"`)
}

func TestCheck_ObjectLitOK(t *testing.T) {
	checkOK(t, `
object Point {
    x: int = 0,
    y: int = 0,
}
final p = Point{ x = 1, y = 2 };
`)
}

func TestCheck_ObjectMemberAccess(t *testing.T) {
	checkOK(t, `
object Point {
    x: int = 0,
    y: int = 0,
    fun sum() > int { return this.x + this.y; }
}
final p = Point{ x = 1, y = 2 };
final s = p.sum();
`)
}

func TestCheck_ObjectUnknownMember(t *testing.T) {
	checkError(t, `
object Point { x: int = 0 }
final p = Point{ x = 1 };
final z = p.z;
`, `has no field or method "z"`)
}

func TestCheck_EnumDecl(t *testing.T) {
	checkOK(t, `
enum Color { Red, Green, Blue }
final c = Color.Green;
`)
}

// A backed enum names the common values without closing the parameter: a plain value
// of the backing type passes where the enum is declared, and only a value of another
// type is refused. This is what lets a host declare `enum<str> TimeLayout` on a layout
// parameter that has no finite set of values.
func TestCheck_BackedEnumAcceptsItsBackingType(t *testing.T) {
	checkOK(t, `
enum<str> Layout { rfc3339 = "2006-01-02T15:04:05Z07:00" }
fun stamp(layout: Layout) > str { return layout.value; }
final _a = stamp(Layout.rfc3339);
final _b = stamp("02 Jan 06");
`)
	checkError(t, `
enum<str> Layout { rfc3339 = "2006-01-02T15:04:05Z07:00" }
fun stamp(layout: Layout) > str { return layout.value; }
final _c = stamp(42);
`, `cannot pass int as argument "layout" of type Layout`)
}

// A fiber wraps an ordinary call, so its arguments are checked against the callee's
// parameters the way a direct call's are.
func TestCheck_FiberArgumentsAreTyped(t *testing.T) {
	checkError(t, `
fun greet(name: str) > str { return name; }
final _f = &greet(1);
`, `cannot pass int as argument "name" of type str`)
}

// A call whose labels could not be resolved reports that one problem. Checking the
// arguments afterwards, against slots they were never matched to, would stack a
// spurious type error on top of the real one.
func TestCheck_UnresolvedArgumentsReportOnce(t *testing.T) {
	errs := checkSource(`
fun f(a: str, b: int) > void {}
f(b: 2);
`)
	require.NotEmpty(t, errs)
	for _, e := range errs {
		assert.NotContains(t, e.Msg, "cannot pass",
			"the argument type check must not run over slots the labels never matched:\n%s", fmtErrors(errs))
	}
}

func TestCheck_EnumUnknownCase(t *testing.T) {
	checkError(t, `
enum Color { Red, Green, Blue }
final c = Color.Yellow;
`, `has no case "Yellow"`)
}

// An anonymous literal checked against an `obj{ ... }` annotation resolves each
// field against the declared field type, as upstream's
// TypeChecker.populateAnonymousObject does for any object target, anonymous or
// named. Upstream Buzz 0.6.0-dev+049a7de runs every program here.
func TestCheck_AnonymousObjectTypeInfersEnumCase(t *testing.T) {
	const tier = "enum Tier { low, high }\n"
	for name, src := range map[string]string{
		"return":      `fun pick() > obj{ tier: Tier, name: str } { return .{ tier = .high, name = "x" }; }`,
		"declaration": `final b: obj{ tier: Tier } = .{ tier = .low };`,
		"discard":     `fun f() > void { _: obj{ tier: Tier } = .{ tier = .low }; }`,
		"nested":      `fun pick() > obj{ inner: obj{ tier: Tier }, tiers: [Tier] } { return .{ inner = .{ tier = .high }, tiers = [.low] }; }`,
		"optional":    `fun pick() > obj{ tier: Tier?, n: int } { return .{ n = 1, tier = .low }; }`,
		"lambda":      `final pick = fun () > obj{ tier: Tier } { return .{ tier = .high }; };`,
		"method":      `object Box { fun pick() > obj{ tier: Tier } { return .{ tier = .low }; } }`,
		"generic":     `fun wrap::<T>(data: T) > obj{ data: T } { return .{ data = data }; }`,
		"function":    `fun pick() > obj{ f: fun () > str, tier: Tier } { return .{ f = fun () > str => "x", tier = .low }; }`,
	} {
		t.Run(name, func(t *testing.T) { checkOK(t, tier+src) })
	}
}

// Upstream rejects an anonymous literal that does not fit its obj{} annotation:
// E66 "Return value: got type `.{ tier: str }`, expected `.{ tier: Tier }`" at a
// return, E4 "Wrong variable type" at a declaration. A missing field fails even
// when it is optional.
func TestCheck_AnonymousObjectTypeMismatch(t *testing.T) {
	const tier = "enum Tier { low, high }\n"
	for name, tc := range map[string]struct{ src, want string }{
		"str for an enum field": {`fun pick() > obj{ tier: Tier } { return .{ tier = "high" }; }`, "wrong property type: field tier"},
		"declared str":          {`final b: obj{ tier: Tier } = .{ tier = "low" };`, "wrong property type: field tier"},
		"extra field":           {`fun pick() > obj{ a: int } { return .{ a = 1, b = 2 }; }`, `has no field "b"`},
		"missing field":         {`fun pick() > obj{ a: int, b: int } { return .{ a = 1 }; }`, `missing field "b"`},
		"missing optional":      {`fun pick() > obj{ a: int, b: int? } { return .{ a = 1 }; }`, `missing field "b"`},
		"unknown case":          {`fun pick() > obj{ tier: Tier } { return .{ tier = .mid }; }`, `has no case "mid"`},
	} {
		t.Run(name, func(t *testing.T) { checkError(t, tier+tc.src, tc.want) })
	}
}

func TestCheck_InjectedGlobalMemberCall(t *testing.T) {
	// A host embedding gopherbuzz can inject a namespace global (the magusfile
	// pattern, where the magus host binds `magus`). Such a global is pre-registered
	// as types.Any via extraGlobals, so member calls on it type-check. checkSource
	// registers none, so exercise checkWithGlobals with a neutral injected name.
	prog, err := ParseEmbedded(`host.project.register(".");`)
	require.NoError(t, err, "parse")
	errs, _ := checkWithGlobals(prog, []string{"host"}, nil, nil, nil, nil, nil, true)
	assert.Emptyf(t, errs, "expected no errors, got:\n%s", fmtErrors(errs))
}

func TestCheck_ForEachList(t *testing.T) {
	checkOK(t, `
final items = [1, 2, 3];
var sum = 0;
foreach (x in items) {
    sum = sum + x;
}
`)
}

func TestCheck_ForEachMap(t *testing.T) {
	checkOK(t, `
final m = {"a": 1, "b": 2};
foreach (k, v in m) {
    final _combined = k + v;
}
`)
}

func TestCheck_ListLen(t *testing.T) {
	checkOK(t, `
final xs = [1, 2, 3];
final n = xs.len;
`)
}

func TestCheck_NullCoalesce(t *testing.T) {
	checkOK(t, `final x = null ?? "fallback";`)
}

func TestCheck_Closure(t *testing.T) {
	checkOK(t, `
fun makeAdder(n: int) > fun(int) > int {
    return fun(x: int) > int { return x + n; };
}
final add5 = makeAdder(5);
`)
}

func TestCheck_MutualRecursion(t *testing.T) {
	checkOK(t, `
fun even(n: int) > bool {
    if (n == 0) { return true; }
    return odd(n - 1);
}
fun odd(n: int) > bool {
    if (n == 0) { return false; }
    return even(n - 1);
}
`)
}

func TestCheck_ForLoop(t *testing.T) {
	checkOK(t, `
var total = 0;
for (var i = 0; i < 10; i = i + 1) {
    total = total + i;
}
`)
}

func TestCheck_Indexing(t *testing.T) {
	checkOK(t, `
final xs = [10, 20, 30];
final a = xs[0];
final m = {"k": "v"};
final b = m["k"];
`)
}

func TestCheck_ParseAnnotInt(t *testing.T) {
	assert.Equal(t, types.Int, types.ParseAnnot("int"), "ParseAnnot(int)")
}

func TestCheck_ParseAnnotList(t *testing.T) {
	lt, ok := types.ParseAnnot("[str]").(*types.ListType)
	require.True(t, ok, "ParseAnnot([str])")
	assert.Equal(t, types.Str, lt.Elem, "ParseAnnot([str])")
}

func TestCheck_ParseAnnotFun(t *testing.T) {
	ft, ok := types.ParseAnnot("fun(int)str").(*types.FuncType)
	require.Truef(t, ok, "ParseAnnot(fun(int)str): %T %v", ft, ft)
	require.Lenf(t, ft.Params, 1, "ParseAnnot(fun(int)str): %T %v", ft, ft)
	assert.Equalf(t, types.Int, ft.Params[0], "ParseAnnot(fun(int)str): %T %v", ft, ft)
	assert.Equalf(t, types.Str, ft.Ret, "ParseAnnot(fun(int)str): %T %v", ft, ft)
}

func TestCheck_ParseAnnotMap(t *testing.T) {
	mt, ok := types.ParseAnnot("{str:int}").(*types.MapType)
	require.Truef(t, ok, "ParseAnnot({str:int}): %T %v", mt, mt)
	assert.Equalf(t, types.Str, mt.Key, "ParseAnnot({str:int}): %T %v", mt, mt)
	assert.Equalf(t, types.Int, mt.Val, "ParseAnnot({str:int}): %T %v", mt, mt)
}

// TestCheckTypeSoundness verifies that OpCheckType makes typed local slots
// runtime-sound: an `any` value laundered into a typed slot is asserted at the
// bind point, so a mismatch is a clear error instead of silently corrupting a
// slot that later reads (and future type-specialized opcodes) trust. Slot-based
// locals live in function bodies (and non-shared top-level); the session
// top-level runs in SharedGlobals (Env) mode, so the assignment cases are wrapped
// in a fun to exercise the slot path the optimization targets.
func TestCheckTypeSoundness(t *testing.T) {
	ctx := context.Background()

	// A string laundered through `any` into an int slot used to evaluate to
	// "hello1" (the str's heap pointer reinterpreted as an int, then concatenated).
	// The reassignment must now assert the type and error instead.
	t.Run("laundered str into int errors", func(t *testing.T) {
		sess := newSession(ctx)
		err := sess.Exec(ctx, `fun f() > int { var i = 0; final a = "hello"; final b: any = a; i = b; return i + 1; }
final __r = f();`)
		require.Errorf(t, err, "expected a type error, got none (__r=%q)", sess.GetGlobal("__r").String())
		assert.Containsf(t, err.Error(), "expected int, got str", "error = %q, want it to mention expected int, got str", err.Error())
	})

	// The matching case still works: an `any` that actually holds an int passes
	// the assertion and the program runs normally.
	t.Run("matching any into int passes", func(t *testing.T) {
		sess := newSession(ctx)
		require.NoError(t, sess.Exec(ctx, `fun f() > int { var i = 0; final a = 41; final b: any = a; i = b; return i + 1; }
final __r = f();`))
		assert.Equal(t, int64(42), sess.GetGlobal("__r").AsInt(), "__r")
	})

	// An annotated declaration from an any source is checked at the decl in either
	// mode (the assertion is emitted before the bind, slot or Env), so this fires
	// at the session top level.
	t.Run("annotated decl from any is checked", func(t *testing.T) {
		sess := newSession(ctx)
		err := sess.Exec(ctx, `var a = "x"; var u: any = a; var n: int = u; final __r = n;`)
		require.Error(t, err, "expected 'expected int' error")
		assert.Contains(t, err.Error(), "expected int", "expected 'expected int' error")
	})
}

// TestCheckTypeNoFalsePositives verifies the inserted checks never fire for
// well-typed code — the common path stays untouched and correct.
func TestCheckTypeNoFalsePositives(t *testing.T) {
	ctx := context.Background()
	noFalsePositive := func(t *testing.T, src string, want int64) {
		t.Helper()
		sess := newSession(ctx)
		require.NoError(t, sess.Exec(ctx, src), "unexpected error")
		assert.Equal(t, want, sess.GetGlobal("__r").AsInt(), "__r")
	}

	t.Run("int loop", func(t *testing.T) {
		noFalsePositive(t, `var s = 0; var i = 0; while (i < 5) { s = s + i; i = i + 1; } final __r = s;`, 10)
	})
	t.Run("typed int decl", func(t *testing.T) {
		noFalsePositive(t, `var x: int = 7; final __r = x + 1;`, 8)
	})
	t.Run("int from typed fn", func(t *testing.T) {
		noFalsePositive(t, `fun id(n: int) > int { return n; } var x: int = id(5); final __r = x + 1;`, 6)
	})
	t.Run("reassign int", func(t *testing.T) {
		noFalsePositive(t, `var x = 1; x = 2; x = x + 3; final __r = x;`, 5)
	})
}

// TestCheck_RedundantImportAlias verifies BZZ1008: for an import path resolveImport
// binds as a single value regardless of aliasing (a "spells/" spell or a "buzz:"
// stdlib module), an alias equal to the path's last segment binds the same name the
// import would without it. collectTopLevel computes the default name from the path
// string alone, so this needs no file on disk (unlike the Session-based import
// tests below). checkSource runs embedded (see TestCheck_RedundantImportAliasIsMagusDialectOnly
// for the strict side of this rule).
func TestCheck_RedundantImportAlias(t *testing.T) {
	checkError(t, `import "spells/harness/codex" as codex;`, `import alias "codex" is redundant, drop `+"`as codex`")
	// The buzz: stdlib scheme is stripped before comparing, matching resolveImport.
	checkError(t, `import "buzz:std" as std;`, `import alias "std" is redundant`)
}

// TestCheck_RedundantImportAliasIsMagusDialectOnly verifies BZZ1008 fires only in
// embedded mode (the REPL, magus eval, magusfile loading), never under upstream-strict
// parsing: upstream's own suite writes `import "buzz:math" as math;` idiomatically
// (tests/behavior/math.buzz, os.buzz), and gopherbuzz must still accept it there, since
// "spells/", "project/" and "magus/spell/" are magus's own dialect and upstream never
// writes them at all. NewSession defaults to strict; TestUpstreamConformance never opts
// into WithEmbedded, which is what keeps the upstream suite green under this rule.
func TestCheck_RedundantImportAliasIsMagusDialectOnly(t *testing.T) {
	// A plain top-level import parses the same either way; only the checker's embedded
	// flag is under test here, so one parse feeds both checkWithGlobals calls below.
	const src = `import "buzz:std" as std;`
	prog, err := Parse(src)
	require.NoError(t, err)

	errs, _ := checkWithGlobals(prog, nil, nil, nil, nil, nil, nil, true)
	assert.NotEmptyf(t, errs, "embedded mode must flag the redundant alias")

	errs, _ = checkWithGlobals(prog, nil, nil, nil, nil, nil, nil, false)
	assert.Emptyf(t, errs, "strict mode must stay silent, got:\n%s", fmtErrors(errs))
}

// TestCheck_FileImportSameNameAliasIsNotRedundant verifies BZZ1008 stays silent for
// a plain FILE import (no "spells/", "project/", "magus/spell/" or "buzz:" prefix)
// even when the alias repeats the path's last segment. resolveImport's file-import
// branch reads imp.Alias for more than the bound name: an alias execs the file in
// an isolated sub-session, while no alias flat-merges its globals into this scope,
// so the alias is what requests isolation and is never redundant there, matching
// magusfile.buzz's own "badges"/"releases"/"drift" imports.
func TestCheck_FileImportSameNameAliasIsNotRedundant(t *testing.T) {
	checkOK(t, `import "badge" as badge;`)
	checkOK(t, `import "./hack/drift" as drift;`)
}

// TestCheck_ImportAliasRenameIsNotRedundant verifies a real rename (the alias
// differs from the path's last segment) is untouched.
func TestCheck_ImportAliasRenameIsNotRedundant(t *testing.T) {
	checkOK(t, `import "spells/harness/claude-code" as claude;`)
}

// TestCheck_FlatImportUnderscoreIsNotRedundant verifies `as _` (upstream's flat
// import) is never flagged: it requests a different binding shape, not a spelling
// of the default name.
func TestCheck_FlatImportUnderscoreIsNotRedundant(t *testing.T) {
	checkOK(t, `import "spells/harness/codex" as _;`)
}

// writeModule drops a .buzz file into dir for an import test.
func writeModule(t *testing.T, dir, name, src string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(src), 0644))
}

// TestImport_ExportedObjectType verifies a flat-imported module's exported
// object type resolves in the importer's annotations and literals — both the
// type-check (during Exec) and the runtime construction/field read.
func TestImport_ExportedObjectType(t *testing.T) {
	dir := t.TempDir()
	writeModule(t, dir, "lib.buzz", `export object Foo { n: int = 0 }`)

	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetIncludeDirs([]string{dir})

	src := `
import "lib";
fun make() > Foo { return Foo{ n = 7 }; }
export final result = make().n;
`
	require.NoError(t, sess.Exec(ctx, src), "exec with imported object type")
	v, ok := sess.Exports()["result"]
	require.True(t, ok, "result not exported")
	require.True(t, v.IsInt(), "result = %v, want 7", v.String())
	assert.Equal(t, int64(7), v.AsInt(), "result = %v, want 7", v.String())
}

// TestImport_ExportedEnumType verifies a flat-imported module's exported enum
// type resolves in the importer (annotation + case access).
func TestImport_ExportedEnumType(t *testing.T) {
	dir := t.TempDir()
	writeModule(t, dir, "palette.buzz", `export enum Color { Red, Green, Blue }`)

	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetIncludeDirs([]string{dir})

	src := `
import "palette";
fun pick() > Color { return Color.Green; }
final c = pick();
`
	require.NoError(t, sess.Exec(ctx, src), "exec with imported enum type")
}

// TestImport_CrossReferencingObjectTypes verifies imported object types that
// reference each other (a field typed as a sibling imported object) resolve.
func TestImport_CrossReferencingObjectTypes(t *testing.T) {
	dir := t.TempDir()
	writeModule(t, dir, "shapes.buzz", `
export object Inner { v: int = 0 }
export object Outer { inner: Inner = Inner{} }
`)

	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetIncludeDirs([]string{dir})

	src := `
import "shapes";
fun build() > Outer { return Outer{ inner = Inner{ v = 3 } }; }
export final got = build().inner.v;
`
	require.NoError(t, sess.Exec(ctx, src), "exec with cross-referencing imported types")
	v, ok := sess.Exports()["got"]
	require.True(t, ok, "got not exported")
	require.True(t, v.IsInt(), "got = %v, want 3", v.String())
	assert.Equal(t, int64(3), v.AsInt(), "got = %v, want 3", v.String())
}

// TestModuleDeclsExportTypes verifies host-supplied module declarations
// (embedded .buzz, no file on the include path) exposes its exported object/enum
// types to the importer — including object-typed and list field defaults, which
// the canonical magus/spell module relies on.
func TestModuleDeclsExportTypes(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetModuleDecls("magus/lib", `
export object Strategy { name: str = "" }
export object Charm { name: str = "", args: [str] = [], strategy: Strategy = Strategy{} }
export object Target { name: str = "", charms: [Charm] = [] }
`)

	src := `
import "magus/lib";
fun pick() > Target {
    return Target{ name = "build", charms = [Charm{ name = "fast" }] };
}
export final tname = pick().name;
`
	require.NoError(t, sess.Exec(ctx, src), "exec with module declarations")
	v, ok := sess.Exports()["tname"]
	require.True(t, ok, "tname not exported")
	require.True(t, v.IsString(), "tname = %v, want \"build\"", v.String())
	assert.Equal(t, "build", v.AsString(), "tname")
}

// TestModuleDeclsReachAnAliasedSubSession covers the case where the importer of
// module declarations is not the top-level chunk but a file imported
// under an alias, which runs in its own sub-session.
//
// The sub-session shares the parent's loadedPaths, so the parent's earlier
// `import "magus/lib"` makes the same import inside the aliased file a no-op:
// collectImportedModule never runs a second time, and the sub-session's checker
// therefore never learns Node or Proj.
//
// `p.nodes ?? []` is what makes that visible, and the reason this test asserts on
// it rather than a plain `p.nodes`: joining the declared `[Node]` with an untyped
// empty list literal needs the ELEMENT type resolvable. Unresolved, the join
// collapses to any, the foreach binding degrades with it, and the failure finally
// surfaces as "`any` is not field accessible" at the first field read: several
// lines below, and in a different file from, the import that was actually wrong.
func TestModuleDeclsReachAnAliasedSubSession(t *testing.T) {
	// page.buzz is flat-imported BY the aliased module, not by the top-level chunk:
	// that is the docs SSG's own shape (magusfile -> `import "render" as renderer` ->
	// `import "site/development" as _`), and the extra hop is what puts the annotated
	// file inside the sub-session.
	dir := writeTxtar(t, `
-- page.buzz --
import "magus/lib";
export fun catalog(p: Proj) > str {
    var s = "";
    foreach (n in p.nodes ?? []) { s = s + n.name; }
    return s;
}
-- render.buzz --
import "page" as _;
export fun run(p: Proj) > str { return catalog(p); }
`)

	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetIncludeDirs([]string{dir})
	sess.SetModuleDecls("magus/lib", `
export object Node { name: str = "" }
export object Proj { nodes: [Node] = [] }
`)

	// The parent imports the module declarations FIRST; that ordering is what armed the
	// loadedPaths guard before the aliased import below ran.
	src := `
import "magus/lib";
import "render" as renderer;
export final got = renderer\run(Proj{ nodes = [Node{ name = "build" }] });
`
	require.NoError(t, sess.Exec(ctx, src), "exec with module declarations used inside an aliased import")
	v, ok := sess.Exports()["got"]
	require.True(t, ok, "got not exported")
	require.True(t, v.IsString(), "got = %v, want \"build\"", v.String())
	assert.Equal(t, "build", v.AsString(), "got")
}

// TestImport_NonExportedObjectType_Errors verifies that only EXPORTED types
// cross the module boundary: a non-exported imported object is not visible to
// the importer's checker, so using it is a compile-time "undefined type" error.
func TestImport_NonExportedObjectType_Errors(t *testing.T) {
	dir := t.TempDir()
	writeModule(t, dir, "internal.buzz", `object Secret { n: int = 0 }`)

	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetIncludeDirs([]string{dir})

	err := sess.Exec(ctx, `import "internal"; final s = Secret{ n = 1 };`)
	require.Error(t, err, "expected error using a non-exported imported type, got nil")
	assert.Containsf(t, err.Error(), "undefined type", "error = %q, want it to mention \"undefined type\"", err.Error())
}

// A host type bound first under the bare name `Run` must not capture
// `models\Run{...}`: building against its def nulled every field set.
func TestImport_QualifiedObjectLiteral_HostTypeOfSameName(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetIncludeDirs([]string{"testdata"})
	sess.SetModuleDecls("host", `export object Run { inv: str = "" }`)

	src := `
import "host";
import "module_qualified_object_literal" as models;
final r = models\Run{ id = "1", sha = "abc" };
export final got = "{r.id} {r.sha}";
`
	require.NoError(t, sess.Exec(ctx, src))
	assert.Equal(t, "1 abc", sess.Exports()["got"].String())
}

// An aliased import's types are reachable only through the alias, as in
// upstream, so a bare name means the same type to the checker and the VM.
func TestImport_UnqualifiedNameIsTheImporters(t *testing.T) {
	session := func(t *testing.T, host bool) *Session {
		t.Helper()
		sess := NewSession(context.Background(), WithEmbedded())
		t.Cleanup(func() { _ = sess.Close() })
		sess.SetIncludeDirs([]string{"testdata"})
		if host {
			sess.SetModuleDecls("host", `export object Run { inv: str = "" }`)
		}
		return sess
	}

	t.Run("the host's type", func(t *testing.T) {
		src, err := os.ReadFile("testdata/unqualified_name_host_and_alias.buzz")
		require.NoError(t, err)
		sess := session(t, true)
		require.NoError(t, sess.Exec(context.Background(), string(src)))
		assert.Equal(t, "x abc", sess.Exports()["got"].String())
	})

	t.Run("not the alias's field", func(t *testing.T) {
		_, err := session(t, true).Compile(`
import "host";
import "module_qualified_object_literal" as models;
final r = Run{ sha = "abc" };
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `object Run has no field "sha"`)
	})

	t.Run("undefined with only the alias", func(t *testing.T) {
		_, err := session(t, false).Compile(`
import "module_qualified_object_literal" as models;
final r = Run{ sha = "abc" };
`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `undefined type "Run"`)
	})
}

func TestCheck_ObjectLiteralUnknownFieldHasCode(t *testing.T) {
	src, err := os.ReadFile("testdata/err_object_literal_unknown_field.buzz")
	require.NoError(t, err)
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	t.Cleanup(func() { _ = sess.Close() })
	_, err = sess.Compile(string(src))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `object Run has no field "id"`)
	assert.Contains(t, err.Error(), string(ArgumentError))
}

func TestNamedArguments(t *testing.T) {
	checkOK(t, `
fun f(a: int, b: int) > int { return a - b; }
final r = f(b: 1, a: 2);
`)
	checkOK(t, `
fun f(a: int, b: int) > int { return a - b; }
final r = f(2, b: 1);
`)
	checkError(t, `
fun f(a: int, b: int) > int { return a - b; }
final r = f(a: 2, c: 1);
`, `unknown argument name "c"`)
	checkError(t, `
fun f(a: int, b: int) > int { return a - b; }
final r = f(a: 2, a: 1);
`, `given more than once`)
	checkError(t, `
fun f(a: int, b: int) > int { return a - b; }
final r = f(b: 1, 2);
`, "positional argument after named argument")
	checkError(t, `
fun f(a: int, b: int) > int { return a - b; }
final r = f(a: 2);
`, `missing argument "b"`)
}

// Conformance suite for advanced language semantics — fibers, closures/upvalues,
// scope, and recursion — the bug-prone areas surfaced while writing the
// bubblegum example. Every expected value here was differentially verified
// against the upstream Buzz interpreter (zig build of buzz-language/buzz, run via
// `buzz run-script` / `buzz test`): a program was run on BOTH runtimes and the
// outputs compared. A divergence is therefore a real conformance defect, not a
// guess at intended semantics.
//
// Programs are driven through globals (resume/resolve results stored in finals)
// and asserted with GetGlobal, mirroring TestFiberBasic, so no main()/auto-main
// or stdout capture is involved.
//
// Reproduce the differential check (with upstream built at ~/.local/bin/buzz):
//
//	{ echo 'import "buzz:std";'; cat body.buzz; } | buzz run-script /dev/stdin
//	{ echo 'import "std";';      cat body.buzz; } | go run ./cmd/buzz /dev/stdin

// confRejects asserts that src is REJECTED (lenient syntax upstream forbids must
// not slip through gopherbuzz's checker) and the error mentions wantSubstr. This
// is the strict-parity direction: every leniency removed from the parser/checker
// gets a test here proving the lenient form now fails. Each snippet was confirmed
// to error on the upstream Buzz interpreter too.
func confRejects(t *testing.T, src, wantSubstr string) {
	t.Helper()
	sess := newSession(context.Background())
	defer func() { _ = sess.Close() }()
	err := sess.Exec(context.Background(), src)
	require.Error(t, err, "expected lenient program to be rejected")
	assert.Contains(t, err.Error(), wantSubstr)
}

// TestConformance_FiberYieldTypeNeedNotBeOptional pins the rule this file used to
// assert the opposite of. Upstream required a fiber's yield type to be optional or
// void until fb54e7b, which dropped the check and instead types `resume` as the
// yield type made optional. gopherbuzz needs no counterpart to that second half:
// this checker does not model optionality (types.annotParser consumes a trailing
// `?` and records nothing, and Null is assignable to every type), so removing the
// reject was the whole change. Verified against the upstream binary at
// 0.5.0-265-g294d8f9; testdata/57_fiber_nonoptional_yield.buzz runs one end to end.
func TestConformance_FiberYieldTypeNeedNotBeOptional(t *testing.T) {
	for _, annot := range []string{"int", "int?", "void", "[str]", "Point"} {
		t.Run(annot, func(t *testing.T) {
			src := fmt.Sprintf(`object Point { x: int = 0 }
fun g() > void *> %s { _ = yield %s; }
final f = &g();
final __r = resume f;`, annot, yieldOperand(annot))
			_, err := ParseEmbedded(src)
			require.NoErrorf(t, err, "a %q yield type must parse", annot)
		})
	}
}

// yieldOperand returns a value of the given yield-type annotation, so each case
// in the test above yields something its own signature admits.
func yieldOperand(annot string) string {
	switch annot {
	case "[str]":
		return `["a"]`
	case "Point":
		return "Point{ x = 1 }"
	default:
		return "1"
	}
}

// TestConformance_StrictParityRejections pins the leniencies gopherbuzz no longer
// accepts, matching upstream Buzz. Each case is valid upstream-Buzz-rejected and
// gopherbuzz-rejected.
func TestConformance_StrictParityRejections(t *testing.T) {
	t.Run("untyped parameter", func(t *testing.T) {
		confRejects(t, `fun f(n) > int { return n; } final r = f(1);`,
			"must have a type annotation")
	})
	t.Run("untyped lambda parameter", func(t *testing.T) {
		confRejects(t, `final g = fun(x) > int { return x; }; final r = g(1);`,
			"must have a type annotation")
	})
	t.Run("return type without >", func(t *testing.T) {
		confRejects(t, `fun f() int { return 1; } final r = f();`,
			"return type must be preceded by '>'")
	})
	t.Run("bare void return type without >", func(t *testing.T) {
		confRejects(t, `fun f() void { } f();`,
			"return type must be preceded by '>'")
	})
	t.Run("function-type return without >", func(t *testing.T) {
		confRejects(t, `fun mk() fun(int) > int { return fun(x: int) > int { return x; }; } final r = mk();`,
			"return type must be preceded by '>'")
	})
	t.Run("reserved word as variable name", func(t *testing.T) {
		confRejects(t, `final out = 1; final r = out;`,
			"reserved word")
	})
	t.Run("reserved word as parameter name", func(t *testing.T) {
		confRejects(t, `fun f(type: int) > int { return type; } final r = f(1);`,
			"reserved word")
	})
	t.Run("reserved word as function name", func(t *testing.T) {
		confRejects(t, `fun match() > int { return 1; } final r = match();`,
			"reserved word")
	})
}

// confStrictRejects asserts src parses fine in the embedding-lenient mode but is
// rejected by strict Parse (the default script-conformance mode), and the strict error
// mentions wantSubstr. These are the leniencies that cannot be removed from the
// default path without breaking the REPL/eval/magusfile embedding, so they are
// enforced only in strict (portable-script) mode.
func confStrictRejects(t *testing.T, src, wantSubstr string) {
	t.Helper()
	if _, err := ParseEmbedded(src); err != nil {
		t.Fatalf("expected lenient ParseEmbedded to accept, got: %v", err)
	}
	_, err := Parse(src)
	require.Error(t, err, "expected strict Parse to reject")
	assert.Contains(t, err.Error(), wantSubstr)
}

// TestConformance_StrictModeRejections pins the leniencies enforced only in
// strict Parse (upstream script conformance): no top-level control flow, and
// labeled call arguments. Each is accepted by the lenient embedding parser.
func TestConformance_StrictModeRejections(t *testing.T) {
	t.Run("top-level if", func(t *testing.T) {
		confStrictRejects(t, `if (true) { final a = 1; }`, "not allowed at the top level")
	})
	t.Run("top-level foreach", func(t *testing.T) {
		confStrictRejects(t, `foreach (i in 0..3) { final a = i; }`, "not allowed at the top level")
	})
	t.Run("top-level while", func(t *testing.T) {
		confStrictRejects(t, `var i = 0; while (i < 3) { i = i + 1; }`, "not allowed at the top level")
	})
	t.Run("top-level return", func(t *testing.T) {
		confStrictRejects(t, `return;`, "not allowed at the top level")
	})
	t.Run("unlabeled second argument (literal)", func(t *testing.T) {
		confStrictRejects(t, `fun f(a: int, b: int) > int { return a + b; } final r = f(1, 2);`,
			"must be labeled")
	})
	t.Run("top-level call is still allowed", func(t *testing.T) {
		if _, err := Parse(`fun f() > void {} f();`); err != nil {
			t.Fatalf("strict mode should allow top-level calls, got: %v", err)
		}
	})
	t.Run("bare-identifier arg is still allowed (implicit label)", func(t *testing.T) {
		if _, err := Parse(`fun f(a: int, b: int) > int { return a + b; } final b = 5; final r = f(1, b);`); err != nil {
			t.Fatalf("strict mode should allow bare-identifier args, got: %v", err)
		}
	})
}

func conf(t *testing.T, src string) *Session {
	t.Helper()
	sess := newSession(context.Background())
	t.Cleanup(func() { _ = sess.Close() })
	require.NoError(t, sess.Exec(context.Background(), src))
	return sess
}

// --- Fibers -----------------------------------------------------------------

// A resumed `yield X` expression evaluates to the value it yielded (upstream:
// `final a = yield 7;` binds a == 7). Regression test for the OpYield fix that
// previously pushed Null as the expression result.
func TestConformance_YieldExpressionValue(t *testing.T) {
	s := conf(t, `
fun g() > int *> int? { final a = yield 7; return a; }
final f = &g();
final y = resume f;    // 7 (the yielded value)
final done = resume f; // null (fiber completed)
final r = resolve f;   // 7 (return value == a, proving the yield expr was 7)
`)
	assert.Equal(t, int64(7), s.GetGlobal("y").AsInt(), "resume returns yielded value")
	assert.True(t, s.GetGlobal("done").IsNull(), "resume after completion is null")
	assert.Equal(t, int64(7), s.GetGlobal("r").AsInt(), "yield expression evaluated to the yielded value")
}

// foreach over &fn() drives the fiber, binding each yielded value in turn.
func TestConformance_ForeachOverFiber(t *testing.T) {
	s := conf(t, `
fun squares(n: int) > void *> int? { foreach (i in 1..n) { _ = yield (i * i); } }
var sum = 0;
foreach (v in &squares(5)) { sum = sum + v; }
final total = sum; // 1+4+9+16 = 30
`)
	assert.Equal(t, int64(30), s.GetGlobal("total").AsInt())
}

// Two instances of the same fiber function keep independent local state.
func TestConformance_FiberInstancesIndependent(t *testing.T) {
	s := conf(t, `
fun ticker() > int *> int? { var i = 0; while (true) { _ = yield i; i = i + 1; } }
final a = &ticker();
final b = &ticker();
final a0 = resume a; final a1 = resume a; // 0, 1
final b0 = resume b;                        // 0 (independent)
final a2 = resume a;                        // 2
`)
	assert.Equal(t, int64(0), s.GetGlobal("a0").AsInt())
	assert.Equal(t, int64(1), s.GetGlobal("a1").AsInt())
	assert.Equal(t, int64(0), s.GetGlobal("b0").AsInt(), "second fiber instance has its own state")
	assert.Equal(t, int64(2), s.GetGlobal("a2").AsInt())
}

// A fiber may drive another fiber (nested resume).
func TestConformance_NestedFibers(t *testing.T) {
	s := conf(t, `
fun inner() > int *> int? { _ = yield 10; _ = yield 20; return 0; }
fun outer() > int *> int? {
    final g = &inner();
    _ = yield (resume g) ?? -1;
    _ = yield (resume g) ?? -1;
    return 0;
}
final f = &outer();
final x = resume f; // 10
final y = resume f; // 20
`)
	assert.Equal(t, int64(10), s.GetGlobal("x").AsInt())
	assert.Equal(t, int64(20), s.GetGlobal("y").AsInt())
}

// Ordinary recursion inside a fiber body works across yields.
func TestConformance_RecursionInFiber(t *testing.T) {
	s := conf(t, `
fun fact(n: int) > int { if (n <= 1) { return 1; } return n * fact(n - 1); }
fun gen() > int *> int? { _ = yield fact(5); _ = yield fact(6); return 0; }
final f = &gen();
final a = resume f; // 120
final b = resume f; // 720
`)
	assert.Equal(t, int64(120), s.GetGlobal("a").AsInt())
	assert.Equal(t, int64(720), s.GetGlobal("b").AsInt())
}

// --- Closures / upvalues ----------------------------------------------------

// A closure captures and mutates an upvalue; calls share the same cell.
func TestConformance_ClosureCounter(t *testing.T) {
	s := conf(t, `
fun makeCounter() > fun () > int {
    var n = 0;
    return fun () > int { n = n + 1; return n; };
}
final c = makeCounter();
final a = c(); final b = c(); final d = c(); // 1, 2, 3
`)
	assert.Equal(t, int64(1), s.GetGlobal("a").AsInt())
	assert.Equal(t, int64(2), s.GetGlobal("b").AsInt())
	assert.Equal(t, int64(3), s.GetGlobal("d").AsInt())
}

// Each loop iteration's closure captures the iteration's value (inside a fn).
func TestConformance_LoopVarCaptureInFunction(t *testing.T) {
	s := conf(t, `
fun build() > int {
    var sum = 0;
    foreach (i in 0..3) {
        final f = fun () > int { return i; };
        sum = sum + f();
    }
    return sum; // 0+1+2 = 3
}
final total = build();
`)
	assert.Equal(t, int64(3), s.GetGlobal("total").AsInt())
}

// Nested closures resolve upvalues through multiple enclosing scopes.
func TestConformance_NestedClosureUpvalues(t *testing.T) {
	s := conf(t, `
fun outer(x: int) > fun (y: int) > int {
    return fun (y: int) > int {
        final inner = fun (z: int) > int { return x + y + z; };
        return inner(100);
    };
}
final r = outer(1)(20); // 1 + 20 + 100 = 121
`)
	assert.Equal(t, int64(121), s.GetGlobal("r").AsInt())
}

// --- Scope: global vs local -------------------------------------------------

// A local shadows a global; mutating the local leaves the global untouched.
func TestConformance_LocalShadowsGlobal(t *testing.T) {
	s := conf(t, `
var g = 100;
fun f() > int { var g = 5; g = g + 1; return g; }
final local = f(); // 6
final global = g;  // 100 (unchanged)
`)
	assert.Equal(t, int64(6), s.GetGlobal("local").AsInt())
	assert.Equal(t, int64(100), s.GetGlobal("global").AsInt())
}

// A function with no shadowing mutates the global directly.
func TestConformance_GlobalMutationFromFunction(t *testing.T) {
	s := conf(t, `
var counter = 0;
fun bump() > void { counter = counter + 1; }
bump(); bump(); bump();
final result = counter; // 3
`)
	assert.Equal(t, int64(3), s.GetGlobal("result").AsInt())
}

// --- Recursion --------------------------------------------------------------

func TestConformance_Recursion(t *testing.T) {
	s := conf(t, `
fun fact(n: int) > int { if (n <= 1) { return 1; } return n * fact(n - 1); }
fun isEven(n: int) > bool { if (n == 0) { return true; } return isOdd(n - 1); }
fun isOdd(n: int) > bool { if (n == 0) { return false; } return isEven(n - 1); }
final f = fact(6);    // 720
final e = isEven(10); // true
final o = isOdd(7);   // true
`)
	assert.Equal(t, int64(720), s.GetGlobal("f").AsInt())
	assert.True(t, s.GetGlobal("e").AsBool())
	assert.True(t, s.GetGlobal("o").AsBool())
}

// --- Known conformance gaps (differentially confirmed; tracked, not fixed) --
//
// These are documented divergences from upstream Buzz, each confirmed by running
// the same source on both runtimes. They are skipped rather than deleted so the
// expected (upstream) behavior is recorded and the tests start passing once the
// underlying defect is fixed.

// GAP: yield operand precedence. Upstream parses `yield a + b` as `(yield a) + b`
// (yield is a .Primary-precedence prefix); gopherbuzz consumes the whole
// expression as `yield (a + b)`. Fixing the parser is blocked on the mid-
// expression resume gap below, so it is held to preserve the superset invariant.
func TestConformance_GAP_YieldPrecedence(t *testing.T) {
	t.Skip("known gap: `yield a + b` parses as yield(a+b); upstream is (yield a)+b. See parser.go yield note.")
	s := conf(t, `
fun g() > void *> int? { _ = yield 2 + 10; }
final f = &g();
final y = resume f; // upstream: 2  (gopherbuzz currently: 12)
`)
	assert.Equal(t, int64(2), s.GetGlobal("y").AsInt())
}

// GAP: resuming a fiber whose `yield` sits mid-expression. Upstream evaluates
// `(yield 5) + 3` to 8 after resume; gopherbuzz yields null for the resumed
// sub-expression and errors ("null in arithmetic"). Blocks the precedence fix.
func TestConformance_GAP_YieldMidExpressionResume(t *testing.T) {
	t.Skip("known gap: resuming a fiber with pending stack ops after the yield loses the resumed value")
	s := conf(t, `
fun g() > int *> int? { final r = (yield 5) + 3; return r; }
final f = &g();
final y = resume f;  // 5
final _c = resume f; // completes
final r = resolve f; // upstream: 8
`)
	assert.Equal(t, int64(5), s.GetGlobal("y").AsInt())
	assert.Equal(t, int64(8), s.GetGlobal("r").AsInt())
}

// GAP: `=>` expression-body (arrow) functions/lambdas. Upstream supports
// `fun (n: int) > int => n * 2`; gopherbuzz has no `=>` token and requires a
// `{ return ...; }` block body.
func TestConformance_GAP_ArrowLambda(t *testing.T) {
	t.Skip("known gap: gopherbuzz lacks `=>` expression-body lambdas; use a block body")
	s := conf(t, `final double = fun (n: int) > int => n * 2; final r = double(21);`)
	assert.Equal(t, int64(42), s.GetGlobal("r").AsInt())
}

// TestExternObjectMethod covers `extern fun` inside an object: a method the HOST
// binds, declared with a semicolon where a body would be.
//
// It exists because Buzz has no nested namespace (`NamespaceStmt` carries a single
// name), so a group of related host functions reached as `magus\cache.remote(...)`
// is not a sub-module. It is an OBJECT held by the module, exactly as upstream's
// `io\File.open(...)` is, and its members are static methods. Without extern here
// the only way to declare one was to give it a body that never runs, which states
// something false in a file whose entire purpose is to state signatures.
//
// The payoff is the last case: an object reports an unknown member, where a
// namespace could not. A typo in `magus\cache.remote` used to type-check and reach
// the VM as null.
func TestExternObjectMethod(t *testing.T) {
	const decl = `export object cache {
    static extern fun remote(spell: any) > void;
}
`
	checkOK(t, decl+`fun main() > void { cache.remote(null); }`)
	checkError(t, decl+`fun main() > void { cache.nosuch(null); }`, `has no field or method "nosuch"`)

	// The signature is real, not a formality: arity is enforced like any other call.
	checkError(t, decl+`fun main() > void { cache.remote(); }`, "argument")

	// An extern INSTANCE method (no `static`) is accepted too: the modifier is
	// orthogonal to where the implementation comes from.
	checkOK(t, `export object handle {
    extern fun close() > void;
}
`)
}

// TestSetModuleDeclsMerges covers a module declared by more than one owner.
//
// `crypto` is the real case: half of it is Buzz's own stdlib (hash, HashAlgorithm,
// declared in std/crypto.buzz) and half is the embedding host's (sha256Hex and
// friends, generated from magus's descriptors). The two register independently, so
// SetModuleDecls is called twice for the same path.
//
// It used to ASSIGN, which made that last-writer-wins and dropped one half silently.
// The symptom was not a missing declaration but a member with no signature: a call to
// `crypto\hash` type-checked as untyped, so neither its arity nor its argument types
// were enforced, and a member that had genuinely been removed looked identical to one
// declared by the other owner.
func TestSetModuleDeclsMerges(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()

	sess.SetModuleDecls("twoowners", `export extern fun fromFirst(a: str) > str;`)
	sess.SetModuleDecls("twoowners", `export extern fun fromSecond(b: int) > int;`)

	_, err := sess.Eval(ctx, `
import "twoowners";
fun main() > void {
    final _ = twoowners\fromFirst("x");
    final _ = twoowners\fromSecond(1);
}
`)
	// Both halves resolve. Either would fail with "no member" if the other had won.
	require.NoError(t, err, "both owners' declarations must survive")

	// A surviving declaration also carries its parameter types, in both halves: a
	// merge that kept the NAME but lost the signature reads as untyped, which is the
	// failure this test cannot see from "no member" alone.
	_, err = sess.Eval(ctx, `import "twoowners"; final _s = twoowners\fromFirst(1);`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `cannot pass int as argument "a" of type str`)
}

// TestConformance_FiberAnnotationOrder pins `> Ret *> Yield !> Err`. gopherbuzz
// parsed !> first, so upstream's documented order (src/lib/sqlite.buzz:193) did not
// parse here, and the order gopherbuzz did accept is one upstream rejects, reading
// the `*>` as a continuation of the error list. Measured against the upstream binary
// at 0.5.0-265-g294d8f9.
func TestConformance_FiberAnnotationOrder(t *testing.T) {
	const body = ` { _ = yield 1; return 0; }
final f = &g();
final __r = resume f;`

	t.Run("upstream order parses", func(t *testing.T) {
		_, err := ParseEmbedded(`fun g() > int *> int !> str` + body)
		require.NoError(t, err, "`> Ret *> Yield !> Err` is upstream's order and must parse")
	})

	t.Run("the reverse is rejected, as upstream rejects it", func(t *testing.T) {
		_, err := ParseEmbedded(`fun g() > int !> str *> int` + body)
		require.Error(t, err, "`!> Err *> Yield` parses nowhere but here; accepting it is the divergence")
	})
}

// typeWarnings type-checks src and returns only the non-fatal diagnostics.
func typeWarnings(t *testing.T, src string) []typeError {
	t.Helper()
	prog, err := ParseEmbedded(src)
	require.NoError(t, err)
	errs, warnings := checkWithGlobals(prog, nil, nil, nil, nil, nil, nil, true)
	require.Empty(t, errs, "the fixture must type-check cleanly, or the warning is not what failed it")
	return warnings
}

// checkerLinearSuite pins the checker's cost to the size of the tree.
type checkerLinearSuite struct{ suite.Suite }

func TestCheckerLinearSuite(t *testing.T) { suite.Run(t, new(checkerLinearSuite)) }

func chain(first, op, term string, n int) string {
	var sb strings.Builder
	sb.WriteString(first)
	for i := 1; i < n; i++ {
		sb.WriteString(" " + op + " " + term)
	}
	return sb.String()
}

// checkCounted checks src and counts infer calls. Callers bound the count:
// a loaded runner misses a deadline, and go test -timeout ends a hang.
func (s *checkerLinearSuite) checkCounted(src string) ([]typeError, int) {
	prog, err := ParseEmbedded(src)
	s.Require().NoError(err)
	c := &checker{
		types:    map[string]types.Type{},
		required: map[*types.ObjectType][]string{},
		embedded: true,
		base:     (*checkPrelude)(nil).sync(nil, nil),
	}
	errs, _ := c.checkProgram(prog, nil, nil)
	return errs, c.inferCalls
}

func (s *checkerLinearSuite) TestAnyOperandChainInfersEachNodeOnce() {
	const n = 64
	errs, calls := s.checkCounted("fun main() > void { final a: any = 1; final _x = " + chain("a", "-", "a", n) + "; }")
	s.Empty(errs)
	s.LessOrEqual(calls, 4*(2*n+8))
}

func (s *checkerLinearSuite) TestIntLiteralChainInfersEachNodeOnce() {
	// The function block takes one level and n operands take n-1 more.
	const n = parseDepthCap
	errs, calls := s.checkCounted("fun main() > void { final _x = " + chain("1", "+", "1", n) + "; }")
	s.Empty(errs)
	s.LessOrEqual(calls, 4*(2*n+8))
}

func (s *checkerLinearSuite) TestUndefinedOperandIsReportedOncePerOccurrence() {
	const n = 64
	errs, calls := s.checkCounted("fun main() > void { final _x = " + chain("zz", "/", "zz", n) + "; }")
	var got int
	for _, e := range errs {
		got += strings.Count(e.Msg, "undefined: zz")
	}
	s.Equal(n, got)
	s.LessOrEqual(calls, 4*(2*n+8))
}

// accumulationSuite pins BZZ3002: what rebuilds an accumulator from itself
// in a loop by copying it whole, and what only looks like it.
type accumulationSuite struct{ suite.Suite }

func TestAccumulationSuite(t *testing.T) { suite.Run(t, new(accumulationSuite)) }

// warnsOnce asserts src carries exactly one BZZ3002 on name, naming kind.
func (s *accumulationSuite) warnsOnce(src, name, kind string) {
	got := typeWarnings(s.T(), src)
	s.Require().Len(got, 1)
	s.Equal(LoopAccumulation, got[0].Code)
	s.Equal(SeverityWarning, got[0].Severity, "BZZ3002 must never fail a compile")
	s.Contains(got[0].Msg, `"`+name+`"`)
	s.Contains(got[0].Msg, "the whole "+kind)
}

func (s *accumulationSuite) TestAStringPrependedInAWhile() {
	s.warnsOnce(`var s = ""; var i = 0; while (i < 3) { s = "x" + s; i = i + 1; }`, "s", "string")
}

func (s *accumulationSuite) TestAStringPrependedInAForeach() {
	s.warnsOnce(`var s = ""; foreach (p in ["a"]) { s = p + s; }`, "s", "string")
}

func (s *accumulationSuite) TestAStringPrependedInAForBody() {
	s.warnsOnce(`var s = ""; for (i: int = 0; i < 3; i = i + 1) { s = "x" + s; }`, "s", "string")
}

func (s *accumulationSuite) TestAStringPrependedInADoUntil() {
	s.warnsOnce(`var s = ""; var i = 0; do { s = "x" + s; i = i + 1; } until (i > 2);`, "s", "string")
}

func (s *accumulationSuite) TestTheStringFixNamesTheFirstOperand() {
	got := typeWarnings(s.T(), `var s = ""; foreach (p in ["a"]) { s = p + s; }`)
	s.Require().Len(got, 1)
	s.Contains(got[0].Msg, `make "s" the first operand`)
}

func (s *accumulationSuite) TestAStringDeepInTheConcatSpine() {
	s.warnsOnce(`var s = ""; foreach (p in ["a"]) { s = "<" + s + p + ">"; }`, "s", "string")
}

func (s *accumulationSuite) TestAnInterpolationOpeningWithText() {
	s.warnsOnce(`var s = ""; foreach (p in ["a"]) { s = "<{s}{p}"; }`, "s", "string")
}

func (s *accumulationSuite) TestAnInterpolationOpeningWithAnotherName() {
	s.warnsOnce(`var s = ""; foreach (p in ["a"]) { s = "{p}{s}"; }`, "s", "string")
}

// The post clause runs every pass, so it accumulates as the body does.
func (s *accumulationSuite) TestAStringPrependedInAForPostClause() {
	s.warnsOnce(`var s = ""; for (i: int = 0; i < 3; i = i + 1, s = "x" + s) { }`, "s", "string")
}

// A binding the for clause makes runs once, so the body grows it every pass.
func (s *accumulationSuite) TestAStringDeclaredInTheForClause() {
	s.warnsOnce(`for (s: str = "", i: int = 0; i < 3; i = i + 1) { s = "x" + s; }`, "s", "string")
}

func (s *accumulationSuite) TestAnOuterStringPrependedInANestedLoop() {
	s.warnsOnce(`var r = "";
foreach (p in ["a"]) {
    final q = p;
    foreach (c in ["b"]) { r = q + c + r; }
}`, "r", "string")
}

func (s *accumulationSuite) TestAListGrownByConcatenation() {
	s.warnsOnce(`var xs = [<int>]; foreach (x in [1, 2]) { xs = xs + [x]; }`, "xs", "list")
}

func (s *accumulationSuite) TestAListGrownByCompoundAssignment() {
	s.warnsOnce(`var xs = [<int>]; foreach (x in [1, 2]) { xs += [x]; }`, "xs", "list")
}

func (s *accumulationSuite) TestAListPrependedByConcatenation() {
	s.warnsOnce(`var xs = [<int>]; foreach (x in [1, 2]) { xs = [x] + xs; }`, "xs", "list")
}

func (s *accumulationSuite) TestAMapGrownByConcatenation() {
	s.warnsOnce(`var m = {<str: int>}; foreach (k in ["a"]) { m = m + {k: 1}; }`, "m", "map")
}

func (s *accumulationSuite) TestTheListFixNamesAppend() {
	got := typeWarnings(s.T(), `var xs = [<int>]; foreach (x in [1]) { xs = xs + [x, x]; }`)
	s.Require().Len(got, 1)
	s.Contains(got[0].Msg, "append() each element")
}

// The speculative return-inference pass discards warnings, or this reports twice.
func (s *accumulationSuite) TestAnAccumulationInAFunctionIsReportedOnce() {
	got := typeWarnings(s.T(), `fun build(xs: [str]) > str { var s = ""; foreach (x in xs) { s = x + s; } return s; }`)
	s.Len(got, 1)
}

// vm.appendString extends a long str that leads its rebuild in place.
func (s *accumulationSuite) TestAStringAppendedStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = ""; foreach (p in ["a"]) { s = s + p; }`))
}

func (s *accumulationSuite) TestAStringAppendedByInterpolationStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = ""; foreach (p in ["a"]) { s = "{s}{p}"; }`))
}

func (s *accumulationSuite) TestAStringAppendedByCompoundAssignmentStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = ""; foreach (p in ["a"]) { s += p; }`))
}

func (s *accumulationSuite) TestAStringAppendedByAConcatChainStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = ""; foreach (p in ["a"]) { s = s + p + "\n"; }`))
}

func (s *accumulationSuite) TestAnInterpolationLeadingTheConcatSpineStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = ""; foreach (p in ["a"]) { s = "{s}," + p; }`))
}

func (s *accumulationSuite) TestAnOuterStringAppendedInANestedLoopStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var r = "";
foreach (p in ["a"]) {
    final q = p;
    foreach (c in ["b"]) { r = r + q + c; }
}`))
}

func (s *accumulationSuite) TestAConcatOutsideALoopStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = ""; s = s + "x"; var xs = [<int>]; xs = xs + [1];`))
}

func (s *accumulationSuite) TestAnIntCounterStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var i = 0; foreach (p in ["a"]) { i = i + 1; }`))
}

func (s *accumulationSuite) TestAnIntBuiltFromAMethodCallStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var n = 0; foreach (p in ["a"]) { n = n + p.len(); }`))
}

func (s *accumulationSuite) TestAStringRebuiltWithoutGrowingStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = "ab"; foreach (p in ["a"]) { s = s.trim(); }`))
}

// Each pass cuts r shorter, so the copies shrink rather than accumulate.
func (s *accumulationSuite) TestATruncationFromItsOwnSubstringsStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var r = "a<b>c"; var i = 0;
while (i < 3) { r = r.sub(0, len: 1) + r.sub(2); i = i + 1; }`))
}

func (s *accumulationSuite) TestADifferentAccumulatorStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = ""; final t = "x"; foreach (p in ["a"]) { s = t + p; }`))
}

func (s *accumulationSuite) TestAnInterpolationOfOtherNamesStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var s = ""; final t = "x"; foreach (p in ["a"]) { s = "{t}{p}"; }`))
}

func (s *accumulationSuite) TestAMethodCallOnAnotherNameStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var r = ""; final t = "ab";
foreach (p in ["a"]) { r = t.sub(1) + p; }`))
}

func (s *accumulationSuite) TestAListAppendStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `final parts: mut [str] = mut [<str>]; foreach (p in ["a"]) { parts.append(p); }`))
}

func (s *accumulationSuite) TestAListRebuiltWithoutConcatenationStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `var xs = [1, 2]; foreach (x in [1]) { xs = xs.sub(1); }`))
}

// A binding the body declares starts over each pass, so it never accumulates.
func (s *accumulationSuite) TestAStringDeclaredInsideTheLoopStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `foreach (p in ["<a>"]) {
    var tag = p;
    tag = "<b " + tag;
}`))
}

func (s *accumulationSuite) TestAStringDeclaredInsideAForBodyStaysQuiet() {
	s.Empty(typeWarnings(s.T(), `for (i: int = 0; i < 2; i = i + 1) {
    var tag = "x";
    tag = tag + "y";
}`))
}

func TestImmutableWriteIsRejected(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"map key", `final m = {"a": 1}; m["b"] = 2;`},
		{"object field", `object Point { x: int } final p = Point{ x = 1 }; p.x = 2;`},
		{"typed immutable map parameter", `fun f(m: {str: int}) > void { m["b"] = 2; }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs := checkSource(tc.src)
			require.Len(t, errs, 1, fmtErrors(errs))
			assert.Equal(t, ImmutableWrite, errs[0].Code)
		})
	}
}

func TestImmutableWriteStaysQuiet(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"mut map", `final m = mut {"a": 1}; m["b"] = 2;`},
		{"mut object", `object Point { x: int } final p = mut Point{ x = 1 }; p.x = 2;`},
		{"mut map parameter", `fun f(m: mut {str: int}) > void { m["b"] = 2; }`},
		{"mut list element", `final xs = mut [1, 2]; xs[0] = 3;`},
		{"this field in a method of a mut receiver", `object Counter { n: int = 0, fun bump() > void { this.n = this.n + 1; } } final c = mut Counter{}; c.bump();`},
		{"untracked value", `fun f(m: any) > void { m["b"] = 2; }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkOK(t, tc.src)
		})
	}
}

func TestRedundantUnwrapWarns(t *testing.T) {
	for _, src := range []string{
		`final n: int = 3; final _m = n!;`,
		`final _m = 3!;`,
		`fun f(n: int) > int { return n!; }`,
	} {
		got := typeWarnings(t, src)
		require.Len(t, got, 1, src)
		assert.Equal(t, RedundantUnwrap, got[0].Code)
		assert.Equal(t, SeverityWarning, got[0].Severity)
	}
}

func TestRedundantUnwrapStaysQuiet(t *testing.T) {
	for _, src := range []string{
		`final n: int? = null; final _m = n!;`,
		`fun f(n: int?) > int { return n!; }`,
		`fun f(n: any) > any { return n!; }`,
		`fun g() > int? { return null; } final v = g(); final _m = v!;`,
	} {
		assert.Empty(t, typeWarnings(t, src), src)
	}
}

// TestCheck_ArgumentType covers argument type checking at a call site, which upstream
// Buzz reports as `.call_argument_type` ("Bad argument type", TypeChecker.zig). Before
// this the checker inferred each argument against its parameter and threw the answer
// away, so a declaration bought existence and arity and nothing else.
func TestCheck_ArgumentType(t *testing.T) {
	t.Run("int for str", func(t *testing.T) {
		checkError(t, `fun f(name: str) > bool { return name == "x"; } final _b = f(name: 42);`,
			`cannot pass int as argument "name" of type str`)
	})
	t.Run("positional too", func(t *testing.T) {
		checkError(t, `fun f(name: str) > bool { return name == "x"; } final _b = f(42);`,
			`cannot pass int as argument "name" of type str`)
	})
	t.Run("mut list satisfies a plain list", func(t *testing.T) {
		checkOK(t, `fun f(xs: [int]) > int { return xs.len(); } final _n = f(mut [1, 2]);`)
	})
	t.Run("any escapes", func(t *testing.T) {
		checkOK(t, `fun f(x: any) > void {} fun g(n: int) > void { f(n); }`)
	})
	t.Run("an erased type parameter asserts nothing", func(t *testing.T) {
		checkOK(t, `fun count::<T>(list: [T]) > int { return list.len(); } final _n = count::<int>([1, 2]);`)
	})
	t.Run("a default the caller never wrote is not an argument", func(t *testing.T) {
		// Upstream walks the call's OWN arguments and fills the rest from defaults
		// untouched. gopherbuzz splices a default into the call node, which must not
		// then read as something the caller passed.
		checkOK(t, `fun f(a: str, b: any = null) > str { return a; } final _s = f("x");`)
	})
}

// TestCheck_ExternArgumentType is the same check over a host module's declarations,
// which is where it pays: an extern's signature is generated from the host descriptor,
// so a magusfile calling it wrong is caught at load instead of at run time.
func TestCheck_ExternArgumentType(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetModuleDecls("hostmod", `export extern fun readFile(path: str) > str;`)

	_, err := sess.Eval(ctx, `import "hostmod"; final _s = hostmod\readFile(path: 1);`)
	require.Error(t, err, "an extern's declared parameter types must be enforced")
	assert.Contains(t, err.Error(), `cannot pass int as argument "path" of type str`)
}

// TestCheck_DeclaredGlobalNamespace covers a namespace a host binds as a GLOBAL rather
// than behind an import, declaring it through DeclareModuleTypes. Its declarations were
// collected but never built into a namespace object, so the global fell back to Unknown
// and every call through it went unchecked - an unknown member reached the VM as "null
// is not callable".
func TestCheck_DeclaredGlobalNamespace(t *testing.T) {
	newSess := func(t *testing.T) *Session {
		t.Helper()
		sess := NewSession(context.Background(), WithEmbedded())
		t.Cleanup(func() { sess.Close() })
		sess.SetGlobal("host", vmpackage.NewMap())
		sess.DeclareModuleTypes("host", `export extern fun hasCharm(name: str) > bool;`)
		return sess
	}

	t.Run("unknown member", func(t *testing.T) {
		sess := newSess(t)
		_, err := sess.Eval(context.Background(), `host\nosuch("x");`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `module host has no member "nosuch"`)
		assert.Contains(t, err.Error(), string(UnknownMember))
	})
	t.Run("argument type", func(t *testing.T) {
		sess := newSess(t)
		_, err := sess.Eval(context.Background(), `final _b = host\hasCharm(name: 42);`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `cannot pass int as argument "name" of type str`)
	})
	t.Run("a correct call still resolves", func(t *testing.T) {
		sess := newSess(t)
		_, err := sess.Compile(`final _b = host\hasCharm(name: "rw");`)
		require.NoError(t, err)
	})
}

// TestTypeErrorRendersCode pins the inline rendering: a coded type error shows [BZZ####], the position,
// the message, and a see: link.
func TestTypeErrorRendersCode(t *testing.T) {
	e := typeError{Line: 4, Col: 3, Code: UndefinedName, Msg: "undefined: foo"}
	got := e.Error()
	for _, want := range []string{"[BZZ1001]", "buzz: line 4:3", "undefined: foo", "see: "} {
		if !strings.Contains(got, want) {
			t.Errorf("Error() = %q, want it to contain %q", got, want)
		}
	}
}

// TestTypeErrorNoCodeRendersPlain pins that an unclassified error (empty Code) renders as a plain message
// with no [BZZ] tag and no see: link, matching Rust/TS, where an error either earns a code or has none.
func TestTypeErrorNoCodeRendersPlain(t *testing.T) {
	got := typeError{Line: 2, Col: 1, Msg: "void function cannot return a value"}.Error()
	want := "buzz: line 2:1: void function cannot return a value"
	if got != want {
		t.Errorf("Error() = %q, want exactly %q (no code, no see: link)", got, want)
	}
}

// TestTypeErrorAsDiagnostic pins the errors.As bridge an embedder branches on. magus sits
// above this module and its lowest layers below it, so nothing outside this package can name
// typeError; without As the BZZ code is reachable only by substring-matching a sentence
// written for humans, and the one caller that tried instead matched nothing at all.
func TestTypeErrorAsDiagnostic(t *testing.T) {
	// Wrapped the way a workspace load wraps it, so this exercises the chain rather than a
	// top-level assertion that would pass for the wrong reason.
	err := fmt.Errorf("magusfile: exec magusfile.buzz: %w",
		typeError{Line: 4, Col: 3, Code: UndefinedType, Msg: `undefined type "Secret"`})

	var d *diagnostics.Error
	if !errors.As(err, &d) {
		t.Fatal("errors.As found no *diagnostics.Error in a coded type error")
	}
	if d.Code != UndefinedType {
		t.Errorf("code = %q, want %q", d.Code, UndefinedType)
	}
	if !strings.Contains(d.Error(), `undefined type "Secret"`) {
		t.Errorf("message did not survive: %q", d.Error())
	}
}

// TestTypeErrorWithNoCodeIsNotADiagnostic keeps the bridge honest: an unclassified error has
// no diagnostic to hand back, and answering with an empty code would make every plain type
// error look like a coded one to a caller switching on the code.
func TestTypeErrorWithNoCodeIsNotADiagnostic(t *testing.T) {
	var d *diagnostics.Error
	if errors.As(typeError{Line: 2, Col: 1, Msg: "void function cannot return a value"}, &d) {
		t.Errorf("an uncoded type error reported itself as %v", d)
	}
}

// TestCheck_ErrorInsideInterpolationPointsIntoTheString: an interpolated
// expression was parsed as its own one-line source, so every diagnostic in it
// reported 1:1 wherever the string sat. Columns follow upstream's convention;
// see token.StringPart.Col.
func TestCheck_ErrorInsideInterpolationPointsIntoTheString(t *testing.T) {
	cases := []struct {
		name, src string
		line, col int
	}{
		{"undefined call", "final xs = [1, 2];\nfinal s = \"n={len(xs)}\";\n", 2, 14},
		{"unknown method", "final xs = [1, 2];\nfinal s = \"{xs.zzz()}\";\n", 2, 15},
		{"second expression", "final xs = [1, 2];\nfinal s = \"{xs.len()} {nope}\";\n", 2, 15},
		{"multiline string, second line", "final xs = [1, 2];\nfinal s = `a\n  {nope}`;\n", 3, 3},
		{"nested string", "final xs = [1, 2];\nfinal s = \"{\"in {nope}\"}\";\n", 2, 16},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := checkSource(tc.src)
			require.NotEmpty(t, errs)
			assert.Equal(t, tc.line, errs[0].Line, fmtErrors(errs))
			assert.Equal(t, tc.col, errs[0].Col, fmtErrors(errs))
		})
	}
}

// TestCheck_PositionsMatchUpstream runs the probes the upstream binary was run
// on, at the pin 294d8f9 (`buzz <file>`, BUZZ_PATH unset), and expects the
// line:col it printed. Inside an interpolation upstream counts from the `{` and
// skips the text of earlier expressions on the line, so its column is not the
// token's own; matching it keeps an editor jump identical on both.
func TestCheck_PositionsMatchUpstream(t *testing.T) {
	cases := []struct {
		name, src string
		upstream  string // what upstream printed, verbatim
		line, col int
	}{
		{"p1", "import \"buzz:std\";\n\nfun main() > void {\n    std.print(\"hi\");\n}\n",
			"p1.buzz:4:5: [E75] Syntax error: `std` is not defined", 4, 5},
		{"p2a", "import \"buzz:std\";\n\nfun main() > void {\n    final xs = mut [1, 2];\n    xs.push(3);\n    std\\print(\"{xs.len()}\");\n}\n",
			"p2a.buzz:5:8: [E57] Syntax error: List property doesn't exist.", 5, 8},
		{"p2b", "import \"buzz:std\";\n\nfun main() > void {\n    final s = \"abc\";\n    std\\print(s.toUpperCase());\n}\n",
			"p2b.buzz:5:17: [E57] Syntax error: String property doesn't exist.", 5, 17},
		{"p3", "import \"buzz:std\";\n\nfun main() > void {\n    final xs = [1, 2];\n    std\\print(\"{len(xs)}\");\n}\n",
			"p3.buzz:5:16: [E75] Syntax error: `len` is not defined", 5, 16},
		{"p4", "import \"buzz:std\";\n\nfun f() > int {\n    return null;\n}\n\nfun main() > void {\n    std\\print(\"{f()}\");\n}\n",
			"p4.buzz:4:12: [E66] Compile error: Return value: got type `void`, expected `int`", 4, 12},
		{"i1", "import \"buzz:std\";\n\nfun main() > void {\n    std\\print(\"ab{  nope}\");\n}\n",
			"i1.buzz:4:20: [E75] Syntax error: `nope` is not defined", 4, 20},
		{"i2", "import \"buzz:std\";\n\nfun main() > void {\n    final xs = [1];\n    std\\print(\"{xs.zzz()}\");\n}\n",
			"i2.buzz:5:19: [E57] Syntax error: List property doesn't exist.", 5, 19},
		{"i3", "import \"buzz:std\";\n\nfun main() > void {\n    std\\print(\"{1} {nope}\");\n}\n",
			"i3.buzz:4:19: [E75] Syntax error: `nope` is not defined", 4, 19},
		{"i4", "import \"buzz:std\";\n\nfun main() > void {\n    final s = `a\n  {nope}`;\n    std\\print(s);\n}\n",
			"i4.buzz:5:3: [E75] Syntax error: `nope` is not defined", 5, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog, err := Parse(tc.src)
			require.NoError(t, err)
			errs, _ := checkWithGlobals(prog, nil, nil, nil, nil, nil, nil, false)
			require.NotEmpty(t, errs, "upstream: %s", tc.upstream)
			assert.Equal(t, [2]int{tc.line, tc.col}, [2]int{errs[0].Line, errs[0].Col}, "upstream: %s\ngot: %s", tc.upstream, fmtErrors(errs))
		})
	}
}

// A module's namespace type is shared by a session's checks until a type it
// names is imported; then the next check rebuilds it against that type.
func TestCheckPrelude_NamespaceRebuiltWhenItsTypeArrives(t *testing.T) {
	host, err := ParseEmbedded("export extern fun make() > Late;\n")
	require.NoError(t, err)
	late, err := ParseEmbedded("export object Late { n: int = 0 }\n")
	require.NoError(t, err)
	funcs := map[string][]*ast.FunDecl{"host": {host.Stmts[0].(*ast.FunDecl)}}
	prog, err := ParseEmbedded("final x = 1;\n")
	require.NoError(t, err)

	p := (*checkPrelude)(nil).sync(nil, nil)
	checkWithPrelude(prog, []string{"host"}, p, funcs, nil, nil, nil, nil, true, nil, nil, nil, nil, nil, nil, nil)
	before := p.ns["host"]
	require.NotNil(t, before)
	assert.IsType(t, &types.NamedType{}, before.typ.Fields["make"].(*types.FuncType).Ret)

	p = p.sync(late.Stmts, nil)
	assert.Nil(t, p.ns["host"])
	checkWithPrelude(prog, []string{"host"}, p, funcs, nil, nil, nil, nil, true, nil, nil, nil, nil, nil, nil, nil)
	assert.Same(t, p.types["Late"], p.ns["host"].typ.Fields["make"].(*types.FuncType).Ret)
}

// A sub-session's prelude is a copy: what it registers never reaches its parent's.
func TestCheckPrelude_CloneIsIsolated(t *testing.T) {
	late, err := ParseEmbedded("export object Late { n: int = 0 }\n")
	require.NoError(t, err)
	parent := (*checkPrelude)(nil).sync(nil, nil)
	child := parent.clone().sync(late.Stmts, nil)
	assert.Contains(t, child.types, "Late")
	assert.NotContains(t, parent.types, "Late")
	assert.Empty(t, parent.imported)
}

// Upstream parses each imported script with its own globals (Parser.zig importScript),
// so a module names a namespace only by importing it, whoever else in the closure did.
func TestImport_NamespaceVisibleOnlyWhereImported(t *testing.T) {
	for _, tc := range []struct {
		name    string
		modules map[string]string
		entry   string
		wantErr string
	}{
		{
			name:    "type in a flat import the entry's import does not reach",
			modules: map[string]string{"b.buzz": `export fun f(t: demo\Thing?) > void {}`},
			entry:   "import \"example/demo\";\nimport \"b\";\n_ = demo\\answer;",
			wantErr: `no import binds demo in this module`,
		},
		{
			name:    "value in a flat import the entry's import does not reach",
			modules: map[string]string{"b.buzz": `export fun f() > int { return demo\answer; }`},
			entry:   "import \"example/demo\";\nimport \"b\";\n_ = demo\\answer;",
			wantErr: `undefined: demo`,
		},
		{
			name:    "type in an aliased import",
			modules: map[string]string{"b.buzz": `export fun f(t: demo\Thing?) > void {}`},
			entry:   "import \"example/demo\";\nimport \"b\" as bb;\n_ = demo\\answer;",
			wantErr: `no import binds demo in this module`,
		},
		{
			name:    "entry names what only its import imported",
			modules: map[string]string{"b.buzz": "import \"example/demo\";\nexport fun f() > int { return demo\\answer; }"},
			entry:   "import \"b\";\nfun g(t: demo\\Thing?) > void {}",
			wantErr: `no import binds demo in this module`,
		},
		{
			name:    "sibling module names what another sibling imported",
			modules: map[string]string{"a.buzz": "import \"example/demo\";\nexport fun f() > int { return demo\\answer; }", "c.buzz": `export fun g() > int { return demo\answer; }`},
			entry:   "import \"a\";\nimport \"c\";",
			wantErr: `undefined: demo`,
		},
		{
			name:    "both modules import it",
			modules: map[string]string{"b.buzz": "import \"example/demo\";\nexport fun f(t: demo\\Thing?) > int { return demo\\answer; }"},
			entry:   "import \"example/demo\";\nimport \"b\";\nfun g(t: demo\\Thing?) > void { f(t); }",
		},
		{
			name:    "aliased module imports it",
			modules: map[string]string{"b.buzz": "import \"example/demo\";\nexport fun f(t: demo\\Thing?) > int { return demo\\answer; }"},
			entry:   "import \"example/demo\";\nimport \"b\" as bb;\nfun g(t: demo\\Thing?) > void { _ = bb\\f(t); }",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, src := range tc.modules {
				writeModule(t, dir, name, src)
			}
			ctx := context.Background()
			sess := NewSession(ctx, WithEmbedded())
			defer sess.Close()
			sess.SetIncludeDirs([]string{dir})
			demo := vmpackage.NewMap()
			demo.MapSet("answer", vmpackage.IntValue(42))
			sess.SetNativeModule("example/demo", demo)
			sess.DeclareModuleTypes("demo", "export object Thing { n: int = 0 }\nexport final answer: int = 0;")

			err := sess.Exec(ctx, tc.entry)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

// A REPL line sees the namespaces earlier lines imported.
func TestImport_EntryNamespaceOutlivesItsChunk(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	demo := vmpackage.NewMap()
	demo.MapSet("answer", vmpackage.IntValue(42))
	sess.SetNativeModule("example/demo", demo)
	sess.DeclareModuleTypes("demo", "export object Thing { n: int = 0 }\nexport final answer: int = 0;")

	require.NoError(t, sess.Exec(ctx, `import "example/demo";`))
	require.NoError(t, sess.Exec(ctx, "fun g(t: demo\\Thing?) > int { return demo\\answer; }"))
}

// A namespace no import in the module binds is BZZ1009, apart from BZZ1002 (the
// namespace is imported but declares no such type): the fix is an import line, not a
// declaration. The line is named when a registered native module binds the namespace.
func TestUnimportedNamespace(t *testing.T) {
	const fix = "; add `import \"example/demo\";`"
	for _, tc := range []struct {
		name, src string
		code      diagnostics.Code
		msg       string
	}{
		{"type annotation", `fun f(t: demo\Thing?) > void {}`, UnimportedNamespace, `undefined type "demo\Thing": no import binds demo in this module` + fix},
		{"object literal", `final t = demo\Thing{};`, UnimportedNamespace, `undefined type "demo\Thing": no import binds demo in this module` + fix},
		{"value", `final n = demo\answer;`, UnimportedNamespace, `undefined: demo\answer: no import binds demo in this module` + fix},
		{"unregistered namespace", `fun f(t: other\Thing?) > void {}`, UnimportedNamespace, `undefined type "other\Thing": no import binds other in this module`},
		{"imported, type missing", "import \"example/demo\";\nfun f(t: demo\\Nope?) > void {}", UndefinedType, `undefined type "demo\Nope": demo declares no type Nope`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			sess := NewSession(ctx, WithEmbedded())
			defer sess.Close()
			sess.SetNativeModule("example/demo", vmpackage.NewMap())
			sess.DeclareModuleTypes("demo", "export object Thing { n: int = 0 }\nexport final answer: int = 0;")

			err := sess.Exec(ctx, tc.src)
			d, ok := DiagnosticFromError(err)
			require.True(t, ok, "want a positioned diagnostic, got %v", err)
			assert.Equal(t, tc.code, d.Code)
			assert.Equal(t, tc.msg, d.Msg)
		})
	}
}

// Two registered modules binding the same name leave the import line unnamed rather
// than guess between them.
func TestUnimportedNamespace_AmbiguousPathNamesNoLine(t *testing.T) {
	ctx := context.Background()
	sess := NewSession(ctx, WithEmbedded())
	defer sess.Close()
	sess.SetNativeModule("a/demo", vmpackage.NewMap())
	sess.SetNativeModule("b/demo", vmpackage.NewMap())

	d, ok := DiagnosticFromError(sess.Exec(ctx, `final n = demo\answer;`))
	require.True(t, ok)
	assert.Equal(t, UnimportedNamespace, d.Code)
	assert.Equal(t, `undefined: demo\answer: no import binds demo in this module`, d.Msg)
}

// A builtin method takes a str where upstream declares one (obj.zig typedefs such
// as `extern fun startsWith(needle: str) > bool`), and a case is not its value.
func TestCheck_EnumPassedWhereABuiltinTakesStr(t *testing.T) {
	const decl = "enum<str> E { a = \"a\" }\n"
	for name, src := range map[string]string{
		"list append":    `final l = mut ["a"]; l.append(E.a);`,
		"list insert":    `final l = mut ["a"]; l.insert(0, value: E.a);`,
		"list join":      `final _s = ["a"].join(E.a);`,
		"map hasKey":     `final m = {"a": 1}; final _b = m.hasKey(E.a);`,
		"map remove":     `final m = mut {"a": 1}; final _r = m.remove(E.a);`,
		"str indexOf":    `final _i = "abc".indexOf(E.a);`,
		"str startsWith": `final _b = "abc".startsWith(E.a);`,
		"str endsWith":   `final _b = "abc".endsWith(E.a);`,
		"str split":      `final _p = "a,b".split(E.a);`,
		"str replace":    `final _p = "a,b".replace("a", with: E.a);`,
	} {
		t.Run(name, func(t *testing.T) {
			checkError(t, decl+src, "cannot pass E as argument")
		})
	}
	t.Run("its value passes", func(t *testing.T) {
		checkOK(t, decl+`final _b = "abc".startsWith(E.a.value); final l = mut ["a"]; l.append(E.a.value);`)
	})
	t.Run("a str where the enum is expected stays open", func(t *testing.T) {
		checkOK(t, decl+`final l = mut [E.a]; l.append("b");`)
	})
}

// Upstream reads a qualified name in a conformance list, so a module's object can
// conform to another module's protocol.
func TestCheck_QualifiedProtocolConformance(t *testing.T) {
	ctx := context.Background()
	compile := func(t *testing.T, src string) error {
		t.Helper()
		sess := NewSession(ctx, WithEmbedded())
		t.Cleanup(func() { _ = sess.Close() })
		sess.SetModuleDecls("shapes", `export protocol Drawable { fun draw() > str; }`)
		_, err := sess.Compile(src)
		return err
	}
	_, err := ParseEmbedded(`object<a\b\P, Q> X {}`)
	require.NoError(t, err, "a qualified protocol must parse")

	require.NoError(t, compile(t, `import "shapes";
object<shapes\Drawable> Box { fun draw() > str { return "box"; } }
fun show(d: shapes\Drawable) > str { return d.draw(); }
final _s = show(Box{});`))

	err = compile(t, `import "shapes"; object<shapes\Drawable> Box {}`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `object Box is declared as conforming to protocol shapes\Drawable but does not implement method "draw"`)
}

// Two modules may each declare a Named. An object conforms to the one it names:
// upstream interns a protocol on its module's qualifier and name.
func TestCheck_ProtocolConformanceIsByDeclaringModule(t *testing.T) {
	ctx := context.Background()
	const decls = `export protocol Named { fun name() > str; }
export fun greet(n: Named) > str { return n.name(); }`
	compile := func(t *testing.T, src string) error {
		t.Helper()
		sess := NewSession(ctx, WithEmbedded())
		t.Cleanup(func() { _ = sess.Close() })
		sess.SetModuleDecls("cats", decls)
		sess.SetModuleDecls("dogs", decls)
		_, err := sess.Compile(src)
		return err
	}
	const cat = `object<cats\Named> Cat { fun name() > str { return "cat"; } }
`

	t.Run("flat imports", func(t *testing.T) {
		const imports = `import "cats"; import "dogs";
`
		require.NoError(t, compile(t, imports+cat+`final _s = cats\greet(Cat{});`))
		err := compile(t, imports+cat+`final _s = dogs\greet(Cat{});`)
		require.Error(t, err, "a conformer of cats\\Named is no dogs\\Named")
		assert.Contains(t, err.Error(), `cannot pass Cat as argument "n" of type Named`)
		err = compile(t, imports+cat+`final _n: dogs\Named = Cat{};`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `cannot assign Cat to Named variable "_n"`)
	})

	t.Run("aliased imports", func(t *testing.T) {
		const imports = `import "cats" as c; import "dogs" as d;
`
		const aliased = `object<c\Named> Cat { fun name() > str { return "cat"; } }
`
		require.NoError(t, compile(t, imports+aliased+`final _s = c\greet(Cat{});`))
		err := compile(t, imports+aliased+`final _s = d\greet(Cat{});`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `cannot pass Cat as argument "n" of type Named`)
	})

	t.Run("the entry's own protocol is not a module's", func(t *testing.T) {
		const own = `import "cats" as c;
protocol Named { fun name() > str; }
object<Named> Mine { fun name() > str { return "mine"; } }
fun hail(n: Named) > str { return n.name(); }
`
		require.NoError(t, compile(t, own+`final _s = hail(Mine{});`))
		err := compile(t, own+`final _s = c\greet(Mine{});`)
		require.Error(t, err, "the entry's Named must not satisfy the module's")
		assert.Contains(t, err.Error(), `cannot pass Mine as argument "n" of type Named`)
		err = compile(t, own+`object<c\Named> Cat { fun name() > str { return "cat"; } }
final _s = hail(Cat{});`)
		require.Error(t, err, "the module's Named must not satisfy the entry's")
		assert.Contains(t, err.Error(), `cannot pass Cat as argument "n" of type Named`)
	})

	t.Run("a module's object conforms to that module's protocol", func(t *testing.T) {
		sess := NewSession(ctx, WithEmbedded())
		t.Cleanup(func() { _ = sess.Close() })
		sess.SetModuleDecls("cats", decls+`
export object<Named> Tabby { fun name() > str { return "tabby"; } }`)
		_, err := sess.Compile(`import "cats";
protocol Named { fun name() > str; }
fun hail(n: Named) > str { return n.name(); }
final _ok = cats\greet(cats\Tabby{});`)
		require.NoError(t, err)
		_, err = sess.Compile(`import "cats";
protocol Named { fun name() > str; }
fun hail(n: Named) > str { return n.name(); }
final _no = hail(cats\Tabby{});`)
		require.Error(t, err, "an imported object's bare conformance is never the importer's protocol")
		assert.Contains(t, err.Error(), `cannot pass Tabby as argument "n" of type Named`)
	})
}

// An object may conform to a protocol its own module imported under an alias
// the importer never binds. Only that module's compile resolves the alias.
func TestCheck_ImportedObjectConformsThroughItsOwnModulesImports(t *testing.T) {
	sess := NewSession(context.Background(), WithEmbedded())
	t.Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls("app", `export protocol Repository { fun name() > str; }
export fun hello(r: Repository) > str { return r.name(); }`)
	sess.SetModuleDecls("store", `import "app" as a;
export protocol Repository { fun size() > int; }
export fun count(r: Repository) > int { return r.size(); }
export object<a\Repository, Repository> Names {
    fun name() > str { return "ada"; }
    fun size() > int { return 1; }
}
export object<Repository> Sized { fun size() > int { return 2; } }`)
	const imports = `import "app" as app; import "store" as store;
`
	_, err := sess.Compile(imports + `final _h = app\hello(store\Names{});
final _c = store\count(store\Names{}) + store\count(store\Sized{});`)
	require.NoError(t, err)

	_, err = sess.Compile(imports + `final _h = app\hello(store\Sized{});`)
	require.Error(t, err, "store's own Repository is not app's")
	assert.Contains(t, err.Error(), `cannot pass Sized as argument "r" of type Repository`)
}

// Upstream is silent on two files sharing a namespace and a protocol name.
// They intern as one type there, so they are one here: no rule is added.
func TestCheck_ProtocolsOfOneNamespaceInTwoModulesAreOneTypeAsUpstream(t *testing.T) {
	sess := NewSession(context.Background(), WithEmbedded())
	t.Cleanup(func() { _ = sess.Close() })
	const decls = `namespace pets;
export protocol Named { fun name() > str; }
export fun greet(n: Named) > str { return n.name(); }`
	sess.SetModuleDecls("cats", decls)
	sess.SetModuleDecls("dogs", decls)
	_, err := sess.Compile(`import "cats" as c; import "dogs" as d;
object<c\Named> Cat { fun name() > str { return "cat"; } }
final _s = d\greet(Cat{});`)
	require.NoError(t, err)
}

// Upstream refuses a literal that leaves a field with no default unset
// (TypeChecker.zig, property_not_initialized); an optional field defaults to null.
func TestCheck_ObjectLiteralMissingRequiredField(t *testing.T) {
	checkError(t, `object O { a: str, b: int } final _o = O{ a = "x" };`, "Property `b` was not initialized and has no default value")
	checkOK(t, `object O { a: str = "", b: int?, static s: int = 1 } final _o = O{};`)
	checkOK(t, `object O { a: str } final _o = O{ a = "x" };`)

	t.Run("a module's object", func(t *testing.T) {
		ctx := context.Background()
		sess := NewSession(ctx, WithEmbedded())
		t.Cleanup(func() { _ = sess.Close() })
		sess.SetModuleDecls("host", `export object Site { file: str }`)
		_, err := sess.Compile(`import "host"; final _s = host\Site{};`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Property `file` was not initialized and has no default value")
		assert.Contains(t, err.Error(), string(ArgumentError))
	})
}

const resultDecl = `object Failure { message: str = "" }
object Result::<T> { value: T? = null, err: Failure? = null }
`

func TestGenericObjectFieldTakesTheInstanceArgument(t *testing.T) {
	checkOK(t, resultDecl+`
fun port() > Result::<int> { return Result::<int>{ value = 80 }; }
final r = port();
if (r.value -> v) { final _n: int = v + 1; }
if (r.err -> e) { final _m: str = e.message; }
final lst: Result::<[int]> = Result::<[int]>{ value = [1, 2] };
if (lst.value -> l) { final _first: int = l[0]; }
`)
	checkError(t, resultDecl+`final r = Result::<int>{ value = 1 }; if (r.value -> v) { final _s: str = v; }`,
		"cannot assign int to str")
}

func TestGenericObjectInstancesOfDifferentArgumentsMismatch(t *testing.T) {
	checkError(t, resultDecl+`fun f() > Result::<int> { return Result::<str>{ value = "nope" }; }`,
		"return type mismatch: got Result::<str>, want Result::<int>")
	checkError(t, resultDecl+`final _r: Result::<int> = Result::<str>{};`,
		"cannot assign Result::<str> to Result::<int>")
	checkError(t, resultDecl+`final _r = Result::<int>{ value = "nope" };`,
		"wrong property type: field Result.value is int, got str")
}

func TestGenericObjectMethodReturnTakesTheInstanceArgument(t *testing.T) {
	checkError(t, `object Box::<T> {
    item: T,
    fun get() > T { return this.item; }
}
final b = Box::<int>{ item = 1 };
final _s: str = b.get();`, "cannot assign int to str")
}

// A generic function's own parameters stay erased, so Result::<T> matches any instance.
func TestGenericObjectInsideAGenericFunctionStaysErased(t *testing.T) {
	checkOK(t, resultDecl+`
fun wrap::<T>(x: T) > Result::<T> { return Result::<T>{ value = x }; }
final _r: Result::<int> = wrap(1);
`)
}

func TestGenericObjectWithoutArgumentsMatchesAnyInstance(t *testing.T) {
	checkOK(t, resultDecl+`
fun f() > Result::<int> { return Result{}; }
final _raw: Result = Result::<str>{};
`)
}

func TestDiscardedValueWarns(t *testing.T) {
	for _, src := range []string{
		`fun f() > int { return 1; } f();`,
		`final x = 1; x + 1;`,
		`"text";`,
	} {
		got := typeWarnings(t, src)
		require.Len(t, got, 1, src)
		assert.Equal(t, DiscardedValue, got[0].Code)
		assert.Equal(t, SeverityWarning, got[0].Severity)
		assert.Contains(t, got[0].Msg, "discarded value of type `")
	}
}

func TestDiscardedValueStaysQuiet(t *testing.T) {
	for _, src := range []string{
		`fun f() > void {} f();`,
		`fun g() {} g();`,
		`var x = 1; x = 2;`,
		`fun f() > int { return 1; } _ = f();`,
		`null;`,
	} {
		assert.Empty(t, typeWarnings(t, src), src)
	}
}

func TestCheck_ExplicitTypeArgumentsFillTheDeclaredReturn(t *testing.T) {
	const decls = `object R::<T> { v: T? = null, }
fun mk::<T>(x: T) > R::<T> { return R::<T>{ v = x }; }
fun id::<T>(x: T) > T { return x; }
fun pair::<A, B>(a: A, b: B) > R::<B> { return R::<B>{ v = b }; }
`
	checkOK(t, decls+`fun f() > R::<int> { return mk::<int>(1); }`)
	checkOK(t, decls+`final r: R::<int> = mk::<int>(1); final n: int = id::<int>(2);`)
	checkOK(t, decls+`final r: R::<str> = pair::<int, str>(1, b: "b");`)
	checkError(t, decls+`final r: R::<str> = mk::<int>(1);`, "cannot assign")
	checkError(t, decls+`final r = mk::<int, str>(1);`, "wrong type argument count: got 2, want 1")
}

// Upstream Buzz accepts each write in the TestCheck_Write tests.
func TestCheck_WriteOptionalFieldAcceptsNull(t *testing.T) {
	checkOK(t, `object P { x: int? } final p = mut P{ x = 1 }; p.x = null;`)
}

func TestCheck_WriteAnyFieldAcceptsAnyValue(t *testing.T) {
	checkOK(t, `object P { x: any } final p = mut P{ x = 1 }; p.x = "s";`)
}

func TestCheck_WriteOptionalListAcceptsNull(t *testing.T) {
	checkOK(t, `final l: mut [int?] = mut [1]; l[0] = null; l.append(null); l.insert(0, value: null);`)
}

func TestCheck_WriteAnyListAcceptsAnyValue(t *testing.T) {
	checkOK(t, `final l: mut [any] = mut [1]; l[0] = "s"; l.append(2.5); l.insert(0, value: true);`)
}

func TestCheck_WriteUnannotatedEmptyListAcceptsAnyValue(t *testing.T) {
	checkOK(t, `final l = mut []; l.append("s"); l.append(1);`)
}

func TestCheck_WriteAnyMapAcceptsAnyValue(t *testing.T) {
	checkOK(t, `final m: mut {str: any} = mut {}; m["a"] = 1; m["b"] = "x"; final k: {str: any} = {"a": 1, "b": "s"};`)
}

func TestCheck_WriteAnyKeyMapAcceptsAnyKey(t *testing.T) {
	checkOK(t, `final m: mut {any: int} = mut {}; m["a"] = 1; m[2] = 3;`)
}

func TestCheck_WriteOptionalMapValueAcceptsNull(t *testing.T) {
	checkOK(t, `final m: mut {str: int?} = mut {}; m["a"] = null;`)
}

func TestCheck_WriteProtocolElementAcceptsConformingObject(t *testing.T) {
	checkOK(t, `protocol Named { fun name() > str; }
object<Named> A { fun name() > str { return "a"; } }
final l: mut [Named] = mut []; l.append(A{});
final m: mut {str: Named} = mut {}; m["a"] = A{};`)
}

func TestCheck_WriteGenericElementInsideGenericFunction(t *testing.T) {
	checkOK(t, `fun put::<T>(l: mut [T], v: T) > void { l[0] = v; l.append(v); }
final l: mut [int] = mut [0]; put::<int>(l, v: 1);`)
}

func TestCheck_WriteMutableValueIntoImmutableElement(t *testing.T) {
	checkOK(t, `final m: mut {str: [int]} = mut {}; m["a"] = mut [1]; final k: {str: int} = mut {"a": 1};`)
}

func TestCheck_WriteEnumCaseResolvesAgainstElementType(t *testing.T) {
	checkOK(t, `enum E { a, b } final l: mut [E] = mut []; l.append(.b); l.insert(0, value: .a); l[0] = .b;`)
}

func TestCheck_WriteObjectIntoOptionalField(t *testing.T) {
	checkOK(t, `object Q { a: int } object P { q: Q? } final p = mut P{ q = null }; p.q = Q{ a = 1 };`)
}

func TestCheck_WriteMapLiteralFitsExpectedMapType(t *testing.T) {
	checkOK(t, `fun f() > {str: int} { return {}; }
fun g(m: {str: int}) > void {}
g({"a": 1}); g({});
final k: {str: [int]} = {"a": [1], "b": []};`)
}

// crossImportModules is a spell-shaped module tree. mg exports a generic handle.
// go and ts export one each over their own enum. rsA declares namespace rs.
const crossImportModules = `
-- mg.buzz --
namespace mg;

export object Context {
    cwd: str = ".",
}

export object Record {
    stdout: str,
    code: int,
    ok: bool,
}

export object Spell::<T> {
    name: str,

    fun run(ctx: Context, op: T, args: [str] = []) > void {
    }

    fun capture(ctx: Context, op: T, args: [str] = [], allowFailure: bool = false) > Record {
        return Record{ stdout = "{args.len()}", code = 0, ok = allowFailure };
    }
}
-- go.buzz --
namespace go;

import "mg";

export enum<str> Op {
    goTest = "go-test",
    goBuild = "go-build",
    goVet = "go-vet",
}

export final spell = mg\Spell::<Op>{ name = "go" };
-- go2.buzz --
namespace go2;

import "mg";

export enum<str> Op {
    goVet = "go-vet",
}

fun make() > mg\Spell::<Op> {
    return mg\Spell::<Op>{ name = "go" };
}

export final spell = make();
-- ts.buzz --
namespace ts;

import "mg";

export enum<str> Op {
    tsc = "tsc",
    eslint = "eslint",
}

export final spell = mg\Spell::<Op>{ name = "typescript" };
-- rsA.buzz --
namespace rs;

export enum<str> Op {
    cargoTest = "cargo-test",
    clippy = "clippy",
}

export fun run(ctx: str, op: Op) > str {
    return "{ctx} {op.value}";
}

export object Spell {
    fun cargoTest(ctx: str) > void {}
}

export final spell = Spell{};
-- host.buzz --
namespace host;

export protocol Runnable {
    fun name() > str;
    fun run(ctx: str, op: str) > str;
}
`

// CrossImportSuite runs programs that use an imported module's types in a
// strict session. Each case names the error upstream Buzz gives the program.
type CrossImportSuite struct {
	suite.Suite
	dir string
}

func TestCrossImportSuite(t *testing.T) {
	suite.Run(t, new(CrossImportSuite))
}

func (s *CrossImportSuite) SetupTest() {
	s.dir = writeTxtar(s.T(), crossImportModules)
}

func (s *CrossImportSuite) exec(src string) (*Session, error) {
	ctx := context.Background()
	sess := NewSession(ctx)
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetIncludeDirs([]string{s.dir})
	return sess, sess.Exec(ctx, src)
}

func (s *CrossImportSuite) refuses(src, want string) {
	s.T().Helper()
	_, err := s.exec(`import "mg";
import "go";
import "ts";

final ctx = mg\Context{};
` + src)
	s.Require().Error(err, "the program is accepted")
	s.Contains(err.Error(), want)
}

// Gap 1: upstream infers .goTest from the parameter type of go\spell.run.
func (s *CrossImportSuite) TestEnumCaseInferredThroughImportedGenericMethod() {
	_, err := s.exec(`import "mg";
import "go";

final ctx = mg\Context{};
go\spell.run(ctx, op: .goTest);
go\spell.run(ctx, op: .goBuild, args: ["-race"]);
final vet = go\spell.capture(ctx, op: .goVet);
final mod = go\spell.capture(ctx, op: .goVet, allowFailure: true);
`)
	s.Require().NoError(err)
}

// Gap 2: an omitted args and allowFailure take their declared defaults. The
// export is a literal in go and the result of a typed function in go2.
func (s *CrossImportSuite) TestDefaultArgumentAppliedAcrossImport() {
	sess, err := s.exec(`import "mg";
import "go";
import "go2";

final ctx = mg\Context{};
final plain = go\spell.capture(ctx, op: .goVet);
final made = go2\spell.capture(ctx, op: go2\Op.goVet);
export final plainArgs = plain.stdout;
export final plainOk = plain.ok;
export final madeArgs = made.stdout;
export final madeOk = made.ok;
`)
	s.Require().NoError(err)
	exports := sess.Exports()
	s.Equal("0", exports["plainArgs"].AsString())
	s.False(exports["plainOk"].AsBool())
	s.Equal("0", exports["madeArgs"].AsString())
	s.False(exports["madeOk"].AsBool())
}

// Gap 3, upstream E9: Argument `allowFail` does not exists.
func (s *CrossImportSuite) TestImportedMethodRefusesUnknownLabel() {
	s.refuses(`final r = go\spell.capture(ctx, op: .goVet, allowFail: true);`, `unknown argument name "allowFail"`)
}

// Gap 3, upstream E9: Argument `allowFailure` does not exists. run has none.
func (s *CrossImportSuite) TestImportedMethodRefusesLabelOfAnotherMethod() {
	s.refuses(`go\spell.run(ctx, op: .goTest, allowFailure: true);`, `unknown argument name "allowFailure"`)
}

// Gap 3, upstream E8: Bad argument type: got type `str`, expected `[str]`.
func (s *CrossImportSuite) TestImportedMethodRefusesWrongArgumentType() {
	s.refuses(`go\spell.run(ctx, op: .goTest, args: "-race");`, `cannot pass str as argument "args" of type [str]`)
}

// Gap 3, upstream E4: Wrong variable type: got type `void`, expected `Record`.
func (s *CrossImportSuite) TestImportedMethodRefusesUsedVoidResult() {
	s.refuses(`final rec: mg\Record = go\spell.run(ctx, op: .goTest);`, "cannot assign void to Record")
}

// Gap 3, upstream E57: Property `walk` does not exists in object `Spell`.
func (s *CrossImportSuite) TestImportedObjectRefusesUnknownMethod() {
	s.refuses(`go\spell.walk(ctx);`, `object Spell has no field or method "walk"`)
}

// Gap 3, upstream E8: Bad argument type: got type `Op`, expected `Op`.
func (s *CrossImportSuite) TestImportedMethodRefusesAnotherModulesEnum() {
	s.refuses(`go\spell.run(ctx, op: ts\Op.tsc);`, `cannot pass Op as argument "op" of type Op`)
}

// Gap 3, upstream E8: Bad argument type: got type `str`, expected `Op`.
// Accepted, the program would dispatch go::null and exit 0.
func (s *CrossImportSuite) TestImportedMethodRefusesStringForEnum() {
	s.refuses(`go\spell.run(ctx, op: "go-test");`, `cannot pass str as argument "op" of type Op`)
}

// Gap 4: rsA.buzz declares namespace rs, so rs\ is the name upstream binds.
func (s *CrossImportSuite) TestUnaliasedImportIsTypedByDeclaredNamespace() {
	_, err := s.exec(`import "rsA";

final a = rs\run("ctx", op: .clippy);
final b = rs\run("ctx", op: rs\Op.clippy);
`)
	s.Require().NoError(err)

	_, err = s.exec(`import "rsA";

final a = rs\run("ctx", op: .clipy);
`)
	s.Require().Error(err, "upstream E90: Could not infer type for enum case `clipy`")
	s.Contains(err.Error(), `enum Op has no case "clipy"`)

	_, err = s.exec(`import "rsA";

final a = rs\run("ctx", op: "clippy");
`)
	s.Require().Error(err)
	s.Contains(err.Error(), `cannot pass str as argument "op" of type Op`)

	_, err = s.exec(`import "rsA";

rs\spell.cargoTset("ctx");
`)
	s.Require().Error(err)
	s.Contains(err.Error(), `has no field or method "cargoTset"`)

	_, err = s.exec(`import "rsA";

final rec: str = rs\spell.cargoTest("ctx");
`)
	s.Require().Error(err)
	s.Contains(err.Error(), "cannot assign void to str")
}

// Gap 5, upstream E60: Method not conforming to protocol.
func (s *CrossImportSuite) TestMethodWithWrongSignatureDoesNotSatisfyProtocol() {
	_, err := s.exec(`import "host";

object<host\Runnable> Spell {
    fun name() > str => "x";
    fun run(ctx: str, op: int) > str => "y";
}

final s = Spell{};
`)
	s.Require().Error(err)
	s.Contains(err.Error(), "method not conforming to protocol")

	_, err = s.exec(`import "host";

object<host\Runnable> Spell {
    fun name() > str => "x";
    fun run(ctx: str, op: str) > str => "y";
}

final s = Spell{};
`)
	s.Require().NoError(err)
}

// Gap 6, upstream E42: Bad list type: got type `Spell::<Op>`, expected `Spell::<Op>`.
func (s *CrossImportSuite) TestListOfTwoInstantiationsOfOneGenericIsRefused() {
	_, err := s.exec(`import "go";
import "ts";

final spells = [ go\spell, ts\spell ];
`)
	s.Require().Error(err)
	s.Contains(err.Error(), "bad list type")

	_, err = s.exec(`import "go";

final spells = [ go\spell, go\spell ];
`)
	s.Require().NoError(err)
}

func TestCheck_MatchEnumFieldSubjectExhaustive(t *testing.T) {
	checkOK(t, `enum E { a, b, c }
object O { k: E }
fun f(o: O) > str {
    return match (o.k) { .a -> "a", .b -> "b", .c -> "c" };
}`)
}

func TestCheck_MatchEnumFieldSubjectNonExhaustive(t *testing.T) {
	checkError(t, `enum E { a, b, c }
object O { k: E }
fun f(o: O) > str {
    return match (o.k) { .a -> "a", .b -> "b" };
}`, "missing case(s): c")
}

func TestCheck_MatchOptionalEnumSubjectBareCaseRefused(t *testing.T) {
	checkError(t, `enum E { a, b }
fun f(x: E?) > str {
    return match (x) { .a -> "a", .b -> "b", null -> "n" };
}`, "cannot infer which enum .a")
	checkError(t, `enum E { a, b }
fun f(x: E?) > str {
    return match (x) { .a -> "a", else -> "n" };
}`, "cannot infer which enum .a")
	checkError(t, `enum E { a, b }
object O { k: E? }
fun f(o: O) > str {
    return match (o.k) { .a -> "a", .b -> "b", null -> "n" };
}`, "cannot infer which enum .a")
}

func TestCheck_MatchOptionalEnumSubjectNeedsElse(t *testing.T) {
	checkError(t, `enum E { a, b }
fun f(x: E?) > str {
    return match (x) { E.a -> "a", E.b -> "b", null -> "n" };
}`, "an `else` branch is required")
}

func TestCheck_MatchOptionalEnumSubjectUnwrapped(t *testing.T) {
	checkOK(t, `enum E { a, b }
fun f(x: E?) > str {
    return match (x!) { .a -> "a", .b -> "b" };
}`)
	checkOK(t, `enum E { a, b }
fun f(x: E?) > str {
    return match (x) { E.a -> "a", E.b -> "b", else -> "n" };
}`)
	checkOK(t, `enum E { a, b }
fun f(x: E?) > str {
    if (x -> v) {
        return match (v) { .a -> "a", .b -> "b" };
    }
    return "n";
}`)
	checkOK(t, `enum E { a, b }
fun f(x: E?) > str {
    final y = x ?? E.a;
    return match (y) { .a -> "a", .b -> "b" };
}`)
}

func TestCheck_InlineIfBindingIsNotNull(t *testing.T) {
	checkOK(t, `fun f(x: int?) > int { return if (x -> v) v else 0; }`)
	checkOK(t, `fun f(x: any) > int { return if (x as v: int) v else 0; }`)
	checkOK(t, `fun f(v: int?) > int { return if (v -> v) v else 0; }`)
}

func TestCheck_InlineIfBindingKeepsTheNullReturnCheck(t *testing.T) {
	checkError(t, `fun f(x: int?) > int { return if (x -> v) v else null; }`, "return value is null")
	checkError(t, `fun f(x: any) > int { return if (x as v: int) v else null; }`, "return value is null")
	checkError(t, `fun f(x: int?, y: int?) > int { return if (x -> _v) y else 0; }`, `"y" is optional`)
	checkError(t, `fun f(v: int?) > int { return if (v -> v) v else v; }`, `"v" is optional`)
}

func TestCheck_InlineIfBindingHasTheConditionsType(t *testing.T) {
	checkError(t, `fun f(x: int?) > str { return if (x -> v) v else 0; }`, "got int, want str")
	checkError(t, `fun f(x: any) > str { return if (x as v: int) v else 0; }`, "got int, want str")
}

func TestCheck_InlineIfBindingIsOutOfScopeInElse(t *testing.T) {
	checkError(t, `fun f(x: int?) > int { return if (x -> v) v else v; }`, "undefined: v")
	checkError(t, `fun f(x: int?, b: bool) > int { return if (x -> v) v else if (b) v else 0; }`, "undefined: v")
}

const matchModuleSource = "namespace px;\n\nexport enum<str> Kind {\n    exited = \"exited\",\n    signaled = \"signaled\",\n}\n\nexport object Err {\n    kind: Kind,\n    code: int = 0,\n}\n"

func matchModuleSession(t *testing.T) *Session {
	t.Helper()
	dir := t.TempDir()
	writeModule(t, dir, "px.buzz", matchModuleSource)
	sess := NewSession(context.Background())
	t.Cleanup(func() { sess.Close() })
	sess.SetIncludeDirs([]string{dir})
	return sess
}

func TestCheck_MatchImportedEnumCasesExhaustive(t *testing.T) {
	sess := matchModuleSession(t)
	assert.Empty(t, sess.Diagnostics("import \"px\";\n\nfun say(kind: px\\Kind) > str {\n    return match (kind) {\n        px\\Kind.exited -> \"exited\",\n        px\\Kind.signaled -> \"signaled\",\n    };\n}\n"))
}

func TestCheck_MatchImportedEnumFieldSubjectExhaustive(t *testing.T) {
	sess := matchModuleSession(t)
	assert.Empty(t, sess.Diagnostics("import \"px\";\n\nfun say(e: px\\Err) > str {\n    return match (e.kind) {\n        px\\Kind.exited -> \"exited\",\n        px\\Kind.signaled -> \"signaled\",\n    };\n}\n"))
	assert.Empty(t, sess.Diagnostics("import \"px\";\n\nfun say(e: px\\Err) > str {\n    return match (e.kind) {\n        .exited -> \"exited\",\n        .signaled -> \"signaled\",\n    };\n}\n"))
	diags := sess.Diagnostics("import \"px\";\n\nfun say(e: px\\Err) > str {\n    return match (e.kind) {\n        px\\Kind.exited -> \"exited\",\n    };\n}\n")
	require.NotEmpty(t, diags)
	assert.Contains(t, diags[0].Msg, "missing case(s): signaled")
}

func TestCheck_MatchImportedEnumFieldOfUnwrappedOptional(t *testing.T) {
	sess := matchModuleSession(t)
	assert.Empty(t, sess.Diagnostics("import \"px\";\n\nobject Run { error: px\\Err? }\n\nfun say(ran: Run) > str {\n    final failed: px\\Err? = ran.error;\n    if (failed -> e) {\n        return match (e.kind) {\n            px\\Kind.exited -> \"exited\",\n            px\\Kind.signaled -> \"signaled\",\n        };\n    }\n    return \"none\";\n}\n"))
	assert.Empty(t, sess.Diagnostics("import \"px\";\n\nfun say(failed: px\\Err?) > str {\n    if (failed -> e) {\n        return match (e.kind) {\n            px\\Kind.exited -> \"exited\",\n            px\\Kind.signaled -> \"signaled\",\n        };\n    }\n    return \"none\";\n}\n"))
}

// sizedSuite checks programs over the sized integers `ints` exports.
type sizedSuite struct{ suite.Suite }

func TestSizedSuite(t *testing.T) { suite.Run(t, new(sizedSuite)) }

// compile compiles src on a session that provides ints.
func (s *sizedSuite) compile(src string) (*vmpackage.Chunk, error) {
	sess := NewSession(context.Background())
	provideInts(sess)
	return sess.Compile(src)
}

func (s *sizedSuite) refused(src, substr string) {
	s.T().Helper()
	_, err := s.compile(src)
	s.Require().Error(err)
	s.Contains(err.Error(), substr)
}

func (s *sizedSuite) TestADeclaredNameConflictsWithAnExport() {
	s.refused("import \"ints\";\nobject int64 { n: int = 1 }\n", `type "int64" is declared here and also exported`)
}

func (s *sizedSuite) TestNamesAreFreeWithoutTheImport() {
	sess := NewSession(context.Background())
	provideInts(sess)
	err := sess.Exec(context.Background(), "object int64 { n: int = 1 }\nfinal v = int64{};\nfinal __r = v is int64;\n")
	s.Require().NoError(err, "an upstream program keeps every name")
	s.Equal("true", sess.GetGlobal("__r").String(), "is matches the declared object")
	s.refused("final x: int64 = 1;\n", "int64")
}

func (s *sizedSuite) TestQualifiedNamesResolve() {
	_, err := s.compile("import \"ints\";\nfinal x: ints\\int64 = 1;\nfinal y: int64 = x;\n")
	s.NoError(err)
}

func (s *sizedSuite) TestNoImplicitIntWidening() {
	s.refused("import \"ints\";\nfinal n = 1;\nfinal x: int64 = n;\n", "convert it with `x as int64` (checked) or int64(x) (wrapping)")
}

func (s *sizedSuite) TestFoldOverflowIsAnError() {
	s.refused("import \"ints\";\nfinal x: int8 = 100 + 100;\n", "constant 200 overflows int8")
	s.refused("import \"ints\";\nfinal x: uint8 = -1;\n", "constant -1 overflows uint8")
	s.refused("import \"ints\";\nfinal x: int32 = 1 / 0;\n", "division by zero")
	_, err := s.compile("import \"ints\";\nfinal x: int8 = -128;\nfinal y: uint64 = 0xFFFF_FFFF_FFFF_FFFF;\n")
	s.NoError(err, "each type's whole range is writable")
}

func (s *sizedSuite) TestAnUnmarkedWideLiteralStaysAnError() {
	s.refused("final x = 140737488355328;\n", "int overflow")
}

func (s *sizedSuite) TestWrappingConversionTakesIntegersOnly() {
	s.refused("import \"ints\";\nfinal x = int64(1.5);\n", "convert a double with `x as int64`")
	s.refused("import \"ints\";\nfinal x = int64(\"1\");\n", "cannot convert str to int64")
}

func (s *sizedSuite) TestAnUncheckedProgramIsRefused() {
	prog, err := ParseEmbedded("import \"ints\";\nfinal x = 1;\n")
	s.Require().NoError(err)
	_, err = CompileWith(prog, CompileOptions{})
	s.ErrorContains(err, "must be type-checked")
}

// TestAFailedCheckedCastIsCaught converts a raw local that does not fit, in a
// called function, interpreted and native. The native run deopts on the check.
func (s *sizedSuite) TestAFailedCheckedCastIsCaught() {
	was := vmpackage.JITEnabled()
	defer vmpackage.SetJIT(was)
	const narrow = "import \"ints\";\nfun narrow() > uint8 {\n    final w: int64 = 300;\n    final r = w as uint8;\n    return r;\n}\n"
	for _, jit := range []bool{false, true} {
		vmpackage.SetJIT(jit)
		sess := NewSession(context.Background())
		provideInts(sess)
		err := sess.Exec(context.Background(), narrow+"fun caught() > str {\n    try {\n        return \"kept {narrow()}\";\n    } catch (e) {\n        return \"caught {e}\";\n    }\n}\nfinal __r = caught();\n")
		s.Require().NoError(err, "jit=%v", jit)
		s.Equal("caught buzz: int64 300 does not fit uint8", sess.GetGlobal("__r").String(), "jit=%v", jit)

		sess = NewSession(context.Background())
		provideInts(sess)
		err = sess.Exec(context.Background(), narrow+"final __r = narrow();\n")
		s.ErrorContains(err, "int64 300 does not fit uint8", "with no handler the run fails, jit=%v", jit)
	}
}

func (s *sizedSuite) TestAWideLiteralOnTheLeftTakesTheSizedType() {
	sess := NewSession(context.Background())
	provideInts(sess)
	err := sess.Exec(context.Background(), "import \"ints\";\nfinal x: int64 = 1;\nfinal __r = 140737488355328 + x;\n")
	s.Require().NoError(err)
	s.Equal("140737488355329", sess.GetGlobal("__r").String())
	s.refused("import \"ints\";\nfinal n = 1;\nfinal __r = 140737488355328 + n;\n", "int overflow")
}

func (s *sizedSuite) TestAForInitKeepsItsAnnotation() {
	sess := NewSession(context.Background())
	provideInts(sess)
	err := sess.Exec(context.Background(), "import \"ints\";\nfun sum(n: int64) > int64 {\n    var s: int64 = 0;\n    for (var i: int64 = 0; i < n; i = i + 1) {\n        s = s + i;\n    }\n    return s;\n}\nfinal __r = sum(5);\n")
	s.Require().NoError(err)
	s.Equal("10", sess.GetGlobal("__r").String())
}

func (s *sizedSuite) TestAConversionArgumentIsTypedOnItsOwn() {
	sess := NewSession(context.Background())
	provideInts(sess)
	err := sess.Exec(context.Background(), "import \"ints\";\nfinal n = 3;\nfinal __r: int32 = int32(n * 100000000);\n")
	s.Require().NoError(err)
	s.Equal("300000000", sess.GetGlobal("__r").String())
	s.refused("import \"ints\";\nfinal x = uint8(300);\n", "constant 300 overflows uint8")
}

// upstreamRefusalsSuite holds programs upstream Buzz refuses at compile time.
// Each test names the code upstream reports.
type upstreamRefusalsSuite struct{ suite.Suite }

func TestUpstreamRefusals(t *testing.T) { suite.Run(t, new(upstreamRefusalsSuite)) }

func (s *upstreamRefusalsSuite) refused(src, substr string) {
	s.T().Helper()
	errs := checkStrict(s.T(), src)
	for _, e := range errs {
		if strings.Contains(e.Msg, substr) {
			return
		}
	}
	s.Failf("not refused", "want an error containing %q, got:\n%s", substr, fmtErrors(errs))
}

// Upstream E28 "Optional doesn't have field access", at the `.code` of `failure.exit.code`.
func (s *upstreamRefusalsSuite) TestFieldReadThroughAnOptionalField() {
	s.refused(`import "buzz:std";

object Exit { code: int = 0 }
object Failure { exit: Exit? = null }

fun main() > void {
    final failed: Failure? = Failure{};
    if (failed -> failure) {
        std\print("exited {failure.exit.code}");
    }
}
`, "optional")
}

// Upstream E42 "Bad list type: got type `Captures`, expected `Runs`", at the second element.
func (s *upstreamRefusalsSuite) TestListOfTwoObjectTypes() {
	s.refused(`import "buzz:std";

object Runs { n: int = 0 }
object Captures { n: int = 0 }

fun main() > void {
    final mixed = [ Runs{}, Captures{} ];
    std\print("{mixed.len()}");
}
`, "Captures")
}

// Upstream E55 "A member with that name already exists.", at the method `code`.
func (s *upstreamRefusalsSuite) TestMethodNamedLikeAField() {
	s.refused(`import "buzz:std";

object Error {
    code: str = "",

    fun code() > str => this.code;
}

fun main() > void {
    std\print(Error{}.code());
}
`, "already")
}

// Upstream E66 "Return value: got type `Result::<int, OpError>`, expected `Result::<int, Failure>`".
func (s *upstreamRefusalsSuite) TestReturnAResultOfTheConcreteErrorAsOneOfTheProtocol() {
	s.refused(upstreamProtocolResult+`
fun target() > Result::<int, Failure> {
    return verb();
}

fun main() > void {
    std\print("{target().error != null}");
}
`, "Failure")
}

// Upstream E4 "Wrong variable type: got type `Result::<int, OpError>`, expected `Result::<int, Failure>`".
func (s *upstreamRefusalsSuite) TestBindAResultOfTheConcreteErrorToOneOfTheProtocol() {
	s.refused(upstreamProtocolResult+`
fun main() > void {
    final wide: Result::<int, Failure> = verb();
    std\print("{wide.error != null}");
}
`, "Failure")
}

// Upstream E28 "`generic type #18-1` is not field accessible", at the `.plain` of `f.plain()`.
func (s *upstreamRefusalsSuite) TestMethodCallOnAnUnboundGeneric() {
	s.refused(`import "buzz:std";

protocol Failure { fun plain() > Error; }
object<Failure> Error { message: str = "", fun plain() > Error => this; }

object Result::<T, E> { value: T? = null, error: E? = null }

fun message::<T, E>(r: Result::<T, E>) > str {
    final failed: E? = r.error;
    if (failed -> f) {
        return f.plain().message;
    }
    return "";
}

fun main() > void {
    std\print(message::<int, Error>(Result::<int, Error>{ error = Error{ message = "m" } }));
}
`, "generic type")
}

const upstreamProtocolResult = `import "buzz:std";

protocol Failure { fun plain() > Error; }
object<Failure> Error { message: str = "", fun plain() > Error => this; }
object<Failure> OpError { error: Error, fun plain() > Error => this.error; }

object Result::<T, E> { value: T? = null, error: E? = null }
fun err::<T, E>(error: E) > Result::<T, E> { return Result::<T, E>{ error = error }; }

fun verb() > Result::<int, OpError> {
    return err::<int, OpError>(OpError{ error = Error{ message = "exited 1" } });
}
`
