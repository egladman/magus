package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type SlicesSuite struct{ lowering }

func TestSlices(t *testing.T) { suite.Run(t, new(SlicesSuite)) }

func (s *SlicesSuite) TestStackPopPreservesAliases() {
	const src = `package probe
import "strconv"
func Probe() string {
	stack := []int{1, 2}
	stack = append(stack, 3)
	stack = stack[:len(stack)-1]
	shared := []int{4, 5}
	alias := shared
	shared = shared[:len(shared)-1]
	return strconv.Itoa(stack[1] + len(stack) + len(shared) + alias[1])
}`
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	m := modules["probe"]
	s.Require().Empty(m.Refusals)
	s.Contains(m.Source, `\popSlice::<int>(stack)`)
	s.NotContains(m.Source, "stack.sub(")
	s.NotContains(m.Source, `\popSlice::<int>(shared)`)
	s.Equal(s.goProbe(src), s.run(modules, probeDriver))
}

func (s *SlicesSuite) TestStackPopRejectsUnderflow() {
	const src = `package probe
func Probe() string {
	stack := []int{}
	stack = stack[:len(stack)-1]
	return "unexpected success"
}`
	files := map[string]string{"probe/probe.go": src}
	modules := s.generate(files, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	out, err := s.goRun(files)
	s.Require().Error(err)
	s.Contains(out, "slice bounds out of range")
	err = s.session(modules, nil).Exec(s.T().Context(), probeDriver)
	s.Require().ErrorContains(err, "slice bounds out of range")
}

func (s *SlicesSuite) TestMakeInitializesEachElement() {
	s.agree(`package probe
import "strconv"
func Probe() string {
	n := 3
	flags := make([]bool, n)
	words := make([]string, 2, n)
	counts := make([]int, n)
	empty := make([]int, n-3)
	flags[0] = true
	if flags[2] || words[1] != "" || counts[2] != 0 {
		return "wrong zero"
	}
	return strconv.Itoa(len(flags) + len(words) + len(counts) + len(empty))
}`)
}

func (s *SlicesSuite) TestMutableZeroValuesStayIndependent() {
	s.agree(`package probe
import "strconv"
type Cell struct { Count int }
func Probe() string {
	cells := make([]Cell, 2)
	cells[0].Count = 7
	return strconv.Itoa(cells[1].Count)
}`)
}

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
