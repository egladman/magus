package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type FmtSuite struct{ lowering }

func TestFmt(t *testing.T) { suite.Run(t, new(FmtSuite)) }

func (s *FmtSuite) TestHexVerbRefuses() {
	s.refuses("import \"fmt\"\n\nfunc F(n int) string { return fmt.Sprintf(\"%x\", n) }", stdGap("fmt"), "buzzgen lowers %s, %v, %d, %q and %w")
}

func (s *FmtSuite) TestPrintlnRefuses() {
	s.refuses("func F() { println(1) }", gapExpression, "builtin println as a statement")
}
