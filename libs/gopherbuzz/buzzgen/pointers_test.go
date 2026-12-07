package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type PointersSuite struct{ lowering }

func TestPointers(t *testing.T) { suite.Run(t, new(PointersSuite)) }

func (s *PointersSuite) TestPointerToScalarRefuses() {
	s.refuses("func F(p *int) int { return 1 }", gapAddressOf, "pointer to int")
}
