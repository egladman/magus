package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type EmbeddingSuite struct{ lowering }

func TestEmbedding(t *testing.T) { suite.Run(t, new(EmbeddingSuite)) }

func (s *EmbeddingSuite) TestLiteralSettingAnEmbeddedFieldRefuses() {
	s.refuses("type A struct{ N int }\n\ntype B struct{ A }\n\nfunc F() B { return B{A: A{N: 1}} }", gapEmbedded, "a literal setting an embedded field")
}
