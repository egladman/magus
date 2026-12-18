package vm

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetFFIProviderNoPanic(t *testing.T) {
	// GetFFIProvider may return nil on unsupported platforms; it must not panic.
	assert.NotPanics(t, func() { _ = GetFFIProvider() })
}

func TestSetGetFFIProviderRoundTrip(t *testing.T) {
	// Save whatever is currently installed.
	original := GetFFIProvider()
	t.Cleanup(func() { SetFFIProvider(original) })

	// Install a mock provider and verify it is returned by GetFFIProvider.
	mock := &mockFFIProvider{}
	SetFFIProvider(mock)
	assert.Equal(t, mock, GetFFIProvider(), "GetFFIProvider() after SetFFIProvider")
}

func TestSetFFIProviderNilClears(t *testing.T) {
	original := GetFFIProvider()
	t.Cleanup(func() { SetFFIProvider(original) })

	SetFFIProvider(nil)
	assert.Nil(t, GetFFIProvider(), "GetFFIProvider() after SetFFIProvider(nil)")
}

func TestRegisterFFIProviderIgnoresNil(t *testing.T) {
	original := GetFFIProvider()
	t.Cleanup(func() { SetFFIProvider(original) })

	// Set a known provider, then call RegisterFFIProvider with nil; the known
	// provider should remain.
	mock := &mockFFIProvider{}
	SetFFIProvider(mock)
	RegisterFFIProvider(nil)
	assert.Equal(t, mock, GetFFIProvider(), "GetFFIProvider() after RegisterFFIProvider(nil)")
}

func TestParseCDeclsEmptyInput(t *testing.T) {
	sigs, err := ParseCDecls("")
	require.NoError(t, err, "ParseCDecls('')")
	assert.Empty(t, sigs, "ParseCDecls('')")
}

func TestParseCDeclsWhitespaceOnly(t *testing.T) {
	sigs, err := ParseCDecls("   \n\t  ")
	require.NoError(t, err, "ParseCDecls(whitespace)")
	assert.Empty(t, sigs, "ParseCDecls(whitespace)")
}

func TestParseCDeclsSimpleVoidNoParams(t *testing.T) {
	sigs, err := ParseCDecls("void foo(void);")
	require.NoError(t, err, "ParseCDecls")
	require.Len(t, sigs, 1, "ParseCDecls")
	sig := sigs[0]
	assert.Equal(t, "foo", sig.Name)
	assert.Equal(t, CVoid, sig.Ret)
	assert.Empty(t, sig.Params)
}

func TestParseCDeclsIntParam(t *testing.T) {
	sigs, err := ParseCDecls("int add(int a, int b);")
	require.NoError(t, err, "ParseCDecls")
	require.Len(t, sigs, 1, "ParseCDecls")
	sig := sigs[0]
	assert.Equal(t, "add", sig.Name)
	assert.Equal(t, CInt, sig.Ret)
	require.Len(t, sig.Params, 2)
	assert.Equal(t, CInt, sig.Params[0].Type)
}

func TestParseCDeclsMultipleDecls(t *testing.T) {
	sigs, err := ParseCDecls("void foo(void); int bar(int x);")
	require.NoError(t, err, "ParseCDecls")
	assert.Len(t, sigs, 2, "ParseCDecls")
}

func TestParseCDeclsDoubleReturn(t *testing.T) {
	sigs, err := ParseCDecls("double sqrt(double x);")
	require.NoError(t, err, "ParseCDecls")
	require.Len(t, sigs, 1, "ParseCDecls")
	assert.Equal(t, CDouble, sigs[0].Ret)
}

// mockFFIProvider satisfies the FFIProvider interface for testing.
type mockFFIProvider struct{}

func (m *mockFFIProvider) OpenLibrary(libname string, sigs []CFuncSig) (Value, error) {
	return NewMap(), nil
}

// These tests exercise the portable FFI API: the C-decl parser and the
// provider boundary. They run on every platform, purego or not.

