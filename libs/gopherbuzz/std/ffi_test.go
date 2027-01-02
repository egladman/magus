package std

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// findCC returns the path to a C compiler, skipping the test if none is found.
func findCC(t *testing.T) string {
	t.Helper()
	for _, c := range []string{"cc", "clang", "gcc"} {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	t.Skip("no C compiler on PATH")
	return ""
}

// compileLib compiles csrc into a shared library named lib<base> in a fresh temp
// dir and returns its path.
func compileLib(t *testing.T, cc, base, csrc string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, base+".c")
	require.NoError(t, os.WriteFile(src, []byte(csrc), 0o644))
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	lib := filepath.Join(dir, fmt.Sprintf("lib%s%s", base, ext))
	out, err := exec.Command(cc, "-shared", "-fPIC", "-o", lib, src).CombinedOutput()
	require.NoErrorf(t, err, "cc: %s", out)
	return lib
}

// TestZdefExternVar compiles a tiny C library with data symbols and verifies
// every extern binding mode end-to-end: scalar load, double load, char* load,
// pointer load, and address-of for an opaque (array/struct-like) symbol. The
// pointer symbol points at the opaque one, so the script can prove the two
// modes agree without the test hard-coding any address.
func TestZdefExternVar(t *testing.T) {
	if vm.GetFFIProvider() == nil {
		t.Skip("no FFI provider on this platform")
	}
	cc := findCC(t)
	lib := compileLib(t, cc, "exvar", `
int answer = 42;
double ratio = 0.5;
const char *greeting = "hello";
int storage[4] = {1, 2, 3, 4};
int *firstcell = storage;
`)

	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithFFI())
	defer sess.Close()
	Register(sess)

	script := fmt.Sprintf(`
final lib = zdef("%s",
    "extern int answer;"
    + "extern double ratio;"
    + "extern const char *greeting;"
    + "extern struct Opaque storage;"
    + "extern int *firstcell;");
export final answer = lib.answer;
export final ratio = lib.ratio;
export final greeting = lib.greeting;
export final agree = lib.firstcell == lib.storage;
`, lib)
	require.NoError(t, sess.Exec(ctx, script), "exec")
	exp := sess.Exports()
	answer := exp["answer"]
	assert.True(t, answer.IsInt(), "answer IsInt")
	assert.Equal(t, int64(42), answer.AsInt(), "answer")
	ratio := exp["ratio"]
	assert.True(t, ratio.IsFloat(), "ratio IsFloat")
	assert.Equal(t, 0.5, ratio.AsFloat(), "ratio")
	greeting := exp["greeting"]
	assert.True(t, greeting.IsString(), "greeting IsStr")
	assert.Equal(t, "hello", greeting.AsString(), "greeting")
	agree := exp["agree"]
	assert.True(t, agree.IsBool(), "agree IsBool")
	assert.True(t, agree.AsBool(), "firstcell (pointer load) != storage (address-of)")
}

// TestZdefPoint2DReturn verifies the by-value two-double struct return
// (CGPoint/NSPoint shape) end-to-end against a compiled fixture. purego
// builds the register-pair return path on amd64/arm64 (darwin and linux),
// which covers this checkout's CI as well as the macOS frameworks that
// motivated it (CGEventGetLocation).
func TestZdefPoint2DReturn(t *testing.T) {
	if vm.GetFFIProvider() == nil {
		t.Skip("no FFI provider on this platform")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("struct returns need amd64/arm64")
	}
	cc := findCC(t)
	lib := compileLib(t, cc, "pt", `
typedef struct { double x; double y; } pt;
pt locate(double x, double y) { pt p = { x * 2.0, y + 1.0 }; return p; }
`)

	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithFFI())
	defer sess.Close()
	Register(sess)

	script := fmt.Sprintf(`
final lib = zdef("%s", "CGPoint locate(double x, double y);");
final p = lib.locate(3.0, 4.0);
export final x = p["x"];
export final y = p["y"];
`, lib)
	require.NoError(t, sess.Exec(ctx, script), "exec")
	exp := sess.Exports()
	x := exp["x"]
	assert.True(t, x.IsFloat(), "x IsFloat")
	assert.Equal(t, 6.0, x.AsFloat(), "x")
	y := exp["y"]
	assert.True(t, y.IsFloat(), "y IsFloat")
	assert.Equal(t, 5.0, y.AsFloat(), "y")
}

