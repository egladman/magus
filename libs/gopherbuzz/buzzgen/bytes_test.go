package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type BytesSuite struct{ lowering }

func TestBytes(t *testing.T) { suite.Run(t, new(BytesSuite)) }

func (s *BytesSuite) TestStringToByteSliceRefuses() {
	s.refuses("func F(s string) []byte { return []byte(s) }", gapConversion, "string to []byte")
}

func (s *BytesSuite) TestBytesPackageRefuses() {
	s.refuses("import \"bytes\"\n\nfunc F(a, b []byte) bool { return bytes.Equal(a, b) }", libraryGap("bytes"), "bytes.Equal")
}
