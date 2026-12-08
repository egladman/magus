package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type IntegersSuite struct{ lowering }

func TestIntegers(t *testing.T) { suite.Run(t, new(IntegersSuite)) }

func (s *IntegersSuite) TestInt64CentsRepresentableMultiplicationAgreesWithGo() {
	s.agree(`package probe

import "fmt"

type Cents int64

func Probe() string {
	var cents Cents = 3_000_000
	var multiplier Cents = 2_000_000
	return fmt.Sprintf("%d", int64(cents*multiplier))
}`)
}

func (s *IntegersSuite) TestSignedNarrowingConversionRefusesWraparound() {
	s.refuses("func F(n int64) int8 { return int8(n) }", gapConversion, "int8(int64) wraps in Go")
}

func (s *IntegersSuite) TestConstantPastFortyEightBitsRefuses() {
	s.refuses("const Big = 1 << 60", gapIntRange, "does not fit a Buzz int")
}
