package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type GenericsSuite struct{ lowering }

func TestGenerics(t *testing.T) { suite.Run(t, new(GenericsSuite)) }

func (s *GenericsSuite) TestGenericFunctionRefuses() {
	s.refuses("func F[T any](v T) T { return v }", gapGeneric, "generic function F")
}
