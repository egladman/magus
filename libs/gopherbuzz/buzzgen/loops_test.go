package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type LoopsSuite struct{ lowering }

func TestLoops(t *testing.T) { suite.Run(t, new(LoopsSuite)) }

func (s *LoopsSuite) TestRangeIntoExistingVariablesRefuses() {
	s.refuses("func F(xs []int) int {\n\ti := 0\n\tfor i = range xs {\n\t}\n\treturn i\n}", gapStatement, "range assigning existing variables")
}
