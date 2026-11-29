//go:build integration

package bindings

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/egladman/magus/internal/interp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_ParseTargets(t *testing.T) {
	src := &interp.Source{
		Dir:    t.TempDir(),
		Engine: "buzz",
	}

	// Write a minimal magusfile.buzz to a temp file.
	path := filepath.Join(src.Dir, "magusfile.buzz")
	content := `
import "magus";

export fun build(ctx: magus\Context, args: [str]) > void {}
export fun test(ctx: magus\Context, args: [str]) > void {}
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	src.Files = []string{path}

	parsed, err := interp.Parse(context.Background(), src)
	require.NoError(t, err)
	targets := parsed.Targets

	got := make(map[string]bool)
	for _, tgt := range targets {
		got[tgt.Key] = true
	}
	for _, want := range []string{"build", "test"} {
		assert.Truef(t, got[want], "target %q not found; got %v", want, targets)
	}
}

func TestIntegration_RunTarget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magusfile.buzz")
	// We can't capture the side effect of an empty function body,
	// so we test that Run succeeds without error.
	content := `
import "magus";
export fun greet(ctx: magus\Context, args: [str]) > void {}
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	_, err := interp.RunDir(testContext(), dir, "greet", nil)
	require.NoError(t, err)
}

func TestIntegration_UnknownTarget(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magusfile.buzz")
	content := `import "magus";
export fun build(ctx: magus\Context, args: [str]) > void {}
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	_, err := interp.RunDir(testContext(), dir, "notexist", nil)
	assert.Error(t, err, "expected error for unknown target")
}

func TestIntegration_ProjectRegister(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magusfile.buzz")
	content := `
import "magus";
magus\project(".", {
    "outputs": ["bin/*"],
});
export fun build(ctx: magus\Context, args: [str]) > void {}
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0644))
	_, err := interp.RunDir(testContext(), dir, "build", nil)
	require.NoError(t, err)
}
