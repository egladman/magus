package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type LocaltypesSuite struct{ lowering }

func TestLocaltypes(t *testing.T) { suite.Run(t, new(LocaltypesSuite)) }

func (s *LocaltypesSuite) TestTypeInsideAFunctionRefuses() {
	s.refuses("func F() int {\n\ttype pair struct{ a int }\n\treturn pair{a: 1}.a\n}", gapStatement, "type declared inside a function")
}
