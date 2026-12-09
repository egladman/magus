package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ConcurrencySuite struct{ lowering }

func TestConcurrency(t *testing.T) { suite.Run(t, new(ConcurrencySuite)) }

func (s *ConcurrencySuite) TestGoStatementRefuses() {
	s.refuses("func G() {}\n\nfunc F() { go G() }", gapGoroutine, "go statement")
}

func (s *ConcurrencySuite) TestSelectRefuses() {
	s.refuses("func F() {\n\tselect {}\n}", gapSelect, "select")
}

func (s *ConcurrencySuite) TestChannelTypeRefuses() {
	s.refuses("func F(c chan int) int { return 1 }", gapChannel, "channel chan int")
}
