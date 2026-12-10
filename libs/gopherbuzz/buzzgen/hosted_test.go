package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type HostedSuite struct{ lowering }

func TestHosted(t *testing.T) { suite.Run(t, new(HostedSuite)) }

func (s *HostedSuite) TestTimeRefusesNamingTheHostModulesDesign() {
	s.refuses("import \"time\"\n\nfunc F() int64 { return time.Now().UnixMilli() }", libraryGap("time"), "host-modules design")
}

func (s *HostedSuite) TestRegexpRefuses() {
	s.refuses("import \"regexp\"\n\nfunc F(s string) bool { return regexp.MustCompile(\"a\").MatchString(s) }", libraryGap("regexp"), "no regular expressions")
}
