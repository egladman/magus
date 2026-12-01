package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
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
	require.Equal(t, UnknownKey{Key: "concurrencyy", Lines: []int{1}, Suggestion: "concurrency"}, ue.Keys[0])
	require.Empty(t, ue.Keys[1].MovedTo)
	require.NotContains(t, ue.Error(), "moved to")
}
