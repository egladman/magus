package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type MathSuite struct{ lowering }

func TestMath(t *testing.T) { suite.Run(t, new(MathSuite)) }

func (s *MathSuite) TestMathRefuses() {
	s.refuses("import \"math\"\n\nfunc F(x float64) float64 { return math.Sqrt(x) }", libraryGap("math"), "math.Sqrt")
}
