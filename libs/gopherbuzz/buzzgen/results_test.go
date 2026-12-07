package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ResultsSuite struct{ lowering }

func TestResults(t *testing.T) { suite.Run(t, new(ResultsSuite)) }

func (s *ResultsSuite) TestErrorUsedInsideAnExpressionRefuses() {
	s.refuses("func G() error { return nil }\n\nfunc F() bool { return G() == nil }", gapMultiResult, "used inside an expression")
}