// TestZdefRect4DReturn covers the 32-byte by-value struct return (CGRect
// shape): hidden sret pointer on amd64, four-register HFA on arm64.
func TestZdefRect4DReturn(t *testing.T) {
	if vm.GetFFIProvider() == nil {
		t.Skip("no FFI provider on this platform")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("struct returns need amd64/arm64")
	}
	cc := findCC(t)
	lib := compileLib(t, cc, "rect", `
typedef struct { double x; double y; double w; double h; } rect;
rect bounds(double offset) { rect r = { offset, offset + 1.0, 1920.0, 1080.0 }; return r; }
`)

	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithFFI())
	defer sess.Close()
	Register(sess)

	script := fmt.Sprintf(`
final lib = zdef("%s", "CGRect bounds(double offset);");
final r = lib.bounds(100.0);
export final ok = r["x"] == 100.0 and r["y"] == 101.0 and r["w"] == 1920.0 and r["h"] == 1080.0;
`, lib)
	require.NoError(t, sess.Exec(ctx, script), "exec")
	ok := sess.Exports()["ok"]
	assert.True(t, ok.IsBool(), "ok IsBool")
	assert.True(t, ok.AsBool(), "rect fields wrong")
}

// TestZdefZigDialect runs the upstream-style Zig declarations end-to-end:
// same fixture semantics as the C-dialect tests, declared as Zig.
func TestZdefZigDialect(t *testing.T) {
	if vm.GetFFIProvider() == nil {
		t.Skip("no FFI provider on this platform")
	}
	cc := findCC(t)
	lib := compileLib(t, cc, "zigd", `
int answer = 41;
int add(int a, int b) { return a + b; }
double halve(double x) { return x / 2.0; }
const char *greet(void) { return "hey"; }
`)

	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithFFI())
	defer sess.Close()
	Register(sess)

	script := fmt.Sprintf(`
final lib = zdef("%s",
    "fn add(a: c_int, b: c_int) c_int;"
    + "fn halve(x: f64) f64;"
    + "fn greet() [*:0]const u8;"
    + "var answer: c_int;");
export final sum = lib.add(20, 22);
export final half = lib.halve(9.0);
export final hello = lib.greet();
export final answer = lib.answer;
`, lib)
	require.NoError(t, sess.Exec(ctx, script), "exec")
	exp := sess.Exports()
	sum := exp["sum"]
	assert.True(t, sum.IsInt(), "sum IsInt")
	assert.Equal(t, int64(42), sum.AsInt(), "sum")
	half := exp["half"]
	assert.True(t, half.IsFloat(), "half IsFloat")
	assert.Equal(t, 4.5, half.AsFloat(), "half")
	hello := exp["hello"]
	assert.True(t, hello.IsString(), "hello IsStr")
	// "hey\x00", not "hey": a C string carries its terminator on the way back, the
	// same way ffi\cstr adds one on the way in, so a value that round-trips through C
	// compares equal to the one that went in. Upstream's ffi.buzz asserts exactly that
	// (`get_data_msg(data) == "bye world\000"`). This expectation predated the rule.
	assert.Equal(t, "hey\x00", hello.AsString(), "hello")
	answer := exp["answer"]
	assert.True(t, answer.IsInt(), "answer IsInt")
	assert.Equal(t, int64(41), answer.AsInt(), "answer")
}

