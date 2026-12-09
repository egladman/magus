package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type UrlsSuite struct{ lowering }

func TestUrls(t *testing.T) { suite.Run(t, new(UrlsSuite)) }

func (s *UrlsSuite) TestEscapeAgrees() {
	s.agree(`package probe
import "net/url"
func Probe() string {
    out := ""
    for _, text := range []string{"", "plain-text_1.~", "a b", "a+b", "a/b?c=d&e", "$&+,/:;=?@", "!*'()#[]%", "héllo 日本", "\x00\x7f"} {
        out += "[" + url.QueryEscape(text) + "|" + url.PathEscape(text) + "]"
    }
    return out
}`)
}

func (s *UrlsSuite) TestUnescapeAgrees() {
	s.agree(`package probe
import (
    "fmt"
    "net/url"
)
func Probe() string {
    out := ""
    for _, text := range []string{"", "plain", "a+b", "a%20b", "%41%62%4a%4A", "%e6%97%a5%E6%9C%AC", "%", "%4", "%zz", "%4g", "ab%", "ab%2", "x%zzyyy", "100%"} {
        q, qerr := url.QueryUnescape(text)
        p, perr := url.PathUnescape(text)
        out += fmt.Sprintf("[%q|%v|%q|%v]", q, qerr, p, perr)
    }
    return out
}`)
}

func (s *UrlsSuite) TestParseRefusesNamingTheHostModule() {
	s.refuses("import \"net/url\"\n\nfunc F(s string) bool { _, err := url.Parse(s); return err == nil }", libraryGap("net/url"), "net/url.Parse")
}
