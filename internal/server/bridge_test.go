package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// `magus mcp --help` names the HTTP URL only when the server would serve it, and otherwise
// says which transports remain.
func TestMCPUsageNamesOnlyServedTransports(t *testing.T) {
	off := false
	usage := func(cfg config.MCP) string {
		var b strings.Builder
		WriteMCPUsage(&b, cfg)
		return b.String()
	}

	got := usage(config.MCP{Address: "127.0.0.1:9000"})
	assert.Contains(t, got, "http://127.0.0.1:9000/mcp")

	got = usage(config.MCP{Address: "127.0.0.1:9000", HTTP: &off})
	assert.NotContains(t, got, "http://")
	assert.NotContains(t, got, "--probe=liveness,mcp")
	assert.Contains(t, got, "mcp.http=false")
	assert.Contains(t, got, "unix socket")

	got = usage(config.MCP{Enabled: &off})
	assert.NotContains(t, got, "http://")
	assert.Contains(t, got, "mcp.enabled=false")
}

func stdioDeps(t *testing.T, m *magus.Magus) HostDeps {
	t.Helper()
	state := fixture.StateBase(t)
	return HostDeps{
		Version: "test",
		Build:   func() types.MagusBuild { return types.MagusBuild{} },
		Place: func(root string) (jobs.Location, error) {
			return jobs.Location{CacheDir: m.CacheDir(), Root: root, StateBase: state, Skew: contract.RefuseSkew}, nil
		},
	}
}

// The command's own serve path, driven over pipes: every line on the wire is a JSON-RPC
// frame answering a request, and a print to os.Stdout while it serves lands on stderr.
func TestServeMCPStdioKeepsTheWireToProtocolFrames(t *testing.T) {
	editor := fixture.FleetLeases()[0]
	editor.Parent = "fleet/root"
	editor.Paths.Write = []string{"allowed.txt"}
	root, _ := fixture.SeedLeases(t, editor)
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte("import \"magus\";\n\nmagus\\project({})\n"), 0o644))
	m, err := magus.Open(t.Context(), root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })

	deps := stdioDeps(t, m)
	loc, err := deps.Place(m.Root())
	require.NoError(t, err)
	store := jobs.NewStore(loc)
	allowed := filepath.Join(m.Root(), "allowed.txt")
	outside := filepath.Join(m.Root(), "outside.txt")
	for _, path := range []string{allowed, outside} {
		require.NoError(t, os.WriteFile(path, []byte("before\n"), 0o644))
	}
	ctx, err := jobtypes.WithLease(withSecrets(t.Context()), editor.ID)
	require.NoError(t, err)
	stdout := os.Stdout
	var notices strings.Builder
	prevLog := slog.Default()
	slog.SetDefault(slog.New(cache.NewLogHandler(&notices, "pretty", &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prevLog) })
	logged := testkit.CaptureStderr(t, func() {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		served := make(chan error, 1)
		defer func() { _ = inW.Close() }()
		go func() {
			served <- ServeMCPStdio(ctx, m, inR, outW, deps)
			_ = outW.Close()
		}()
		wire := bufio.NewScanner(outR)
		wire.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

		frames := []string{
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"cmd-test","version":"1"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"config","arguments":{}}}`,
		}
		type reply struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      int             `json:"id"`
			Result  json.RawMessage `json:"result"`
		}
		send := func(id int, frame string) string {
			t.Helper()
			_, err := io.WriteString(inW, frame+"\n")
			require.NoError(t, err)
			require.True(t, wire.Scan(), "no reply to %s", frame)
			var got reply
			require.NoError(t, json.Unmarshal(wire.Bytes(), &got), "the wire carried a line that is not JSON-RPC: %q", wire.Text())
			assert.NotEmpty(t, got.Result)
			assert.Equal(t, reply{JSONRPC: "2.0", ID: id, Result: got.Result}, got)
			return string(got.Result)
		}
		for i, frame := range frames {
			send(i+1, frame)
			if i == 0 {
				fmt.Println("stray")
			}
		}

		// The stdio process keeps its caller but must recheck the shared
		// ledger on every edit, even within one connection.
		splice := func(id int, path, block string) string {
			doc := fmt.Sprintf("## %s\n```%s\n```\n", path, block)
			return send(id, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"splice","arguments":{"document":%q,"apply":true}}}`, id, doc))
		}
		const change = "old\nbefore\n```\n```new\nfirst"
		response := splice(4, "allowed.txt", change)
		data, err := os.ReadFile(allowed)
		require.NoError(t, err, response)
		assert.Equal(t, "first\n", string(data), "%s", response)
		assert.Contains(t, splice(5, "outside.txt", change), "denied")
		data, err = os.ReadFile(outside)
		require.NoError(t, err)
		assert.Equal(t, "before\n", string(data))

		_, err = store.Update(t.Context(), editor.ID, func(row *jobtypes.Job) { row.State = jobtypes.StatePass })
		require.NoError(t, err)
		assert.Contains(t, splice(6, "allowed.txt", "old\nfirst\n```\n```new\nsecond"), "missing or not live")
		data, err = os.ReadFile(allowed)
		require.NoError(t, err)
		assert.Equal(t, "first\n", string(data))

		require.NoError(t, inW.Close())
		require.NoError(t, <-served)
		for wire.Scan() {
			t.Errorf("the wire carried a line nobody asked for: %q", wire.Text())
		}
		assert.Same(t, stdout, os.Stdout, "os.Stdout is restored once serving stops")
	})

	assert.Contains(t, notices.String(), "magus: serving MCP over stdio for "+m.Root())
	assert.NotContains(t, logged, "serving MCP over stdio", "the notice is a record, not a write to stderr")
	assert.Contains(t, logged, "stray\n")
}

