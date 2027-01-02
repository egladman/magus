package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/hostmodules"
	"github.com/egladman/magus/internal/interp/bindings/gen/bridge"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/result"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/vcs/checkout"
)

// A module that is gone leaves a file this generator wrote; the next run removes it.
func TestModuleDeclsPrunesAFileNoModuleWrites(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "retired.buzz")
	nested := filepath.Join(dir, "magus", "retired.buzz")
	handWritten := filepath.Join(dir, "notes.buzz")
	require.NoError(t, os.MkdirAll(filepath.Dir(nested), 0o755))
	require.NoError(t, os.WriteFile(stale, []byte(moduleDeclsHeader+"\n"), 0o644))
	require.NoError(t, os.WriteFile(nested, []byte(moduleDeclsHeader+"\n"), 0o644))
	require.NoError(t, os.WriteFile(handWritten, []byte("// a person wrote this\n"), 0o644))

	require.NoError(t, writeModuleDecls(dir))

	assert.NoFileExists(t, stale)
	assert.NoFileExists(t, nested)
	assert.FileExists(t, handWritten)
	assert.FileExists(t, filepath.Join(dir, "fs.buzz"))
	assert.FileExists(t, filepath.Join(dir, "magus", "vcs.buzz"))
}

func TestModuleDeclsFlags(t *testing.T) {
	run := scribe("moduledecls")
	require.EqualError(t, run(nil), "usage: magus-utils moduledecls -outdir <dir>")
	require.Error(t, run([]string{"-outdir"}))
	require.Error(t, run([]string{"-unknown"}))

	dir := t.TempDir()
	require.NoError(t, run([]string{"-outdir", dir + "/unused", "-outdir", dir}))
	require.FileExists(t, dir+"/fs.buzz")
}

// A namespace's Objects are declared like a signature's objects are: with everything
// they reference, ahead of their first use.
func TestCollectMirrorsVisitsNamespaceObjects(t *testing.T) {
	got, err := collectMirrors(std.Module{
		Name:       "probe",
		Namespaces: []std.Namespace{{Name: "guard", Objects: []string{"SpawnRequest"}}},
	})
	require.NoError(t, err)
	require.Contains(t, got, "SpawnRequest")
	require.Contains(t, got, "Job", "SpawnRequest.lease brings Job with it")
	assert.Less(t, slices.Index(got, "Job"), slices.Index(got, "SpawnRequest"), "declared before use")

	_, err = collectMirrors(std.Module{
		Name:       "probe",
		Namespaces: []std.Namespace{{Name: "guard", Objects: []string{"NoSuchObject"}}},
	})
	assert.ErrorContains(t, err, `object "NoSuchObject" does not cross into Buzz`)
}

// Every bundle declares each type it names, so executing it alone cannot stop on one
// another bundle declares. CheckStatus, reached only through Check's field, is the case
// that used to go missing, and TypeFunc used to name a Function nothing declared.
func TestEveryModuleDeclBundleDeclaresTheTypesItNames(t *testing.T) {
	for _, mod := range hostmodules.All() {
		src, err := renderModuleDecls(mod)
		require.NoError(t, err, mod.Name)
		prog, err := buzz.Parse(namespaceImports(mod.Name, src) + src)
		require.NoError(t, err, mod.Name)
		assert.Empty(t, undeclaredTypeNames(prog), mod.Name)
	}
	for _, module := range nestedModules() {
		src, err := namespaceDeclSource(module)
		require.NoError(t, err, module)
		prog, err := buzz.Parse(src)
		require.NoError(t, err, module)
		assert.Empty(t, undeclaredTypeNames(prog), module)
	}
}

