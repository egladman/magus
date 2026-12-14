package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ViewsSuite struct{ lowering }

func TestViews(t *testing.T) { suite.Run(t, new(ViewsSuite)) }

func (s *ViewsSuite) TestOverlap() {
	s.agree(`package probe
import "strconv"
func Probe() string {
	a := []int{1, 2, 3, 4}
	b := a[1:3]
	c := b[1:]
	c[0] = 7
	a[1]++
	return strconv.Itoa(b[0]*100 + a[2]*10 + len(c))
}`)
}

func (s *ViewsSuite) TestAppendSharesUntilCapacity() {
	s.agree(`package probe
import "strconv"
func Probe() string {
	a := []int{1, 2, 3, 4}
	b := a[1:2]
	b = append(b, 5, 6)
	c := b
	b = append(b, 7)
	b[0] = 8
	return strconv.Itoa(a[2]*1000 + c[0]*100 + b[0]*10 + len(c))
}`)
}

func (s *ViewsSuite) TestFullSliceLimitsAppend() {
	s.agree(`package probe
import "strconv"
func Probe() string {
	a := make([]int, 2, 5)
	b := a[1:4:4]
	b[0] = 4
	c := b[:1:1]
	c = append(c, 8)
	return strconv.Itoa(a[1]*100 + cap(b)*10 + b[1])
}`)
}

func (s *ViewsSuite) TestRangeKeepsItsOriginalHeader() {
	s.agree(`package probe
import "strconv"
func Probe() string {
	var a = []int{1, 2, 3, 4}
	b := a[1:]
	sum := 0
	for i, v := range b {
		if i == 0 {
			b = b[:1]
			a[2] = 7
		}
		sum += v
	}
	return strconv.Itoa(sum*10 + len(b))
}`)
}

func (s *ViewsSuite) TestGrowthDetachesOldStorage() {
	s.agree(`package probe
import "strconv"
func Probe() string {
	items := []int{1, 2}
	original := items
	for i := 0; i < 1024; i++ {
		items = append(items, i)
	}
	items[1] = 5
	return strconv.Itoa(original[1] + items[1025])
}`)
}

func (s *ViewsSuite) TestAppendOverlappingRange() {
	s.agree(`package probe
import "strconv"
func Probe() string {
	a := []int{1, 2, 3, 4}
	b := a[:1]
	b = append(b, a[:3]...)
	var c []int
	c = append(c, b...)
	return strconv.Itoa(a[2]*100 + a[3]*10 + c[3])
}`)
}

func (s *ViewsSuite) TestBounds() {
	const src = `package probe
func Probe() string {
	a := []int{1, 2}
	b := a[1:]
	i := 1
	b[i] = 9
	return "unreachable"
}`
	files := map[string]string{"probe/probe.go": src}
	modules := s.generate(files, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	_, err := s.goRun(files)
	s.Require().Error(err)
	err = s.session(modules, nil).Exec(s.T().Context(), probeDriver)
	s.Require().ErrorContains(err, "index out of range")
}
