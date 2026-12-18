package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/egladman/magus/internal/stamp"
	"github.com/egladman/magus/libs/spell"
)

// Save validates what it writes with validateAfterMerge, which layers the file
// with yaml.Unmarshal, where a written `false` DOES land. Load merges with
// mergeConfig instead, and the two disagreed: `magus config set server.enabled
// false` accepted the value, wrote it, and then loaded back as enabled. The round
// trip through both code paths is the only thing that catches that divergence.
func TestSave_PlainBoolFalseSurvivesTheRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magus.yaml")
	require.NoError(t, Save(stamp.Judge{}, path, "server.enabled", "false"))

	cfg, err := Load(path)
	require.NoError(t, err)
	assert.False(t, cfg.Server.Enabled, "config set server.enabled false must load back disabled")
}

// A retired key is refused by name, with the key that replaced it, and nothing is written:
// a set that landed under the old key would be a setting magus silently ignores.
func TestSave_RetiredKeyNamesItsReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magus.yaml")
	err := Save(stamp.Judge{}, path, "daemon.maintenance.sync_graph", "1h")
	require.EqualError(t, err, `config key "daemon.maintenance.sync_graph" was renamed to "server.maintenance.sync_graph"`)
	assert.NoFileExists(t, path)
}

// TestSave_AllValueTypes exercises config set across every value kind: a *bool,
// a float, a duration, a map, and a name-addressed slice-of-struct entry
// (sandbox.allow). Each must Save and Load back to the expected typed value.
func TestSave_AllValueTypes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magus.yaml")
	for _, c := range []struct{ key, value string }{
		{"hints.enabled", "false"},                              // *bool
		{"volatility.threshold", "0.25"},                        // float64
		{"server.idle_ttl", "30m"},                              // time.Duration
		{"telemetry.headers", "{Authorization: Bearer xyz}"},    // map[string]string
		{"sandbox.allow.homebin.path", "/home/user/.local/bin"}, // slice-of-struct (by name)
		{"sandbox.allow.homebin.mode", "ro"},
	} {
		require.NoError(t, Save(stamp.Judge{}, path, c.key, c.value), "Save(%s=%s)", c.key, c.value)
	}

	cfg, err := Load(path)
	require.NoError(t, err)
	require.NotNil(t, cfg.Hints.Enabled)
	assert.False(t, *cfg.Hints.Enabled, "hints.enabled should be false")
	assert.Equal(t, 0.25, cfg.Volatility.Threshold)
	assert.Equal(t, 30*time.Minute, cfg.Server.IdleTTL)
	assert.Equal(t, "Bearer xyz", cfg.Telemetry.Headers["Authorization"])

	var got *spell.SandboxAllow
	for i := range cfg.Sandbox.Allow {
		if cfg.Sandbox.Allow[i].Name == "homebin" {
			got = &cfg.Sandbox.Allow[i]
		}
	}
	require.NotNil(t, got, "sandbox.allow homebin entry not found")
	want := spell.SandboxAllow{Name: "homebin", Path: "/home/user/.local/bin", Mode: spell.SandboxAccessRO}
	assert.Equal(t, want, *got)
}

// TestKnownKeys checks that the reflection-derived key set is well-formed: non-empty,
// sorted, no duplicates, no empty segments. It deliberately does NOT assert an exact
// hardcoded key list: that would mirror the Config struct (the single source of truth,
// and already surfaced in the drift-gated docs/config.md), forcing a manual test edit
// for every new field while protecting nothing the struct does not.
func TestKnownKeys(t *testing.T) {
	keys := KnownKeys()
	require.NotEmpty(t, keys, "KnownKeys returned empty list")
	assert.True(t, slices.IsSorted(keys), "KnownKeys not sorted: %v", keys)
	seen := map[string]bool{}
	for _, k := range keys {
		assert.NotEmpty(t, k, "empty config key")
		assert.False(t, seen[k], "duplicate config key %q", k)
		seen[k] = true
	}
}

func TestSave_CreatesMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magus.yaml")

	require.NoError(t, Save(stamp.Judge{}, path, "cache.dir", "/tmp/mydir"))

	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "/tmp/mydir", cfg.Cache.Dir)
}

func TestSave_MutatesOnlyTouchedKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magus.yaml")

	require.NoError(t, os.WriteFile(path, []byte("concurrency: 4\nlog:\n  format: plain\n"), 0o644))
	require.NoError(t, Save(stamp.Judge{}, path, "cache.dir", "/data/cache"))

	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "/data/cache", cfg.Cache.Dir)
	assert.Equal(t, 4, cfg.Concurrency)
	assert.Equal(t, "plain", cfg.Log.Format)
}

func TestSave_IntValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magus.yaml")

	assert.Error(t, Save(stamp.Judge{}, path, "concurrency", "banana"), "expected error for non-int value")
	require.NoError(t, Save(stamp.Judge{}, path, "concurrency", "8"))
	cfg, _ := Load(path)
	assert.Equal(t, 8, cfg.Concurrency)
}

func TestSave_BoolValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magus.yaml")

	for _, bad := range []string{"maybe", "y", "nope"} {
		assert.Error(t, Save(stamp.Judge{}, path, "dry_run", bad), "expected error for %q", bad)
	}

	for _, good := range []string{"true", "1", "false", "0"} {
		require.NoError(t, Save(stamp.Judge{}, path, "dry_run", good), "Save bool %q", good)
	}

	require.NoError(t, Save(stamp.Judge{}, path, "dry_run", "true"))
	cfg, _ := Load(path)
	assert.True(t, cfg.DryRun, "DryRun should be true")
}

