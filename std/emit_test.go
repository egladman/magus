//go:build !wasm

package std

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
)

// EmitModuleSuite covers the template half of the splice module.
type EmitModuleSuite struct {
	suite.Suite
	root string
}

func TestEmitModule(t *testing.T) { suite.Run(t, new(EmitModuleSuite)) }

func (s *EmitModuleSuite) SetupTest() {
	s.root = filesystem.ResolveRulePath(s.T().TempDir())
	s.write("tmpl/pkg.go.tmpl", "{{interpolation}}\npackage {{pkg:ident}}\n\nconst Name = {{name:string}}\n")
}

func (s *EmitModuleSuite) write(rel, body string) {
	abs := filepath.Join(s.root, filepath.FromSlash(rel))
	s.Require().NoError(os.MkdirAll(filepath.Dir(abs), 0o755))
	s.Require().NoError(os.WriteFile(abs, []byte(body), 0o644))
}

func (s *EmitModuleSuite) read(rel string) string {
	body, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	s.Require().NoError(err)
	return string(body)
}

// inRoot is a run in s.root carrying the go language, as magus buzz carries the
// workspace's.
func (s *EmitModuleSuite) inRoot() context.Context {
	golang := spells.NewSpell("golang",
		spells.WithLanguage("go"),
		spells.WithLanguageExtensions([]string{".go"}),
		spells.WithSyntax(&spells.Syntax{Encodings: []spells.Encoding{
			{Name: "ident", Pattern: `[\p{L}_][\p{L}\p{Nd}_]*`, Reserved: []string{"type", "range"}},
			{Name: "string", Open: `"`, Close: `"`, Control: `\x{hex2}`, Escapes: []spells.Escape{
				{Text: `\`, To: `\\`}, {Text: `"`, To: `\"`}, {Text: "\n", To: `\n`},
			}},
		}}))
	return WithLanguages(WithCurrentWorkingDirectory(context.Background(), s.root), []*spells.Spell{golang})
}

func (s *EmitModuleSuite) load(ctx context.Context, rel string, values map[string]any) types.Result[types.Template] {
	r, err := SpliceTemplate(ctx, rel, values)
	s.Require().NoError(err)
	return r
}

func (s *EmitModuleSuite) loaded(values map[string]any) types.Template {
	r := s.load(s.inRoot(), "tmpl/pkg.go.tmpl", values)
	s.Require().True(r.IsOk(), "%+v", r.Error)
	return r.Value
}

func (s *EmitModuleSuite) plan(ctx context.Context, changes ...types.SpliceChange) types.Plan {
	p, err := SplicePlan(ctx, changes)
	s.Require().NoError(err)
	return p
}

func (s *EmitModuleSuite) templatedCreate(path string, t types.Template) types.SpliceChange {
	c, err := SpliceTemplatedCreate(context.Background(), path, t, types.CreateOptions{})
	s.Require().NoError(err)
	return c
}

func (s *EmitModuleSuite) TestLoadBindsEveryInterpolation() {
	t := s.loaded(map[string]any{"pkg": "price", "name": "say \"hi\""})

	s.Equal(types.Template{
		Strings: []string{"package ", "\n\nconst Name = ", "\n"},
		Interpolations: []types.Interpolation{
			{Value: "price", Expression: "pkg", Encoding: "ident"},
			{Value: "say \"hi\"", Expression: "name", Encoding: "string"},
		},
		Source: "tmpl/pkg.go.tmpl",
	}, t)
}

func (s *EmitModuleSuite) TestLoadReportsEveryProblemUnderACode() {
	r := s.load(s.inRoot(), "tmpl/pkg.go.tmpl", map[string]any{"pkg": "price", "extra": "x"})

	s.Require().False(r.IsOk())
	s.Equal(types.Diagnostic{
		Code: string(types.EmitMissingValue),
		Message: "tmpl/pkg.go.tmpl:4:14: [MGS1068] interpolation \"name\" has no value: add \"name\" to values\n" +
			"tmpl/pkg.go.tmpl: [MGS1069] value \"extra\" is read by no interpolation: remove it from values",
		URL:  types.CodeURL(types.EmitMissingValue),
		Hint: "fix each problem in the template or in values, then load again",
	}, *r.Error)
}

func (s *EmitModuleSuite) TestLoadReadsThroughTheReadPolicy() {
	ctx := sandbox.WithPolicy(context.Background(), &sandbox.Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{
		{Path: filepath.Join(s.root, "open"), Read: true, Write: true},
	}}})
	ctx = WithCurrentWorkingDirectory(ctx, s.root)

	r := s.load(ctx, "tmpl/pkg.go.tmpl", map[string]any{"pkg": "price", "name": "x"})

	s.Require().False(r.IsOk())
	s.Equal(string(types.PathReadDenied), r.Error.Code)
}

func (s *EmitModuleSuite) TestTextHoldsNoInterpolation() {
	t, err := SpliceTemplateText(s.inRoot(), "{{pkg:ident}}")
	s.Require().NoError(err)
	s.Equal(types.Template{Strings: []string{"{{pkg:ident}}"}}, t)
}

