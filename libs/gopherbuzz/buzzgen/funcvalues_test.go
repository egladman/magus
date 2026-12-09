package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type FuncvaluesSuite struct{ lowering }

func TestFuncvalues(t *testing.T) { suite.Run(t, new(FuncvaluesSuite)) }

func (s *FuncvaluesSuite) TestMethodValueRefuses() {
	s.refuses("type T struct{ N int }\n\nfunc (t *T) Get() int { return t.N }\n\nfunc F(t *T) func() int { return t.Get }", gapExpression, "method value Get")
}

func (s *FuncvaluesSuite) TestLiteralCalledInPlaceRefuses() {
	s.refuses("func F() int { return func() int { return 1 }() }", gapExpression, "calling a func literal where it is written")
}
