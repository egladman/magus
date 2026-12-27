package std

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/testkit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestMain(m *testing.M) {
	// magusfile-api-generate rewrites the std API lock through this variable.
	testkit.Main(m, "UPDATE_STD_API_LOCK")
}

// withSecrets gives a context the resolver main installs in production; output
// capture refuses to run without one.
func withSecrets(ctx context.Context) context.Context {
	return testkit.WithEnvResolver(ctx)
}

// The covImpl* functions below are Method Impls and Field Resolvers of every shape
// validateMethod and validateField accept or reject. They are package-level rather
// than closures because implementationName and implementationPackage read the runtime function name,
// which a closure spells as ".funcN".

func covImplementationStringString(_ context.Context, _ string) (string, error) { return "", nil }

func covImplementationVariadic(_ context.Context, _ ...string) (string, error) { return "", nil }

func covImplementationNoContext(_ string) (string, error) { return "", nil }

func covImplementationNoReturn(_ context.Context) {}

func covImplementationTwoStrings(_ context.Context) (string, string) { return "", "" }

func covResolverContext(_ context.Context) (string, error) { return "", nil }

func covResolverBare() (string, error) { return "", nil }

// TestValidateModuleAcceptsWellFormedDeclarations covers the shapes the registry
// lets through: a plain method, a variadic one, an Extern with no Impl, a namespace of
// Externs, and both Field Resolver arities.
func TestValidateModuleAcceptsWellFormedDeclarations(t *testing.T) {
	tests := []struct {
		name string
		mod  Module
	}{
		{
			name: "method with one arg and one return",
			mod: Module{Name: "covok", Methods: []Method{{
				Name: "f", Args: []Arg{{Name: "a"}},
				Returns: []Ret{{}}, Impl: covImplementationStringString,
			}}},
		},
		{
			name: "variadic method",
			mod: Module{Name: "covok", Methods: []Method{{
				Name: "f", Args: []Arg{{Name: "parts", Variadic: true}},
				Returns: []Ret{{}}, Impl: covImplementationVariadic,
			}}},
		},
		{
			name: "extern method carries no Impl",
			mod:  Module{Name: "covok", Methods: []Method{{Name: "f", Extern: (func(context.Context) error)(nil)}}},
		},
		{
			name: "namespace of externs",
			mod: Module{Name: "covok", Namespaces: []Namespace{{
				Name: "ns", Methods: []Method{{Name: "f", Extern: (func(context.Context) error)(nil)}},
			}}},
		},
		{
			name: "field resolver taking a context",
			mod:  Module{Name: "covok", Fields: []Field{{Name: "v", Resolver: covResolverContext}}},
		},
		{
			name: "field resolver taking nothing",
			mod:  Module{Name: "covok", Fields: []Field{{Name: "v", Resolver: covResolverBare}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, ValidateModule(tc.mod))
		})
	}
}

