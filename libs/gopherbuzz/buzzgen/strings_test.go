package buzzgen

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type StringsSuite struct{ lowering }

func TestStrings(t *testing.T) { suite.Run(t, new(StringsSuite)) }

func (s *StringsSuite) TestEmptySeparatorAgrees() {
	s.agree(`package probe
import "strings"
func Probe() string {
    out := ""
    for _, text := range []string{"", "abc"} {
        for _, sep := range []string{"", "b", "x"} {
            before, after, found := strings.Cut(text, sep)
            out += "[" + before + "|" + after + "]"
            if found { out += "f" }
            if strings.Contains(text, strings.TrimSpace(sep)) { out += "c" }
            if strings.Index(text, sep) == 0 { out += "z" }
        }
    }
    return out
}`)
}

func (s *StringsSuite) TestConstantSeparatorLowersWithoutEmptyGuard() {
	const src = `package probe

import "strings"

func Probe() string {
	text := "a*b"
	out := ""
	if strings.Contains(text, "*") {
		out += "c"
	}
	if strings.Index(text, "*") == 1 {
		out += "i"
	}
	if strings.Index(text, "x") < 0 {
		out += "m"
	}
	return out
}
`
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	source := modules["probe"].Source
	s.NotContains(source, `== ""`)
	s.Contains(source, `text.indexOf("*") != null`)
	s.Contains(source, `text.indexOf("*") ?? -1`)
	s.Equal(s.goProbe(src), s.run(modules, probeDriver))
}

func (s *StringsSuite) TestContainsAnyAgrees() {
	s.agree(`package probe
import "strings"
func Probe() string {
    out := ""
    for _, text := range []string{"", "abc", "hé😀", "日本語"} {
        for _, chars := range []string{"", "x", "ca", "😀é", "本"} {
            if strings.ContainsAny(text, chars) { out += "y" } else { out += "n" }
        }
    }
    return out
}`)
}

func (s *StringsSuite) TestContainsRuneAgrees() {
	s.agree(`package probe
import "strings"
func Probe() string {
    out := ""
    for _, text := range []string{"", "abc", "hé😀�", "日本語"} {
        for _, r := range []rune{'a', 'é', '😀', '本', -1, 0xD800, 0x110000, 0xFFFD} {
            if strings.ContainsRune(text, r) { out += "y" } else { out += "n" }
        }
    }
    return out
}`)
}

func (s *StringsSuite) TestTrimRightAgrees() {
	s.agree(`package probe
import "strings"
func Probe() string {
    out := ""
    for _, text := range []string{"", "1.500", "1.000", "000", "abc", "hé😀😀", "日本語本"} {
        for _, cutset := range []string{"", "0", "0.", "😀", "本", "z"} {
            out += "[" + strings.TrimRight(text, cutset) + "]"
        }
    }
    return out
}`)
}

func (s *StringsSuite) TestFieldsAgrees() {
	s.agree(`package probe
import "strings"
func Probe() string {
    out := ""
    for _, text := range []string{"", "abc", " \t\n", " a\tb\nc ", "é\u0085本\u00a0😀", "a\u1680b\u2000c\u200ad\u2028e\u2029f\u202fg\u205fh\u3000i", "a\u200bb"} {
        out += "[" + strings.Join(strings.Fields(text), "|") + "]"
    }
    return out
}`)
}

func (s *StringsSuite) TestBuilderWriteBytePreservesRawBytes() {
	s.agree(`package probe
import "strings"
func Probe() string {
    var b strings.Builder
    b.WriteString("before")
    next := func() byte { b.Reset(); return 255 }
    b.WriteByte(next())
    b.WriteByte(0)
    b.WriteByte(128)
    return b.String()
}`)
}

func (s *StringsSuite) TestBuilderWriteRuneAgrees() {
	s.agree(`package probe
import "strings"
func Probe() string {
    var b strings.Builder
    for _, r := range []rune{'a', 'é', '😀', -1, 0xD800, 0x110000, 0} { b.WriteRune(r) }
    return b.String()
}`)
}

