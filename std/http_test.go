package std

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type HTTPRevalidateSuite struct{ suite.Suite }

func TestHTTPRevalidate(t *testing.T) { suite.Run(t, new(HTTPRevalidateSuite)) }

func BenchmarkETagCachePutGet(b *testing.B) {
	c := &etagCache{entries: map[string]etagEntry{}}
	for i := range b.N {
		key := fmt.Sprintf("GET /%d", i%etagMaxEntries)
		c.put(key, etagEntry{etag: "t", body: "b"})
		c.get(key)
	}
}

// etagServer ties each ETag to the Authorization header and answers 304 on a
// match. It records every If-None-Match it receives.
func (s *HTTPRevalidateSuite) etagServer() (*httptest.Server, *[]string) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("If-None-Match"))
		tag := fmt.Sprintf("%q", r.Header.Get("Authorization"))
		w.Header().Set("ETag", tag)
		w.Header().Set("X-Marker", "fresh")
		if r.Header.Get("If-None-Match") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, "body for "+r.Header.Get("Authorization"))
	}))
	s.T().Cleanup(srv.Close)
	return srv, &seen
}

func (s *HTTPRevalidateSuite) TestSendsIfNoneMatchAndServesCachedBodyOn304() {
	srv, seen := s.etagServer()
	opts := types.HTTPOptions{Revalidate: true}
	auth := map[string]string{"Authorization": "Bearer one"}

	first, err := HTTPGet(context.Background(), srv.URL+"/a", auth, opts, types.HTTPRetry{})
	s.Require().NoError(err)
	s.Equal(200, first.Status)

	second, err := HTTPGet(context.Background(), srv.URL+"/a", auth, opts, types.HTTPRetry{})
	s.Require().NoError(err)
	second.Headers = map[string]string{"X-Marker": second.Headers["X-Marker"]}
	second.HeaderValues = map[string][]string{"X-Marker": second.HeaderValues["X-Marker"]}
	s.Equal(types.HTTPResponse{
		Status:       304,
		Body:         "body for Bearer one",
		Headers:      map[string]string{"X-Marker": "fresh"},
		HeaderValues: map[string][]string{"X-Marker": {"fresh"}},
	}, second)
	s.Equal([]string{"", `"Bearer one"`}, *seen)
}

func (s *HTTPRevalidateSuite) TestADifferentAuthorizationDoesNotShareAnEntry() {
	srv, seen := s.etagServer()
	opts := types.HTTPOptions{Revalidate: true}
	one := map[string]string{"Authorization": "Bearer one"}
	two := map[string]string{"Authorization": "Bearer two"}

	_, err := HTTPGet(context.Background(), srv.URL+"/b", one, opts, types.HTTPRetry{})
	s.Require().NoError(err)
	other, err := HTTPGet(context.Background(), srv.URL+"/b", two, opts, types.HTTPRetry{})
	s.Require().NoError(err)

	other.Headers, other.HeaderValues = nil, nil
	s.Equal(types.HTTPResponse{Status: 200, Body: "body for Bearer two"}, other)
	s.Equal([]string{"", ""}, *seen)
}

func (s *HTTPRevalidateSuite) TestWithoutTheOptionNothingIsSentOrKept() {
	srv, seen := s.etagServer()
	auth := map[string]string{"Authorization": "Bearer three"}

	for range 2 {
		res, err := HTTPGet(context.Background(), srv.URL+"/c", auth, types.HTTPOptions{}, types.HTTPRetry{})
		s.Require().NoError(err)
		s.Equal(200, res.Status)
	}
	s.Equal([]string{"", ""}, *seen)
}

func (s *HTTPRevalidateSuite) TestRevalidateOnPOSTIsRefused() {
	srv, seen := s.etagServer()

	_, err := HTTPPost(context.Background(), srv.URL+"/p", "x", nil, types.HTTPOptions{Revalidate: true}, types.HTTPRetry{})

	s.Require().Error(err)
	s.Contains(err.Error(), "post")
	s.Contains(err.Error(), "revalidate is only supported on GET")
	s.Empty(*seen)
}

func (s *HTTPRevalidateSuite) TestA304WithNoStoredEntryIsAnError() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	s.T().Cleanup(srv.Close)

	_, err := HTTPGet(context.Background(), srv.URL+"/n", nil, types.HTTPOptions{Revalidate: true}, types.HTTPRetry{})

	s.Require().Error(err)
	s.Contains(err.Error(), srv.URL+"/n")
}

