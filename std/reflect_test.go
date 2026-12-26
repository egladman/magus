package std

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImplName(t *testing.T) {
	topName := implementationName(Method{Impl: StringsCompare})
	assert.Equal(t, "std.StringsCompare", topName)

	var recv methodReceiver
	mvName := implementationName(Method{Impl: recv.Method})
	assert.Contains(t, mvName, "methodReceiver")
	assert.True(t, strings.HasSuffix(mvName, "-fm"), "method value name %q should end in -fm", mvName)

	assert.Contains(t, implementationName(Method{Impl: makeClosure()}), ".func")
	assert.Contains(t, implementationName(Method{Impl: genericFunc[int]}), "[...]")
	assert.Equal(t, "", implementationName(Method{Impl: nil}))
	assert.Equal(t, "", implementationName(Method{Impl: 42}))
}

func TestBareName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"std.StringsCompare", "StringsCompare"}, {"std.StringsCompare-fm", "StringsCompare-fm"},
		{"std.glob.func1", "glob.func1"}, {"std.GenericFunc[...]", "GenericFunc[...]"},
		{"NoQualifier", "NoQualifier"}, {"", ""},
	} {
		assert.Equalf(t, tc.want, bareName(tc.in), "bareName(%q)", tc.in)
	}
}

func TestMethodFuncName(t *testing.T) {
	assert.Equal(t, "StringsCompare", MethodFuncName(Method{Impl: StringsCompare}))
	assert.Equal(t, "", MethodFuncName(Method{Impl: nil}))
}

func TestCamelCase(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"glob", "glob"}, {"read_file", "readFile"}, {"has_charm", "hasCharm"},
		{"a_b_c", "aBC"}, {"hmac_sha256_hex", "hmacSha256Hex"},
		{"trailing_", "trailing"}, {"double__under", "doubleUnder"}, {"", ""},
	} {
		assert.Equalf(t, tc.want, CamelCase(tc.in), "CamelCase(%q)", tc.in)
	}
}

type methodReceiver struct{}

func (methodReceiver) Method() {}

func makeClosure() func() { return func() {} }

func genericFunc[T any]() {}

// TestMethodSource resolves an Impl back to the file it is defined in, which is
// what links a generated doc page to the code.
func TestMethodSource(t *testing.T) {
	// go test's cwd is this package dir, regardless of -trimpath.
	repoRoot, err := filepath.Abs("..")
	require.NoError(t, err)

	for _, impl := range []any{nil, 42} {
		assert.Emptyf(t, MethodSource(Method{Impl: impl}, repoRoot), "MethodSource(Impl=%v)", impl)
	}

	file := MethodSource(Method{Impl: StringsCompare}, repoRoot)
	if file == "" {
		t.Skip("built with -trimpath: no absolute path to relativize")
	}
	assert.Equal(t, "std/strings.go", file)

	// A file outside repoRoot relativizes to a "..' path and is reported as unknown
	// rather than as a path escaping the tree.
	assert.Empty(t, MethodSource(Method{Impl: StringsCompare}, t.TempDir()))
}

func TestFieldFuncName(t *testing.T) {
	assert.Equal(t, "covResolverContext", FieldFuncName(Field{Resolver: covResolverContext}))
	assert.Empty(t, FieldFuncName(Field{}))
}

func TestFieldResolverTakesCtx(t *testing.T) {
	assert.True(t, FieldResolverTakesContext(Field{Resolver: covResolverContext}))
	assert.False(t, FieldResolverTakesContext(Field{Resolver: covResolverBare}))
	assert.False(t, FieldResolverTakesContext(Field{}))
}

// TestImplPackage covers the qualifier codegen writes at the call site. It stops
// assuming every Impl lives in package std, so the assertion is on the pair rather
// than on the identifier alone.
func TestImplPackage(t *testing.T) {
	path, ident := MethodImplementationPackage(Method{Impl: StringsCompare})
	assert.True(t, strings.HasSuffix(path, "/std"), "import path %q should end at the std package", path)
	assert.Equal(t, "std", ident)

	path, ident = FieldResolverPackage(Field{Resolver: covResolverContext})
	assert.True(t, strings.HasSuffix(path, "/std"), "import path %q should end at the std package", path)
	assert.Equal(t, "std", ident)

	for _, impl := range []any{nil, 42} {
		p, i := MethodImplementationPackage(Method{Impl: impl})
		assert.Emptyf(t, p, "MethodImplPackage(Impl=%v) path", impl)
		assert.Emptyf(t, i, "MethodImplPackage(Impl=%v) ident", impl)
	}
	p, i := FieldResolverPackage(Field{})
	assert.Empty(t, p)
	assert.Empty(t, i)
}