// A declaration naming another host module's type imports that module and leaves the
// mirror to the module's own file.
func TestModuleDeclsImportTheHostModuleTheyName(t *testing.T) {
	probe := std.Module{
		Name: "probe",
		Doc:  "Probe.",
		Methods: []std.Method{{
			Name:    "show",
			Doc:     "Shows a plan, like `splice\\plan` does.",
			Args:    []std.Arg{{Name: "plan", Type: std.TypeAnyMap, Object: `splice\Plan`}},
			Returns: []std.Ret{{Type: std.TypeString}},
		}},
	}
	src, err := renderModuleDecls(probe)
	require.NoError(t, err)
	assert.Contains(t, src, `export extern fun show(plan: splice\Plan) > str;`)
	assert.NotContains(t, src, "export object Plan")

	imports := namespaceImports(probe.Name, src)
	assert.Equal(t, "import \"splice\";\n\n", imports)

	prog, err := buzz.Parse(imports + src)
	require.NoError(t, err)
	assert.Empty(t, undeclaredTypeNames(prog))

	var splice std.Module
	for _, mod := range hostmodules.All() {
		if mod.Name == "splice" {
			splice = mod
		}
	}
	spliceSrc, err := renderModuleDecls(splice)
	require.NoError(t, err)
	sess := buzz.NewSession(t.Context(), buzz.WithEmbedded())
	t.Cleanup(func() { _ = sess.Close() })
	sess.SetModuleDecls(result.ModulePath, result.Source)
	sess.SetModuleDecls("splice", namespaceImports("splice", spliceSrc)+spliceSrc)
	sess.SetModuleDecls("probe", imports+src)
	require.NoError(t, sess.Exec(t.Context(), `import "splice";
import "probe";
export fun shown(plan: splice\Plan) > str {
    return probe\show(plan);
}
`))

	assert.Empty(t, namedHostModules("splice", `export extern fun x(p: splice\Plan) > str;`), "a module never imports itself")
	assert.Empty(t, namedHostModules("probe", "// see `splice\\Plan`\n"), "a comment names no type")
}

// newNamespaceSession is a session holding every nested namespace's
// declarations, as one magus registers.
func newNamespaceSession(t *testing.T) *buzz.Session {
	t.Helper()
	sess := buzz.NewSession(t.Context(), buzz.WithEmbedded())
	for _, module := range nestedModules() {
		src, err := namespaceDeclSource(module)
		require.NoError(t, err, module)
		sess.SetModuleDecls(module, src)
	}
	return sess
}

func TestUndeclaredTypeNames(t *testing.T) {
	prog, err := buzz.Parse(`export enum<str> Kind { a = "a" }
export object Rec {
    kind: Kind = Kind.a,
    status: Status = Status.none,
    items: [Item] = [<Item>],
    static extern fun each(fn: fun (item: Item, at: int) > bool) > void;
}
export extern fun walk(callback: Function) > {str: Rec} !> any;
export final v: magus\Dir = null;
`)
	require.NoError(t, err)
	assert.Equal(t, []string{"Function", "Item", "Status", `magus\Dir`}, undeclaredTypeNames(prog))
}

// Each module's records and enums run on their own, which is what lets a script build
// a magus\ record at run time.
func TestModuleRecordDeclsRunAlone(t *testing.T) {
	for _, mod := range hostmodules.All() {
		src, err := renderRecordDecls(mod)
		require.NoError(t, err, mod.Name)
		sess := newNamespaceSession(t)
		require.NoError(t, sess.Exec(t.Context(), namespaceImports(mod.Name, src)+src), mod.Name)
		_ = sess.Close()
	}

	var magus std.Module
	for _, mod := range hostmodules.All() {
		if mod.Name == "magus" {
			magus = mod
		}
	}
	require.Equal(t, "magus", magus.Name)
	src, err := renderRecordDecls(magus)
	require.NoError(t, err)
	src = namespaceImports(magus.Name, src) + src
	sess := newNamespaceSession(t)
	t.Cleanup(func() { _ = sess.Close() })
	require.NoError(t, sess.Exec(t.Context(), src))
	sess.DeclareModuleTypes("magus", src)
	require.NoError(t, sess.Exec(t.Context(), `
export fun build() > str {
    final none = DiagnosticCode{}.origin == DiagnosticOrigin.unknown;
    return "{DirsOptions{ language = "go", depth = 2 }.language} {none}";
}
`))
	got, err := sess.CallValue(t.Context(), sess.Exports()["build"], nil)
	require.NoError(t, err)
	assert.Equal(t, "go true", got.AsString())
}

// A nullable return declares `str?`, so the checker makes a caller handle null. Only a
// string takes it: a nullable of any other tag has no caller and is refused.
func TestBuzzReturnTypeDeclaresANullableString(t *testing.T) {
	got, err := buzzReturnType(std.Method{Returns: []std.Ret{{Type: std.TypeString, Nullable: true}}})
	require.NoError(t, err)
	assert.Equal(t, "str?", got)

	_, err = buzzReturnType(std.Method{Returns: []std.Ret{{Type: std.TypeInt, Nullable: true}}})
	assert.ErrorContains(t, err, "a nullable return is a str?")
}

