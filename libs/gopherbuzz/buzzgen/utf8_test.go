package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type Utf8Suite struct{ lowering }

func TestUtf8(t *testing.T) { suite.Run(t, new(Utf8Suite)) }

func (s *Utf8Suite) TestRuneCountRefuses() {
	s.refuses("import \"unicode/utf8\"\n\nfunc F(s string) int { return utf8.RuneCountInString(s) }", libraryGap("unicode/utf8"), "utf8.RuneCountInString")
}
