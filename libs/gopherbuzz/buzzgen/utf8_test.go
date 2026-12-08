package buzzgen

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"
)

type Utf8Suite struct{ lowering }

func TestUtf8(t *testing.T) { suite.Run(t, new(Utf8Suite)) }

func (s *Utf8Suite) TestRuneCountInStringAgreesForASCIIAndMultibyteRunes() {
	s.agree("package probe\n\nimport (\"strconv\"; \"unicode/utf8\")\n\nfunc Probe() string {\n\tvalues := []string{\"\", \"ascii\", \"héllo\", \"日本語\", \"a😀b\"}\n\tout := \"\"\n\tfor _, value := range values { out += strconv.Itoa(utf8.RuneCountInString(value)) + \"|\" }\n\treturn out\n}")
}

func (s *Utf8Suite) TestRuneCountInStringAgreesForMalformedBytes() {
	s.agree("package probe\n\nimport (\"strconv\"; \"unicode/utf8\")\n\nfunc Probe() string {\n\tvalues := []string{\"\\xff\", \"\\xe2\\x82\", \"a\\xffb\", \"\\xc0\\x80\"}\n\tout := \"\"\n\tfor _, value := range values { out += strconv.Itoa(utf8.RuneCountInString(value)) + \"|\" }\n\treturn out\n}")
}

func (s *Utf8Suite) TestRuneStartAgreesForLeadingAndContinuationBytes() {
	s.agree("package probe\n\nimport (\"strconv\"; \"unicode/utf8\")\n\nfunc Probe() string {\n\tvalues := []byte{0, 127, 128, 191, 192, 193, 244, 255}\n\tout := \"\"\n\tfor _, value := range values { out += strconv.FormatBool(utf8.RuneStart(value)) + \"|\" }\n\treturn out\n}")
}

func (s *Utf8Suite) TestRuneStartAgreesWhenArgumentHasSideEffects() {
	s.agree("package probe\n\nimport (\"strconv\"; \"unicode/utf8\")\n\nvar calls int\nfunc next() byte { calls++; return 128 }\nfunc Probe() string { result := utf8.RuneStart(next()); return strconv.FormatBool(result) + strconv.Itoa(calls) }")
}

func (s *Utf8Suite) TestDecodeRuneInStringRefuses() {
	s.refuses("import \"unicode/utf8\"\n\nfunc F(s string) rune { r, _ := utf8.DecodeRuneInString(s); return r }", libraryGap("unicode/utf8"), "utf8.DecodeRuneInString")
}

func (s *Utf8Suite) TestRuneCountInStringAgreesForNULCombiningAndReplacementRunes() {
	s.agree("package probe\n\nimport (\"strconv\"; \"unicode/utf8\")\n\nfunc Probe() string { values := []string{\"a\\x00b\", \"é\", \"�\"}; result := \"\"; for _, value := range values { result += strconv.Itoa(utf8.RuneCountInString(value)) + \"|\" }; return result }")
}

func (s *Utf8Suite) TestFullRuneAgreesForNamedInputCases() {
	cases := []struct {
		name string
		expr string
	}{
		{name: "nil", expr: "nil"},
		{name: "empty", expr: "[]byte{}"},
		{name: "ASCII", expr: "[]byte{'a'}"},
		{name: "two-byte partial", expr: "[]byte{0xc2}"},
		{name: "two-byte complete", expr: "[]byte{0xc2, 0xa2}"},
		{name: "three-byte partial", expr: "[]byte{0xe2, 0x82}"},
		{name: "invalid continuation is complete", expr: "[]byte{0xe2, 'A'}"},
		{name: "overlong prefix is malformed", expr: "[]byte{0xe0, 0x80}"},
		{name: "three-byte complete", expr: "[]byte{0xe2, 0x82, 0xac}"},
		{name: "four-byte partial", expr: "[]byte{0xf0, 0x9f, 0x98}"},
		{name: "invalid third byte is complete", expr: "[]byte{0xf0, 0x90, 'A'}"},
		{name: "four-byte complete", expr: "[]byte{0xf0, 0x9f, 0x98, 0x80}"},
		{name: "invalid leading byte", expr: "[]byte{0x80}"},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			src := fmt.Sprintf("package probe\nimport (\"strconv\"; \"unicode/utf8\")\nfunc Probe() string { return strconv.FormatBool(utf8.FullRune(%s)) }", tc.expr)
			s.agree(src)
		})
	}
}
