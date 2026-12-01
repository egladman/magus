package template

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type ParseSuite struct{ suite.Suite }

func TestParse(t *testing.T) { suite.Run(t, new(ParseSuite)) }

func (s *ParseSuite) codes(ps Problems) []types.DiagnosticCode {
	out := make([]types.DiagnosticCode, len(ps))
	for i, p := range ps {
		out[i] = p.Code
	}
	return out
}

func (s *ParseSuite) TestAnInterpolationPassesTheTextAroundItThrough() {
	p, ps := Parse([]byte("{{interpolation}}\nfunc {{name:ident}}() {}\n"))
	s.Empty(ps)
	s.Equal(Parsed{
		Count:          2,
		Strings:        []string{"func ", "() {}\n"},
		Interpolations: []Interpolation{{Name: "name", Encoding: "ident", Line: 2, Column: 6}},
	}, p)
}

func (s *ParseSuite) TestAFileWithNoInterpolationsIsOneString() {
	p, ps := Parse([]byte("{{{interpolation}}}\nplain {{ text }}\n"))
	s.Empty(ps)
	s.Equal([]string{"plain {{ text }}\n"}, p.Strings)
	s.Empty(p.Interpolations)
}

func (s *ParseSuite) TestAShorterBraceRunIsText() {
	p, ps := Parse([]byte("{{interpolation}}\nx := T{a: 1} ${VAR}\n"))
	s.Empty(ps)
	s.Equal([]string{"x := T{a: 1} ${VAR}\n"}, p.Strings)
}

func (s *ParseSuite) TestExtraBracesAroundAnInterpolationAreText() {
	p, ps := Parse([]byte("{{interpolation}}\n{{{name:ident}}}\n"))
	s.Empty(ps)
	s.Equal([]string{"{", "}\n"}, p.Strings)
	s.Equal(2, p.Interpolations[0].Column)
}

func (s *ParseSuite) TestAGithubExpressionPassesUnderCountThree() {
	p, ps := Parse([]byte("{{{interpolation}}}\nsha: ${{ github.sha }} {{{svc:ident}}}\n"))
	s.Empty(ps)
	s.Equal([]string{"sha: ${{ github.sha }} ", "\n"}, p.Strings)
}

func (s *ParseSuite) TestWhitespaceAndConversionAreRead() {
	p, ps := Parse([]byte("{{interpolation}}\n{{ a }}{{\tb!r:q }}{{c!s}}\n"))
	s.Empty(ps)
	s.Equal([]Interpolation{
		{Name: "a", Line: 2, Column: 1},
		{Name: "b", Conversion: "r", Encoding: "q ", Line: 2, Column: 8},
		{Name: "c", Conversion: "s", Line: 2, Column: 19},
	}, []Interpolation{p.Interpolations[0], p.Interpolations[1], p.Interpolations[2]})
}

func (s *ParseSuite) TestTheFinalNewlineIsKept() {
	p, ps := Parse([]byte("{{interpolation}}\na\n\n{{x:raw}}"))
	s.Empty(ps)
	s.Equal([]string{"a\n\n", ""}, p.Strings)
}

func (s *ParseSuite) TestABadHeaderIsRefused() {
	for _, src := range []string{"", "interpolation\nx", "{{hole}}\nx", "{{interpolation}}x\n", "{{interpolation}\nx", "{{ interpolation }}\nx", "{{{{{{{{{interpolation}}}}}}}}}\nx", "{{interpolation}}\r\nx"} {
		_, ps := Parse([]byte(src))
		s.Contains(s.codes(ps), types.EmitBadHeader, "%q", src)
	}
}

func (s *ParseSuite) TestABraceRunOfTwiceTheCountIsRefused() {
	_, ps := Parse([]byte("{{interpolation}}\nx {{{{a:raw}}}}\n"))
	s.Equal(Problems{{
		Code:    types.EmitBadBraces,
		Line:    2,
		Column:  3,
		Message: "4 opening braces in a row: text holds at most 1 with delimiter 2; raise the count on line 1",
	}}, ps)
}

func (s *ParseSuite) TestAnUnclosedInterpolationIsRefused() {
	_, ps := Parse([]byte("{{interpolation}}\n{{a:raw\n}}\n"))
	s.Equal([]types.DiagnosticCode{types.EmitBadBraces}, s.codes(ps))
	s.Equal(2, ps[0].Line)
}

