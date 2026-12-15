package bindings

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"github.com/egladman/magus/internal/interp/bindings/gen/bridge"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/internal/spell"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/buzzgen"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// blob deliberately includes NUL and 0xFF bytes — invalid UTF-8 — to prove the
// byte-level http primitives move bytes opaquely and never round-trip a payload
// through a rune-oriented Buzz string.
var blob = []byte{0x00, 0x01, 0xff, 0xfe, 'h', 'i', 0x00, 0x80, 0x7f, 0xff, 'b', 'y', 'e', 0x00}

func newHTTPBytesSession(t *testing.T) *buzz.Session {
	t.Helper()
	sess := buzz.NewSession(context.Background(), buzz.WithEmbedded())
	http := vm.NewMap()
	registerHTTPBytes(http)
	sess.SetNativeModule("http", http)
	return sess
}

// callHTTPExport execs src, then invokes the exported function name with args.
func callHTTPExport(t *testing.T, sess *buzz.Session, src, name string, args ...vm.Value) vm.Value {
	t.Helper()
	require.NoError(t, sess.Exec(context.Background(), src), "Exec")
	fn, ok := sess.Exports()[name]
	require.True(t, ok, "export %q not found", name)
	v, err := sess.CallValue(context.Background(), fn, args)
	require.NoError(t, err, "call %q", name)
	return v
}

func TestSizeReportsByteLength(t *testing.T) {
	p := filepath.Join(t.TempDir(), "blob.bin")
	require.NoError(t, os.WriteFile(p, blob, 0o644))
	src := `
import "http" as xhttp
export fun sz(p: str) > int { return xhttp\byteSize(p); }`
	got := callHTTPExport(t, newHTTPBytesSession(t), src, "sz", vm.StringValue(p))
	assert.Equal(t, int64(len(blob)), got.AsInt())
}

func TestUploadChunkedReassembles(t *testing.T) {
	var mu sync.Mutex
	chunks := map[int64][]byte{}
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cr := r.Header.Get("Content-Range")
		var off, end, total int64
		_, err := fmt.Sscanf(cr, "bytes %d-%d/%d", &off, &end, &total)
		assert.NoError(t, err, "bad Content-Range %q", cr)
		mu.Lock()
		chunks[off] = body
		ranges = append(ranges, cr)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	srcFile := filepath.Join(t.TempDir(), "upload.bin")
	require.NoError(t, os.WriteFile(srcFile, blob, 0o644))

	// chunk_size 4 over a 14-byte blob forces 4 chunks (4+4+4+2).
	src := `
import "http" as xhttp
export fun up(url: str, src: str, chunk: int) > any {
    return xhttp\upload_chunked("PATCH", url, src, chunk, {});
}`
	got := callHTTPExport(t, newHTTPBytesSession(t), src, "up", vm.StringValue(srv.URL), vm.StringValue(srcFile), vm.IntValue(4))
	require.True(t, got.IsList(), "upload return = %v, want [status, body]", got)
	require.Len(t, got.ListItems(), 2, "upload return = %v, want [status, body]", got)
	assert.Equal(t, int64(204), got.ListItems()[0].AsInt(), "final status")

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, ranges, 4, "got chunks %v", ranges)
	// Reassemble in offset order and compare to the original.
	offsets := make([]int64, 0, len(chunks))
	for off := range chunks {
		offsets = append(offsets, off)
	}
	sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })
	var got2 []byte
	for _, off := range offsets {
		got2 = append(got2, chunks[off]...)
	}
	assert.Equal(t, blob, got2, "reassembled")
}

func TestUploadSingleShotNoContentRange(t *testing.T) {
	var gotRange string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Content-Range")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	srcFile := filepath.Join(t.TempDir(), "upload.bin")
	require.NoError(t, os.WriteFile(srcFile, blob, 0o644))
	src := `
import "http" as xhttp
export fun up(url: str, src: str) > any {
    return xhttp\upload_chunked("PUT", url, src, 0, {});
}`
	got := callHTTPExport(t, newHTTPBytesSession(t), src, "up", vm.StringValue(srv.URL), vm.StringValue(srcFile))
	assert.Equal(t, int64(200), got.ListItems()[0].AsInt(), "status")
	assert.Empty(t, gotRange, "single-shot upload sent Content-Range %q, want none", gotRange)
	assert.Equal(t, blob, gotBody, "uploaded bytes")
}

