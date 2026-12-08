package buzzgen

import (
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/stretchr/testify/suite"
)

type BytesSuite struct{ lowering }

func TestBytes(t *testing.T) { suite.Run(t, new(BytesSuite)) }

func (s *BytesSuite) TestUint16AgreementCases() {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "big endian unsigned maximum",
			src: `package probe
import (
	"encoding/binary"
	"fmt"
)
func Probe() string { return fmt.Sprintf("%d", binary.BigEndian.Uint16([]byte{255, 255})) }
`,
		},
		{
			name: "little endian byte order",
			src: `package probe
import (
	"encoding/binary"
	"fmt"
)
func Probe() string { return fmt.Sprintf("%d", binary.LittleEndian.Uint16([]byte{1, 2})) }
`,
		},
		{
			name: "slice evaluated once",
			src: `package probe
import (
	"encoding/binary"
	"fmt"
)
var calls int
func data() []byte { calls++; return []byte{255, 254} }
func Probe() string { value := binary.BigEndian.Uint16(data()); return fmt.Sprintf("%d|%d", value, calls) }
`,
		},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() { s.agree(tc.src) })
	}
}

func (s *BytesSuite) TestUint16GeneratedReadsKeepBoundsChecks() {
	modules := s.generate(map[string]string{"probe/probe.go": `package probe
import "encoding/binary"
func Probe() int { return int(binary.BigEndian.Uint16([]byte{1, 2})) }
`}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	s.Contains(modules["probe"].Source, "buzzgen\\bigEndianUint16(")
	for _, name := range []string{"bigEndianUint16", "littleEndianUint16"} {
		for _, input := range []string{"[]", "[1]"} {
			s.Run(name+input, func() {
				sess := buzz.NewSession(s.T().Context())
				s.T().Cleanup(func() { s.NoError(sess.Close()) })
				err := sess.Exec(s.T().Context(), binarySupport+"\n"+name+"("+input+");")
				s.ErrorContains(err, "Out of bound list access")
			})
		}
	}
}

func (s *BytesSuite) TestOtherBinaryMethodsRefuse() {
	s.refuses("import \"encoding/binary\"\nfunc F(b []byte) uint32 { return binary.BigEndian.Uint32(b) }", stdGap("encoding/binary"), "bigEndian.Uint32")
}

func (s *BytesSuite) TestStringToByteSliceRefuses() {
	s.refuses("func F(s string) []byte { return []byte(s) }", gapConversion, "string to []byte")
}

func (s *BytesSuite) TestBytesPackageRefuses() {
	s.refuses("import \"bytes\"\n\nfunc F(a, b []byte) bool { return bytes.Equal(a, b) }", libraryGap("bytes"), "bytes.Equal")
}
