package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type SlicesSuite struct{ lowering }

func TestSlices(t *testing.T) { suite.Run(t, new(SlicesSuite)) }

func (s *SlicesSuite) TestMinRefusesSignedZeroAndNaN() {
	s.refuses("import \"slices\"\n\nfunc F(xs []float64) float64 { return slices.Min(xs) }", gapExpression, "slices.Min requires signed zero")
}

func (s *SlicesSuite) TestSortedRefusesNaNOrdering() {
	s.refuses("import \"slices\"\n\nfunc F(xs []float32) []float32 { return slices.Sorted(slices.Values(xs)) }", gapExpression, "slices.Sorted requires NaN ordering")
}

func (s *SlicesSuite) TestMinAgreesOnInts() {
	s.agree(`package probe
import (
	"slices"
	"strconv"
)
func Probe() string { return strconv.Itoa(slices.Min([]int{4, -2, 3})) }`)
}

func (s *SlicesSuite) TestSortedAgreesAndLeavesInputAlone() {
	s.agree(`package probe
import (
	"slices"
	"strings"
)
func Probe() string {
	values := []string{"c", "a", "b"}
	return strings.Join(values, "") + "|" + strings.Join(slices.Sorted(slices.Values(values)), "")
}`)
}

func (s *SlicesSuite) TestValuesRefusesIterator() {
	s.refuses("import \"slices\"\n\nfunc F(xs []int) { slices.Values(xs) }", gapStatement, "slices.Values returns an iterator")
}

func (s *SlicesSuite) TestCapRefuses() {
	s.refuses("func F(xs []int) int { return cap(xs) }", gapExpression, "cap: Buzz lists have no capacity")
}

func (s *SlicesSuite) TestThreeIndexSliceRefuses() {
	s.refuses("func F(xs []int) []int { return xs[0:1:2] }", gapExpression, "three-index slice")
}