func (s *HTTPRevalidateSuite) TestTheETagCacheEvictsOldestPastItsByteBound() {
	c := &etagCache{entries: map[string]etagEntry{}}
	body := strings.Repeat("x", etagMaxBody)

	for i := range 20 {
		c.put(fmt.Sprintf("k%d", i), etagEntry{etag: "t", body: body})
	}

	_, oldest := c.get("k0")
	_, newest := c.get("k19")
	s.False(oldest)
	s.True(newest)
	s.LessOrEqual(c.bytes, etagMaxBytes)
}

// TestParseHTTPOpts checks the curl-style options record is read, including the
// seconds-to-duration conversion. Retry settings are NOT here any more: they moved
// to the typed HttpRetry policy.
func (s *HTTPRevalidateSuite) TestNoTimeoutLeavesTheClientUnbounded() {
	o, err := parseHTTPOptions(types.HTTPOptions{NoTimeout: true})
	s.Require().NoError(err)
	s.True(o.custom(), "noTimeout needs a client of its own")
	s.Equal(time.Duration(0), o.client(httpRetry{}).Timeout)
	s.Equal(time.Duration(0), o.client(httpRetry{attempts: 2}).Timeout)
}

func (s *HTTPRevalidateSuite) TestNoTimeoutBesideATimeoutIsRefused() {
	_, err := HTTPGet(context.Background(), "http://127.0.0.1:1/", nil, types.HTTPOptions{
		NoTimeout:      true,
		TimeoutSeconds: float64(1),
	}, types.HTTPRetry{})
	s.Require().Error(err)
	s.Contains(err.Error(), "noTimeout is set beside timeoutSeconds 1")
}

func (s *HTTPRevalidateSuite) TestRepeatedHeadersKeepEveryValue() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Add("set-cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.Header().Set("x-marker", "one")
	}))
	s.T().Cleanup(srv.Close)

	resp, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{})
	s.Require().NoError(err)
	s.Equal([]string{"a=1", "b=2"}, resp.HeaderValues["Set-Cookie"])
	s.Equal([]string{"one"}, resp.HeaderValues["X-Marker"])
	s.Equal("a=1", resp.Headers["Set-Cookie"])
	s.Equal("one", resp.Headers["X-Marker"])
}

func TestParseHTTPOpts(t *testing.T) {
	t.Parallel()
	o, err := parseHTTPOptions(types.HTTPOptions{
		Fail:           true,
		FailWithBody:   true,
		FailEarly:      true,
		TimeoutSeconds: float64(1.5),
	})
	require.NoError(t, err)
	assert.True(t, o.fail, "fail not set")
	assert.True(t, o.failWithBody, "failWithBody not set")
	assert.True(t, o.failEarly, "failEarly not set")
	assert.Equal(t, 1500*time.Millisecond, o.timeout)
	assert.True(t, o.custom(), "an explicit timeout needs a client of its own")

	// The zero record is the default (non-custom) request.
	zero, err := parseHTTPOptions(types.HTTPOptions{})
	require.NoError(t, err)
	assert.False(t, zero.custom(), "zero opts should not be custom")
	assert.False(t, httpOpts{}.custom(), "zero opts should not be custom")
	// fail/fail_with_body are applied after the response, so they need no client.
	failing, err := parseHTTPOptions(types.HTTPOptions{Fail: true})
	require.NoError(t, err)
	assert.False(t, failing.custom())
}