// TestZdefZigStructs exercises the Zig dialect's extern-struct declarations:
// the layout binds as {size, align, offsets}, struct pointers pass by
// reference, and a two-f64 struct returns by value through the CGPoint path.
func TestZdefZigStructs(t *testing.T) {
	if vm.GetFFIProvider() == nil {
		t.Skip("no FFI provider on this platform")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("struct returns need amd64/arm64")
	}
	cc := findCC(t)
	lib := compileLib(t, cc, "zs", `
typedef struct { int id; double score; } rec;
typedef struct { double x; double y; } pt;
void rec_init(rec *r, int id, double score) { r->id = id; r->score = score; }
double rec_score(const rec *r) { return r->score; }
pt rec_at(double x) { pt p = { x, x * 2.0 }; return p; }
`)

	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithFFI())
	defer sess.Close()
	Register(sess)

	script := fmt.Sprintf("\nimport \"ffi\";\nfinal lib = zdef(\"%s\", `\n    const Rec = extern struct { id: c_int, score: f64 };\n    const Pt = extern struct { x: f64, y: f64 };\n    fn rec_init(r: *Rec, id: c_int, score: f64) void;\n    fn rec_score(r: *Rec) f64;\n    fn rec_at(x: f64) Pt;\n`);\nfinal lay = lib.Rec;\nfinal r = ffi\\alloc(lay[\"size\"]);\nlib.rec_init(r, 7, 9.5);\nexport final id = ffi\\read(r, lay[\"offsets\"][0], \"c_int\");\nexport final score = lib.rec_score(r);\nfinal p = lib.rec_at(3.0);\nexport final py = p[\"y\"];\n", lib)
	require.NoError(t, sess.Exec(ctx, script), "exec")
	exp := sess.Exports()
	id := exp["id"]
	assert.True(t, id.IsInt(), "id IsInt")
	assert.Equal(t, int64(7), id.AsInt(), "id")
	score := exp["score"]
	assert.True(t, score.IsFloat(), "score IsFloat")
	assert.Equal(t, 9.5, score.AsFloat(), "score")
	py := exp["py"]
	assert.True(t, py.IsFloat(), "py IsFloat")
	assert.Equal(t, 6.0, py.AsFloat(), "py")
}

// cLibSource is a tiny C library exercising every FFI capability: a scalar call,
// a float call, a pointer out-parameter, a by-reference struct, and a callback.
const cLibSource = `
#include <stdint.h>

int add(int a, int b) { return a + b; }
double scale(double x) { return x * 2.5; }

/* out-parameter: caller passes &out, we write through it */
void fill(int *out) { *out = 99; }

/* by-reference struct: { int32 id; double score } -> layout [0, 8], size 16 */
typedef struct { int32_t id; double score; } Rec;
void rec_init(Rec *r, int32_t id, double score) { r->id = id; r->score = score; }
int32_t rec_id(Rec *r) { return r->id; }

/* callback: apply a function pointer to x */
int apply(int (*f)(int), int x) { return f(x); }
`

