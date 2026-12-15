package buzzgen

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

const stubHTTP = `
export object Options { timeoutSeconds: double = 0.0, noTimeout: bool = false, }
export object Response { status: int, body: str, headers: {str: str}, headerValues: {str: [str]}, }
export fun request(method: str, url: str, body: str, headers: {str: str}, opts: Options) > Response !> any {
    if (url == "offline" or url == method) { throw "offline"; }
    final test = headers["X-Test"] ?? "";
    return Response{
        status = 404,
        body = "{method}{url}{body}",
        headers = {"Verb": method, "X-Test": test, "Set-Cookie": "a=1"},
        headerValues = {"Verb": [method], "X-Test": [test], "Set-Cookie": ["a=1", "b=2"]},
    };
}
`

const stubHTTPOptions = `
export object Options { timeoutSeconds: double = 0.0, noTimeout: bool = false, }
export object Response { status: int, body: str, headers: {str: str}, headerValues: {str: [str]}, }
export fun request(method: str, url: str, body: str, headers: {str: str}, opts: Options) > Response !> any {
    return Response{ status = 200, body = "{opts.noTimeout}:{opts.timeoutSeconds}", headers = {<str: str>}, headerValues = {<str: [str]>} };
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

func (s *HTTPSuite) TestRepeatedHeadersKeepEveryValue() {
	modules := s.generate(map[string]string{"probe/client.go": `package probe
import (
	"net/http"
	"strings"
)
func Probe(url string) string {
	resp, err := http.Get(url)
	if err != nil { return "get" }
	return strings.Join(resp.Header["Set-Cookie"], ";") + " " + resp.Header.Get("set-cookie")
}
`}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	got := s.runBeside(modules, map[string]string{"http": stubHTTP}, `import "probe/gen/probe"; export final got = probe\Probe("/");`)
	s.Equal("a=1;b=2 a=1", got)
}

func (s *HTTPSuite) TestAClientWithNoTimeoutLowersToNoTimeout() {
	modules := s.generate(map[string]string{"probe/client.go": `package probe
import (
	"io"
	"net/http"
)
func read(resp *http.Response) string {
	data, err := io.ReadAll(resp.Body)
	if err != nil { return "body" }
	return string(data)
}
func Probe(url string) string {
	resp, err := http.Get(url)
	if err != nil { return "get" }
	plain := read(resp)
	client := http.Client{}
	resp, err = client.Get(url)
	if err != nil { return "client" }
	bare := read(resp)
	timed := http.Client{Timeout: 2500000000}
	resp, err = timed.Get(url)
	if err != nil { return "timed" }
	return plain + " " + bare + " " + read(resp)
}
`}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	got := s.runBeside(modules, map[string]string{"http": stubHTTPOptions}, `import "probe/gen/probe"; export final got = probe\Probe("/");`)
	s.Equal("true:0 true:0 false:2.5", got)
}