func (s *EmitModuleSuite) TestInterpolationWritesAScalarInItsStringForm() {
	t, err := SpliceTemplateValue(s.inRoot(), int64(8080), "raw", "port")
	s.Require().NoError(err)
	s.Equal(types.Template{Strings: []string{"", ""}, Interpolations: []types.Interpolation{
		{Value: int64(8080), Expression: "port", Conversion: "s", Encoding: "raw"}}}, t)

	out, err := SpliceRender(s.inRoot(), t, "a.go")
	s.Require().NoError(err)
	s.Equal(types.Ok("8080"), out)
}

func (s *EmitModuleSuite) TestJoinPutsSepBetweenParts() {
	a, _ := SpliceTemplateValue(s.inRoot(), "A", "ident", "a")
	b, _ := SpliceTemplateValue(s.inRoot(), "B", "ident", "b")
	t, err := SpliceTemplateJoin(s.inRoot(), []types.Template{a, b}, ", ")
	s.Require().NoError(err)

	out, err := SpliceRender(s.inRoot(), t, "a.go")
	s.Require().NoError(err)
	s.Equal(types.Ok("A, B"), out)
}

func (s *EmitModuleSuite) TestRenderWritesTheFileText() {
	out, err := SpliceRender(s.inRoot(), s.loaded(map[string]any{"pkg": "price", "name": "say \"hi\""}), "x/price.go")
	s.Require().NoError(err)
	s.Equal(types.Ok("package price\n\nconst Name = \"say \\\"hi\\\"\"\n"), out)
}

func (s *EmitModuleSuite) TestRenderRefusalNamesTheTemplateLineAndCode() {
	out, err := SpliceRender(s.inRoot(), s.loaded(map[string]any{"pkg": "type", "name": "x"}), "x/price.go")
	s.Require().NoError(err)
	s.Require().False(out.IsOk())
	s.Equal(types.Diagnostic{
		Code:    string(types.EmitRefusedValue),
		Message: "tmpl/pkg.go.tmpl:2:9: [MGS1074] pkg: \"type\" is reserved, so :ident refuses it",
		URL:     types.CodeURL(types.EmitRefusedValue),
		Hint:    "fix each problem in the template or its values, then render again",
	}, *out.Error)
}

func (s *EmitModuleSuite) TestRenderWithoutLanguagesIsRefused() {
	ctx := WithCurrentWorkingDirectory(context.Background(), s.root)
	t, _ := SpliceTemplateText(ctx, "x\n")

	out, err := SpliceRender(ctx, t, "a.go")

	s.Require().NoError(err)
	s.Require().False(out.IsOk())
	s.Equal(string(types.EmitUnknownEncoding), out.Error.Code)
	s.NotEmpty(out.Error.Hint)
}

// A template held by another template's interpolation crosses from Buzz as a map of its
// members, and renders as a block all the same.
func (s *EmitModuleSuite) TestANestedTemplateFromBuzzRendersAsABlock() {
	outer := types.Template{Strings: []string{"func f() {\n\t", "\n}\n"}, Interpolations: []types.Interpolation{{
		Expression: "body", Encoding: "block", Value: map[string]any{
			"strings": []any{"", "\nb()\n"}, "source": "",
			"interpolations": []any{map[string]any{"value": "a()", "expression": "first", "conversion": "", "encoding": "raw"}},
		},
	}}}

	out, err := SpliceRender(s.inRoot(), outer, "a.go")

	s.Require().NoError(err)
	s.Equal(types.Ok("func f() {\n\ta()\n\tb()\n}\n"), out)
}

func (s *EmitModuleSuite) TestAMapThatIsNotATemplateIsRefusedByKind() {
	outer := types.Template{Strings: []string{"", "\n"}, Interpolations: []types.Interpolation{{
		Expression: "body", Encoding: "block", Value: map[string]any{"strings": []any{"a"}},
	}}}

	out, err := SpliceRender(s.inRoot(), outer, "a.go")

	s.Require().NoError(err)
	s.Require().False(out.IsOk())
	s.Equal(string(types.EmitWrongKind), out.Error.Code)
}

func (s *EmitModuleSuite) TestCreateFromCarriesPathAndTemplate() {
	t, _ := SpliceTemplateText(s.inRoot(), "x\n")

	s.Equal(types.SpliceChange{Kind: types.ChangeCreate, Path: "a.go", Template: t}, s.templatedCreate("a.go", t))
}

func (s *EmitModuleSuite) TestCreateFromAnEmptyTemplateStillCarriesOne() {
	s.Equal(types.Template{Strings: []string{""}}, s.templatedCreate("a.go", types.Template{}).Template)
}

