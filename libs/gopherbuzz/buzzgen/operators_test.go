package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type OperatorsSuite struct{ lowering }

func TestOperators(t *testing.T) { suite.Run(t, new(OperatorsSuite)) }

func (s *OperatorsSuite) TestAndNotRefuses() {
	s.refuses("func F(a, b int) int { return a &^ b }", gapExpression, "&^: Buzz has no and-not operator")
}
