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

func (s *SlicesSuite) TestMaxAgreesOnIntsAndStrings() {
	s.agree(`package probe
import (
 "slices"
 "strconv"
)
func Probe() string {
 return strconv.Itoa(slices.Max([]int{-4, 7, 3})) + "|" + slices.Max([]string{"a", "z", "b"})
}`)
}

func (s *SlicesSuite) TestMaxRefusesSignedZeroAndNaN() {
	s.refuses("import \"slices\"\nfunc F(xs []float64) float64 { return slices.Max(xs) }", gapExpression, "slices.Max requires signed zero")
}

func (s *SlicesSuite) TestDeleteFuncAgreesWithCallbackOrder() {
	s.agree(`package probe
import (
 "slices"
 "strings"
)
func Probe() string {
 seen := ""
 kept := slices.DeleteFunc([]string{"a", "b", "c", "b"}, func(v string) bool {
  seen += v
  return v == "b"
 })
 return seen + "|" + strings.Join(kept, "")
}`)
}

func (s *SlicesSuite) TestDeleteFuncAgreesOnEmptyAllAndNone() {
	s.agree(`package probe
import (
 "slices"
 "strconv"
 "strings"
)
func Probe() string {
 calls := 0
 empty := slices.DeleteFunc([]string{}, func(v string) bool { calls++; return true })
 all := slices.DeleteFunc([]string{"a", "b"}, func(v string) bool { calls++; return true })
 none := slices.DeleteFunc([]string{"a", "b"}, func(v string) bool { calls++; return false })
 return strings.Join(empty, "") + "|" + strings.Join(all, "") + "|" + strings.Join(none, "") + "|" + strconv.Itoa(calls)
}`)
}

func (s *SlicesSuite) TestDeleteFuncAgreesOnFreshFields() {
	s.agree(`package probe
import (
 "slices"
 "strings"
)
func Probe() string {
 seen := ""
 kept := slices.DeleteFunc(strings.Fields(" a  skip\tb c "), func(v string) bool {
  seen += v + ":"
  return v == "skip"
 })
 return seen + "|" + strings.Join(kept, ",")
}`)
}

func (s *SlicesSuite) TestDeleteFuncRefusesAliasedSlice() {
	s.refuses(`import "slices"
func F(xs []int) []int { return slices.DeleteFunc(xs, func(v int) bool { return v == 0 }) }`, gapValueCopy, "aliases can observe compaction")
}

func (s *SlicesSuite) TestDeleteFuncRefusesSliceView() {
	s.refuses(`import "slices"
func F(xs []int) []int { return slices.DeleteFunc(xs[:], func(v int) bool { return v == 0 }) }`, gapValueCopy, "aliases can observe compaction")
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
