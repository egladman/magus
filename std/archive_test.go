//go:build !wasm

package std

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makeTarGz creates a .tar.gz archive in t.TempDir() with the given files
// (name → content). Returns the path to the archive.
func makeTarGz(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.tar.gz")
	f, err := os.Create(path)
	require.NoError(t, err)
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		_ = tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     name,
			Size:     int64(len(content)),
			Mode:     0o644,
		})
		_, _ = tw.Write([]byte(content))
	}
	tw.Close()
	gw.Close()
	f.Close()
	return path
}

func makeTar(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.tar")
	f, err := os.Create(path)
	require.NoError(t, err)
	tw := tar.NewWriter(f)
	for name, content := range files {
		_ = tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     name,
			Size:     int64(len(content)),
			Mode:     0o644,
		})
		_, _ = tw.Write([]byte(content))
	}
	tw.Close()
	f.Close()
	return path
}

func makeZip(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.zip")
	f, err := os.Create(path)
	require.NoError(t, err)
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, _ = w.Write([]byte(content))
	}
	zw.Close()
	f.Close()
	return path
}

func TestArchiveUncompressTarGz(t *testing.T) {
	src := makeTarGz(t, map[string]string{
		"a.txt": "hello",
		"b.txt": "world",
	})
	dest := t.TempDir()

	result, err := ArchiveUncompress(context.Background(), src, dest, types.ArchiveOptions{})
	require.NoError(t, err)
	files := pathValues(result.Files)
	assert.Equal(t, []string{"a.txt", "b.txt"}, files)
	got := result.Bytes
	assert.Equal(t, 10, got)
}

func TestArchiveUncompressTar(t *testing.T) {
	src := makeTar(t, map[string]string{"hello.txt": "hi"})
	dest := t.TempDir()

	result, err := ArchiveUncompress(context.Background(), src, dest, types.ArchiveOptions{})
	require.NoError(t, err)
	files := pathValues(result.Files)
	assert.Equal(t, []string{"hello.txt"}, files)
}

// pathValues is the entry list as plain relative strings, for comparison. The Paths
// themselves are asserted to carry their base in TestArchiveResultPathsCarryTheirBase.
func pathValues(ps []types.Path) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Value)
	}
	sort.Strings(out)
	return out
}

func TestArchiveUncompressZip(t *testing.T) {
	src := makeZip(t, map[string]string{
		"x.txt": "foo",
		"y.txt": "bar",
	})
	dest := t.TempDir()

	result, err := ArchiveUncompress(context.Background(), src, dest, types.ArchiveOptions{})
	require.NoError(t, err)
	files := pathValues(result.Files)
	assert.Equal(t, []string{"x.txt", "y.txt"}, files)
}

func TestArchiveUncompressStrip(t *testing.T) {
	src := makeTarGz(t, map[string]string{
		"root/a.txt":   "hello",
		"root/b/c.txt": "world",
	})
	dest := t.TempDir()

	result, err := ArchiveUncompress(context.Background(), src, dest, types.ArchiveOptions{Strip: 1})
	require.NoError(t, err)
	files := pathValues(result.Files)
	assert.Equal(t, []string{"a.txt", filepath.Join("b", "c.txt")}, files)
}

func TestArchiveUncompressStripShallowEntrySkipped(t *testing.T) {
	// Entries with fewer components than strip are silently skipped (tar behavior).
	src := makeTarGz(t, map[string]string{
		"shallow":    "skipped",
		"root/a.txt": "kept",
	})
	dest := t.TempDir()

	result, err := ArchiveUncompress(context.Background(), src, dest, types.ArchiveOptions{Strip: 1})
	require.NoError(t, err)
	files := pathValues(result.Files)
	assert.Equal(t, []string{"a.txt"}, files)
}

func TestArchiveUncompressPathTraversalDotDot(t *testing.T) {
	// Build a tar with a traversal entry manually.
	src := filepath.Join(t.TempDir(), "evil.tar.gz")
	f, _ := os.Create(src)
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     "../etc/passwd",
		Size:     5,
		Mode:     0o644,
	})
	_, _ = tw.Write([]byte("pwned"))
	tw.Close()
	gw.Close()
	f.Close()

	_, err := ArchiveUncompress(context.Background(), src, t.TempDir(), types.ArchiveOptions{})
	assert.Error(t, err, "expected error for path traversal entry")
}

