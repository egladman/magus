package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type StrconvSuite struct{ lowering }

func TestStrconv(t *testing.T) { suite.Run(t, new(StrconvSuite)) }

func (s *StrconvSuite) TestFormatIntInHexRefuses() {
	s.refuses("import \"strconv\"\n\nfunc F(n int64) string { return strconv.FormatInt(n, 16) }", stdGap("strconv"), "strconv.FormatInt in a base other than 10")
}
