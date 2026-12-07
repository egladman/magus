package pack

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// modulePath is the Go module the example application is copied into.
const modulePath = "example.test/hello"

// buildEnv has go resolve the example's module from the module cache alone.
var buildEnv = []string{"GOFLAGS=-mod=mod", "GOWORK=off", "GOPROXY=off", "GOSUMDB=off"}

// example copies testdata/hello into a new Go module that requires this
// checkout's gopherbuzz, and loads its manifest.
func example(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "hello"))))
	writeIcon(t, filepath.Join(dir, "icon.png"), minIconSide, minIconSide)
	writeModule(t, dir)
	app, err := Load(filepath.Join(dir, ManifestName))
	require.NoError(t, err)
	return app
}

func writeIcon(t *testing.T, file string, width, height int) {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height))))
	require.NoError(t, os.WriteFile(file, buf.Bytes(), 0o600))
}

// writeModule writes a go.mod that points at this checkout's gopherbuzz, with
// the replacements gopherbuzz's own go.mod makes, and its go.sum.
func writeModule(t *testing.T, dir string) {
	t.Helper()
	lib, err := filepath.Abs("..")
	require.NoError(t, err)
	own, err := os.ReadFile(filepath.Join(lib, "go.mod"))
	require.NoError(t, err)
	var mod strings.Builder
	fmt.Fprintf(&mod, "module %s\n\ngo 1.26\n\n", modulePath)
	fmt.Fprintf(&mod, "require github.com/egladman/magus/libs/gopherbuzz v0.0.0\n\n")
	fmt.Fprintf(&mod, "replace github.com/egladman/magus/libs/gopherbuzz => %s\n", lib)
	for _, line := range strings.Split(string(own), "\n") {
		name, target, ok := strings.Cut(strings.TrimPrefix(line, "replace "), " => ")
		if !ok || !strings.HasPrefix(line, "replace ") {
			continue
		}
		fmt.Fprintf(&mod, "replace %s => %s\n", name, filepath.Join(lib, target))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod.String()), 0o600))
	sum, err := os.ReadFile(filepath.Join(lib, "go.sum"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o600))
}

func write(t *testing.T, file, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
}

// requireRefusal fails unless err carries a Refusal for field whose reason
// contains reason.
func requireRefusal(t *testing.T, err error, field, reason string) {
	t.Helper()
	require.Error(t, err)
	for _, r := range Refusals(err) {
		if r.Field == field && strings.Contains(r.Reason, reason) {
			return
		}
	}
	require.Failf(t, "refusal not found", "want %s: ...%s...\ngot  %v", field, reason, err)
}