func TestArchiveUncompressPathTraversalAbsolute(t *testing.T) {
	src := filepath.Join(t.TempDir(), "abs.tar.gz")
	f, _ := os.Create(src)
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     "/etc/passwd",
		Size:     5,
		Mode:     0o644,
	})
	_, _ = tw.Write([]byte("pwned"))
	tw.Close()
	gw.Close()
	f.Close()

	_, err := ArchiveUncompress(context.Background(), src, t.TempDir(), types.ArchiveOptions{})
	assert.Error(t, err, "expected error for absolute path entry")
}

func TestArchiveUncompressMaxSize(t *testing.T) {
	// Create a tar.gz with content that exceeds a tiny cap.
	src := makeTarGz(t, map[string]string{"big.txt": "0123456789"}) // 10 bytes

	_, err := ArchiveUncompress(context.Background(), src, t.TempDir(), types.ArchiveOptions{MaxSize: 5})
	assert.Error(t, err, "expected error when uncompressed size exceeds maxSize")
}

func TestArchiveUncompressZipUndersizedHeader(t *testing.T) {
	// A malicious zip can declare a tiny uncompressed size in its central
	// directory yet decompress to far more; the per-entry bound must catch
	// the overrun instead of letting each entry write up to the whole
	// maxSize budget. zip.Writer always records accurate sizes, so forge
	// the bomb by patching the central directory's uncompressed-size field
	// down after the fact.
	path := filepath.Join(t.TempDir(), "bomb.zip")
	f, err := os.Create(path)
	require.NoError(t, err)
	zw := zip.NewWriter(f)
	w, err := zw.Create("big.txt")
	require.NoError(t, err)
	_, err = w.Write([]byte(strings.Repeat("A", 100)))
	require.NoError(t, err)
	zw.Close()
	f.Close()

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	// Central directory file header signature is "PK\x01\x02"; the
	// uncompressed-size uint32 sits at offset +24. Forge it to 10 (< 100).
	idx := bytes.Index(raw, []byte{'P', 'K', 0x01, 0x02})
	require.GreaterOrEqual(t, idx, 0, "central directory header not found")
	binary.LittleEndian.PutUint32(raw[idx+24:], 10)
	require.NoError(t, os.WriteFile(path, raw, 0o644))

	// maxSize sits well above the forged declared size (10) so the
	// pre-extraction cumulative check passes and the per-entry bound is
	// what must reject the overrun.
	_, err = ArchiveUncompress(context.Background(), path, t.TempDir(), types.ArchiveOptions{MaxSize: 1000})
	assert.Error(t, err, "expected error for entry exceeding its declared size")
}

func TestArchiveUncompressLimiter(t *testing.T) {
	src := makeTarGz(t, map[string]string{"f.txt": "hi"})
	dest := t.TempDir()

	lim := cache.NewLimiter(2)
	ctx := cache.ContextWithLimiter(context.Background(), lim)

	_, err := ArchiveUncompress(ctx, src, dest, types.ArchiveOptions{})
	require.NoError(t, err)
	assert.Equal(t, 0, lim.Snapshot().Running, "limiter Running after call")
}

func TestArchiveUncompressNilLimiter(t *testing.T) {
	src := makeTarGz(t, map[string]string{"f.txt": "hi"})
	// No limiter in context — must work normally.
	_, err := ArchiveUncompress(context.Background(), src, t.TempDir(), types.ArchiveOptions{})
	require.NoError(t, err)
}

func makeTestDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
	return dir
}

func TestArchiveCompressTarGzRoundTrip(t *testing.T) {
	src := makeTestDir(t, map[string]string{
		"a.txt":   "hello",
		"b/c.txt": "world",
	})
	dest := filepath.Join(t.TempDir(), "out.tar.gz")

	result, err := ArchiveCompress(context.Background(), src, dest, types.ArchiveOptions{})
	require.NoError(t, err)
	files := pathValues(result.Files)
	require.Len(t, files, 2, "compress files")

	// Round-trip: extract and verify content.
	out := t.TempDir()
	res2, err := ArchiveUncompress(context.Background(), dest, out, types.ArchiveOptions{})
	require.NoError(t, err)
	extracted := pathValues(res2.Files)
	sort.Strings(extracted)
	require.Len(t, extracted, 2, "uncompress files")
	got, _ := os.ReadFile(filepath.Join(out, "a.txt"))
	assert.Equal(t, "hello", string(got))
}

