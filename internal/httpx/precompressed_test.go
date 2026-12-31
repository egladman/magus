package httpx

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type FileServerSuite struct {
	suite.Suite
	dir     string
	built   time.Time
	handler http.Handler
}

func TestFileServer(t *testing.T) { suite.Run(t, new(FileServerSuite)) }

func (s *FileServerSuite) SetupTest() {
	s.dir = s.T().TempDir()
	s.built = time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	s.handler = FileServer(http.Dir(s.dir))
	s.write("app.wasm", "plain bytes", 0)
}

// write leaves name in the served directory, modified age after the build.
func (s *FileServerSuite) write(name, body string, age time.Duration) {
	p := filepath.Join(s.dir, name)
	s.Require().NoError(os.WriteFile(p, []byte(body), 0o600))
	s.Require().NoError(os.Chtimes(p, s.built.Add(age), s.built.Add(age)))
}

func (s *FileServerSuite) do(method, path string, headers map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	return w
}

func (s *FileServerSuite) get(path, acceptEncoding string) *httptest.ResponseRecorder {
	headers := map[string]string{}
	if acceptEncoding != "" {
		headers["Accept-Encoding"] = acceptEncoding
	}
	return s.do(http.MethodGet, path, headers)
}

func (s *FileServerSuite) assertServed(w *httptest.ResponseRecorder, coding, body string) {
	s.T().Helper()
	s.Equal(http.StatusOK, w.Code)
	s.Equal(coding, w.Header().Get("Content-Encoding"))
	s.Equal("application/wasm", w.Header().Get("Content-Type"))
	s.Equal("Accept-Encoding", w.Header().Get("Vary"))
	s.Equal(body, w.Body.String())
}

func (s *FileServerSuite) TestSendsTheCopyTheClientAccepts() {
	s.write("app.wasm.br", "brotli", 0)
	s.write("app.wasm.gz", "gzipped", 0)

	s.assertServed(s.get("/app.wasm", "br"), "br", "brotli")
	s.assertServed(s.get("/app.wasm", "gzip"), "gzip", "gzipped")
	s.assertServed(s.get("/app.wasm", "GZIP"), "gzip", "gzipped")
	s.assertServed(s.get("/app.wasm", "gzip, deflate, br, zstd"), "br", "brotli")
	s.assertServed(s.get("/app.wasm", "br;q=0.5, gzip;q=0.9"), "gzip", "gzipped")
	s.assertServed(s.get("/app.wasm", "br;q=0, *"), "gzip", "gzipped")
	s.Equal("6", s.get("/app.wasm", "br").Header().Get("Content-Length"))
}

func (s *FileServerSuite) TestAClientThatAcceptsNeitherGetsThePlainFile() {
	s.write("app.wasm.br", "brotli", 0)
	s.write("app.wasm.gz", "gzipped", 0)

	for _, accept := range []string{"", "identity", "zstd", "br;q=0, gzip;q=0", "*;q=0", "br;q=high"} {
		s.assertServed(s.get("/app.wasm", accept), "", "plain bytes")
	}
}

func (s *FileServerSuite) TestAMissingCopyChangesNothing() {
	w := s.get("/app.wasm", "br, gzip")
	s.Equal("plain bytes", w.Body.String())
	s.Empty(w.Header().Get("Content-Encoding"))
	s.Empty(w.Header().Get("Vary"))

	s.write("app.wasm.gz", "gzipped", 0)
	s.assertServed(s.get("/app.wasm", "br"), "", "plain bytes")
	s.assertServed(s.get("/app.wasm", "br, gzip"), "gzip", "gzipped")

	s.write("orphan.txt.gz", "gzipped", 0)
	s.Equal(http.StatusNotFound, s.get("/orphan.txt", "gzip").Code)
}

func (s *FileServerSuite) TestACopyOlderThanItsFileIsIgnored() {
	s.write("app.wasm.br", "old brotli", -time.Second)
	s.assertServed(s.get("/app.wasm", "br, gzip"), "", "plain bytes")

	s.write("app.wasm.gz", "gzipped", time.Second)
	s.assertServed(s.get("/app.wasm", "br, gzip"), "gzip", "gzipped")
}