// TestHTTPOptsShouldRetry exercises the decider directly. It answers "is this
// failure worth another attempt", which is asked only when a policy allows one.
func TestHTTPOptsShouldRetry(t *testing.T) {
	t.Parallel()
	resp := func(code int) *http.Response { return &http.Response{StatusCode: code} }
	connRefused := fmt.Errorf("dial: %w", syscall.ECONNREFUSED)
	timeoutErr := timeoutError{}

	assertRetry := func(want bool, opts httpOpts, policy httpRetry, r *http.Response, err error) {
		t.Helper()
		assert.Equal(t, want, opts.shouldRetry(policy, r, err))
	}
	none := httpRetry{}

	t.Run("5xx is retryable", func(t *testing.T) {
		assertRetry(true, httpOpts{}, none, resp(503), nil)
	})
	t.Run("408 is retryable", func(t *testing.T) {
		assertRetry(true, httpOpts{}, none, resp(408), nil)
	})
	t.Run("429 is retryable", func(t *testing.T) {
		assertRetry(true, httpOpts{}, none, resp(429), nil)
	})
	t.Run("404 is not", func(t *testing.T) {
		assertRetry(false, httpOpts{}, none, resp(404), nil)
	})
	t.Run("404 under all_errors", func(t *testing.T) {
		assertRetry(true, httpOpts{}, httpRetry{allErrs: true}, resp(404), nil)
	})
	t.Run("2xx never retries", func(t *testing.T) {
		assertRetry(false, httpOpts{}, httpRetry{allErrs: true}, resp(200), nil)
	})
	t.Run("fail_early skips 503", func(t *testing.T) {
		assertRetry(false, httpOpts{failEarly: true}, none, resp(503), nil)
	})
	t.Run("timeout is retryable", func(t *testing.T) {
		assertRetry(true, httpOpts{}, none, nil, timeoutErr)
	})
	t.Run("connrefused off by default", func(t *testing.T) {
		assertRetry(false, httpOpts{}, none, nil, connRefused)
	})
	t.Run("connrefused opted in", func(t *testing.T) {
		assertRetry(true, httpOpts{}, httpRetry{connRefused: true}, nil, connRefused)
	})
	t.Run("connrefused via all_errors", func(t *testing.T) {
		assertRetry(true, httpOpts{}, httpRetry{allErrs: true}, nil, connRefused)
	})
	t.Run("other transport err no retry", func(t *testing.T) {
		assertRetry(false, httpOpts{}, none, nil, errors.New("boom"))
	})
}

// timeoutError is a net.Error reporting Timeout()==true.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// TestHTTPClientTimeout checks that both the shared default client and a
// per-call client built from opts carry a non-zero overall Timeout, so a
// stalled server cannot hang a request indefinitely.
func TestHTTPClientTimeout(t *testing.T) {
	t.Parallel()
	assert.Equal(t, defaultHTTPTimeout, defaultHTTPClient.Timeout, "default client timeout")

	// A client built for a retry policy still carries the default timeout.
	o, err := parseHTTPOptions(types.HTTPOptions{})
	require.NoError(t, err)
	assert.Equal(t, defaultHTTPTimeout, o.client(httpRetry{attempts: 2}).Timeout, "policy client default timeout")

	// An explicit timeout opt overrides the default.
	o, err = parseHTTPOptions(types.HTTPOptions{TimeoutSeconds: float64(0.25)})
	require.NoError(t, err)
	assert.True(t, o.custom(), "timeout opt should make the request custom")
	assert.Equal(t, 250*time.Millisecond, o.client(httpRetry{}).Timeout, "explicit timeout opt")
}

// TestHTTPTimeoutBoundsSlowServer checks that a server which accepts the
// connection then stalls is bounded by the per-call timeout rather than
// hanging forever.
func TestHTTPTimeoutBoundsSlowServer(t *testing.T) {
	t.Parallel()
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-block // never write; hold the request open until the test ends
	}))
	defer srv.Close()
	defer close(block)

	start := time.Now()
	// No retry policy, so this is already a single attempt; the timeout is what
	// bounds it.
	_, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{
		TimeoutSeconds: float64(0.05), // 50ms
	}, types.HTTPRetry{})
	require.Error(t, err, "want a timeout error, not a hang")
	assert.Less(t, time.Since(start), 5*time.Second, "request was not bounded by timeout")
}

func TestHTTPFail(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()

	// Without fail: a 404 is a normal result map.
	res, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{})
	require.NoError(t, err, "unexpected error without fail")
	assert.Equal(t, http.StatusNotFound, res.Status)

	// With fail: a 404 becomes an error, no body in the message.
	_, err = HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{Fail: true}, types.HTTPRetry{})
	require.Error(t, err, "fail: want a 404 error")
	assert.Contains(t, err.Error(), "404", "fail: want a 404 error")
	assert.NotContains(t, err.Error(), "nope", "fail: body leaked into error")

	// With fail_with_body: the body is surfaced in the error.
	_, err = HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{FailWithBody: true}, types.HTTPRetry{})
	require.Error(t, err, "fail_with_body: want body in error")
	assert.Contains(t, err.Error(), "nope", "fail_with_body: want body in error")
}