func (s *ParseSuite) TestAnInterpolationClosedByTooFewBracesIsRefused() {
	_, ps := Parse([]byte("{{{interpolation}}}\n{{{a:raw}}\n"))
	s.Equal([]types.DiagnosticCode{types.EmitBadBraces}, s.codes(ps))
}

func (s *ParseSuite) TestABadInterpolationInsideIsRefused() {
	for _, body := range []string{"", "  ", "9a", "a.b", "a[0]", "a=", "a!x", "a!", "a b", "a:{x}", "é"} {
		_, ps := Parse([]byte(fmt.Sprintf("{{interpolation}}\n{{%s}}\n", body)))
		s.Equal([]types.DiagnosticCode{types.EmitBadInterpolation}, s.codes(ps), "%q", body)
	}
}

func (s *ParseSuite) TestBadBytesAreRefusedOncePerKindPerLine() {
	_, ps := Parse([]byte("\xef\xbb\xbf{{interpolation}}\na\r\nb\r\nc\x00\x00\xff\n"))
	s.Equal([]types.DiagnosticCode{
		types.EmitBadBytes, types.EmitBadBytes, types.EmitBadBytes, types.EmitBadBytes, types.EmitBadBytes,
	}, s.codes(ps))
	s.Equal([]int{1, 2, 3, 4, 4}, []int{ps[0].Line, ps[1].Line, ps[2].Line, ps[3].Line, ps[4].Line})
}

func (s *ParseSuite) TestLoadBindsValuesInOrder() {
	t, ps := Load("a.tmpl", []byte("{{interpolation}}\n{{x:ident}} {{y!s:string}} {{x:raw}}\n"), map[string]any{"x": "A", "y": 3})
	s.Empty(ps)
	s.Equal(types.Template{
		Strings: []string{"", " ", " ", "\n"},
		Interpolations: []types.Interpolation{
			{Value: "A", Expression: "x", Encoding: "ident"},
			{Value: 3, Expression: "y", Conversion: "s", Encoding: "string"},
			{Value: "A", Expression: "x", Encoding: "raw"},
		},
		Source: "a.tmpl",
	}, t)
}

func (s *ParseSuite) TestLoadRefusesMissingUnusedAndNullValues() {
	_, ps := Load("a.tmpl", []byte("{{interpolation}}\n{{a:raw}} {{b:raw}} {{n:raw}} {{n:raw}}\n"), map[string]any{"a": "1", "n": nil, "z": "9"})
	s.Equal([]types.DiagnosticCode{types.EmitMissingValue, types.EmitNullValue, types.EmitUnusedValue}, s.codes(ps))
	s.Equal(0, ps[2].Line)
}

func (s *ParseSuite) TestLoadChecksTypesAtConstruction() {
	_, ps := Load("x.tmpl", []byte("{{interpolation}}\n{{n:raw}} {{v!s:raw}} {{body:block}}"),
		map[string]any{"n": 3, "v": []any{}, "body": "x"})
	s.Equal([]types.DiagnosticCode{types.EmitWrongKind, types.EmitWrongKind, types.EmitWrongKind}, s.codes(ps))
}

func (s *ParseSuite) TestLoadRefusesAnInterpolationTypedWithTheWrongCount() {
	_, ps := Load("a.tmpl", []byte("{{interpolation}}\n{{a:raw}} {b:raw} {c}\n"), map[string]any{"a": "1", "b": "2"})
	s.Equal([]types.DiagnosticCode{types.EmitBadBraces}, s.codes(ps))
	s.Equal(11, ps[0].Column)
}

func (s *ParseSuite) TestLoadReportsEveryProblemInOnePass() {
	_, ps := Load("a.tmpl", []byte("{{interpolation}}\n{{a.b:raw}}\n{{{{x}}}}\n{{q:raw}}\n"), map[string]any{})
	s.Equal([]types.DiagnosticCode{types.EmitBadInterpolation, types.EmitBadBraces}, s.codes(ps))
}

func (s *ParseSuite) TestAProblemNamesItsPlace() {
	_, ps := Parse([]byte("{{interpolation}}\n  {{a.b}}\n"))
	s.Equal("t.tmpl:2:5: [MGS1066] interpolation \"a.b\" reads a dotted or indexed name: compute one name in Buzz", ps.Lines("t.tmpl")[0])
}