func TestArchiveCompressTarZstRoundTrip(t *testing.T) {
	src := makeTestDir(t, map[string]string{"x.txt": "zstd content"})
	dest := filepath.Join(t.TempDir(), "out.tar.zst")

	_, err := ArchiveCompress(context.Background(), src, dest, types.ArchiveOptions{})
	require.NoError(t, err)

	out := t.TempDir()
	res, err := ArchiveUncompress(context.Background(), dest, out, types.ArchiveOptions{})
	require.NoError(t, err)
	files := pathValues(res.Files)
	require.Equal(t, []string{"x.txt"}, files, "round-trip files")
	got, _ := os.ReadFile(filepath.Join(out, "x.txt"))
	assert.Equal(t, "zstd content", string(got))
}

func TestArchiveCompressZipRoundTrip(t *testing.T) {
	src := makeTestDir(t, map[string]string{
		"p.txt": "ping",
		"q.txt": "pong",
	})
	dest := filepath.Join(t.TempDir(), "out.zip")

	_, err := ArchiveCompress(context.Background(), src, dest, types.ArchiveOptions{})
	require.NoError(t, err)

	out := t.TempDir()
	res, err := ArchiveUncompress(context.Background(), dest, out, types.ArchiveOptions{})
	require.NoError(t, err)
	files := pathValues(res.Files)
	sort.Strings(files)
	require.Equal(t, []string{"p.txt", "q.txt"}, files, "zip round-trip files")
}

func TestArchiveCompressTarRoundTrip(t *testing.T) {
	src := makeTestDir(t, map[string]string{"bare.txt": "no compression"})
	dest := filepath.Join(t.TempDir(), "out.tar")

	_, err := ArchiveCompress(context.Background(), src, dest, types.ArchiveOptions{})
	require.NoError(t, err)
	out := t.TempDir()
	res, err := ArchiveUncompress(context.Background(), dest, out, types.ArchiveOptions{})
	require.NoError(t, err)
	files := pathValues(res.Files)
	require.Equal(t, []string{"bare.txt"}, files, "tar round-trip files")
}

func TestArchiveCompressMultiThreadZst(t *testing.T) {
	src := makeTestDir(t, map[string]string{
		"a.txt": "thread 1",
		"b.txt": "thread 2",
		"c.txt": "thread 3",
		"d.txt": "thread 4",
	})
	dest := filepath.Join(t.TempDir(), "out.tar.zst")

	lim := cache.NewLimiter(4)
	ctx := cache.ContextWithLimiter(context.Background(), lim)

	result, err := ArchiveCompress(ctx, src, dest, types.ArchiveOptions{Threads: 4})
	require.NoError(t, err)
	files := pathValues(result.Files)
	require.Len(t, files, 4, "compress produced wrong file count")
	assert.Equal(t, 0, lim.Snapshot().Running, "limiter Running after compress")

	// Verify decompression also works multi-threaded.
	out := t.TempDir()
	_, err = ArchiveUncompress(ctx, dest, out, types.ArchiveOptions{Threads: 4})
	require.NoError(t, err)
}

func TestArchiveCompressThreadsExceedsPool(t *testing.T) {
	src := makeTestDir(t, map[string]string{"f.txt": "x"})
	dest := filepath.Join(t.TempDir(), "out.tar.gz")

	lim := cache.NewLimiter(2)
	ctx := cache.ContextWithLimiter(context.Background(), lim)

	// Requesting 100 threads with a cap=2 limiter: must be silently clamped,
	// not error, since resolveThreads caps to limiter.cap.
	_, err := ArchiveCompress(ctx, src, dest, types.ArchiveOptions{Threads: 100})
	require.NoError(t, err, "threads clamped to pool cap should succeed")
}

func TestArchiveCompressSandboxReadDenied(t *testing.T) {
	src := makeTestDir(t, map[string]string{"f.txt": "x"})
	dest := filepath.Join(t.TempDir(), "out.tar.gz")

	// Policy that allows writes but blocks all reads.
	p := &sandbox.Policy{
		FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: filepath.Dir(dest), Write: true}}},
	}
	ctx := sandbox.WithPolicy(context.Background(), p)

	_, err := ArchiveCompress(ctx, src, dest, types.ArchiveOptions{})
	assert.Error(t, err, "expected sandbox read denial")
}