// MAGUS_OFFLINE refuses every request a script sends, by name, before it leaves the
// process; 0 and false leave it off, as for a remote-spell fetch.
func TestHTTPRefusesUnderMagusOffline(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write([]byte("online"))
	}))
	defer srv.Close()

	registry := imageClient(nil)
	t.Setenv("MAGUS_OFFLINE", "1")
	require.NotNil(t, registry.CheckRequest)
	require.ErrorContains(t, registry.CheckRequest(), "MAGUS_OFFLINE")
	_, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{})
	require.ErrorContains(t, err, "MAGUS_OFFLINE")
	_, err = HTTPDownload(context.Background(), srv.URL, filepath.Join(t.TempDir(), "out"), nil, types.HTTPOptions{}, types.HTTPRetry{})
	require.ErrorContains(t, err, "MAGUS_OFFLINE")
	assert.Zero(t, hits, "no request may leave the process")

	for _, off := range []string{"0", "false"} {
		t.Setenv("MAGUS_OFFLINE", off)
		require.NoError(t, registry.CheckRequest())
		res, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{})
		require.NoError(t, err, off)
		assert.Equal(t, "online", res.Body, off)
	}
}

// TestHTTPFailCarriesTheStatus is what lets a Buzz caller tell a 404 from a 500.
// The thrown value used to be a message and nothing else, so branching on the
// status meant substring-matching prose, the one part of an error nobody promises
// to keep stable.
func TestHTTPFailCarriesTheStatus(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{Fail: true}, types.HTTPRetry{})
	require.Error(t, err)

	var se *StatusError
	require.ErrorAs(t, err, &se, "the error must carry its status structurally")
	assert.Equal(t, &StatusError{Method: "get", URL: srv.URL, Status: http.StatusNotFound}, se)

	fields := se.BuzzError()
	assert.Equal(t, "404", fields["status"], "a Buzz catch must be able to index the status")
	assert.Equal(t, srv.URL, fields["url"])
	assert.Equal(t, "get", fields["method"])
	// Additive: message reads exactly as it did, so anything matching on it still works.
	assert.Contains(t, fields["message"], "server returned 404")
	assert.NotContains(t, fields, "body", "fail without fail_with_body must not carry one")

	_, err = HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{FailWithBody: true}, types.HTTPRetry{})
	require.ErrorAs(t, err, &se)
	assert.Equal(t, "nope\n", se.BuzzError()["body"])
}

func TestHTTPRetryThenSucceeds(t *testing.T) {
	t.Parallel()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&hits, 1) < 3 {
			http.Error(w, "later", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	res, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{
		Attempts: 3.0,
		DelayMs:  1.0, // keep the test fast
		Fixed:    true,
	})
	require.NoError(t, err)
	// The response headers are the transport's own (Date, Content-Length), not this test's to pin.
	assert.Equal(t, types.HTTPResponse{Status: http.StatusOK, Body: "ok", Headers: res.Headers, HeaderValues: res.HeaderValues}, res)
	assert.Equal(t, int32(3), atomic.LoadInt32(&hits), "server hits")
}

func TestHTTPFailEarlyDisablesStatusRetry(t *testing.T) {
	t.Parallel()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		http.Error(w, "later", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	// The policy would normally retry a 503; fail_early stops it at the first try.
	res, err := HTTPGet(context.Background(), srv.URL, nil,
		types.HTTPOptions{FailEarly: true},
		types.HTTPRetry{Attempts: 5, DelayMs: 1})
	require.NoError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, res.Status)
	assert.Equal(t, int32(1), atomic.LoadInt32(&hits), "server hits (fail_early)")
}

func TestHTTPRetryAllErrors(t *testing.T) {
	t.Parallel()
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&hits, 1) < 2 {
			http.Error(w, "bad", http.StatusBadRequest) // 400: not in the default transient set
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()

	res, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{
		Attempts:  3.0,
		DelayMs:   1.0,
		AllErrors: true,
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.Status)
	assert.Equal(t, int32(2), atomic.LoadInt32(&hits), "server hits")
}

