package disk

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "space.jsonl")
	got, err := Read(path)
	require.NoError(t, err)
	assert.Empty(t, got)

	s := types.DiskSample{At: 12.5, Path: "/w", TotalBytes: 3, FreeBytes: 0, Action: "reclaimed", Detail: "a\nb"}
	require.NoError(t, writeSamples(t.Context(), path, s))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"at":12.5,"path":"/w","total_bytes":3,"free_bytes":0,"action":"reclaimed","detail":"a\nb"}`, string(data))
	got, err = Read(path)
	require.NoError(t, err)
	assert.Equal(t, []types.DiskSample{s}, got)

	for name, bad := range map[string]string{
		"malformed":    "not json",
		"wrong keys":   `{"at":1,"path":"/w","totalBytes":2,"freeBytes":1}`,
		"missing free": `{"total_bytes":1}`,
		"null total":   `{"total_bytes":null,"free_bytes":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(path, append(data, bad+"\n"...), 0o600))
			got, err := Read(path)
			assert.ErrorContains(t, err, path+" line 2")
			assert.Nil(t, got)
		})
	}
}

func TestWriteSamples(t *testing.T) {
	const row = `{"at":1,"path":"/w","total_bytes":2,"free_bytes":1,"action":"sample"}` + "\n"
	const future = `{ "at": 2, "total_bytes": 2, "free_bytes": 0, "extra": 9007199254740993 }` + "\n"
	s := types.DiskSample{At: 3, Path: "/w", Action: "started"}
	path := filepath.Join(t.TempDir(), "space.jsonl")
	before := strings.Repeat(row, 2*keepLines-2) + future
	require.NoError(t, os.WriteFile(path, []byte(before), 0o600))
	require.NoError(t, writeSamples(t.Context(), path, s))
	boundary, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(boundary), before))
	require.Equal(t, 2*keepLines, strings.Count(string(boundary), "\n"))

	// Both an ordinary append and a compaction must wait on the same lock.
	blocked := func() {
		t.Helper()
		require.NoError(t, file.WithLock(t.Context(), path+".lock", 0, func() error {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			assert.ErrorIs(t, writeSamples(ctx, path, s), context.Canceled)
			return nil
		}))
	}
	blocked()
	s.Action = "reclaimed"
	require.NoError(t, writeSamples(t.Context(), path, s))
	blocked()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(data), strings.Repeat(row, keepLines-3)+future))
	got, err := Read(path)
	require.NoError(t, err)
	require.Len(t, got, keepLines)
	assert.Equal(t, "started", got[keepLines-2].Action)
	assert.Equal(t, s, got[keepLines-1])
}

func TestUnfinishedSample(t *testing.T) {
	path := filepath.Join(t.TempDir(), "space.jsonl")
	before := []byte(`{"at":1`)
	require.NoError(t, os.WriteFile(path, before, 0o600))
	_, err := Read(path)
	assert.ErrorIs(t, err, lines.ErrUnfinished)
	assert.ErrorIs(t, writeSamples(t.Context(), path, types.DiskSample{}), lines.ErrUnfinished)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, got)
}
