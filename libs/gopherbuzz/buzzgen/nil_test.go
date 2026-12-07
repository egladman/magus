package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type NilSuite struct{ lowering }

func TestNil(t *testing.T) { suite.Run(t, new(NilSuite)) }

func (s *NilSuite) TestSliceComparedToNilRefuses() {
	s.refuses("func F(xs []int) bool { return xs == nil }", gapExpression, "comparing a slice or map to nil")
}