// TestValidateModuleRejectsMismatchedDeclarations walks every rejection
// validateModule can produce. Each case asserts the message names WHICH member is
// wrong as well as what is wrong with it: the error surfaces as a panic while the
// registry builds, where the member name is the only thing locating the mistake.
func TestValidateModuleRejectsMismatchedDeclarations(t *testing.T) {
	method := func(m Method) Module { return Module{Name: "covbad", Methods: []Method{m}} }
	field := func(f Field) Module { return Module{Name: "covbad", Fields: []Field{f}} }

	tests := []struct {
		name string
		mod  Module
		want string
	}{
		{
			name: "extern carrying an Impl",
			mod:  method(Method{Name: "f", Extern: (func(context.Context) error)(nil), Impl: covImplementationStringString}),
			want: "method is Extern but carries an Impl",
		},
		{
			name: "nil Impl",
			mod:  method(Method{Name: "f"}),
			want: "method Impl must not be nil",
		},
		{
			name: "Impl is not a function",
			mod:  method(Method{Name: "f", Impl: 42}),
			want: "method Impl must be a function, got int",
		},
		{
			name: "Impl takes no arguments at all",
			mod:  method(Method{Name: "f", Impl: func() error { return nil }}),
			want: "method Impl must take context.Context as first arg",
		},
		{
			name: "Impl first arg is not a context",
			mod:  method(Method{Name: "f", Args: []Arg{{Name: "a"}}, Returns: []Ret{{}}, Impl: covImplementationNoContext}),
			want: "method Impl first arg must be context.Context, got string",
		},
		{
			name: "declared variadic but Impl is not",
			mod:  method(Method{Name: "f", Args: []Arg{{Name: "a", Variadic: true}}, Returns: []Ret{{}}, Impl: covImplementationStringString}),
			want: "declaration says variadic but Impl is not variadic",
		},
		{
			name: "Impl is variadic but the declaration is not",
			mod:  method(Method{Name: "f", Args: []Arg{{Name: "a"}}, Returns: []Ret{{}}, Impl: covImplementationVariadic}),
			want: "method Impl is variadic but declaration has no variadic arg",
		},
		{
			name: "arg count disagrees",
			mod:  method(Method{Name: "f", Returns: []Ret{{}}, Impl: covImplementationStringString}),
			want: "method Impl takes 2 args, declaration has 1 (incl. ctx)",
		},
		{
			name: "Impl returns nothing",
			mod:  method(Method{Name: "f", Impl: covImplementationNoReturn}),
			want: "method Impl must return error as last value",
		},
		{
			name: "last return is not an error",
			mod:  method(Method{Name: "f", Impl: func(_ context.Context) string { return "" }}),
			want: "method Impl last return must be error, got string",
		},
		{
			name: "return count disagrees",
			mod:  method(Method{Name: "f", Args: []Arg{{Name: "a"}}, Impl: covImplementationStringString}),
			want: "method Impl has 1 non-error returns, declaration has 0",
		},
		{
			name: "namespace with no methods",
			mod:  Module{Name: "covbad", Namespaces: []Namespace{{Name: "ns"}}},
			want: `namespace "ns" declares no methods`,
		},
		{
			name: "namespace method that is not Extern",
			mod: Module{Name: "covbad", Namespaces: []Namespace{{
				Name: "ns", Methods: []Method{{Name: "f", Args: []Arg{{Name: "a"}}, Returns: []Ret{{}}, Impl: covImplementationStringString}},
			}}},
			want: `namespace "ns" method "f" must be Extern`,
		},
		{
			name: "namespace method that is Extern and carries an Impl",
			mod: Module{Name: "covbad", Namespaces: []Namespace{{
				Name: "ns", Methods: []Method{{Name: "f", Extern: (func(context.Context) error)(nil), Impl: covImplementationStringString}},
			}}},
			want: `namespace "ns" method "f": method is Extern but carries an Impl`,
		},
		{
			name: "nil field resolver",
			mod:  field(Field{Name: "v"}),
			want: `field "v": field Resolver must not be nil`,
		},
		{
			name: "field resolver is not a function",
			mod:  field(Field{Name: "v", Resolver: "nope"}),
			want: "field Resolver must be a function, got string",
		},
		{
			name: "field resolver takes two arguments",
			mod:  field(Field{Name: "v", Resolver: covImplementationStringString}),
			want: "field Resolver must take 0 or 1 args (ctx), got 2",
		},
		{
			name: "field resolver's single argument is not a context",
			mod:  field(Field{Name: "v", Resolver: covImplementationNoContext}),
			want: "field Resolver single arg must be context.Context, got string",
		},
		{
			name: "field resolver returns one value",
			mod:  field(Field{Name: "v", Resolver: func(_ context.Context) string { return "" }}),
			want: "field Resolver must return (T, error), got 1 returns",
		},
		{
			name: "field resolver's second return is not an error",
			mod:  field(Field{Name: "v", Resolver: covImplementationTwoStrings}),
			want: "field Resolver second return must be error, got string",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateModule(tc.mod)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// A protocol argument is accepted on a method that takes `any` and names one of
// the module's Protocols, whose methods each hold a signature.
func TestValidateModuleChecksAProtocolArgument(t *testing.T) {
	takesAny := (func(context.Context, any) error)(nil)
	takesString := (func(context.Context, string) error)(nil)
	sink := Method{Name: "f", Args: []Arg{{Name: "a", Protocol: "P"}}, Extern: takesAny}
	protocol := Protocol{Name: "P", Methods: []Method{{Name: "m", Args: []Arg{{Name: "a"}}, Extern: takesString}}}

	require.NoError(t, ValidateModule(Module{Name: "covok", Methods: []Method{sink}, Protocols: []Protocol{protocol}}))

	err := ValidateModule(Module{Name: "covbad", Methods: []Method{sink}})
	require.ErrorContains(t, err, `method "f": arg a: protocol "P" is not one of the module's Protocols`)

	sink.Extern = takesString
	err = ValidateModule(Module{Name: "covbad", Methods: []Method{sink}, Protocols: []Protocol{protocol}})
	require.ErrorContains(t, err, `method "f": arg a: protocol "P" needs an argument of type any, got string`)
}

// A protocol method has no Impl, so its types are read from its Extern. That
// signature is checked as any other is.
func TestValidateModuleRequiresAProtocolMethodSignature(t *testing.T) {
	err := ValidateModule(Module{Name: "covbad", Protocols: []Protocol{{Name: "P", Methods: []Method{{Name: "m"}}}}})
	require.ErrorContains(t, err, `protocol "P" method "m" must hold its signature in Extern`)

	err = ValidateModule(Module{Name: "covbad", Protocols: []Protocol{{
		Name: "P", Methods: []Method{{Name: "m", Args: []Arg{{Name: "a"}}, Extern: (func(context.Context) error)(nil)}},
	}}})
	require.ErrorContains(t, err, `protocol "P" method "m": method Impl takes 1 args, declaration has 2 (incl. ctx)`)
}

// TestIndexModulesPanicsRatherThanIndexingABadModule covers both of the registry's
// refusals. It indexes a throwaway list, so the real registry is untouched.
func TestIndexModulesPanicsRatherThanIndexingABadModule(t *testing.T) {
	assert.PanicsWithValue(t, `host: duplicate module registration: "uuid"`, func() {
		indexModules([]Module{{Name: "uuid"}, {Name: "uuid"}})
	}, "a second module under a live name must not silently replace it")

	assert.Panics(t, func() {
		indexModules([]Module{{Name: "zzz-cov-never-registered", Methods: []Method{{Name: "f"}}}})
	}, "a method with no Impl and no Extern must not reach the registry")
}

func TestGetAndAllReadTheRegistry(t *testing.T) {
	got, ok := Get("uuid")
	require.True(t, ok, "uuid is in the portable list")
	assert.Equal(t, "uuid", got.Name)

	_, ok = Get("zzz-cov-no-such-module")
	assert.False(t, ok)

	all := All()
	require.NotEmpty(t, all)
	names := make([]string, 0, len(all))
	for _, m := range all {
		names = append(names, m.Name)
	}
	assert.Contains(t, names, "uuid")
	assert.Contains(t, names, "env")
}

func TestModuleImportPath(t *testing.T) {
	assert.Equal(t, "encoding/json", Module{Name: "json", Path: "encoding/json"}.ImportPath(),
		"a module with a Path is imported by the full path, not the short name")
	assert.Equal(t, "fs", Module{Name: "fs"}.ImportPath(),
		"no Path means the name is the import spelling")
}

func TestTypeTagGoType(t *testing.T) {
	for _, tc := range []struct {
		tag  TypeTag
		want string
	}{
		{TypeString, "string"},
		{TypeInt, "int"},
		{TypeIndex, "int"},
		{TypeFloat, "float64"},
		{TypeBool, "bool"},
		{TypeStringSlice, "[]string"},
		{TypeFloatSlice, "[]float64"},
		{TypeByteSlice, "[]byte"},
		{TypeStringSliceSlice, "[][]string"},
		{TypeStringMapMap, "map[string]map[string]string"},
		{TypeStringMap, "map[string]string"},
		{TypeAnyMap, "map[string]any"},
		{TypeAny, "any"},
		{TypeInvalid, "<invalid>"},
		{TypeTag(9999), "<invalid>"},
	} {
		assert.Equalf(t, tc.want, tc.tag.GoType(), "TypeTag(%d).GoType()", int(tc.tag))
	}
}

// covArrow is signature.go's return separator, surrounding spaces included.
const covArrow = " -> "

// TestNoModuleDeclaresFields keeps the host modules to members Buzz can declare.
//
// A Method becomes `export extern fun name() > str` in the generated declarations,
// so the checker knows its type and a caller's mistake is a compile error. A Field
// becomes a plain value on the module map and gets NO declaration at all: Buzz's
// parser accepts `extern` only before `fun` (parser.go), and upstream Buzz declares
// its whole native stdlib the same way, so there is no syntax for an extern value to
// generate. The checker therefore cannot type a Field, and nothing about it is
// checkable.
//
// That is not theoretical. vcs.name and vcs.base were Fields; four of the module's
// own doc-strings described `vcs.name()` with call parens, the docs site, the buzz
// reference and the editor hovers all render from those doc-strings, and a magusfile
// written against them compiled clean and failed at RUNTIME with "str is not
// callable", inside a branch that only executes in CI. Both are Methods now, and
// `vcs.name()` is what the module both documents and accepts.
//
// The Field machinery is still wired (magus-docs, langservice-manifest, and the
// ModuleFieldEntry boundary type all render it) because removing it would change a
// Buzz-visible introspection shape for no functional gain. This gate is what keeps it
// unused: a constant that cannot be type-checked is not worth the parens it saves.
func TestNoModuleDeclaresFields(t *testing.T) {
	for _, m := range All() {
		assert.Emptyf(t, m.Fields,
			"module %q declares Fields, which generate no extern declaration and so cannot be\n"+
				"type-checked - a caller writing %s\\%s() compiles clean and fails at runtime.\n"+
				"Declare it as a Method returning the value instead.",
			m.Name, m.Name, fieldNames(m))
	}
}

func fieldNames(m Module) string {
	if len(m.Fields) == 0 {
		return "<field>"
	}
	return m.Fields[0].Name
}

// stdAPILockPath is the committed snapshot of every member a magusfile can call on a
// std host module, one dotted name per line, sorted.
var stdAPILockPath = filepath.Join("gen", "std-api.lock")

// stdAPINames lists the Buzz-facing member names of every std module: methods as
// <module>.<method>, namespace members as <module>.<namespace>.<member> and fields
// as <module>.<field>. The magus module is left out because magus-api.lock owns it.
func stdAPINames(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, m := range All() {
		if m.Name == "magus" {
			continue
		}
		for _, f := range m.Fields {
			out = append(out, fmt.Sprintf("%s.%s", m.Name, CamelCase(f.Name)))
		}
		for _, meth := range m.Methods {
			out = append(out, fmt.Sprintf("%s.%s", m.Name, BuzzMethodName(meth)))
		}
		for _, ns := range m.Namespaces {
			for _, meth := range ns.Methods {
				out = append(out, fmt.Sprintf("%s.%s.%s", m.Name, ns.Name, BuzzMethodName(meth)))
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestStdAPILocked pins the std method names the way TestMagusAPILocked pins magus.*.
// A Method.Name is the identifier every magusfile calls, and Buzz reads a missing
// member as null, so a rename or removal loads fine and fails later with "null is not
// callable". Added members fail too, which is settled by regenerating the lock.
func TestStdAPILocked(t *testing.T) {
	got := stdAPINames(t)

	if os.Getenv("UPDATE_STD_API_LOCK") != "" {
		require.NoError(t, os.MkdirAll(filepath.Dir(stdAPILockPath), 0o755))
		require.NoError(t, os.WriteFile(stdAPILockPath, []byte(strings.Join(got, "\n")+"\n"), 0o644))
		t.Logf("wrote %s (%d members)", stdAPILockPath, len(got))
		return
	}

	data, err := os.ReadFile(stdAPILockPath)
	require.NoError(t, err, "the std API lock must be committed; regenerate with `magus run magusfile-api-generate .`")
	want := strings.Fields(string(data))

	gotSet := map[string]bool{}
	for _, n := range got {
		gotSet[n] = true
	}
	wantSet := map[string]bool{}
	for _, n := range want {
		wantSet[n] = true
	}
	for _, n := range want {
		assert.Truef(t, gotSet[n],
			"%s was REMOVED or renamed in the std API.\n"+
				"A magusfile still calling it loads fine and fails at run time with "+
				"\"null is not callable\". Move every in-repo caller, list the change under "+
				"Breaking in the changelog, then regenerate the lock with "+
				"`magus run magusfile-api-generate .`", n)
	}
	for _, n := range got {
		assert.Truef(t, wantSet[n],
			"%s was ADDED to the std API; regenerate the lock with "+
				"`magus run magusfile-api-generate .`", n)
	}
}

type covRecord struct{ N int }

func covRecordMethod(_ context.Context, _ covRecord, _ string) (string, error) { return "", nil }

// ObjectSuite covers std.Object: each method binds as a private extern that
// takes the record first.
type ObjectSuite struct {
	suite.Suite
}

func TestObject(t *testing.T) {
	suite.Run(t, new(ObjectSuite))
}

func (s *ObjectSuite) object() Object {
	return Object{Name: "Rec", Methods: []Method{{
		Name: "label_of", Args: []Arg{{Name: "prefix"}},
		Returns: []Ret{{}}, Impl: covRecordMethod,
	}}}
}

func (s *ObjectSuite) TestExternTakesTheRecordFirst() {
	o := s.object()
	ext := Module{Name: "covok"}.ObjectExtern(o, o.Methods[0])
	// A func is never DeepEqual to another, so the Impl is compared by name.
	s.Equal(MethodFuncName(o.Methods[0]), MethodFuncName(ext))
	ext.Impl = nil
	s.Equal(Method{
		Name:     "covok__Rec__labelOf",
		BuzzName: "covok__Rec__labelOf",
		Args:     []Arg{{Name: "recv", Type: TypeAnyMap, Object: "Rec"}, {Name: "prefix", Type: TypeString}},
		Returns:  []Ret{{Type: TypeString}},
	}, ext)
}

func (s *ObjectSuite) TestSignatureNamesTheRecord() {
	o := s.object()
	s.Equal("Rec.labelOf(prefix) -> string", o.Signature(o.Methods[0]))
}

func (s *ObjectSuite) TestModuleListsEveryObjectExtern() {
	mod := Module{Name: "covok", Objects: []Object{s.object()}}
	externs := mod.ObjectExterns()
	s.Require().Len(externs, 1)
	s.Equal("covok__Rec__labelOf", externs[0].Name)
}

func (s *ObjectSuite) TestAWellFormedObjectValidates() {
	s.NoError(ValidateModule(Module{Name: "covok", Objects: []Object{s.object()}}))
}

func (s *ObjectSuite) TestAnImplementationWithoutTheRecordIsRefused() {
	o := Object{Name: "Rec", Methods: []Method{{
		Name: "f", Args: []Arg{{Name: "a"}},
		Returns: []Ret{{}}, Impl: covImplementationStringString,
	}}}
	err := ValidateModule(Module{Name: "covbad", Objects: []Object{o}})
	s.ErrorContains(err, `object "Rec" method "f"`)
}

func (s *ObjectSuite) TestAnExternObjectMethodIsRefused() {
	o := Object{Name: "Rec", Methods: []Method{{Name: "f", Extern: (func(context.Context) error)(nil)}}}
	s.ErrorContains(ValidateModule(Module{Name: "covbad", Objects: []Object{o}}), "needs an Impl")
}

func (s *ObjectSuite) TestAnObjectWithNoMethodsIsRefused() {
	s.ErrorContains(ValidateModule(Module{Name: "covbad", Objects: []Object{{Name: "Rec"}}}), "declares no methods")
}
