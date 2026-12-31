package watch

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/require"
)

func TestStreamDescriptors(t *testing.T) {
	// Count while other parallel tests are suspended. A kqueue watch here
	// would consume at least 513 descriptors.
	root := buildBenchWorkspace(t, 256)
	count := func() int {
		t.Helper()
		entries, err := os.ReadDir("/dev/fd")
		require.NoError(t, err)
		return len(entries)
	}
	before := count()
	start := time.Now()
	w, err := New(t.Context(), WithRoot(root))
	require.NoError(t, err)
	defer w.Close()
	delta := count() - before
	t.Logf("256 directories and 256 files: %d additional descriptors, startup %v", delta, time.Since(start))
	require.Less(t, delta, 32)
}

func TestStreamImmediateWriteAndMove(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(root, alias))
	src := buildBenchWorkspace(t, 1)
	dst := filepath.Join(other, "moved")
	file := filepath.Join(alias, "immediate")
	w, err := New(t.Context(), WithRoot(alias), WithRoot(other), WithDebounce(10*time.Millisecond))
	require.NoError(t, err)
	defer w.Close()
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	require.NoError(t, os.Rename(src, dst))
	want := map[string]bool{file: true, filepath.Join(dst, "pkg-0000", "main.go"): true}
	timeout := time.After(5 * time.Second)
	for len(want) > 0 {
		select {
		case batch, ok := <-w.Events():
			require.True(t, ok)
			for _, path := range batch.Paths {
				delete(want, path)
			}
		case err := <-w.Errors():
			t.Fatalf("watch: %v", err)
		case <-timeout:
			t.Fatalf("missing events for %v", want)
		}
	}
}

func TestStreamRescan(t *testing.T) {
	root := t.TempDir()
	gone := filepath.Join(root, "gone")
	added := filepath.Join(root, "added")
	ignored := filepath.Join(root, "ignored")
	require.NoError(t, os.WriteFile(gone, nil, 0o600))
	n := &streamNotifier{
		roots:  map[string][]string{root: {root}},
		ignore: func(path string) bool { return path == ignored },
		known:  make(map[string]struct{}),
		events: make(chan fsnotify.Event, 8),
		errors: make(chan error, 2),
	}
	require.NoError(t, n.scan(root, root, false))
	require.NoError(t, os.Remove(gone))
	require.NoError(t, os.WriteFile(added, nil, 0o600))
	require.NoError(t, os.WriteFile(ignored, nil, 0o600))
	n.handle(streamEvent{root, mustScan | kernelDropped})
	require.Len(t, n.errors, 1)
	require.ErrorIs(t, <-n.errors, fsnotify.ErrEventOverflow)
	var paths []string
	for len(n.events) != 0 {
		paths = append(paths, (<-n.events).Name)
	}
	require.ElementsMatch(t, []string{root, gone, added}, paths)
	require.NotContains(t, n.known, gone)
	require.Contains(t, n.known, added)
}

func TestStreamStartupFailure(t *testing.T) {
	_, err := New(t.Context(), WithRoot(filepath.Join(t.TempDir(), "missing")))
	require.ErrorIs(t, err, os.ErrNotExist)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = New(ctx, WithRoot(t.TempDir()))
	require.ErrorIs(t, err, context.Canceled)
}