// TestPathHasPrefix checks the URL-subtree matching that drives mount routing:
// "/" matches everything, a subtree prefix matches its bare form and anything
// under it, and it does not spuriously match a sibling path.
func TestPathHasPrefix(t *testing.T) {
	t.Parallel()
	assert.True(t, pathHasPrefix("/anything", "/"), "root prefix matches all")
	assert.True(t, pathHasPrefix("/console/", "/console/"), "trailing-slash path under subtree")
	assert.True(t, pathHasPrefix("/console/app.js", "/console/"), "file under subtree")
	assert.True(t, pathHasPrefix("/console", "/console/"), "bare form of subtree")
	assert.False(t, pathHasPrefix("/console-x/y", "/console/"), "sibling path not matched")
	assert.False(t, pathHasPrefix("/other", "/console/"), "unrelated path not matched")
}

// mountResp is a GET result captured for whole-struct assertions.
type mountResp struct {
	Status int
	Body   string
}

// getMount performs a GET against a localhost port+path and returns the status
// and body as a single struct.
func getMount(t *testing.T, port int, path string) mountResp {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d%s", port, path)
	resp, err := http.Get(url) //nolint:noctx // short-lived localhost test request
	require.NoError(t, err, "GET %s", path)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err, "read body %s", path)
	return mountResp{Status: resp.StatusCode, Body: string(raw)}
}

// TestHTTPServeSingleDir checks the single-root mode: a "dir" opt serves files
// from that directory.
func TestHTTPServeSingleDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte("home page"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "note.txt"), []byte("a note"), 0o600))

	port, err := HTTPServe(context.Background(), types.HTTPServerOptions{Dir: dir})
	require.NoError(t, err)
	require.NotZero(t, port)

	assert.Equal(t, mountResp{Status: http.StatusOK, Body: "home page"}, getMount(t, port, "/"))
	assert.Equal(t, mountResp{Status: http.StatusOK, Body: "a note"}, getMount(t, port, "/note.txt"))
	assert.Equal(t, http.StatusNotFound, getMount(t, port, "/missing").Status)
}

// TestHTTPServeSendsAPrecompressedCopy checks both ways of naming a root reach the
// handler that looks for compressed copies.
func TestHTTPServeSendsAPrecompressedCopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.js"), []byte("plain"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "app.js.br"), []byte("brotli"), 0o600))

	encoding := func(opts types.HTTPServerOptions) string {
		port, err := HTTPServe(context.Background(), opts)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/app.js", port), nil)
		require.NoError(t, err)
		req.Header.Set("Accept-Encoding", "br")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		return resp.Header.Get("Content-Encoding")
	}
	assert.Equal(t, "br", encoding(types.HTTPServerOptions{Dir: dir}))
	assert.Equal(t, "br", encoding(types.HTTPServerOptions{Mounts: map[string]string{"/": dir}}))
}

// TestHTTPServeRefusesAHostThatIsNotLoopback stands in for a DNS rebinding
// page: it reaches the loopback port under a name the attacker controls.
func TestHTTPServeRefusesAHostThatIsNotLoopback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte("home page"), 0o600))
	port, err := HTTPServe(context.Background(), types.HTTPServerOptions{Dir: dir})
	require.NoError(t, err)

	get := func(host, origin string) mountResp {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
		require.NoError(t, err)
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return mountResp{Status: resp.StatusCode, Body: string(raw)}
	}

	refused := get(fmt.Sprintf("rebind.example:%d", port), "")
	assert.Equal(t, http.StatusForbidden, refused.Status)
	assert.NotContains(t, refused.Body, "home page")
	assert.NotContains(t, refused.Body, "mcp.allowed_origins", "no MCP setting widens http.server")
	assert.Equal(t, http.StatusForbidden, get(fmt.Sprintf("localhost:%d", port), "http://rebind.example").Status, "a foreign Origin is refused too")
	assert.Equal(t, mountResp{Status: http.StatusOK, Body: "home page"}, get(fmt.Sprintf("localhost:%d", port), ""))
	assert.Equal(t, mountResp{Status: http.StatusOK, Body: "home page"}, get(fmt.Sprintf("127.0.0.1:%d", port), ""))
}

