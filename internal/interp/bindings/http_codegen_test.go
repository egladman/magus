//go:build !wasm

package bindings_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	bindgen "github.com/egladman/magus/internal/interp/bindings/gen"
	"github.com/egladman/magus/internal/spell"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/buzzgen"
	buzzstd "github.com/egladman/magus/libs/gopherbuzz/std"
)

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
	s.SetNativeModule("http", bindgen.RegisterHttp(ctx, s))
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