func (s *StringsSuite) TestBuilderWriteRuneEvaluatesArgumentBeforeReadingText() {
	s.agree(`package probe
import "strings"
func Probe() string {
    var b strings.Builder
    b.WriteString("before")
    next := func() rune { b.Reset(); return 'x' }
    b.WriteRune(next())
    return b.String()
}`)
}

func (s *StringsSuite) TestTrimImpureOperandsAgree() {
	s.agree(`package probe
import "strings"
import "strconv"
func Probe() string {
    n := 0
    next := func() string { n++; return strconv.Itoa(n) }
    return strings.TrimPrefix(next(), next()) + strings.TrimSuffix(next(), next()) + strconv.Itoa(n)
}`)
}

func (s *StringsSuite) TestReplacerReplaceAgrees() {
	s.agree(`package probe
import "strings"
func Probe() string {
    out := ""
    for _, text := range []string{"", "abcab", "é😀", "aaaa"} {
        out += strings.NewReplacer("ab", "x", "a", "Y", "x", "Z").Replace(text) + "|"
        out += strings.NewReplacer("", "-", "a", "A").Replace(text) + "|"
        out += strings.NewReplacer("a", "A", "", "-").Replace(text) + "|"
        out += strings.NewReplacer().Replace(text) + "|"
    }
    return out
}`)
}

func (s *StringsSuite) TestReplacerImpureArgumentsAgree() {
	s.agree(`package probe
import "strings"
import "strconv"
func Probe() string {
    n := 0
    next := func() string { n++; return strconv.Itoa(n) }
    return strings.NewReplacer(next(), next(), next(), next()).Replace("13") + strconv.Itoa(n)
}`)
}

func (s *StringsSuite) TestReplacerVariadicRefuses() {
	s.refuses("import \"strings\"\nfunc F(pairs []string) string { return strings.NewReplacer(pairs...).Replace(\"x\") }", gapVariadic, "spreading a slice into a variadic parameter")
}

func (s *StringsSuite) TestStringSearchAndFieldsDecodeInvalidUTF8AsGoDoes() {
	const source = `package probe
import "strings"
func Inspect(text, chars string) string {
    out := strings.Join(strings.Fields(text), "|") + "/"
    if strings.ContainsAny(text, chars) { out += "any" }
    if strings.ContainsRune(text, 0xFFFD) { out += "rune" }
    return out
}`
	modules := s.generate(map[string]string{"probe/probe.go": source}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	for _, text := range []string{"a\xffb", "\xe2\x82 \xc0\x80", "a\xed\xa0\x80\t\xf0\x9f"} {
		for _, chars := range []string{"\xff", "é", "\ufffd"} {
			want := strings.Join(strings.Fields(text), "|") + "/"
			if strings.ContainsAny(text, chars) {
				want += "any"
			}
			if strings.ContainsRune(text, 0xFFFD) {
				want += "rune"
			}
			driver := "import \"probe/gen/probe\";\nexport final got = probe\\Inspect(\"" + base64.StdEncoding.EncodeToString([]byte(text)) + "\".decodeBase64(), chars: \"" + base64.StdEncoding.EncodeToString([]byte(chars)) + "\".decodeBase64());\n"
			s.Equal(want, s.run(modules, driver))
		}
	}
}

func (s *StringsSuite) TestBuilderWriteRuneNonPlainReceiverRefuses() {
	s.refuses(`import "strings"
func F(builders []strings.Builder) string {
    builders[0].WriteRune('x')
    return builders[0].String()
}`, stdGap("strings"), "strings.Builder.WriteRune requires a plain builder receiver")
}

func (s *StringsSuite) TestReplacerLocalPointerRefuses() {
	s.refuses(`import "strings"
func F() string {
    r := strings.NewReplacer("a", "b")
    return r.Replace("a")
}`, gapAddress, "pointer to strings.Replacer")
}

func (s *StringsSuite) TestBuilderGrowRefuses() {
	s.refuses("import \"strings\"\nfunc F() string { var b strings.Builder; b.Grow(10); return b.String() }", stdGap("strings"), "strings.Builder.Grow")
}
