package buzzgen

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

const stubHTTP = `
export object Options { timeoutSeconds: double = 0.0, }
export object Response { status: int, body: str, headers: {str: str}, }
export fun request(method: str, url: str, body: str, headers: {str: str}, opts: Options) > Response !> any {
    if (url == "offline" or url == method) { throw "offline"; }
    return Response{ status = 404, body = "{method}{url}{body}", headers = {"verb": method, "X-Test": headers["X-TEST"] ?? ""} };
}
`

type HTTPSuite struct{ lowering }

func TestHTTP(t *testing.T) { suite.Run(t, new(HTTPSuite)) }

func (s *HTTPSuite) TestSharedTransport() {
	modules := s.generate(map[string]string{"probe/client.go": `package probe
import (
	"net/http"
	"strings"
)
func Probe(url string) string {
	resp, err := http.Get(url)
	if err != nil { return "get" }
	resp, err = http.Post(url, "text/plain", strings.NewReader("body"))
	if err != nil { return "post" }
	return resp.Header.Get("verb")
}
`}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	s.NotContains(modules["probe"].Source, "catch (")
	s.Equal(1, strings.Count(modules["probe/gen/shim"].Source, `http\request(`))
	got := s.runBeside(modules, map[string]string{"http": stubHTTP}, `import "probe/gen/probe"; export final got = probe\Probe("GET") + probe\Probe("POST") + probe\Probe("/");`)
	s.Equal("getpostPOST", got)
}

func (s *HTTPSuite) TestClient() {
	modules := s.generate(map[string]string{"probe/client.go": `package probe
import (
	"io"
	"net/http"
	"strings"
)
func Probe(url string) string {
	req, err := http.NewRequest("PATCH", url, strings.NewReader("edit"))
	if err != nil { return "request" }
	req.Header.Set("X-Test", "one")
	resp, err := http.DefaultClient.Do(req)
	if err != nil { return "transport" }
	defer resp.Body.Close()
	if resp.StatusCode != 404 { return "status" }
	data, err := io.ReadAll(resp.Body)
	if err != nil { return "body" }
	return resp.Header.Get("x-test") + string(data)
}
`}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	got := s.runBeside(modules, map[string]string{"http": stubHTTP}, `import "probe/gen/probe"; export final got = probe\Probe("/path") + probe\Probe("offline");`)
	s.Equal("onePATCH/pathedittransport", got)
}
