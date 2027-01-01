package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/server"
	"github.com/egladman/magus/internal/workspace/lock"
	"github.com/egladman/magus/libs/clikit/output"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/daemon"
)

// TestPrintStatusTextRendersMCPEndpoint proves the mcp endpoint block appears in the full
// text render (not just the isolated helper). server.PrintStatusText writes to an *os.File, so a
// temp file stands in for stdout.
func TestPrintStatusTextRendersMCPEndpoint(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "status-*")
	require.NoError(t, err)
	r := daemon.Snapshot{
		MCPEndpoint: &daemon.MCPEndpoint{Enabled: true, URL: "http://127.0.0.1:7391/mcp", Reachable: true, State: "serving"},
	}
	server.PrintStatusText(f, r, server.StatusView{})
	require.NoError(t, f.Close())
	body, err := os.ReadFile(f.Name())
	require.NoError(t, err)
	out := string(body)
	assert.Contains(t, out, "mcp endpoint")
	assert.Contains(t, out, "http://127.0.0.1:7391/mcp")
	assert.Contains(t, out, "serving")
}

// TestWriteStatusStructuredFormats covers the dispatch: a machine-readable format bypasses
// every text renderer above and emits the snapshot itself.
func TestWriteStatusStructuredFormats(t *testing.T) {
	// --tee is process-global, so a leftover value from another test would send this
	// render at a file that may no longer be writable.
	prevTee := global.tee.Path
	t.Cleanup(func() { global.tee.Path = prevTee })
	global.tee.Path = ""

	r := daemon.Snapshot{Cache: daemon.Cache{Dir: "/tmp/c"}}

	t.Run("json", func(t *testing.T) {
		out := captureStdout(t, func() {
			require.NoError(t, writeStatus(io.Discard, r, output.Options{Format: outputJSON}, 0, false))
		})
		assert.Contains(t, out, `"dir": "/tmp/c"`)
	})

	t.Run("yaml", func(t *testing.T) {
		out := captureStdout(t, func() {
			require.NoError(t, writeStatus(io.Discard, r, output.Options{Format: outputYAML}, 0, false))
		})
		assert.Contains(t, out, "dir: /tmp/c")
	})

	t.Run("compact wins over the text frame", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, writeStatus(&buf, r, output.Options{Format: outputText}, 0, true))
		assert.Equal(t, "no broker · no server\n", buf.String())
	})
}

// TestStatusListsLocksUnderABrokenMagusfile: status reads the locks without evaluating a
// magusfile, so one that does not parse hides nothing.
func TestStatusListsLocksUnderABrokenMagusfile(t *testing.T) {
	brokerEnv(t)
	t.Setenv("MAGUS_BROKER", "off")
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte("export fun ("), 0o600))
	hold, err := lock.Acquire(t.Context(), []*types.Project{{Path: "web"}}, lock.Options{
		CacheDir:    filepath.Join(root, ".magus"),
		Root:        root,
		Output:      io.Discard,
		CommandLine: []string{"magus", "run", "build", "web"},
	})
	require.NoError(t, err)
	t.Cleanup(hold.Release)

	cmd := exec.Command(magusBin(t), "-s", "server", "status", "-o", "json")
	cmd.Dir = root
	out, err := cmd.Output()
	require.NoError(t, err)
	var got daemon.Snapshot
	require.NoError(t, codecjson.Unmarshal(out, &got))
	want := lock.Held(filepath.Join(root, ".magus"), root)
	require.Len(t, want, 1)
	wantJSON, err := codecjson.Marshal(want)
	require.NoError(t, err)
	gotJSON, err := codecjson.Marshal(got.Locks)
	require.NoError(t, err)
	assert.JSONEq(t, string(wantJSON), string(gotJSON))
}
