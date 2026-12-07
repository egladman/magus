package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type VariadicSuite struct{ lowering }

func TestVariadic(t *testing.T) { suite.Run(t, new(VariadicSuite)) }

func (s *VariadicSuite) TestVariadicParameterRefuses() {
	s.refuses("func F(xs ...int) int { return len(xs) }", gapVariadic, "variadic parameter")
}
