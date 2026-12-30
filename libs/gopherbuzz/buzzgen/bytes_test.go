package buzzgen

import (
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/stretchr/testify/assert"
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
	s.Contains(modules["probe"].Source, "probeShim\\bigEndianUint16(")
	for _, name := range []string{"bigEndianUint16", "littleEndianUint16"} {
		for _, input := range []string{"[]", "[1]"} {
			s.Run(name+input, func() {
				sess := buzz.NewSession(s.T().Context())
				buzzstd.Register(sess)
				t := s.T()
				t.Cleanup(func() { assert.NoError(t, sess.Close()) })
				err := sess.Exec(s.T().Context(), "import \"buffer\";\n"+binarySupport+"\n"+name+"("+input+");")
				s.ErrorContains(err, "Out of bound list access")
			})
		}
	}
}

func (s *BytesSuite) TestOtherBinaryMethodsRefuse() {
	s.refuses("import \"encoding/binary\"\nfunc F(b []byte) uint32 { return binary.BigEndian.Uint32(b) }", stdGap("encoding/binary"), "bigEndian.Uint32")
}

func (s *BytesSuite) TestStringToByteSliceAgreementCases() {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "string to bytes preserves arbitrary raw bytes",
			src: `package probe
func Probe() string { raw := []byte{255, 0, 192, 128, 226, 130}; return string([]byte(string(raw))) }
`,
		},
		{
			name: "conversion returns fresh mutable slices",
			src: `package probe
func Probe() string { source := string([]byte{255, 0}); first := []byte(source); second := []byte(source); first[0] = 1; return string([]byte(source)) + "|" + string(first) + "|" + string(second) }
`,
		},
		{
			name: "empty string converts to empty byte slice",
			src: `package probe
func Probe() string { return string([]byte("")) }
`,
		},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() { s.agree(tc.src) })
	}
}

func (s *BytesSuite) TestByteOperationsAgreementCases() {
	cases := []struct{ name, src string }{
		{"string conversion preserves malformed bytes and NUL", `package probe
func Probe() string { return string([]byte{255, 0, 192, 128, 226, 130}) }
`},
		{"prefix compares raw bytes", `package probe
import ("bytes"; "fmt")
func Probe() string { return fmt.Sprintf("%v|%v|%v|%v", bytes.HasPrefix([]byte{255, 0}, []byte{255}), bytes.HasPrefix([]byte{255}, []byte{255, 0}), bytes.HasPrefix([]byte{255}, []byte{254}), bytes.HasPrefix(nil, nil)) }
`},
		{"equality distinguishes malformed bytes and accepts nil as empty", `package probe
import ("bytes"; "fmt")
func Probe() string { return fmt.Sprintf("%v|%v|%v|%v", bytes.Equal([]byte{255, 0}, []byte{255, 0}), bytes.Equal([]byte{255}, []byte{254}), bytes.Equal(nil, []byte{}), bytes.Equal([]byte{255}, []byte{255, 0})) }
`},
		{"arguments are evaluated once", `package probe
import ("bytes"; "fmt")
var calls int
func data() []byte { calls++; return []byte{255, 0} }
func Probe() string { equal := bytes.Equal(data(), data()); prefix := bytes.HasPrefix(data(), data()); text := string(data()); return fmt.Sprintf("%v|%v|%s|%d", equal, prefix, text, calls) }
`},
		{"empty byte slice converts to empty string", `package probe
func Probe() string { return string([]byte{}) }
`},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() { s.agree(tc.src) })
	}
}

func (s *BytesSuite) TestOtherBytesFunctionsRefuse() {
	s.refuses("import \"bytes\"\nfunc F(a []byte) int { return bytes.Count(a, a) }", libraryGap("bytes"), "bytes.Count")
}
