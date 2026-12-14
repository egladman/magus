package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type HTTPSuite struct{ lowering }

func TestHTTP(t *testing.T) { suite.Run(t, new(HTTPSuite)) }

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
	host := map[string]string{"http": `
export object Options { timeoutSeconds: double = 0.0, }
export object Response { status: int, body: str, headers: {str: str}, }
export fun request(method: str, url: str, body: str, headers: {str: str}, opts: Options) > Response !> any {
    if (url == "offline") { throw "offline"; }
    return Response{ status = 404, body = method + url + body, headers = {"X-Test": headers["X-TEST"] ?? ""} };
}
`}
	got := s.runBeside(modules, host, `import "probe/gen/probe"; export final got = probe\Probe("/path") + probe\Probe("offline");`)
	s.Equal("onePATCH/pathedittransport", got)
}
