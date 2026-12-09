package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type LabelsSuite struct{ lowering }

func TestLabels(t *testing.T) { suite.Run(t, new(LabelsSuite)) }

func (s *LabelsSuite) TestGotoRefuses() {
	s.refuses("func F() {\n\tgoto done\ndone:\n}", gapGoto, "labeled goto")
}

func (s *LabelsSuite) TestFallthroughRefuses() {
	s.refuses("func F(n int) int {\n\tswitch n {\n\tcase 1:\n\t\tfallthrough\n\tcase 2:\n\t\treturn 2\n\t}\n\treturn 0\n}", gapGoto, "fallthrough")
}