// A callback declares the function type its Go func type renders as, labeled
// with the Go parameter names.
func TestExternDeclTypesACallback(t *testing.T) {
	walk := std.Method{Name: "walk", Args: []std.Arg{{Name: "root"}, {Name: "callback"}}, Impl: std.FsWalk}.WithTags()
	got, err := externDecl(walk)
	require.NoError(t, err)
	assert.Equal(t, "export extern fun walk(root: str, callback: fun (path: str, isDir: bool) > WalkStep !> any) > void;\n", got)

	retry := std.Method{Name: "retry", Args: []std.Arg{{Name: "fn"}}, Returns: []std.Ret{{}},
		Extern: (func(ctx context.Context, fn func(ctx context.Context) (any, error)) (any, error))(nil)}.WithTags()
	got, err = externDecl(retry)
	require.NoError(t, err)
	assert.Equal(t, "export extern fun retry(fn: fun () > any !> any) > any;\n", got)
}

// A protocol argument declares the protocol, where its tag alone would declare
// `any`. An optional one is nullable: a protocol has no literal to default to.
func TestExternDeclTypesAProtocolArgument(t *testing.T) {
	sink := std.Method{Name: "sink", Args: []std.Arg{{Name: "logger", Protocol: "Logger"}},
		Extern: (func(context.Context, any) error)(nil)}.WithTags()
	got, err := externDecl(sink)
	require.NoError(t, err)
	assert.Equal(t, "export extern fun sink(logger: Logger) > void;\n", got)

	sink.Args[0].Optional = true
	got, err = externDecl(sink)
	require.NoError(t, err)
	assert.Equal(t, "export extern fun sink(logger: Logger? = null) > void;\n", got)
}

// A module's declarations hold the protocol an argument names, and an argument
// naming one the module does not declare is refused.
func TestRenderModuleDeclsDeclaresTheProtocolAnArgumentNames(t *testing.T) {
	mod := std.Module{
		Name: "probe",
		Methods: []std.Method{{Name: "sink", Args: []std.Arg{{Name: "logger", Protocol: "Logger"}},
			Extern: (func(context.Context, any) error)(nil)}},
		Protocols: []std.Protocol{{Name: "Logger", Methods: []std.Method{
			{Name: "info", Args: []std.Arg{{Name: "message"}}, Extern: (func(context.Context, string) error)(nil)},
		}}},
	}
	got, err := renderModuleDecls(mod)
	require.NoError(t, err)
	assert.Contains(t, got, "export extern fun sink(logger: Logger) > void;\n")
	assert.Contains(t, got, "export protocol Logger {\n    fun info(message: str) > void;\n}\n")

	mod.Protocols = nil
	_, err = renderModuleDecls(mod)
	assert.ErrorContains(t, err, `sink: arg logger: protocol "Logger" is not one of module probe's Protocols`)
}

// One adapter per callback type, named for its parameter and result types.
func TestImplCallbacksNamesOneAdapterPerType(t *testing.T) {
	cbs, err := implementationCallbacks(hostmodules.All())
	require.NoError(t, err)
	names := make([]string, len(cbs))
	for i, cb := range cbs {
		names[i] = callbackAdapterName(cb)
	}
	assert.Equal(t, []string{
		"callbackReturnsAny",
		"callbackStringBoolReturnsWalkStep",
		"callbackStringReturnsAny",
		"callbackStringReturnsBool",
		"callbackStringSliceReturnsBool",
		"callbackVoid",
	}, names)
}

type ModuleDeclsSuite struct {
	suite.Suite
}

func TestModuleDeclsSuite(t *testing.T) {
	suite.Run(t, new(ModuleDeclsSuite))
}

// image\MediaType names values for a str field, so no signature or field names it, and
// the module still declares it.
func (s *ModuleDeclsSuite) TestCollectEnumsDeclaresAnEnumScopedToTheModule() {
	mirrors, err := collectMirrors(std.Image)
	s.Require().NoError(err)
	enums, err := collectEnums(std.Image, mirrors)
	s.Require().NoError(err)
	names := make([]string, 0, len(enums))
	for _, e := range enums {
		names = append(names, e.Name)
	}
	s.Contains(names, "MediaType")

	enums, err = collectEnums(std.Module{Name: "probe"}, nil)
	s.Require().NoError(err)
	s.Empty(enums, "another module declares no enum scoped to image")
}

