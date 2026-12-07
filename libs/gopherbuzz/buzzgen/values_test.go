package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ValuesSuite struct{ lowering }

func TestValues(t *testing.T) { suite.Run(t, new(ValuesSuite)) }

func (s *ValuesSuite) TestStructComparisonRefuses() {
	s.refuses("type P struct{ X int }\n\nfunc F(a, b P) bool { return a == b }", gapValueCopy, "comparing struct values")
}