func TestSave_UnknownKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magus.yaml")
	assert.Error(t, Save(stamp.Judge{}, path, "nonexistent.key", "value"), "expected error for unknown key")
}

var (
	olderWriter = stamp.Writer{Version: "v0.4.3", Commit: "1111111aaaa", Date: "2026-09-01T00:00:00Z"}
	newerWriter = stamp.Writer{Version: "v0.5.0", Commit: "2222222bbbb", Date: "2026-09-20T00:00:00Z"}
)

// Init on an empty config dir writes a file that loads to the defaults and names no key:
// a key it wrote would be one a later magus may remove and then refuse to load.
func TestInitWritesNoKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "magus", Filename)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))

	wrote, err := Init(stamp.Judge{Self: olderWriter}, path, false)
	require.NoError(t, err)
	assert.True(t, wrote)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("%s# written by %s\n", initHeader, olderWriter.String()), string(data))
	var keys map[string]any
	require.NoError(t, yaml.Unmarshal(data, &keys))
	assert.Empty(t, keys)

	cfg, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, Defaults().Cache, cfg.Cache)
}

// An existing config is left alone, keys and all; --force replaces it unless a newer
// magus wrote it.
func TestInitLeavesAnExistingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), Filename)
	mine := fmt.Sprintf("# written by %s\nlog:\n  format: json\n", newerWriter.String())
	require.NoError(t, os.WriteFile(path, []byte(mine), 0o644))

	wrote, err := Init(stamp.Judge{Self: olderWriter}, path, false)
	require.NoError(t, err)
	assert.False(t, wrote)
	assertFileText(t, path, mine)

	_, err = Init(stamp.Judge{Self: olderWriter}, path, true)
	var down *stamp.DowngradeError
	require.ErrorAs(t, err, &down)
	assertFileText(t, path, mine)

	wrote, err = Init(stamp.Judge{Self: newerWriter}, path, true)
	require.NoError(t, err)
	assert.True(t, wrote)
}

// Save refuses a config a newer magus wrote, naming both, and replaces and restamps one
// an older or unstamped magus wrote.
func TestSaveRefusesANewerWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), Filename)
	newer := fmt.Sprintf("# written by %s\nlog:\n  format: json\n", newerWriter.String())
	require.NoError(t, os.WriteFile(path, []byte(newer), 0o644))

	err := Save(stamp.Judge{Self: olderWriter}, path, "log.format", "text")
	var down *stamp.DowngradeError
	require.ErrorAs(t, err, &down)
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "v0.5.0")
	assert.Contains(t, err.Error(), "v0.4.3")
	assertFileText(t, path, newer)

	for _, prior := range []string{fmt.Sprintf("# written by %s\n", olderWriter.String()), ""} {
		require.NoError(t, os.WriteFile(path, []byte(prior+"log:\n  format: json\n"), 0o644))
		require.NoError(t, Save(stamp.Judge{Self: newerWriter}, path, "log.format", "text"))
		assertFileText(t, path, fmt.Sprintf("# written by %s\nlog:\n  format: text\n", newerWriter.String()))
	}
}

func assertFileText(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, string(data))
}

// TestSave_RejectsInvalidScalar verifies that validation fires
// before the file is written for scalar fields with constrained values.
func TestSave_RejectsInvalidScalar(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magus.yaml")

	require.NoError(t, os.WriteFile(path, []byte("log:\n  format: json\n"), 0o644))
	original, _ := os.ReadFile(path)

	err := Save(stamp.Judge{}, path, "log.format", "bogus")
	require.Error(t, err, "Save accepted invalid log value, want validation error")
	var ve *ValidationError
	assert.ErrorAs(t, err, &ve)

	now, _ := os.ReadFile(path)
	assert.Equal(t, string(original), string(now), "file mutated despite validation failure")
}

// TestLoad_RejectsInvalidShardCount verifies the shard_count custom
// validator catches out-of-range CI shard counts.
func TestLoad_RejectsInvalidShardCount(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "magus.yaml")

	require.NoError(t, os.WriteFile(path, []byte("ci:\n  max_shards: 999\n"), 0o644))
	_, err := Load(path)
	require.Error(t, err, "Load accepted max_shards=999, want validation error")
	assert.Contains(t, err.Error(), "ci.max_shards")
}

func TestLoad_ServerAddressValidation(t *testing.T) {
	check := func(t *testing.T, yamlContent string, wantErr bool) {
		dir := t.TempDir()
		path := filepath.Join(dir, "magus.yaml")
		require.NoError(t, os.WriteFile(path, []byte(yamlContent), 0o644))
		_, err := Load(path)
		if wantErr {
			assert.Error(t, err)
		} else {
			assert.NoError(t, err)
		}
	}

	t.Run("unix valid", func(t *testing.T) {
		check(t, "server:\n  address: unix:///tmp/magus.sock\n", false)
	})
	t.Run("empty address", func(t *testing.T) {
		check(t, "server:\n  address: \"\"\n", false)
	})
	t.Run("bare path rejected", func(t *testing.T) {
		check(t, "server:\n  address: /tmp/magus.sock\n", true)
	})
	t.Run("tcp scheme rejected", func(t *testing.T) {
		check(t, "server:\n  address: tcp://localhost:9000\n", true)
	})
	t.Run("unix empty path rejected", func(t *testing.T) {
		check(t, "server:\n  address: unix://\n", true)
	})
}

func TestSave_CreatesParentDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "subdir", "magus.yaml")

	require.NoError(t, Save(stamp.Judge{}, path, "log.format", "json"))
	_, err := os.Stat(path)
	require.NoError(t, err, "file not created")
}