func TestParseCDecls(t *testing.T) {
	sigs, err := ParseCDecls("double sqrt(double x); int abs(int v); void srand(unsigned seed);")
	require.NoError(t, err)
	require.Len(t, sigs, 3)
	assert.Equal(t, "sqrt", sigs[0].Name, "sqrt sig wrong: %+v", sigs[0])
	assert.Equal(t, CDouble, sigs[0].Ret, "sqrt sig wrong: %+v", sigs[0])
	require.Len(t, sigs[0].Params, 1, "sqrt sig wrong: %+v", sigs[0])
	assert.Equal(t, CDouble, sigs[0].Params[0].Type, "sqrt sig wrong: %+v", sigs[0])
	assert.Equal(t, "abs", sigs[1].Name, "abs sig wrong: %+v", sigs[1])
	assert.Equal(t, CInt, sigs[1].Ret, "abs sig wrong: %+v", sigs[1])
	assert.Equal(t, CInt, sigs[1].Params[0].Type, "abs sig wrong: %+v", sigs[1])
	assert.Equal(t, "srand", sigs[2].Name, "srand sig wrong: %+v", sigs[2])
	assert.Equal(t, CVoid, sigs[2].Ret, "srand sig wrong: %+v", sigs[2])
	assert.Equal(t, CUint, sigs[2].Params[0].Type, "srand sig wrong: %+v", sigs[2])
}

func TestParseCDeclsCharPtr(t *testing.T) {
	sigs, err := ParseCDecls("char* getenv(final char* name);")
	require.NoError(t, err)
	assert.Equal(t, CCharPtr, sigs[0].Ret, "getenv sig wrong: %+v", sigs[0])
	assert.Equal(t, CCharPtr, sigs[0].Params[0].Type, "getenv sig wrong: %+v", sigs[0])
}

func TestParseCDeclsExternVar(t *testing.T) {
	sigs, err := ParseCDecls(
		"extern void *kBoolTrue;" +
			"extern const char *greeting;" +
			"extern int answer;" +
			"extern struct Callbacks kCallbacks;" +
			"double sqrt(double x);")
	require.NoError(t, err)
	require.Len(t, sigs, 5)
	assert.True(t, sigs[0].IsVar, "kBoolTrue sig wrong: %+v", sigs[0])
	assert.Equal(t, "kBoolTrue", sigs[0].Name, "kBoolTrue sig wrong: %+v", sigs[0])
	assert.Equal(t, CVoidPtr, sigs[0].Ret, "kBoolTrue sig wrong: %+v", sigs[0])
	assert.True(t, sigs[1].IsVar, "greeting sig wrong: %+v", sigs[1])
	assert.Equal(t, "greeting", sigs[1].Name, "greeting sig wrong: %+v", sigs[1])
	assert.Equal(t, CCharPtr, sigs[1].Ret, "greeting sig wrong: %+v", sigs[1])
	assert.True(t, sigs[2].IsVar, "answer sig wrong: %+v", sigs[2])
	assert.Equal(t, "answer", sigs[2].Name, "answer sig wrong: %+v", sigs[2])
	assert.Equal(t, CInt, sigs[2].Ret, "answer sig wrong: %+v", sigs[2])
	assert.Equal(t, "int", sigs[2].VarTypeName, "answer sig wrong: %+v", sigs[2])
	assert.True(t, sigs[3].IsVar, "kCallbacks sig wrong: %+v", sigs[3])
	assert.Equal(t, "kCallbacks", sigs[3].Name, "kCallbacks sig wrong: %+v", sigs[3])
	assert.Equal(t, CAddr, sigs[3].Ret, "kCallbacks sig wrong: %+v", sigs[3])
	assert.False(t, sigs[4].IsVar, "sqrt sig wrong: %+v", sigs[4])
	assert.Equal(t, "sqrt", sigs[4].Name, "sqrt sig wrong: %+v", sigs[4])
}

