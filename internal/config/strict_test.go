package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/types"
)

func unknownKeysOf(t *testing.T, yamlText string) *UnknownKeysError {
	t.Helper()
	path := filepath.Join(t.TempDir(), Filename)
	require.NoError(t, os.WriteFile(path, []byte(yamlText), 0o644))
	_, _, err := decodeFile(path)
	var ue *UnknownKeysError
	require.True(t, errors.As(err, &ue), "got %v", err)
	return ue
}

func TestMovedKeysNameTheirNewHome(t *testing.T) {
	t.Parallel()
	ue := unknownKeysOf(t, "knowledge:\n  workspaces:\n    - name: a\n      path: /a\nwork:\n  local_only: [x]\nsources:\n  - url: https://go.dev\njobs:\n  model_tier_matrix: /m.buzz\n")
	got := map[string]string{}
	for _, k := range ue.Keys {
		got[k.Key] = k.MovedTo
	}
	require.Equal(t, map[string]string{
		"knowledge.workspaces":   "user.knowledge_workspaces",
		"work.local_only":        "user.local_only",
		"sources":                "user.sources",
		"jobs.model_tier_matrix": "user.model_tier_matrix",
	}, got)
	require.Contains(t, ue.Error(), "(line 2; moved to user.knowledge_workspaces)")
}

func TestAKeyOutsideTheMovedTableKeepsItsMessage(t *testing.T) {
	t.Parallel()
	ue := unknownKeysOf(t, "concurrencyy: 4\nwork:\n  other: 1\n")
	require.Len(t, ue.Keys, 2)
	require.Equal(t, UnknownKey{File: ue.Keys[0].File, Key: "concurrencyy", Lines: []int{1}, Suggestion: "concurrency"}, ue.Keys[0])
	require.Empty(t, ue.Keys[1].MovedTo)
	require.NotContains(t, ue.Error(), "moved to")
}

func writeConfig(t *testing.T, doc string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, Filename), []byte(doc), 0o644))
	return dir
}

func TestStrictIsTheDefaultAndExplainsItself(t *testing.T) {
	t.Parallel()
	_, err := loadDirInto(Defaults(), writeConfig(t, "concurrency: 2\nzzzzzzzz: 1\n"))
	require.ErrorIs(t, err, types.UnknownConfigKey)
	for _, want := range []string{
		"zzzzzzzz  (line 2)",
		"Read by magus version unknown (commit ",
		"comment out or delete the key",
		"magus --ignore-unknown-keys <command>, or MAGUS_IGNORE_UNKNOWN_KEYS=1",
	} {
		require.Contains(t, err.Error(), want)
	}
}

func TestUnknownKeysReturnTheKnownConfigAndNameEachKey(t *testing.T) {
	t.Parallel()
	cfg, err := loadDirInto(Defaults(), writeConfig(t, "concurrency: 2\nzzzzzzzz: 1\nwatch:\n  qqqqqqqq: 2\nsources:\n  - url: https://go.dev\n"))
	var ue *UnknownKeysError
	require.ErrorAs(t, err, &ue)
	require.Equal(t, 2, cfg.Concurrency)
	warnings := ue.Warnings()
	require.Len(t, warnings, 3)
	require.True(t, strings.HasSuffix(warnings[0], `line 2: skipped unknown key "zzzzzzzz"`), warnings[0])
	require.True(t, strings.HasSuffix(warnings[1], `line 4: skipped unknown key "watch.qqqqqqqq"`), warnings[1])
	require.True(t, strings.HasSuffix(warnings[2], `line 5: skipped unknown key "sources"; moved to user.sources`), warnings[2])
}

func TestAnotherErrorStillReturnsAZeroConfig(t *testing.T) {
	t.Parallel()
	cfg, err := loadDirInto(Defaults(), writeConfig(t, "zzzzzzzz: 1\nconcurrency: nope\n"))
	require.ErrorContains(t, err, "cannot unmarshal")
	require.NotErrorIs(t, err, types.UnknownConfigKey)
	require.Equal(t, Config{}, cfg)

	cfg, err = loadRepositoryDirInto(Defaults(), writeConfig(t, "zzzzzzzz: 1\nuser:\n  local_only: [x]\n"))
	require.ErrorContains(t, err, "sets user.local_only")
	require.Equal(t, Config{}, cfg)

	_, err = loadDirInto(Defaults(), writeConfig(t, "ignore_unknown_keys: true\n"))
	require.ErrorContains(t, err, "per run")
}

func TestLoadKeepsTheKnownConfigAcrossTiers(t *testing.T) {
	dir := writeConfig(t, "concurrency: 3\nzzzzzzzz: 1\n")
	path := filepath.Join(dir, Filename)
	cfg, err := Load(path)
	var ue *UnknownKeysError
	require.ErrorAs(t, err, &ue)
	require.ErrorIs(t, err, types.UnknownConfigKey)
	require.Equal(t, 3, cfg.Concurrency)
	require.Len(t, ue.Keys, 1)
}