// TestHTTPServeMounts stands up two roots under a "mounts" prefix map and checks
// that "/" serves the docs root, "/console/" serves the console root, longest-prefix
// precedence lets "/console/" shadow "/" for a shared filename, and an unmounted
// path 404s.
func TestHTTPServeMounts(t *testing.T) {
	t.Parallel()
	docsDir := t.TempDir()
	consoleDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(docsDir, "index.html"), []byte("docs home"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(consoleDir, "index.html"), []byte("console home"), 0o600))
	// A filename that exists in BOTH roots proves longest-prefix routing: served
	// from the console root for a /console/ path, the docs root otherwise.
	require.NoError(t, os.WriteFile(filepath.Join(docsDir, "shared.txt"), []byte("from docs"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(consoleDir, "shared.txt"), []byte("from console"), 0o600))

	port, err := HTTPServe(context.Background(), types.HTTPServerOptions{
		Mounts: map[string]string{
			"/":         docsDir,
			"/console/": consoleDir,
		},
	})
	require.NoError(t, err)
	require.NotZero(t, port)

	assert.Equal(t, mountResp{Status: http.StatusOK, Body: "docs home"}, getMount(t, port, "/"))
	assert.Equal(t, mountResp{Status: http.StatusOK, Body: "console home"}, getMount(t, port, "/console/"))
	// Shared filename: the "/console/" mount wins for a /console/ path (longest
	// prefix), while "/" falls through to the docs root.
	assert.Equal(t, mountResp{Status: http.StatusOK, Body: "from console"}, getMount(t, port, "/console/shared.txt"))
	assert.Equal(t, mountResp{Status: http.StatusOK, Body: "from docs"}, getMount(t, port, "/shared.txt"))
	// A path with no matching file under the docs root 404s.
	assert.Equal(t, http.StatusNotFound, getMount(t, port, "/nope-missing").Status)
}

// TestParseServerOpts exercises the options-bag validation directly: the valid
// single-dir and mounts shapes decode, and every rejection path (unknown key,
// neither/both of dir/mounts, mistyped values) errors with a clear message.
func TestParseServerOpts(t *testing.T) {
	t.Parallel()

	t.Run("dir only", func(t *testing.T) {
		dir, mounts, port, err := parseServerOptions(types.HTTPServerOptions{Dir: "site"})
		require.NoError(t, err)
		assert.Equal(t, "site", dir)
		assert.Nil(t, mounts)
		assert.Equal(t, 0, port)
	})
	t.Run("mounts with port", func(t *testing.T) {
		dir, mounts, port, err := parseServerOptions(types.HTTPServerOptions{
			Mounts: map[string]string{"/": "docs/gen", "/console/": "console/gen"},
			Port:   9001,
		})
		require.NoError(t, err)
		assert.Empty(t, dir)
		assert.Equal(t, map[string]string{"/": "docs/gen", "/console/": "console/gen"}, mounts)
		assert.Equal(t, 9001, port)
	})

	t.Run("neither dir nor mounts", func(t *testing.T) {
		_, _, _, err := parseServerOptions(types.HTTPServerOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "one of")
	})
	t.Run("both dir and mounts", func(t *testing.T) {
		_, _, _, err := parseServerOptions(types.HTTPServerOptions{Dir: "x", Mounts: map[string]string{"/": "y"}})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not both")
	})
}

// TestHTTPServeUnderTracingDoesNotBind checks a dry-run tracing context (as used
// to discover a target's declarations without running it, like fs.watch and
// doRequest already gate) makes HTTPServe return a benign result instead of
// actually binding a socket and serving.
func TestHTTPServeUnderTracingDoesNotBind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	ctx := types.WithTrace(context.Background())
	port, err := HTTPServe(ctx, types.HTTPServerOptions{Dir: dir})
	require.NoError(t, err)
	assert.Zero(t, port, "a dry run must not bind a real port")
}

func TestHTTPDownloadStreamsBinaryToFile(t *testing.T) {
	// NUL and 0xFF bytes: invalid UTF-8, so this fails loudly if the body ever
	// round-trips through a rune-oriented Buzz string instead of streaming.
	blob := []byte{0x00, 0x01, 0xff, 0xfe, 'h', 'i', 0x00, 0x80, 0x7f}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "yes", r.Header.Get("X-Test"), "header not forwarded")
		_, _ = w.Write(blob)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "nested", "out.bin")
	status, err := HTTPDownload(context.Background(), srv.URL, dest,
		map[string]string{"X-Test": "yes"}, types.HTTPOptions{}, types.HTTPRetry{})
	require.NoError(t, err)
	assert.Equal(t, 200, status)

	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, blob, got)
}

func TestHTTPDownloadNon2xxWritesNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "missing.bin")
	status, err := HTTPDownload(context.Background(), srv.URL, dest, nil, types.HTTPOptions{}, types.HTTPRetry{})
	require.NoError(t, err)
	assert.Equal(t, 404, status)

	// An empty file here would read as a cache hit to whatever looks next.
	_, statErr := os.Stat(dest)
	assert.True(t, os.IsNotExist(statErr), "a non-2xx must leave no file behind")
}