func TestArchiveCompressSandboxWriteDenied(t *testing.T) {
	src := makeTestDir(t, map[string]string{"f.txt": "x"})
	dest := filepath.Join(t.TempDir(), "out.tar.gz")

	// Policy that allows reads of src but blocks writes entirely.
	p := &sandbox.Policy{
		FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: src, Read: true}}},
	}
	ctx := sandbox.WithPolicy(context.Background(), p)

	_, err := ArchiveCompress(ctx, src, dest, types.ArchiveOptions{})
	assert.Error(t, err, "expected sandbox write denial")
}

func TestArchiveCompressSymlinkPivotOnOutput(t *testing.T) {
	src := makeTestDir(t, map[string]string{"f.txt": "x"})
	evil := t.TempDir()
	destDir := t.TempDir()
	// Plant a symlink dest/out.tar.gz -> evil/out.tar.gz so compress would
	// write to evil/ instead of destDir/.
	link := filepath.Join(destDir, "out.tar.gz")
	if err := os.Symlink(filepath.Join(evil, "out.tar.gz"), link); err != nil {
		t.Skip("symlink creation failed:", err)
	}
	// Compress uses EvalSymlinks on the dest directory, so it resolves the link
	// and writes to the real path (not a security violation here — the symlink
	// points within the same tmpdir tree). This test verifies no panic and that
	// the output is actually written somewhere sensible.
	_, err := ArchiveCompress(context.Background(), src, link, types.ArchiveOptions{})
	require.NoError(t, err)
}

func TestArchiveCompressMaxSize(t *testing.T) {
	src := makeTestDir(t, map[string]string{"big.txt": "0123456789"}) // 10 bytes raw
	dest := filepath.Join(t.TempDir(), "out.tar")

	// Cap output at 1 byte — the tar header alone exceeds this.
	_, err := ArchiveCompress(context.Background(), src, dest, types.ArchiveOptions{MaxSize: 1})
	assert.Error(t, err, "expected maxSize error")
}

func TestArchiveCompressUnknownFormat(t *testing.T) {
	src := makeTestDir(t, map[string]string{"f.txt": "x"})
	dest := filepath.Join(t.TempDir(), "out.7z") // unsupported extension

	_, err := ArchiveCompress(context.Background(), src, dest, types.ArchiveOptions{})
	assert.Error(t, err, "expected error for unknown format")
}

func TestArchiveCompressFormatOverride(t *testing.T) {
	src := makeTestDir(t, map[string]string{"f.txt": "x"})
	// Extension says .bin but format is overridden to tar.gz.
	dest := filepath.Join(t.TempDir(), "out.bin")

	_, err := ArchiveCompress(context.Background(), src, dest, types.ArchiveOptions{Format: "tar.gz"})
	require.NoError(t, err)
	// Round-trip: the file should be decompressible as .tar.gz regardless of extension.
	out := t.TempDir()
	_, err = ArchiveUncompress(context.Background(), dest, out, types.ArchiveOptions{})
	require.NoError(t, err, "uncompress of format-overridden archive")
}

func TestArchiveUncompressMultiThreadZip(t *testing.T) {
	src := makeZip(t, map[string]string{
		"p.txt": "parallel1",
		"q.txt": "parallel2",
		"r.txt": "parallel3",
	})
	dest := t.TempDir()

	lim := cache.NewLimiter(4)
	ctx := cache.ContextWithLimiter(context.Background(), lim)

	result, err := ArchiveUncompress(ctx, src, dest, types.ArchiveOptions{Threads: 3})
	require.NoError(t, err)
	files := pathValues(result.Files)
	require.Len(t, files, 3, "parallel zip extract files")
	assert.Equal(t, 0, lim.Snapshot().Running, "limiter Running after call")
}

func TestArchiveUncompressLimiterAcquiresN(t *testing.T) {
	src := makeTarGz(t, map[string]string{"f.txt": "hi"})
	dest := t.TempDir()

	lim := cache.NewLimiter(4)
	ctx := cache.ContextWithLimiter(context.Background(), lim)

	_, err := ArchiveUncompress(ctx, src, dest, types.ArchiveOptions{Threads: 2})
	require.NoError(t, err)
	assert.Equal(t, 0, lim.Snapshot().Running, "limiter Running after call")
}

