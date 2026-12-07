package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type HostedSuite struct{ lowering }

func TestHosted(t *testing.T) { suite.Run(t, new(HostedSuite)) }

func (s *HostedSuite) TestRegexpRefuses() {
	s.refuses("import \"regexp\"\n\nfunc F(s string) bool { return regexp.MustCompile(\"a\").MatchString(s) }", libraryGap("regexp"), "no regular expressions")
}
