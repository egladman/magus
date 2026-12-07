package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type StringsSuite struct{ lowering }

func TestStrings(t *testing.T) { suite.Run(t, new(StringsSuite)) }

func (s *StringsSuite) TestBuilderWriteRuneRefuses() {
	s.refuses("import \"strings\"\n\nfunc F() string {\n\tvar b strings.Builder\n\tb.WriteRune('x')\n\treturn b.String()\n}", stdGap("strings"), "strings.Builder.WriteRune")
}
