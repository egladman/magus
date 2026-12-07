package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type SlicesSuite struct{ lowering }

func TestSlices(t *testing.T) { suite.Run(t, new(SlicesSuite)) }

func (s *SlicesSuite) TestCapRefuses() {
	s.refuses("func F(xs []int) int { return cap(xs) }", gapExpression, "cap: Buzz lists have no capacity")
}

func (s *SlicesSuite) TestThreeIndexSliceRefuses() {
	s.refuses("func F(xs []int) []int { return xs[0:1:2] }", gapExpression, "three-index slice")
}
