package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type Utf8Suite struct{ lowering }

func TestUtf8(t *testing.T) { suite.Run(t, new(Utf8Suite)) }

func (s *Utf8Suite) TestRuneCountInStringAgreesForASCIIAndMultibyteRunes() {
	s.agree("package probe\n\nimport (\"strconv\"; \"unicode/utf8\")\n\nfunc Probe() string {\n	values := []string{\"\", \"ascii\", \"héllo\", \"日本語\", \"a😀b\"}\n	out := \"\"\n	for _, value := range values { out += strconv.Itoa(utf8.RuneCountInString(value)) + \"|\" }\n	return out\n}")
}

func (s *Utf8Suite) TestRuneCountInStringAgreesForMalformedBytes() {
	s.agree("package probe\n\nimport (\"strconv\"; \"unicode/utf8\")\n\nfunc Probe() string {\n	values := []string{\"\\xff\", \"\\xe2\\x82\", \"a\\xffb\", \"\\xc0\\x80\"}\n	out := \"\"\n	for _, value := range values { out += strconv.Itoa(utf8.RuneCountInString(value)) + \"|\" }\n	return out\n}")
}

func (s *Utf8Suite) TestRuneStartAgreesForLeadingAndContinuationBytes() {
	s.agree("package probe\n\nimport (\"strconv\"; \"unicode/utf8\")\n\nfunc Probe() string {\n	values := []byte{0, 127, 128, 191, 192, 193, 244, 255}\n	out := \"\"\n	for _, value := range values { out += strconv.FormatBool(utf8.RuneStart(value)) + \"|\" }\n	return out\n}")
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
