package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type FmtSuite struct{ lowering }

func TestFmt(t *testing.T) { suite.Run(t, new(FmtSuite)) }

func (s *FmtSuite) TestHexVerbRefuses() {
	s.refuses("import \"fmt\"\n\nfunc F(n int) string { return fmt.Sprintf(\"%x\", n) }", stdGap("fmt"), "buzzgen lowers %s, %v, %d, %q, %f and %w")
}

func (s *FmtSuite) TestFixedFloatAgrees() {
	s.agree(`package probe
import "fmt"
func Probe() string {
    out := ""
    for _, v := range []float64{0, 0.05, 0.15, 0.25, 0.35, 0.45, 0.5, 1.5, 2.5, 3.5, 9.95, 99.95, 0.999, 2.675, 1.005, 123456.789, 3.14159, 1e-10, 1e9 / 3, 4.7e13, -0.04, -1.25, -2.5, -123.456} {
        out += fmt.Sprintf("[%.1f|%.0f|%.2f|%.3f|%f|%8.1f|%-8.2f|%08.1f|%.f]", v, v, v, v, v, v, v, v, v)
    }
    return out
}`)
}

func (s *FmtSuite) TestFixedFloatRefusesAFlagAndAnInteger() {
	s.refuses("import \"fmt\"\n\nfunc F(v float64) string { return fmt.Sprintf(\"%+.1f\", v) }", stdGap("fmt"), "no other flag")
	s.refuses("import \"fmt\"\n\nfunc F(v int) string { return fmt.Sprintf(\"%.1f\", v) }", stdGap("fmt"), "formats floats only")
}

func (s *FmtSuite) TestPrintlnRefuses() {
	s.refuses("func F() { println(1) }", gapExpression, "builtin println as a statement")
}
