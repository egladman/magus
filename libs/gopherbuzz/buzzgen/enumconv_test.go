package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type EnumconvSuite struct{ lowering }

func TestEnumconv(t *testing.T) { suite.Run(t, new(EnumconvSuite)) }

const kinds = "type Kind string\n\nconst (\n\tKindA Kind = \"a\"\n\tKindB Kind = \"b\"\n)\n\n"

func (s *EnumconvSuite) TestBytesToEnumRefuses() {
	s.refuses(kinds+"func F(b []byte) Kind { return Kind(b) }", gapEnumValue, "only a string converts to an enum")
}

func (s *EnumconvSuite) TestConstantThatIsNoCaseRefuses() {
	s.refuses(kinds+"func F() Kind { return \"zzz\" }", gapEnumValue, "is no case of enum Kind")
}
