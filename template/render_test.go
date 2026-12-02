package template

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
)

type RenderSuite struct{ suite.Suite }

func TestRender(t *testing.T) { suite.Run(t, new(RenderSuite)) }

func goIndex() map[string]spells.LanguageEncodings {
	return map[string]spells.LanguageEncodings{".go": {Spell: "golang", Language: "go", Encodings: []spells.Encoding{
		{Name: "ident", Pattern: `[\p{L}_][\p{L}\p{Nd}_]*`, Reserved: []string{"type", "range"}},
		{Name: "string", Open: `"`, Close: `"`, Control: `\x{hex2}`, Escapes: []spells.Escape{
			{Text: `\`, To: `\\`}, {Text: `"`, To: `\"`}, {Text: "\n", To: `\n`},
		}},
	}}}
}

func interpolation(expr, conv, encoding string, v any) types.Interpolation {
	return types.Interpolation{Value: v, Expression: expr, Conversion: conv, Encoding: encoding}
}

func tmpl(strs []string, interpolations ...types.Interpolation) types.Template {
	return types.Template{Strings: strs, Interpolations: interpolations}
}

func (s *RenderSuite) render(t types.Template) (string, Problems) {
	return Render(t, "x/a.go", goIndex())
}

func (s *RenderSuite) codes(ps Problems) []types.DiagnosticCode {
	var out []types.DiagnosticCode
	for _, p := range ps {
		out = append(out, p.Code)
	}
	return out
}

func (s *RenderSuite) TestEncodedInterpolationsWriteTheirTokens() {
	out, ps := s.render(tmpl([]string{"func ", "() { return ", " }\n"},
		interpolation("name", "", "ident", "Run"), interpolation("msg", "", "string", "say \"hi\"\n")))
	s.Empty(ps)
	s.Equal("func Run() { return \"say \\\"hi\\\"\\n\" }\n", out)
}

func (s *RenderSuite) TestRawCopiesTheValueAndRefusesTheRisky() {
	out, ps := s.render(tmpl([]string{"a ", " b"}, interpolation("x", "", "raw", "!?")))
	s.Empty(ps)
	s.Equal("a !? b", out)

	_, ps = s.render(tmpl([]string{"", ""}, interpolation("x", "", "raw", "")))
	s.Equal([]types.DiagnosticCode{types.EmitRefusedValue}, s.codes(ps))
	_, ps = s.render(tmpl([]string{"", ""}, interpolation("x", "", "raw", "a\nb")))
	s.Equal([]types.DiagnosticCode{types.EmitRefusedValue}, s.codes(ps))
}

func (s *RenderSuite) TestBangSWritesAScalarAsText() {
	out, ps := s.render(tmpl([]string{"port ", " ", " ", ""},
		interpolation("port", "s", "raw", 8080), interpolation("on", "s", "raw", true), interpolation("r", "s", "raw", 1.5)))
	s.Empty(ps)
	s.Equal("port 8080 true 1.5", out)

	_, ps = s.render(tmpl([]string{"", ""}, interpolation("t", "s", "raw", types.Template{Strings: []string{""}})))
	s.Equal([]types.DiagnosticCode{types.EmitWrongKind}, s.codes(ps))
}

func (s *RenderSuite) TestOtherConversionsAreRefused() {
	for _, c := range []string{"r", "a"} {
		_, ps := s.render(tmpl([]string{"", ""}, interpolation("x", c, "raw", "v")))
		s.Equal([]types.DiagnosticCode{types.EmitConversion}, s.codes(ps))
	}
}

func (s *RenderSuite) TestKindsAreChecked() {
	_, ps := s.render(tmpl([]string{"", ""}, interpolation("port", "", "raw", 80)))
	s.Equal([]types.DiagnosticCode{types.EmitWrongKind}, s.codes(ps))
	s.Contains(ps[0].Message, "{{port!s:raw}}")

	_, ps = s.render(tmpl([]string{"", ""}, interpolation("body", "", "block", "text")))
	s.Equal([]types.DiagnosticCode{types.EmitWrongKind}, s.codes(ps))
	s.Contains(ps[0].Message, `splice\templateText`)

	_, ps = s.render(tmpl([]string{"", ""}, interpolation("n", "", "ident", types.Template{Strings: []string{""}})))
	s.Equal([]types.DiagnosticCode{types.EmitWrongKind}, s.codes(ps))
}

func (s *RenderSuite) TestAnInterpolationWithNoEncodingIsRefused() {
	_, ps := s.render(tmpl([]string{"", ""}, interpolation("pkg", "", "", "p")))
	s.Equal([]types.DiagnosticCode{types.EmitNoEncoding}, s.codes(ps))
}

func (s *RenderSuite) TestAnUnknownEncodingNamesWhatExists() {
	_, ps := s.render(tmpl([]string{"", ""}, interpolation("v", "", "comment", "p")))
	s.Equal([]types.DiagnosticCode{types.EmitUnknownEncoding}, s.codes(ps))
	s.Contains(ps[0].Message, "block, ident, raw, string")

	_, ps = Render(tmpl([]string{"", ""}, interpolation("v", "", "string", "p")), "a.yaml", goIndex())
	s.Equal([]types.DiagnosticCode{types.EmitUnknownEncoding}, s.codes(ps))
	s.Contains(ps[0].Message, ".yaml")
}

func (s *RenderSuite) TestEncodingsRefuseWhatTheyCannotWrite() {
	_, ps := s.render(tmpl([]string{"", ""}, interpolation("n", "", "ident", "type")))
	s.Equal([]types.DiagnosticCode{types.EmitRefusedValue}, s.codes(ps))
	_, ps = s.render(tmpl([]string{"", ""}, interpolation("n", "", "ident", "two words")))
	s.Equal([]types.DiagnosticCode{types.EmitRefusedValue}, s.codes(ps))
}

func (s *RenderSuite) TestABlockCarriesTheInterpolationIndentation() {
	inner := tmpl([]string{"if x {\n\treturn\n}\n"})
	out, ps := s.render(tmpl([]string{"func f() {\n\t", "\n}\n"}, interpolation("body", "", "block", inner)))
	s.Empty(ps)
	s.Equal("func f() {\n\tif x {\n\t\treturn\n\t}\n}\n", out)
}

func (s *RenderSuite) TestABlockLeavesEmptyLinesEmpty() {
	inner := tmpl([]string{"a\n\nb\n"})
	out, ps := s.render(tmpl([]string{"  ", "\n"}, interpolation("body", "", "block", inner)))
	s.Empty(ps)
	s.Equal("  a\n\n  b\n", out)
}

func (s *RenderSuite) TestAOneLineBlockIsInline() {
	inner := tmpl([]string{"a, b\n"})
	out, ps := s.render(tmpl([]string{"f(", ") // end\n"}, interpolation("args", "", "block", inner)))
	s.Empty(ps)
	s.Equal("f(a, b) // end\n", out)
}

func (s *RenderSuite) TestAMultiLineBlockSharingALineIsRefused() {
	inner := tmpl([]string{"a\nb\n"})
	_, ps := s.render(tmpl([]string{"x = ", "\n"}, interpolation("body", "", "block", inner)))
	s.Equal([]types.DiagnosticCode{types.EmitBlockShape}, s.codes(ps))
	s.Equal(2, ps[0].Line)

	_, ps = s.render(tmpl([]string{"\t", " tail\n"}, interpolation("body", "", "block", inner)))
	s.Equal([]types.DiagnosticCode{types.EmitBlockShape}, s.codes(ps))
}

func (s *RenderSuite) TestAnEmptyBlockOnItsOwnLineRemovesTheLine() {
	empty := tmpl([]string{""})
	out, ps := s.render(tmpl([]string{"a\n\t", "\nb\n"}, interpolation("opt", "", "block", empty)))
	s.Empty(ps)
	s.Equal("a\nb\n", out)

	out, ps = s.render(tmpl([]string{"a\nx", "y\n"}, interpolation("opt", "", "block", empty)))
	s.Empty(ps)
	s.Equal("a\nxy\n", out)
}

func (s *RenderSuite) TestBlocksNestAndRenderWithTheSameEncodings() {
	leaf := tmpl([]string{"name := ", "\n"}, interpolation("v", "", "string", "q\"x"))
	mid := tmpl([]string{"if x {\n\t", "\n}\n"}, interpolation("leaf", "", "block", leaf))
	out, ps := s.render(tmpl([]string{"func f() {\n\t", "\n}\n"}, interpolation("mid", "", "block", mid)))
	s.Empty(ps)
	s.Equal("func f() {\n\tif x {\n\t\tname := \"q\\\"x\"\n\t}\n}\n", out)
}

func (s *RenderSuite) TestANestedRefusalSaysWhereItSits() {
	leaf := types.Template{Strings: []string{"\n", ""}, Interpolations: []types.Interpolation{interpolation("n", "", "ident", "type")}, Source: "leaf.go.tmpl"}
	_, ps := s.render(tmpl([]string{"", ""}, interpolation("leaf", "", "block", leaf)))
	s.Equal([]types.DiagnosticCode{types.EmitRefusedValue}, s.codes(ps))
	s.Contains(ps[0].Message, "leaf.go.tmpl:3")
}

func (s *RenderSuite) TestEveryRefusalIsReportedWithItsLine() {
	_, ps := s.render(tmpl([]string{"a\n", "\n", "\n", ""},
		interpolation("x", "", "", "v"), interpolation("y", "r", "raw", "v"), interpolation("z", "", "raw", 1)))
	s.Equal([]types.DiagnosticCode{types.EmitNoEncoding, types.EmitConversion, types.EmitWrongKind}, s.codes(ps))
	s.Equal([]int{3, 4, 5}, []int{ps[0].Line, ps[1].Line, ps[2].Line})
}

func (s *RenderSuite) TestAMalformedTemplateIsRefused() {
	_, ps := s.render(types.Template{Strings: []string{"a"}, Interpolations: []types.Interpolation{interpolation("x", "", "raw", "v")}})
	s.Equal([]types.DiagnosticCode{types.EmitBadShape}, s.codes(ps))
}

func (s *RenderSuite) TestAParsedFileRendersByteForByte() {
	tpl, probs := Load("a.go.tmpl", []byte("{{interpolation}}\npackage {{pkg:ident}}\n\n// {{doc:string}}\n"),
		map[string]any{"pkg": "price", "doc": "Round"})
	s.Empty(probs)
	out, ps := s.render(tpl)
	s.Empty(ps)
	s.Equal("package price\n\n// \"Round\"\n", out)
}

func (s *RenderSuite) TestJoinConcatenatesTemplatesAroundTheSeparator() {
	one := tmpl([]string{"case ", ":\n"}, interpolation("c", "", "string", "a"))
	two := tmpl([]string{"case ", ":\n"}, interpolation("c", "", "string", "b"))
	joined := Join([]types.Template{one, two}, "")
	s.Equal([]string{"case ", ":\ncase ", ":\n"}, joined.Strings)
	out, ps := s.render(tmpl([]string{"switch {\n\t", "\n}\n"}, interpolation("cases", "", "block", joined)))
	s.Empty(ps)
	s.Equal("switch {\n\tcase \"a\":\n\tcase \"b\":\n}\n", out)
}

func (s *RenderSuite) TestJoinPutsTheSeparatorBetweenPartsOnly() {
	a := tmpl([]string{"x"})
	b := tmpl([]string{"y"})
	out, ps := s.render(Join([]types.Template{a, b, a}, ", "))
	s.Empty(ps)
	s.Equal("x, y, x", out)

	empty := Join(nil, ", ")
	s.Equal([]string{""}, empty.Strings)
	s.Empty(empty.Interpolations)
}

func (s *RenderSuite) TestARecursiveBlockReturnsAProblem() {
	t := types.Template{Strings: []string{"", ""}, Interpolations: []types.Interpolation{{Encoding: "block", Expression: "self"}}}
	t.Interpolations[0].Value = t
	_, problems := Render(t, "out.txt", nil)
	s.Require().Len(problems, 1)
	s.Equal(types.EmitBadShape, problems[0].Code)
}

func (s *RenderSuite) TestAnInterpolationWithNoExpressionIsStillNamed() {
	_, ps := s.render(tmpl([]string{"", ""}, interpolation("", "", "", "x")))
	s.Require().Len(ps, 1)
	s.True(strings.HasPrefix(ps[0].Message, "an splice\\templateValue value with no expression names no encoding"), ps[0].Message)
}

func (s *RenderSuite) TestAnUnknownEncodingNamesTheLanguageWhenTheSpellIsUnknown() {
	index := map[string]spells.LanguageEncodings{".go": {Language: "go"}}
	_, ps := Render(tmpl([]string{"", ""}, interpolation("x", "", "path", "a")), "a.go", index)
	s.Equal(Problems{{Code: types.EmitUnknownEncoding, Line: 2, Column: 1,
		Message: "the spell declaring go declares no path encoding for .go (a.go); block, raw exist. add it to the spell's mgs_getLanguage, or encode in Buzz and name raw"}}, ps)
}