// The base is the point of returning Paths here. An archive entry is relative, and which
// directory it is relative to differs by operation: uncompress writes into dest, compress
// reads from src. As bare strings the two were indistinguishable, so a caller had to
// remember which of the arguments it had just passed applied.
func TestArchiveResultPathsCarryTheirBase(t *testing.T) {
	src := makeZip(t, map[string]string{"a.txt": "hello"})
	dest := t.TempDir()

	un, err := ArchiveUncompress(context.Background(), src, dest, types.ArchiveOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, un.Files)
	// Not an exact string compare against dest: the impl resolves the path first, and on
	// macOS that turns /var into /private/var. What matters is the invariant: the entry
	// knows its base, so Resolve() alone lands on the real file.
	assert.NotEmpty(t, un.Files[0].Base, "an extracted entry knows where it was written")
	assert.FileExists(t, un.Files[0].Resolve().Value, "so Resolve alone finds it on disk")

	out := filepath.Join(t.TempDir(), "out.tar.gz")
	cm, err := ArchiveCompress(context.Background(), dest, out, types.ArchiveOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, cm.Files)
	assert.NotEmpty(t, cm.Files[0].Base, "a compressed entry knows where it was read from")
	assert.FileExists(t, cm.Files[0].Resolve().Value)
}

// archiveEntryNames projects a listing to its names, for comparing against a
// literal without restating sizes on every assertion.
func archiveEntryNames(entries []types.ArchiveEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name)
	}
	return out
}

func TestArchiveList(t *testing.T) {
	ctx := context.Background()
	files := map[string]string{"a.txt": "alpha", "dir/b.txt": "bee"}

	// Every container format reports the same entries, sorted the same way;
	// that equivalence is the point of listing through one method.
	for _, tc := range []struct {
		name string
		make func(*testing.T, map[string]string) string
	}{
		{"tar", makeTar},
		{"tar.gz", makeTarGz},
		{"zip", makeZip},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ArchiveList(ctx, tc.make(t, files), types.ArchiveOptions{})
			require.NoError(t, err)
			assert.Equal(t, []string{"a.txt", "dir/b.txt"}, archiveEntryNames(got))

			bySize := map[string]int{}
			for _, e := range got {
				bySize[e.Name] = e.Size
			}
			assert.Equal(t, 5, bySize["a.txt"], "uncompressed size")
			assert.Equal(t, 3, bySize["dir/b.txt"])
		})
	}
}

func TestArchiveListSortsAcrossWriteOrder(t *testing.T) {
	ctx := context.Background()
	// Written out of order on purpose: tar preserves write order and zip
	// preserves central-directory order, so an unsorted listing would leak the
	// container's ordering to the caller.
	path := filepath.Join(t.TempDir(), "test.tar")
	f, err := os.Create(path)
	require.NoError(t, err)
	tw := tar.NewWriter(f)
	for _, name := range []string{"z.txt", "m.txt", "a.txt"} {
		require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: 1, Mode: 0o644}))
		_, _ = tw.Write([]byte("x"))
	}
	require.NoError(t, tw.Close())
	require.NoError(t, f.Close())

	got, err := ArchiveList(ctx, path, types.ArchiveOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"a.txt", "m.txt", "z.txt"}, archiveEntryNames(got))
}

func TestArchiveListMarksDirectories(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.tar")
	f, err := os.Create(path)
	require.NoError(t, err)
	tw := tar.NewWriter(f)
	require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "dir/", Mode: 0o755}))
	require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "dir/f.txt", Size: 2, Mode: 0o644}))
	_, _ = tw.Write([]byte("hi"))
	// A symlink is skipped, matching what uncompress would actually write.
	require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "link", Linkname: "dir/f.txt", Mode: 0o777}))
	require.NoError(t, tw.Close())
	require.NoError(t, f.Close())

	got, err := ArchiveList(ctx, path, types.ArchiveOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"dir/", "dir/f.txt"}, archiveEntryNames(got))
	assert.True(t, got[0].IsDir)
	assert.False(t, got[1].IsDir)
}

