package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type IntegersSuite struct{ lowering }

func TestIntegers(t *testing.T) { suite.Run(t, new(IntegersSuite)) }

func (s *IntegersSuite) TestNarrowingConversionRefuses() {
	s.refuses("func F(n int64) int8 { return int8(n) }", gapConversion, "int8(int64) wraps in Go")
}

func (s *IntegersSuite) TestConstantPastFortyEightBitsRefuses() {
	s.refuses("const Big = 1 << 60", gapIntRange, "does not fit a Buzz int")
}