func TestServeMCPStdioRequiresJobPlacement(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile("import \"magus\";\n\nmagus\\project({})\n")
	m, err := magus.Open(t.Context(), w.Root(), magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })

	deps := stdioDeps(t, m)
	loc, err := deps.Place(m.Root())
	require.NoError(t, err)
	loc.StateBase = ""
	for _, tc := range []struct {
		want  string
		place func(string) (jobs.Location, error)
	}{
		{"missing HostDeps.Place", nil},
		{"permission denied", func(string) (jobs.Location, error) { return jobs.Location{}, os.ErrPermission }},
		{"no user state dir", func(string) (jobs.Location, error) { return loc, nil }},
	} {
		deps.Place = tc.place
		var wire strings.Builder
		err := ServeMCPStdio(t.Context(), m, strings.NewReader(""), &wire, deps)
		require.ErrorContains(t, err, tc.want)
		assert.ErrorContains(t, err, m.Root())
		assert.Empty(t, wire.String())
	}
}

func TestServeMCPStdioWatchesTheGraphWhileItServes(t *testing.T) {
	w := testkit.NewWorkspace(t)
	w.Magusfile("import \"magus\";\n\nmagus\\project({})\n")
	m, err := magus.Open(t.Context(), w.Root(), magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	deps := stdioDeps(t, m)
	testkit.CaptureStderr(t, func() {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		served := make(chan error, 1)
		go func() {
			served <- ServeMCPStdio(context.Background(), m, inR, outW, deps)
			_ = outW.Close()
		}()
		wire := bufio.NewScanner(outR)
		_, err := io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"cmd-test","version":"1"}}}`+"\n")
		require.NoError(t, err)
		require.True(t, wire.Scan(), "no reply to initialize")

		watching, _ := m.KnowledgeGraphHealthy()
		assert.True(t, watching, "a stdio session keeps its graph warm")

		require.NoError(t, inW.Close())
		require.NoError(t, <-served)
		assert.Eventually(t, func() bool {
			watching, _ := m.KnowledgeGraphHealthy()
			return !watching
		}, 5*time.Second, 10*time.Millisecond, "the watcher stops with the session")
	})
}