// A script loads a template, fills its interpolations and writes a file that did
// not exist, and a second run writes nothing.
func (s *EmitModuleSuite) TestPlanCreatesANewFileThatApplyWrites() {
	f := s.templatedCreate("price/price.go", s.loaded(map[string]any{"pkg": "price", "name": "p"}))

	p := s.plan(s.inRoot(), f)

	s.Require().NotEmpty(p.Digest)
	s.Require().Len(p.Files, 1)
	got := p
	got.Digest, got.Files = "", nil
	s.Equal(types.Plan{
		Changes:   []types.SpliceChange{{Kind: types.ChangeCreate, Path: "price/price.go", New: "package price\n\nconst Name = \"p\"\n"}},
		Spans:     []types.EditSpan{},
		MakesDirs: []string{"price"},
	}, got)
	s.NoFileExists(filepath.Join(s.root, "price/price.go"))

	r, err := SpliceApply(s.inRoot(), p)
	s.Require().NoError(err)
	s.Require().True(r.IsOk(), "%+v", r.Error)
	s.Equal("package price\n\nconst Name = \"p\"\n", s.read("price/price.go"))

	again := s.plan(s.inRoot(), f)
	s.Empty(again.Refused)
	s.True(again.NothingToDo)
}

func (s *EmitModuleSuite) TestPlanRefusesAnUncleanPathToAFileOnce() {
	s.write("price/price.go", "package mine\n")
	f := s.templatedCreate("./price/price.go", s.loaded(map[string]any{"pkg": "price", "name": "p"}))

	p := s.plan(s.inRoot(), f)

	s.Require().Len(p.Refused, 1, "%+v", p.Refused)
	s.Contains(p.Refused[0].Reason, "exists and holds other content")
}

func (s *EmitModuleSuite) TestPlanRefusesToOverwriteAFile() {
	s.write("price/price.go", "package mine\n")
	f := s.templatedCreate("price/price.go", s.loaded(map[string]any{"pkg": "price", "name": "p"}))

	p := s.plan(s.inRoot(), f)

	s.Equal([]types.Refusal{{Path: "price/price.go",
		Reason: "exists and holds other content; change it with old and new, or remove it first"}}, p.Refused)
	s.Empty(p.Digest)
	s.Empty(p.Files)
	r, err := SpliceApply(s.inRoot(), p)
	s.Require().NoError(err)
	s.Require().False(r.IsOk())
	s.Equal(string(types.EditPlanRefused), r.Error.Code)
	s.Equal("package mine\n", s.read("price/price.go"))
}

func (s *EmitModuleSuite) TestPlanRefusesAPathNamedTwice() {
	t, _ := SpliceTemplateText(s.inRoot(), "x\n")

	p := s.plan(s.inRoot(), s.templatedCreate("a.go", t), s.templatedCreate("./a.go", t))

	s.Equal([]types.Refusal{{Path: "./a.go", Rule: string(types.EmitDuplicatePath),
		Reason: "is created twice (changes 1 and 2); keep one creation per path"}}, p.Refused)
}

func (s *EmitModuleSuite) TestPlanRefusesAnOutputWithNoFinalNewline() {
	t, _ := SpliceTemplateText(s.inRoot(), "x")

	p := s.plan(s.inRoot(), s.templatedCreate("a.go", t))

	s.Equal([]types.Refusal{{Path: "a.go", Rule: string(types.EmitNoFinalNewline),
		Reason: "does not end in a line feed; end a template built in Buzz with a newline"}}, p.Refused)
}

func (s *EmitModuleSuite) TestPlanPlacesARenderRefusalInTheTemplate() {
	f := s.templatedCreate("a.go", s.loaded(map[string]any{"pkg": "range", "name": "p"}))

	p := s.plan(s.inRoot(), f)

	s.Equal([]types.Refusal{{Path: "tmpl/pkg.go.tmpl", Line: 2, Column: 9, Rule: string(types.EmitRefusedValue),
		Reason: "pkg: \"range\" is reserved, so :ident refuses it (writing a.go)"}}, p.Refused)
	s.Empty(p.Files)
}

func (s *EmitModuleSuite) TestPlanWithoutLanguagesIsRefused() {
	t, _ := SpliceTemplateText(context.Background(), "x\n")

	p := s.plan(WithCurrentWorkingDirectory(context.Background(), s.root), s.templatedCreate("a.go", t))

	s.Require().Len(p.Refused, 1)
	s.Equal(string(types.EmitUnknownEncoding), p.Refused[0].Rule)
}

// A plan carries each templated creation as the text it rendered to.
func (s *EmitModuleSuite) TestAPlanCarriesRenderedCreations() {
	a, _ := SpliceTemplateText(s.inRoot(), "a\n")
	b, _ := SpliceTemplateText(s.inRoot(), "b\n")

	p := s.plan(s.inRoot(), s.templatedCreate("a.go", a), s.templatedCreate("b/b.go", b))

	s.Equal([]types.SpliceChange{
		{Kind: types.ChangeCreate, Path: "a.go", New: "a\n"},
		{Kind: types.ChangeCreate, Path: "b/b.go", New: "b\n"},
	}, p.Changes)
}

func (s *EmitModuleSuite) TestATemplatedChangeOfAnotherKindIsRefusedByThePlanner() {
	t, _ := SpliceTemplateText(s.inRoot(), "x\n")

	p := s.plan(s.inRoot(), types.SpliceChange{Kind: types.ChangeRemove, Path: "a.go", Template: t})

	s.Equal([]types.Refusal{{Path: "a.go", Reason: "a removal carries only its path and options; drop old, new, count and syntax"}}, p.Refused)
}
