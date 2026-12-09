package buzzgen

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type RunesSuite struct{ lowering }

func TestRunes(t *testing.T) { suite.Run(t, new(RunesSuite)) }

const runesWalk = "func Walk(s string) string {\n\tout := \"\"\n\tfor i, r := range s {\n\t\tout += strconv.Itoa(i) + \":\" + strconv.Itoa(int(r)) + \" \"\n\t}\n\treturn out\n}\n\n"

// walk is runesWalk, run by Go.
func walk(s string) string {
	out := ""
	for i, r := range s {
		out += strconv.Itoa(i) + ":" + strconv.Itoa(int(r)) + " "
	}
	return out
}

const runesProbe = "package probe\n\nimport \"strconv\"\n\n" + runesWalk +
	"func count(s string) int {\n\tn := 0\n\tfor range s {\n\t\tn++\n\t}\n\treturn n\n}\n\n" +
	"func starts(s string) int {\n\tsum := 0\n\tfor i := range s {\n\t\tsum += i\n\t}\n\treturn sum\n}\n\n" +
	"func lastLetter(s string) int {\n\tlast := -1\n\tfor _, r := range s {\n\t\tif r == ' ' {\n\t\t\tcontinue\n\t\t}\n\t\tif r == '!' {\n\t\t\tbreak\n\t\t}\n\t\tr++\n\t\tlast = int(r)\n\t}\n\treturn last\n}\n\n" +
	"func Probe() string {\n\tout := \"\"\n\tfor _, s := range []string{\"\", \"abc\", \"h\u00e9llo w\", \"\u65e5\u672c\u8a9e\", \"a\U0001F600b!c\"} {\n" +
	"\t\tout += Walk(s) + \"|\" + strconv.Itoa(count(s)) + \"|\" + strconv.Itoa(starts(s)) + \"|\" + strconv.Itoa(lastLetter(s)) + \"\\n\"\n\t}\n\treturn out\n}\n"

func (s *RunesSuite) TestRangeOverAStringWalksRunesAsGoDoes() {
	s.agree(runesProbe)
}

// A lowered string constant cannot hold these bytes, so the driver decodes
// them from base64.
func (s *RunesSuite) TestBytesThatAreNotUTF8ReadAsGoReadsThem() {
	modules := s.generate(map[string]string{"probe/probe.go": runesProbe}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	samples := []string{"a\xffb", "\xe2\x82", "x\xed\xa0\x80", "\xf4\x90\x80\x80", "\xc0\x80", "\xf0\x9f\x98", "\xf0\x9f\x98\x80\x80", "\xdf", "\xe0\x9f\xbf", "\xf0\x8f\xbf\xbf"}
	var want, calls []string
	for _, sample := range samples {
		want = append(want, walk(sample))
		calls = append(calls, "probe\\Walk(\""+base64.StdEncoding.EncodeToString([]byte(sample))+"\".decodeBase64())")
	}
	got := s.run(modules, "import \"probe/gen/probe\";\nexport final got = "+strings.Join(calls, " + \"|\" + ")+";\n")
	s.Equal(strings.Join(want, "|"), got)
}
