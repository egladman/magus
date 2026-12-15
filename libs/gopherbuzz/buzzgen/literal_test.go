package buzzgen

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type LiteralSuite struct{ suite.Suite }

func TestLiteral(t *testing.T) { suite.Run(t, new(LiteralSuite)) }

type literalWords struct {
	Words []string `json:"words"`
}

func (s *LiteralSuite) TestLongScalarListFillsLines() {
	words := make([]string, 25)
	for i := range words {
		words[i] = "reserved"
	}
	got, err := Literal(literalWords{Words: words}, 0)
	s.Require().NoError(err)
	lines := strings.Split(got, "\n")
	s.Less(len(lines), 10)
	for _, line := range lines {
		s.LessOrEqual(len(line), 96)
	}
	s.Contains(got, `"reserved", "reserved",`)
}
