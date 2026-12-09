package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type LocalTypesSuite struct{ lowering }

func TestLocalTypes(t *testing.T) { suite.Run(t, new(LocalTypesSuite)) }

func (s *LocalTypesSuite) TestTypeInsideAFunctionRefuses() {
	s.refuses("func F() int {\n\ttype pair struct{ a int }\n\treturn pair{a: 1}.a\n}", gapStatement, "type declared inside a function")
}
