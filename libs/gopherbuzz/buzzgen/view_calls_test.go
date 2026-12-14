package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ViewCallsSuite struct{ lowering }

func TestViewCalls(t *testing.T) { suite.Run(t, new(ViewCallsSuite)) }

func (s *ViewCallsSuite) TestAcrossCalls() {
	s.agree(`package probe
import "strconv"
func tail(a []int) []int { return a[1:] }
func put(a []int, v int) []int {
	a = append(a, v)
	return a
}
func Probe() string {
	a := []int{2, 3, 4, 5}
	b := put(tail(a[:3]), 9)
	b[0] = 7
	return strconv.Itoa(a[1]*100 + a[3]*10 + len(b))
}`)
}

func (s *ViewCallsSuite) TestAcrossPackages() {
	s.agreeAcross(map[string]string{
		"window/window.go": `package window
func Head(a []int) []int { return a[:1:2] }
func Set(a []int) { a[0] = 7 }
`,
		"probe/probe.go": `package probe
import (
	"strconv"
	"example.com/m/window"
)
func Probe() string {
	a := []int{1, 2, 3, 4}
	b := window.Head(a[1:])
	window.Set(b)
	b = append(b, 9)
	return strconv.Itoa(a[1]*100 + a[2]*10 + cap(b))
}`,
	}, "window", "probe")
}

func (s *ViewCallsSuite) TestInlineResult() {
	s.agree(`package probe
import "strconv"
func tail(xs []int) []int { return xs[1:] }
func Probe() string {
	a := []int{1, 2, 3, 4}
	b := tail(a)[1:]
	tail(a)[0] = 5
	b[0] = 8
	return strconv.Itoa(tail(a)[1]*100 + cap(tail(a))*10 + len(tail(a)) + a[1])
}`)
}

func (s *ViewCallsSuite) TestCapacityAcrossBoundary() {
	s.agree(`package probe
import "strconv"
func size(xs []int) int { return cap(xs) }
func limit(xs []int) []int { return xs[0:1:2] }
func Probe() string {
	a := make([]int, 2, 5)
	b := limit(a)
	return strconv.Itoa(size(a)*10 + size(b))
}`)
}