func (s *ModuleDeclsSuite) TestAForwardingMethodPassesThisAndLabelsItsArguments() {
	o := std.Object{Name: "Change"}
	got, err := forwardingMethod(std.Module{Name: "magus"}, o, std.Method{
		Name: "tier", Args: []std.Arg{{Name: "target", Type: std.TypeString}, {Name: "depth", Type: std.TypeInt}},
		Returns: []std.Ret{{Type: std.TypeString}}, Raises: true,
	})
	s.Require().NoError(err)
	s.Equal("\n    fun tier(target: str, depth: int) > str !> any {\n        return magus__Change__tier(this, target: target, depth: depth);\n    }\n", got)
}

func (s *ModuleDeclsSuite) TestAVoidForwardingMethodReturnsNothing() {
	got, err := forwardingMethod(std.Module{Name: "magus"}, std.Object{Name: "Change"}, std.Method{Name: "bust"})
	s.Require().NoError(err)
	s.Equal("\n    fun bust() > void {\n        magus__Change__bust(this);\n    }\n", got)
}

func (s *ModuleDeclsSuite) TestAVariadicObjectMethodIsRefused() {
	_, err := forwardingMethod(std.Module{Name: "magus"}, std.Object{Name: "Change"}, std.Method{
		Name: "join", Args: []std.Arg{{Name: "parts", Type: std.TypeString, Variadic: true}},
	})
	s.ErrorContains(err, "variadic")
}

func (s *ModuleDeclsSuite) TestTheObjectExternIsDeclaredPrivate() {
	src, err := renderRecordDecls(std.Image)
	s.Require().NoError(err)
	s.Contains(src, "\nextern fun image__Digest__string(recv: Digest) > str;\n")
	s.Contains(src, "return image__Digest__string(this);")
}

func (s *ModuleDeclsSuite) recordModule(name string) std.Module {
	return std.Module{Name: name, Objects: []std.Object{{Name: "Digest", Methods: []std.Method{{
		Name: "string", Returns: []std.Ret{{Type: std.TypeString}}, Impl: std.ImageDigestString,
	}}}}}
}

func (s *ModuleDeclsSuite) load(sess *buzz.Session, mod std.Module) {
	src, err := renderRecordDecls(mod)
	s.Require().NoError(err)
	native := vm.NewMap()
	answer := mod.Name
	for _, ext := range mod.ObjectExterns() {
		native.MapSet(ext.Name, vm.DirectValue(ext.Name, func(context.Context, []vm.Value) (vm.Value, error) {
			return vm.StringValue(answer), nil
		}))
	}
	sess.SetNativeModule(mod.Name, native)
	sess.SetModuleDecls(mod.Name, src)
}

// Two modules may declare one method on one record name, each reaching its
// own Go.
func (s *ModuleDeclsSuite) TestTwoModulesShareAnObjectMethodName() {
	ctx := s.T().Context()
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	s.load(sess, s.recordModule("alpha"))
	s.load(sess, s.recordModule("beta"))
	s.Require().NoError(sess.Exec(ctx, `
import "alpha";
import "beta";
final a = alpha\Digest{}.string();
final b = beta\Digest{}.string();
`))
	s.Equal("alpha", sess.Globals()["a"].AsString())
	s.Equal("beta", sess.Globals()["b"].AsString())
}

// The image decls and the generated trampoline run together, as a magusfile
// loads them: Digest.string() reaches Go through the private extern.
func (s *ModuleDeclsSuite) TestDigestStringCallsGo() {
	ctx := s.T().Context()
	src, err := renderModuleDecls(std.Image)
	s.Require().NoError(err)
	sess := buzz.NewSession(ctx, buzz.WithEmbedded())
	s.T().Cleanup(func() { _ = sess.Close() })
	sess.SetNativeModule("image", bridge.RegisterImage(ctx, sess))
	sess.SetModuleDecls("image", src)
	s.Require().NoError(sess.Exec(ctx, `
import "image";
final set = image\Digest{ algorithm = "sha256", encoded = "ab" }.string();
final unset = image\Digest{}.string();
`))
	s.Equal("sha256:ab", sess.Globals()["set"].AsString())
	s.Empty(sess.Globals()["unset"].AsString())
}