// buildCLib compiles cLibSource into a shared object in a temp dir and returns its
// path, skipping the test if FFI is unsupported here or no C compiler is present.
func buildCLib(t *testing.T) string {
	t.Helper()
	if vm.GetFFIProvider() == nil {
		t.Skipf("FFI unsupported on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	cc := ""
	for _, c := range []string{"cc", "clang", "gcc"} {
		if p, err := exec.LookPath(c); err == nil {
			cc = p
			break
		}
	}
	if cc == "" {
		t.Skip("no C compiler (cc/clang/gcc) on PATH")
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "lib.c")
	require.NoError(t, os.WriteFile(src, []byte(cLibSource), 0o644))
	ext := "so"
	if runtime.GOOS == "darwin" {
		ext = "dylib"
	}
	out := filepath.Join(dir, "libffitest."+ext)
	cmd := exec.Command(cc, "-shared", "-fPIC", "-o", out, src)
	msg, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "compiling C lib:\n%s", msg)
	return out
}

// runBuzz executes src in a fresh std-enabled session and returns __r as a string.
func runBuzz(t *testing.T, src string) string {
	t.Helper()
	sess := buzz.NewSession(context.Background(), buzz.WithEmbedded(), buzz.WithFFI())
	defer func() { _ = sess.Close() }()
	Register(sess)
	require.NoErrorf(t, sess.Exec(context.Background(), src), "Exec\nsrc:\n%s", src)
	r, ok := sess.Globals()["__r"]
	require.Truef(t, ok, "__r not set by script:\n%s", src)
	return r.String()
}

func TestFFIScalarCall(t *testing.T) {
	lib := buildCLib(t)
	got := runBuzz(t, fmt.Sprintf(`
final lib = zdef("%s", "int add(int a, int b);");
final __r = lib.add(40, 2);
`, lib))
	assert.Equal(t, "42", got, "add(40,2)")
}

func TestFFIFloatCall(t *testing.T) {
	lib := buildCLib(t)
	got := runBuzz(t, fmt.Sprintf(`
final lib = zdef("%s", "double scale(double x);");
final __r = lib.scale(4.0);
`, lib))
	assert.Contains(t, []string{"10", "10.0"}, got, "scale(4.0) = %q, want 10", got)
}

func TestFFIPointerOutParam(t *testing.T) {
	lib := buildCLib(t)
	got := runBuzz(t, fmt.Sprintf(`
import "ffi";
final lib = zdef("%s", "void fill(int *out);");
final p = ffi\alloc(ffi\sizeOf("int"));
lib.fill(p);
final __r = ffi\read(p, 0, "int");
ffi\free(p);
`, lib))
	assert.Equal(t, "99", got, "fill out-param")
}

func TestFFIStructByReference(t *testing.T) {
	lib := buildCLib(t)
	// Build a Rec on the Buzz side, let C initialize it, read both fields back.
	got := runBuzz(t, fmt.Sprintf(`
import "ffi";
final lib = zdef("%s", "void rec_init(void *r, int id, double score); int rec_id(void *r);");
final lay = ffi\structLayout(["int", "double"]);
final r = ffi\alloc(lay["size"]);
lib.rec_init(r, 7, 9.5);
final id = ffi\read(r, lay["offsets"][0], "int");
final score = ffi\read(r, lay["offsets"][1], "double");
final viaC = lib.rec_id(r);
ffi\free(r);
final __r = "{id}/{score}/{viaC}";
`, lib))
	assert.Equal(t, "7/9.5/7", got, "struct-by-ref")
}

func TestFFICallback(t *testing.T) {
	lib := buildCLib(t)
	got := runBuzz(t, fmt.Sprintf(`
import "ffi";
final lib = zdef("%s", "int apply(void *f, int x);");
fun triple(n: int) > int { return n * 3; }
final cb = ffi\callback(triple, "int", ["int"]);
final __r = lib.apply(cb, 14);
`, lib))
	assert.Equal(t, "42", got, "apply(triple, 14)")
}

// C keeps the function's address where no mark can see it.
func TestFFICallbackOutlivesACollection(t *testing.T) {
	lib := buildCLib(t)
	ctx := t.Context()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithFFI(), buzz.WithCollection())
	defer func() { _ = sess.Close() }()
	Register(sess)
	before := vm.ReadCollectStats()
	require.NoError(t, sess.Exec(ctx, fmt.Sprintf(`
import "ffi";
final lib = zdef("%s", "int apply(void *f, int x);");
fun scaler(by: int) > int {
    return ffi\callback(fun (n: int) > int { return n * by; }, "int", ["int"]);
}
final cb = scaler(3);
for (var i = 0; i < 20000; i = i + 1) {
    final garbage = [i, i + 1];
    _ = garbage.len();
}
final got = lib.apply(cb, 14);
`, lib)))
	if vm.ReadHeapStats().Objects != 0 {
		require.Greater(t, vm.ReadCollectStats().Collections, before.Collections, "nothing collected, so nothing was tested")
	}

	assert.Equal(t, vm.IntValue(42), sess.GetGlobal("got"))
}

// TestFFILibmStillWorks guards the pre-existing libm path against regressions
// from the parser/type changes.
func TestFFILibmStillWorks(t *testing.T) {
	if vm.GetFFIProvider() == nil {
		t.Skip("FFI unsupported here")
	}
	if runtime.GOOS != "linux" {
		t.Skip("libm name resolution validated on linux")
	}
	got := runBuzz(t, `
import "std";
final lib = zdef("libm", "double sqrt(double x);");
final __r = std\toInt(lib.sqrt(9.0));
`)
	assert.Truef(t, strings.HasPrefix(got, "3"), "sqrt(9.0) = %q, want 3", got)
}
