package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type OperatorsSuite struct{ lowering }

func TestOperators(t *testing.T) { suite.Run(t, new(OperatorsSuite)) }

func (s *OperatorsSuite) TestComputedBoundsEvaluateOnce() {
	s.agree(`package probe
import "strconv"
func Probe() string {
	values := []int{0}
	next := func() int {
		values[0]++
		return values[0]
	}
	n := min(next(), next())
	m := max(len(values), next())
	return strconv.Itoa(n*100 + m*10 + values[0])
}`)
}

func (s *OperatorsSuite) TestAndNotRefuses() {
	s.refuses("func F(a, b int) int { return a &^ b }", gapExpression, "&^: Buzz has no and-not operator")
}