func TestProgressConstructorsUseTheirOwnNameEnum(t *testing.T) {
	mod, ok := hostmodules.Get("progress")
	require.True(t, ok)
	decls, err := renderModuleDecls(mod)
	require.NoError(t, err)
	for _, kind := range []string{"Glyph", "Rotation", "Strip", "Text", "Span", "Column"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			sess := buzz.NewSession(ctx, buzz.WithEmbedded())
			t.Cleanup(func() { _ = sess.Close() })
			sess.SetNativeModule(mod.ImportPath(), bridge.RegisterProgress(ctx, sess))
			sess.SetModuleDecls(result.ModulePath, result.Source)
			sess.SetModuleDecls(mod.ImportPath(), namespaceImports(mod.Name, decls)+decls)
			enum, ok := boundaryEnumNamed(kind + "Name")
			require.True(t, ok)
			require.NotEmpty(t, enum.Cases)
			for _, member := range enum.Cases {
				src := fmt.Sprintf(`import "termkit/progress";
var name = "";
try {
    name = progress\loaderName(progress\new%[1]s(progress\%[1]sName.%[2]s).value!);
} catch (err) {
    name = "{err}";
}`, kind, member.Name)
				require.NoError(t, sess.Exec(ctx, src))
				assert.Equal(t, member.Value, sess.Globals()["name"].AsString())
			}
			raw := fmt.Sprintf(`import "termkit/progress"; fun rejectRaw() > int !> any { return progress\new%s(%q); }`, kind, enum.Cases[0].Value)
			require.ErrorContains(t, sess.Exec(ctx, raw), "cannot pass str")
			wrong := "progress\\GlyphName.dots"
			if kind == "Glyph" {
				wrong = "progress\\StripName.dots"
			}
			mixed := fmt.Sprintf(`import "termkit/progress"; fun rejectMixed() > int !> any { return progress\new%s(%s); }`, kind, wrong)
			require.ErrorContains(t, sess.Exec(ctx, mixed), fmt.Sprintf("of type %sName", kind))
		})
	}
}

// Docs render as `///` lines. A variadic method's doc opens with its Buzz
// signature, and a namespace member's doc is indented with it.
func (s *ModuleDeclsSuite) TestDocsRenderAsTripleSlashLines() {
	mod := std.Module{
		Name: "probe",
		Doc:  "Probe module.\n\nSecond paragraph.",
		Methods: []std.Method{
			{Name: "plain", Doc: "Does a thing.", Args: []std.Arg{{Name: "x", Type: std.TypeString}}},
			{Name: "join", Doc: "Joins parts.", Args: []std.Arg{{Name: "parts", Type: std.TypeString, Variadic: true}}},
		},
		Namespaces: []std.Namespace{{Name: "ns", Methods: []std.Method{{Name: "go", Doc: "Goes."}}}},
	}
	src, err := renderModuleDecls(mod)
	s.Require().NoError(err)
	s.Contains(src, "/// Does a thing.\nexport extern fun plain(")
	s.Contains(src, fmt.Sprintf("/// %s\n/// Joins parts.\n", std.BuzzSignature(mod, mod.Methods[1])))
	s.Contains(src, "    /// Goes.\n    static extern fun go(")
	s.Equal("/// Probe module.\n///\n/// Second paragraph.\n", docComment(mod.Doc))
	s.Empty(docComment(""))
}

func (s *ModuleDeclsSuite) TestAWrappedNullableObjectDeclaresItsMirror() {
	mod := std.Module{Name: "checkout", Methods: []std.Method{{
		Name:    "find",
		Returns: []std.Ret{{Object: `result\Result::<Protection?>`}},
		Impl:    func(context.Context) (*checkout.Protection, error) { return nil, nil },
	}}}
	s.Equal([]string{"Protection"}, methodObjects(mod.Methods[0]))
	src, err := renderModuleDecls(mod)
	s.Require().NoError(err)
	s.Contains(src, "export object Protection {")
	s.Contains(src, `export extern fun find() > result\Result::<Protection?>;`)
}
