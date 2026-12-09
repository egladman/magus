package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type UUIDSuite struct{ lowering }

func TestUUID(t *testing.T) { suite.Run(t, new(UUIDSuite)) }

// uuidModule is a Go module that requires the real library, so the Go side
// of an agreement test runs google/uuid itself.
var uuidModule = map[string]string{
	"go.mod": "module example.com/m\n\ngo 1.24\n\nrequire github.com/google/uuid v1.6.0\n",
	"go.sum": "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\ngithub.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=\n",
}

func (s *UUIDSuite) agreeWithUUID(src string) {
	files := map[string]string{"probe/probe.go": src}
	for name, text := range uuidModule {
		files[name] = text
	}
	s.agreeAcross(files, "probe")
}

func (s *UUIDSuite) TestParseAgrees() {
	s.agreeWithUUID(`package probe
import "github.com/google/uuid"
func Probe() string {
    out := ""
    for _, in := range []string{"", "x", "9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d", "9B1DEB4D-3B7D-4BAD-9BDD-2B0D7B3DCB6D", "{9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d}", "urn:uuid:9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d", "URN:UUID:9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d", "urn:xxxx:9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d", "9b1deb4d3b7d4bad9bdd2b0d7b3dcb6d", "9b1deb4d_3b7d-4bad-9bdd-2b0d7b3dcb6d", "9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6g", "g b1deb4d3b7d4bad9bdd2b0d7b3dcb6d", "9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d0"} {
        u, err := uuid.Parse(in)
        if err != nil {
            out += "[" + err.Error() + "]"
            continue
        }
        out += "[" + u.String() + "]"
    }
    return out
}`)
}

func (s *UUIDSuite) TestNewStringHasTheShapeGoGives() {
	s.agreeWithUUID(`package probe
import (
    "fmt"
    "strings"
    "github.com/google/uuid"
)
func Probe() string {
    out := ""
    seen := map[string]bool{}
    for i := 0; i < 20; i++ {
        s := uuid.NewString()
        u, err := uuid.Parse(s)
        seen[s] = true
        out += fmt.Sprintf("[%d|%s|%s|%s|%s|%s|%v|%v]", len(s), s[8:9], s[13:14], s[18:19], s[23:24], s[14:15], strings.Contains("89ab", s[19:20]), err == nil && u.String() == s)
    }
    return out + fmt.Sprintf("%d", len(seen))
}`)
}