func TestDownloadHonorsSandboxWrite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(blob)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "out.bin")
	src := `
import "http" as xhttp
export fun dl(url: str, dest: str) > int {
    return xhttp\download(url, dest, {});
}`
	sess := newHTTPBytesSession(t)
	require.NoError(t, sess.Exec(context.Background(), src), "Exec")
	fn, ok := sess.Exports()["dl"]
	require.True(t, ok, "export dl not found")

	// A policy with no matching rule denies the write.
	p := &sandbox.Policy{}
	ctx := sandbox.WithPolicy(context.Background(), p)

	_, err := sess.CallValue(ctx, fn, []vm.Value{vm.StringValue(srv.URL), vm.StringValue(dest)})
	assert.Error(t, err, "expected sandbox write denial")
	_, statErr := os.Stat(dest)
	assert.True(t, os.IsNotExist(statErr), "sandbox-denied download must not write dest")
}

func TestUploadChunkedHonorsSandboxRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	srcFile := filepath.Join(t.TempDir(), "upload.bin")
	require.NoError(t, os.WriteFile(srcFile, blob, 0o644))
	src := `
import "http" as xhttp
export fun up(url: str, src: str) > any {
    return xhttp\upload_chunked("PUT", url, src, 0, {});
}`
	sess := newHTTPBytesSession(t)
	require.NoError(t, sess.Exec(context.Background(), src), "Exec")
	fn, ok := sess.Exports()["up"]
	require.True(t, ok, "export up not found")

	// A policy with no matching rule denies the read.
	p := &sandbox.Policy{}
	ctx := sandbox.WithPolicy(context.Background(), p)

	_, err := sess.CallValue(ctx, fn, []vm.Value{vm.StringValue(srv.URL), vm.StringValue(srcFile)})
	assert.Error(t, err, "expected sandbox read denial")
}

func TestByteSizeHonorsSandboxRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "blob.bin")
	require.NoError(t, os.WriteFile(p, blob, 0o644))
	src := `
import "http" as xhttp
export fun sz(p: str) > int { return xhttp\byteSize(p); }`
	sess := newHTTPBytesSession(t)
	require.NoError(t, sess.Exec(context.Background(), src), "Exec")
	fn, ok := sess.Exports()["sz"]
	require.True(t, ok, "export sz not found")

	// A policy with no matching rule denies the read.
	policy := &sandbox.Policy{}
	ctx := sandbox.WithPolicy(context.Background(), policy)

	_, err := sess.CallValue(ctx, fn, []vm.Value{vm.StringValue(p)})
	assert.Error(t, err, "expected sandbox read denial")
}

func TestGeneratedHTTPClient(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	write := func(path, source string) {
		dst := filepath.Join(root, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
		require.NoError(t, os.WriteFile(dst, []byte(source), 0o600))
	}
	write("go.mod", "module example.org/local\n\ngo 1.24\n")
	write("client/client.go", `package client

import (
	"context"
	"io"
	"time"
	"net/http"
	"strings"
)

func Fetch(url string) (string, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPatch, url, strings.NewReader("body"))
	if err != nil { return "", err }
	req.Header.Set("X-Probe", "request")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil { return "", err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict { return "wrong status", nil }
	b, err := io.ReadAll(resp.Body)
	if err != nil { return "", err }
	return resp.Header.Get("X-Probe") + string(b), nil
}
`)
	const path = "example.org/local/client"
	prog, err := buzzgen.Load(root, buzzgen.Config{}, path)
	require.NoError(t, err)
	modules, err := prog.Generate([]string{path}, buzzgen.Base())
	require.NoError(t, err)
	for _, m := range modules {
		require.Empty(t, m.Refusals)
		write(m.Path+".buzz", m.Source)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPatch, r.Method)
		assert.Equal(t, "/test?q=1", r.RequestURI)
		assert.Equal(t, "request", r.Header.Get("X-Probe"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "body", string(body))
		w.Header().Set("X-Probe", "reply")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, " café")
	}))
	defer srv.Close()
	ctx := t.Context()
	s := buzz.NewSession(ctx)
	defer s.Close()
	buzzstd.Register(s)
	s.SetIncludeDirs([]string{root})
	decls, ok := spell.ModuleDecls("http")
	require.True(t, ok)
	s.SetNativeModule("http", bridge.RegisterHttp(ctx, s))
	s.SetModuleDecls("http", decls)
	driver := fmt.Sprintf(`import "client/gen/client";
fun run() > str {
    try {
        return client\Fetch(%q);
    } catch (err: any) {
        return "failed: {err}";
    }
}
export final got = run();`, srv.URL+"/test?q=1")
	require.NoError(t, s.Exec(ctx, driver))
	assert.Equal(t, "reply café", s.Exports()["got"].String())
}
