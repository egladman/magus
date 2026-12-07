package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type DeferSuite struct{ lowering }

func TestDefer(t *testing.T) { suite.Run(t, new(DeferSuite)) }

func (s *DeferSuite) TestDeferRefuses() {
	s.refuses("func G() {}\n\nfunc F() { defer G() }", gapDefer, "defer")
}

func (s *DeferSuite) TestRecoverRefuses() {
	s.refuses("func F() { recover() }", gapPanic, "recover")
}