func (s *FileServerSuite) TestACopyCarryingItsFilesRoundedTimeIsFresh() {
	s.write("app.wasm", "plain bytes", 123456789*time.Nanosecond)
	s.write("app.wasm.br", "brotli", 0)
	s.write("app.wasm.gz", "gzipped", 123456*time.Microsecond)

	s.assertServed(s.get("/app.wasm", "br"), "br", "brotli")
	s.assertServed(s.get("/app.wasm", "gzip"), "gzip", "gzipped")

	s.write("app.wasm.gz", "old gzip", 123455*time.Microsecond)
	s.assertServed(s.get("/app.wasm", "gzip"), "", "plain bytes")
}

func (s *FileServerSuite) TestHeadDescribesTheCopyWithoutABody() {
	s.write("app.wasm.gz", "gzipped", 0)
	w := s.do(http.MethodHead, "/app.wasm", map[string]string{"Accept-Encoding": "gzip"})
	s.assertServed(w, "gzip", "")
	s.Equal("7", w.Header().Get("Content-Length"))
}

func (s *FileServerSuite) TestARangeCountsPlainBytes() {
	s.write("app.wasm.gz", "gzipped", 0)
	tag := s.get("/app.wasm", "gzip").Header().Get("Etag")
	s.NotEmpty(tag)

	w := s.do(http.MethodGet, "/app.wasm", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=6-"})
	s.Equal(http.StatusPartialContent, w.Code)
	s.Empty(w.Header().Get("Content-Encoding"))
	s.Equal("Accept-Encoding", w.Header().Get("Vary"))
	s.Equal("bytes", w.Body.String())

	resumed := s.do(http.MethodGet, "/app.wasm", map[string]string{"Range": "bytes=3-", "If-Range": tag})
	s.Equal(http.StatusOK, resumed.Code, "a download begun compressed restarts whole")
	s.Equal("plain bytes", resumed.Body.String())
}

func (s *FileServerSuite) TestRevalidation() {
	s.write("app.wasm.gz", "gzipped", 0)
	tag := s.get("/app.wasm", "gzip").Header().Get("Etag")

	w := s.do(http.MethodGet, "/app.wasm", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": tag})
	s.Equal(http.StatusNotModified, w.Code)
	s.Empty(w.Body.String())
	s.Empty(w.Header().Get("Content-Length"))

	w = s.do(http.MethodGet, "/app.wasm", map[string]string{"Accept-Encoding": "gzip", "If-Match": `"other"`})
	s.Equal(http.StatusPreconditionFailed, w.Code)
	s.Empty(w.Header().Get("Content-Length"))
}

func (s *FileServerSuite) TestADirectoryServesItsIndexCopy() {
	s.Require().NoError(os.Mkdir(filepath.Join(s.dir, "docs"), 0o700))
	s.write("docs/index.html", "<p>plain</p>", 0)
	s.write("docs/index.html.gz", "gzipped", 0)

	w := s.get("/docs/", "gzip")
	s.Equal("gzip", w.Header().Get("Content-Encoding"))
	s.Equal("text/html; charset=utf-8", w.Header().Get("Content-Type"))
	s.Equal("gzipped", w.Body.String())

	s.Equal(http.StatusMovedPermanently, s.get("/docs", "gzip").Code)
	s.Equal(http.StatusMovedPermanently, s.get("/docs/index.html", "gzip").Code)
}

func (s *FileServerSuite) TestAnUnknownExtensionIsTypedFromThePlainFile() {
	s.write("NOTES", "just words", 0)
	s.write("NOTES.gz", "\x1f\x8b\x08", 0)
	w := s.get("/NOTES", "gzip")
	s.Equal("gzip", w.Header().Get("Content-Encoding"))
	s.Equal("text/plain; charset=utf-8", w.Header().Get("Content-Type"))
}