func TestParseCDeclsExternVarErrors(t *testing.T) {
	_, err := ParseCDecls("extern int;")
	assert.Error(t, err, "extern without a name should fail")
	_, err = ParseCDecls("int loose;")
	assert.Error(t, err, "a variable without the extern keyword should fail")
}

func TestParseCDeclsPoint2D(t *testing.T) {
	sigs, err := ParseCDecls("CGPoint CGEventGetLocation(void *event); NSPoint mouseLocation(void);")
	require.NoError(t, err)
	assert.Equal(t, CPoint2D, sigs[0].Ret, "point returns wrong: %+v", sigs)
	assert.Equal(t, CPoint2D, sigs[1].Ret, "point returns wrong: %+v", sigs)
	_, err = ParseCDecls("void use(CGPoint p);")
	assert.Error(t, err, "by-value struct parameter should be rejected with advice")
}

func TestParseZigDecls(t *testing.T) {
	sigs, err := ParseZigDecls(
		"fn add(a: c_int, b: c_int) c_int;" +
			"fn sqrt(x: f64) f64;" +
			"fn hello(name: [*:0]const u8) void;" +
			"fn open(path: [*:0]const u8, out: **anyopaque, flags: ?*anyopaque) c_int;" +
			"fn location(event: *anyopaque) CGPoint;" +
			"var kCFBooleanTrue: *anyopaque;" +
			"var kCallbacks: anyopaque;")
	require.NoError(t, err)
	require.Len(t, sigs, 7)
	assert.Equal(t, CInt, sigs[0].Ret, "add sig wrong: %+v", sigs[0])
	require.Len(t, sigs[0].Params, 2, "add sig wrong: %+v", sigs[0])
	assert.Equal(t, CInt, sigs[0].Params[0].Type, "add sig wrong: %+v", sigs[0])
	assert.Equal(t, CDouble, sigs[1].Ret, "sqrt sig wrong: %+v", sigs[1])
	assert.Equal(t, CDouble, sigs[1].Params[0].Type, "sqrt sig wrong: %+v", sigs[1])
	assert.Equal(t, CVoid, sigs[2].Ret, "hello sig wrong: %+v", sigs[2])
	assert.Equal(t, CCharPtr, sigs[2].Params[0].Type, "hello sig wrong: %+v", sigs[2])
	assert.Equal(t, CVoidPtr, sigs[3].Params[1].Type, "open pointer params wrong: %+v", sigs[3])
	assert.Equal(t, CVoidPtr, sigs[3].Params[2].Type, "open pointer params wrong: %+v", sigs[3])
	assert.Equal(t, CPoint2D, sigs[4].Ret, "location sig wrong: %+v", sigs[4])
	assert.True(t, sigs[5].IsVar, "kCFBooleanTrue var wrong: %+v", sigs[5])
	assert.Equal(t, CVoidPtr, sigs[5].Ret, "kCFBooleanTrue var wrong: %+v", sigs[5])
	assert.True(t, sigs[6].IsVar, "kCallbacks address-of var wrong: %+v", sigs[6])
	assert.Equal(t, CAddr, sigs[6].Ret, "kCallbacks address-of var wrong: %+v", sigs[6])
}

func TestZigDeclSniffing(t *testing.T) {
	zig := "fn add(a: c_int) c_int;"
	c := "int add(int a);"
	cExtern := "extern void *kFoo;"
	zigVar := "var kFoo: *anyopaque;"
	for src, isZig := range map[string]bool{zig: true, c: false, cExtern: false, zigVar: true} {
		// parse through both entries to ensure each dialect accepts its own
		if isZig {
			_, err := ParseZigDecls(src)
			require.NoErrorf(t, err, "zig dialect rejected %q", src)
		} else {
			_, err := ParseCDecls(src)
			require.NoErrorf(t, err, "c dialect rejected %q", src)
		}
	}
}
