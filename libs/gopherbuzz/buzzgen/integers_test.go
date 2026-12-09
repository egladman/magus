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

// Buzz floors `%`; Go truncates. Proves the support rem gives Go's sign on
// every sign pairing, through a binary, a compound assignment and a for post.
func (s *IntegersSuite) TestSignedRemainderAgreesWithGo() {
	s.agree(`package probe

import "fmt"

func rem(a, b int64) int64 { return a % b }

func remAssign(a, b int64) int64 {
	a %= b
	return a
}

func remPost(a, b int64) int64 {
	n := int64(0)
	for i := a; i < 0; i %= b {
		n++
		i = i + 1
	}
	return n
}

func Probe() string {
	return fmt.Sprintf("%d %d %d %d %d %d %d", rem(-7, 3), rem(7, -3), rem(-7, -3), rem(7, 3), rem(-6, 3), remAssign(-17, 5), remPost(-9, 4))
}`)
}

func (s *IntegersSuite) TestUnsignedRemainderStaysAnOperator() {
	modules := s.generate(map[string]string{"p/p.go": "package p\n\nfunc F(a, b uint32) uint32 { return a % b }\n"}, "p")
	s.Contains(modules["p"].Source, "a % b")
}

// A Buzz shift past 31 is 0. Proves the support shifts agree with Go while
// the answer fits 48 bits, and nothing past that.
func (s *IntegersSuite) TestWideShiftsAgreeWithGo() {
	s.agree(`package probe

import "fmt"

func shr(a int64, n uint) int64 { return a >> n }

func shl(a int64, n uint) int64 { return a << n }

func shrAssign(a int64, n uint) int64 {
	a >>= n
	return a
}

func Probe() string {
	neg, pos := int64(-1<<46), int64(1<<46)
	return fmt.Sprintf("%d %d %d %d %d %d %d %d | %d %d %d %d %d %d | %d %d",
		shr(neg, 31), shr(neg, 32), shr(neg, 40), shr(neg, 47), shr(neg, 64), shr(pos, 32), shr(pos, 46), shr(pos, 100),
		shl(1, 8), shl(1, 31), shl(1, 32), shl(1, 46), shl(-1, 40), shl(3, 0),
		shrAssign(pos, 40), shrAssign(neg, 63))
}`)
}

func (s *IntegersSuite) TestSmallConstantShiftStaysAnOperator() {
	modules := s.generate(map[string]string{"p/p.go": "package p\n\nfunc F(a int64) int64 { return a >> 8 }\n"}, "p")
	s.Contains(modules["p"].Source, "a >> 8")
}