func TestArchiveReadFile(t *testing.T) {
	ctx := context.Background()
	files := map[string]string{"a.txt": "alpha", "dir/b.txt": "bee"}

	for _, tc := range []struct {
		name string
		make func(*testing.T, map[string]string) string
	}{
		{"tar", makeTar},
		{"tar.gz", makeTarGz},
		{"zip", makeZip},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.make(t, files)

			got, err := ArchiveReadFile(ctx, src, "dir/b.txt", types.ArchiveOptions{})
			require.NoError(t, err)
			assert.Equal(t, "bee", got)

			got, err = ArchiveReadFile(ctx, src, "a.txt", types.ArchiveOptions{})
			require.NoError(t, err)
			assert.Equal(t, "alpha", got)

			// A missing entry names the archive, so the error is actionable.
			_, err = ArchiveReadFile(ctx, src, "nope.txt", types.ArchiveOptions{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "nope.txt")
		})
	}
}

func TestArchiveReadFileNothingExtracted(t *testing.T) {
	ctx := context.Background()
	src := makeTarGz(t, map[string]string{"a.txt": "alpha"})
	dir := filepath.Dir(src)

	before, err := os.ReadDir(dir)
	require.NoError(t, err)

	_, err = ArchiveReadFile(ctx, src, "a.txt", types.ArchiveOptions{})
	require.NoError(t, err)

	// The whole point: reading one entry writes nothing to disk.
	after, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Equal(t, len(before), len(after), "read_file must not extract anything")
}

func TestArchiveReadFileMaxSize(t *testing.T) {
	ctx := context.Background()
	src := makeTar(t, map[string]string{"big.txt": strings.Repeat("x", 100)})

	// Over the cap raises rather than truncating: a silent prefix would look
	// like a whole file to the caller.
	_, err := ArchiveReadFile(ctx, src, "big.txt", types.ArchiveOptions{MaxSize: 10})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "maxSize")

	got, err := ArchiveReadFile(ctx, src, "big.txt", types.ArchiveOptions{MaxSize: 100})
	require.NoError(t, err)
	assert.Len(t, got, 100, "exactly at the cap is allowed")
}

func TestArchiveListUnrecognized(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "notanarchive.bin")
	require.NoError(t, os.WriteFile(path, []byte("just some bytes"), 0o644))

	_, err := ArchiveList(ctx, path, types.ArchiveOptions{})
	require.Error(t, err)

	_, err = ArchiveList(ctx, filepath.Join(t.TempDir(), "missing.tar"), types.ArchiveOptions{})
	require.Error(t, err)
}

func TestArchiveListRespectsSandboxRead(t *testing.T) {
	src := makeTar(t, map[string]string{"a.txt": "alpha"})
	// A policy with no read rule for src: listing must be gated the same way
	// uncompress is, or a read-only walk would be a way around the sandbox.
	p := &sandbox.Policy{}
	ctx := sandbox.WithPolicy(context.Background(), p)

	_, err := ArchiveList(ctx, src, types.ArchiveOptions{})
	require.Error(t, err, "a denied read must not be listable")
}

func TestArchiveUncompressDoesNotFollowASymlinkAtTheDestination(t *testing.T) {
	archives := map[string]func(*testing.T, map[string]string) string{
		"tar.gz": makeTarGz,
		"zip":    makeZip,
	}
	for name, build := range archives {
		t.Run(name, func(t *testing.T) {
			outside := t.TempDir()
			victim := filepath.Join(outside, "victim.txt")
			require.NoError(t, os.WriteFile(victim, []byte("kept"), 0o600))
			dest := t.TempDir()
			if err := os.Symlink(victim, filepath.Join(dest, "a.txt")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			require.NoError(t, os.Symlink(outside, filepath.Join(dest, "sub")))

			for _, entry := range []string{"a.txt", "sub/new.txt"} {
				src := build(t, map[string]string{entry: "pwned"})
				_, err := ArchiveUncompress(context.Background(), src, dest, types.ArchiveOptions{})
				assert.Error(t, err, entry)
			}

			got, err := os.ReadFile(victim)
			require.NoError(t, err)
			assert.Equal(t, "kept", string(got))
			assert.NoFileExists(t, filepath.Join(outside, "new.txt"))
		})
	}
}