func TestHTTPDoesNotRetryByDefault(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	// A 500 is squarely in the retryable set. With no policy it must still be
	// requested exactly once; that is the default this asserts.
	_, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{})
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&calls), "no policy must mean one attempt")
}

func TestHTTPRetryPolicyIsHonored(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	_, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{
		Attempts: 3.0,
		DelayMs:  1.0,
	})
	require.NoError(t, err)
	// attempts counts TOTAL tries, not retries after the first.
	assert.Equal(t, int32(3), atomic.LoadInt32(&calls))
}

func TestHTTPRetryAttemptsOneMeansOnce(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	_, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{Attempts: 1.0})
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&calls))
}

func TestHTTPRetryDoesNotRetryClientErrorsWithoutAllErrors(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	// Retrying a 404 cannot succeed; it only delays the report.
	_, err := HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{
		Attempts: 3.0,
		DelayMs:  1.0,
	})
	require.NoError(t, err)
	assert.Equal(t, int32(1), atomic.LoadInt32(&calls))

	atomic.StoreInt32(&calls, 0)
	_, err = HTTPGet(context.Background(), srv.URL, nil, types.HTTPOptions{}, types.HTTPRetry{
		Attempts:  3.0,
		DelayMs:   1.0,
		AllErrors: true,
	})
	require.NoError(t, err)
	assert.Equal(t, int32(3), atomic.LoadInt32(&calls), "all_errors opts into retrying a 4xx")
}

func TestHTTPRetryDownloadUsesThePolicy(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "out.bin")
	status, err := HTTPDownload(context.Background(), srv.URL, dest, nil, types.HTTPOptions{}, types.HTTPRetry{
		Attempts: 5.0,
		DelayMs:  1.0,
	})
	require.NoError(t, err)
	assert.Equal(t, 200, status)
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, "ok", string(got))
}

func TestParseHTTPRetryZeroPolicyDoesNotRetry(t *testing.T) {
	assert.False(t, parseHTTPRetry(types.HTTPRetry{}).retries(), "an omitted policy runs once")
	assert.False(t, parseHTTPRetry(types.HTTPRetry{Attempts: 1}).retries())
	assert.True(t, parseHTTPRetry(types.HTTPRetry{Attempts: 2}).retries())
}

func TestParseHTTPRetryReadsMilliseconds(t *testing.T) {
	// The unit is in the field name for a reason: a caller writing 250 must get
	// 250ms, not 250 seconds.
	r := parseHTTPRetry(types.HTTPRetry{DelayMs: 250, MaxDelayMs: 2000, MaxElapsedMs: 10000})
	assert.Equal(t, httpRetry{delay: 250 * time.Millisecond, maxDelay: 2 * time.Second, maxElapsed: 10 * time.Second}, r)
}

func TestHTTPRedirectAcrossHostsDropsCredentialHeaders(t *testing.T) {
	t.Parallel()
	var seen http.Header
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		_, _ = io.WriteString(w, "ok")
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer origin.Close()

	res, err := HTTPGet(context.Background(), origin.URL, map[string]string{
		"Authorization": "Bearer s", "Cookie": "a=b", "X-Api-Key": "k", "Private-Token": "t", "X-Trace": "keep",
	}, types.HTTPOptions{}, types.HTTPRetry{})
	require.NoError(t, err)
	assert.Equal(t, "ok", res.Body)
	for _, name := range []string{"Authorization", "Cookie", "X-Api-Key", "Private-Token"} {
		assert.Empty(t, seen.Get(name), name)
	}
	assert.Equal(t, "keep", seen.Get("X-Trace"))
}

func TestHTTPRedirectKeepsHeadersOnTheSameHost(t *testing.T) {
	t.Parallel()
	var seen http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/end", http.StatusFound)
			return
		}
		seen = r.Header.Clone()
	}))
	defer srv.Close()

	_, err := HTTPGet(context.Background(), srv.URL+"/start", map[string]string{"X-Api-Key": "k"}, types.HTTPOptions{}, types.HTTPRetry{})
	require.NoError(t, err)
	assert.Equal(t, "k", seen.Get("X-Api-Key"))
}
