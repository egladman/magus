package std

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

func TestCreateReachesContentJudge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.txt")
	ctx := WithEditJudge(t.Context(), EditJudge{
		Covers: func(context.Context, string) bool { return true },
<<<<<<< 2b20c4a52
		Grade: func(_ context.Context, got string, before, after []byte) error {
			require.Equal(t, filesystem.ResolveRulePath(path), got)
			require.Empty(t, before)
			require.Equal(t, "draft", string(after))
=======
		Grade: func(ctx context.Context, got string, before, after []byte) error {
			require.Equal(t, path, got)
			require.Empty(t, before)
			require.Equal(t, "draft", string(after))
			require.False(t, GradingSplice(ctx))
>>>>>>> 6746601c0
			return errors.New("content refused")
		},
	})
	require.EqualError(t, FsWriteFile(ctx, path, "draft"), "content refused")
	require.NoFileExists(t, path)
}

func TestFsReadWriteLines(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")

	require.NoError(t, FsWriteLines(ctx, p, []string{"a", "b", "c"}))

	// Written with a trailing newline; read back without a spurious empty line.
	got, err := FsReadLines(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, got)

	// Round-trips a newline-terminated file unchanged.
	require.NoError(t, FsWriteLines(ctx, p, got))
	again, err := FsReadLines(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, got, again)

	// Empty list writes an empty file, which reads back as an empty list (not [""]).
	require.NoError(t, FsWriteLines(ctx, p, nil))
	empty, err := FsReadLines(ctx, p)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

// TestFsGlob covers the doublestar matcher and its project-relative reporting:
// with a context cwd, FsGlob resolves the pattern against it and reports each
// match relative to that base, so the returned paths read like the pattern.
func TestFsGlob(t *testing.T) {
	dir := t.TempDir()
	// Lay out a small tree: two top-level .txt files, one nested .txt, one .md.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "c.md"), []byte("c"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "d.txt"), []byte("d"), 0o644))

	// With a context cwd, matches come back relative to it (slash-separated by the
	// pattern), independent of the process working directory.
	ctx := WithCurrentWorkingDirectory(context.Background(), dir)

	tests := []struct {
		name    string
		pattern string
		want    []string
	}{
		{"single level", "*.txt", []string{"a.txt", "b.txt"}},
		{"distinct extension", "*.md", []string{"c.md"}},
		{"recursive doublestar", "**/*.txt", []string{"a.txt", "b.txt", filepath.Join("sub", "d.txt")}},
		{"no match", "*.go", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FsGlob(ctx, tc.pattern)
			require.NoError(t, err)
			var values []string // nil, not empty: a no-match case expects nil
			for _, p := range got {
				values = append(values, p.Value)
				// Every match names the directory its value is measured from. That is
				// the fact the old []string dropped, leaving each caller to supply it
				// from memory.
				assert.Equal(t, dir, p.Base, "a match is based at the context cwd")
			}
			sort.Strings(values)
			want := append([]string(nil), tc.want...)
			sort.Strings(want)
			assert.Equal(t, want, values)
		})
	}
}

// TestFsRemoveAll verifies recursive removal and the documented no-error-on-missing
// contract.
func TestFsRemoveAll(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(tree, "sub", "f.txt"), []byte("x"), 0o644))

	require.NoError(t, FsRemoveAll(ctx, tree))
	_, err := os.Stat(tree)
	assert.True(t, os.IsNotExist(err), "tree should be gone")

	// Removing a path that does not exist is not an error.
	require.NoError(t, FsRemoveAll(ctx, filepath.Join(dir, "never-existed")))
}

// TestFsListDir covers entry listing and the documented "empty (nil) if the path
// does not exist" behavior.
func TestFsListDir(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))

	names, err := FsListDir(ctx, dir)
	require.NoError(t, err)
	sort.Strings(names)
	assert.Equal(t, []string{"a.txt", "sub"}, names)

	// A missing directory lists as empty without error.
	missing, err := FsListDir(ctx, filepath.Join(dir, "nope"))
	require.NoError(t, err)
	assert.Empty(t, missing)
}

// TestFsAppendFile verifies append creates the file when absent and appends
// (rather than truncating) when it already exists.
func TestFsAppendFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "log.txt")

	// Append to a non-existent path creates it.
	require.NoError(t, FsAppendFile(ctx, p, "one\n"))
	// A second append adds to the existing content.
	require.NoError(t, FsAppendFile(ctx, p, "two\n"))

	got, err := os.ReadFile(p)
	require.NoError(t, err)
	assert.Equal(t, "one\ntwo\n", string(got))
}

// TestFsChmod verifies the permission bits are changed. POSIX-only: Windows does
// not honor Unix mode bits, so the assertion is skipped there.
func TestFsChmod(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("chmod permission bits are not meaningful on Windows")
	}
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))

	require.NoError(t, FsChmod(ctx, p, 0o600))
	info, err := os.Stat(p)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// A link is a way to reach its target, so fs\symlink refuses one pointing where the
// policy cannot read, including through a ".." that climbs out of a symlinked dir.
func TestFsSymlinkChecksItsTarget(t *testing.T) {
	ws := filesystem.ResolveRulePath(t.TempDir())
	outside := filesystem.ResolveRulePath(t.TempDir())
	require.NoError(t, os.Symlink(outside, filepath.Join(ws, "out")))
	ctx := sandbox.WithPolicy(context.Background(), &sandbox.Policy{
		FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: ws, Read: true, Write: true}}},
	})

	assert.ErrorIs(t, FsSymlink(ctx, filepath.Join(outside, "secret"), filepath.Join(ws, "a")), types.PathReadDenied)
	assert.ErrorIs(t, FsSymlink(ctx, "../secret", filepath.Join(ws, "out", "b")), types.PathWriteDenied,
		"the link itself lands outside")
	require.NoError(t, os.MkdirAll(filepath.Join(outside, "d"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(outside, "d"), filepath.Join(ws, "d")))
	assert.ErrorIs(t, FsSymlink(ctx, "d/../secret", filepath.Join(ws, "c")), types.PathReadDenied,
		"d/.. climbs out of where d leads, not back into ws")
	require.NoError(t, FsSymlink(ctx, "inside.txt", filepath.Join(ws, "e")))
}

// TestFsSymlinkReadlink round-trips FsSymlink and FsReadlink: the link stores the
// target verbatim, and FsReadlink returns it. Skips cleanly where the platform or
// privileges prevent symlink creation (e.g. Windows without the privilege).
func TestFsSymlinkReadlink(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	link := filepath.Join(dir, "link.txt")
	require.NoError(t, os.WriteFile(target, []byte("payload"), 0o644))

	if err := FsSymlink(ctx, target, link); err != nil {
		t.Skipf("symlink unsupported on this platform/privilege level: %v", err)
	}

	// FsReadlink returns the stored target unchanged.
	got, err := FsReadlink(ctx, link)
	require.NoError(t, err)
	assert.Equal(t, target, got)

	// The link resolves to the target's contents.
	data, err := os.ReadFile(link)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(data))

	// FsReadlink on a regular (non-symlink) file errors.
	_, err = FsReadlink(ctx, target)
	assert.Error(t, err, "readlink of a non-symlink should error")
}

// TestRecordModeSkipsFilesystemWrites is the safety gate for deep dry-run: under a
// recording context, effectful filesystem ops must record-and-skip (return nil
// without touching disk), while a normal context still performs the write.
func TestRecordModeSkipsFilesystemWrites(t *testing.T) {
	dir := t.TempDir()
	rec := types.WithTrace(context.Background())
	plain := context.Background()

	t.Run("write_file", func(t *testing.T) {
		p := filepath.Join(dir, "w.txt")
		require.NoError(t, FsWriteFile(rec, p, "data"))
		_, err := os.Stat(p)
		assert.True(t, os.IsNotExist(err), "record mode must not write the file")

		require.NoError(t, FsWriteFile(plain, p, "data"))
		_, err = os.Stat(p)
		require.NoError(t, err, "normal mode must write the file")
	})

	t.Run("mkdir_all", func(t *testing.T) {
		p := filepath.Join(dir, "sub", "deep")
		require.NoError(t, FsMkdirAll(rec, p, 0o755))
		_, err := os.Stat(p)
		assert.True(t, os.IsNotExist(err), "record mode must not create the directory")
	})

	t.Run("remove_all", func(t *testing.T) {
		p := filepath.Join(dir, "keep.txt")
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
		require.NoError(t, FsRemoveAll(rec, p))
		_, err := os.Stat(p)
		require.NoError(t, err, "record mode must not delete the file")
	})

	t.Run("temp_dir_returns_stub_without_creating", func(t *testing.T) {
		got, err := FsTempDir(rec, "pre-")
		require.NoError(t, err)
		assert.NotEmpty(t, got, "record mode temp dir must return a non-empty path")
		_, statErr := os.Stat(got)
		assert.True(t, os.IsNotExist(statErr), "record mode must not create the temp dir")
	})
}

func TestFsRemove(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	f := filepath.Join(dir, "f.txt")
	require.NoError(t, os.WriteFile(f, []byte("x"), 0o644))
	require.NoError(t, FsRemove(ctx, f))
	_, err := os.Stat(f)
	assert.True(t, os.IsNotExist(err))

	// Missing is not an error, matching remove_all.
	require.NoError(t, FsRemove(ctx, filepath.Join(dir, "gone.txt")))

	// An empty directory goes; a populated one does not. That refusal is the
	// whole reason remove exists beside remove_all.
	empty := filepath.Join(dir, "empty")
	require.NoError(t, os.Mkdir(empty, 0o755))
	require.NoError(t, FsRemove(ctx, empty))

	full := filepath.Join(dir, "full")
	require.NoError(t, os.Mkdir(full, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(full, "child"), []byte("x"), 0o644))
	require.Error(t, FsRemove(ctx, full), "a non-empty directory must not be removed")
	_, err = os.Stat(filepath.Join(full, "child"))
	require.NoError(t, err, "the child must survive the refused remove")
}

func TestFsRename(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	src := filepath.Join(dir, "src.txt")
	require.NoError(t, os.WriteFile(src, []byte("payload"), 0o644))

	// The destination's parent does not exist yet: rename creates it rather than
	// making every caller pair this with mkdirall.
	dst := filepath.Join(dir, "nested", "dst.txt")
	require.NoError(t, FsRename(ctx, src, dst))

	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(got))
	_, err = os.Stat(src)
	assert.True(t, os.IsNotExist(err), "the source must be gone")

	require.Error(t, FsRename(ctx, filepath.Join(dir, "missing.txt"), dst))
}

func TestFsSize(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	p := filepath.Join(dir, "f.bin")
	require.NoError(t, os.WriteFile(p, []byte("12345"), 0o644))

	n, err := FsSize(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, 5, n)

	empty := filepath.Join(dir, "empty.bin")
	require.NoError(t, os.WriteFile(empty, nil, 0o644))
	n, err = FsSize(ctx, empty)
	require.NoError(t, err)
	assert.Equal(t, 0, n)

	_, err = FsSize(ctx, filepath.Join(dir, "gone"))
	require.Error(t, err, "a missing path raises rather than reporting 0")
}

func TestFsTempFile(t *testing.T) {
	ctx := context.Background()

	p, err := FsTempFile(ctx, "magus-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(p) })

	// It exists and is empty: the caller writes it, unlike temp_dir which hands
	// back a directory to fill.
	info, err := os.Stat(p)
	require.NoError(t, err)
	assert.Equal(t, int64(0), info.Size())
	assert.Contains(t, filepath.Base(p), "magus-test-")

	// Two calls never collide.
	q, err := FsTempFile(ctx, "magus-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(q) })
	assert.NotEqual(t, p, q)
}

// Under a policy the temp file and dir land in its private temp dir: the shared one is
// granted to none of the run's children, which could not touch what was made there.
func TestFsTempUnderAPolicyUsesItsPrivateTempDir(t *testing.T) {
	private := t.TempDir()
	ctx := sandbox.WithPolicy(context.Background(), &sandbox.Policy{TempDir: private})

	f, err := FsTempFile(ctx, "magus-test-")
	require.NoError(t, err)
	assert.Equal(t, private, filepath.Dir(f))
	d, err := FsTempDir(ctx, "magus-test-")
	require.NoError(t, err)
	assert.Equal(t, private, filepath.Dir(d))
}

func TestFsScratchCheckoutDir(t *testing.T) {
	cache := filesystem.ResolveRulePath(t.TempDir())
	t.Setenv("XDG_CACHE_HOME", cache)
	parent := filepath.Join(cache, "magus", "checkouts", "merge-job-branches")

	dir, err := FsScratchCheckoutDir(context.Background(), "merge-job-branches")
	require.NoError(t, err)
	assert.Equal(t, parent, filepath.Dir(dir))

	denied := sandbox.WithPolicy(context.Background(), &sandbox.Policy{
		FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: filesystem.ResolveRulePath(t.TempDir()), Read: true, Write: true}}},
	})
	_, err = FsScratchCheckoutDir(denied, "graph-diff")
	require.ErrorIs(t, err, types.PathWriteDenied)
	assert.NoDirExists(t, filepath.Join(cache, "magus", "checkouts", "graph-diff"), "a denied call creates nothing")

	_, err = FsScratchCheckoutDir(context.Background(), "a/b")
	require.Error(t, err, "a purpose of two path elements is refused")
}

func TestFsWriteFileAtomic(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "out.txt")

	require.NoError(t, FsWriteFileAtomic(ctx, p, "first"))
	got, err := os.ReadFile(p)
	require.NoError(t, err)
	assert.Equal(t, "first", string(got))

	// Overwrites in place.
	require.NoError(t, FsWriteFileAtomic(ctx, p, "second"))
	got, err = os.ReadFile(p)
	require.NoError(t, err)
	assert.Equal(t, "second", string(got))

	// Permissions match write_file's 0644, not CreateTemp's 0600.
	if runtime.GOOS != "windows" {
		info, err := os.Stat(p)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	}

	// No temporary file is left behind to glob into a later target's sources.
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"out.txt"}, names)

	// A missing parent directory is created rather than raising.
	nested := filepath.Join(dir, "a", "b", "deep.txt")
	require.NoError(t, FsWriteFileAtomic(ctx, nested, "deep"))
	got, err = os.ReadFile(nested)
	require.NoError(t, err)
	assert.Equal(t, "deep", string(got))
}

func TestRecordModeSkipsNewFilesystemWrites(t *testing.T) {
	dir := t.TempDir()
	rec := types.WithTrace(context.Background())

	t.Run("write_file_atomic", func(t *testing.T) {
		p := filepath.Join(dir, "atomic.txt")
		require.NoError(t, FsWriteFileAtomic(rec, p, "data"))
		_, err := os.Stat(p)
		assert.True(t, os.IsNotExist(err), "record mode must not write the file")
	})

	t.Run("rename", func(t *testing.T) {
		src := filepath.Join(dir, "src.txt")
		require.NoError(t, os.WriteFile(src, []byte("x"), 0o644))
		require.NoError(t, FsRename(rec, src, filepath.Join(dir, "moved.txt")))
		_, err := os.Stat(src)
		require.NoError(t, err, "record mode must leave the source in place")
	})

	t.Run("remove", func(t *testing.T) {
		p := filepath.Join(dir, "keep.txt")
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
		require.NoError(t, FsRemove(rec, p))
		_, err := os.Stat(p)
		require.NoError(t, err, "record mode must not delete the file")
	})
}

// The bootstrap trap this guards: `magus run go-build .` is driven by the magus on
// PATH, so an installed binary older than the checkout regenerates with its own
// renderer. Measured 2026-09-01: a PATH magus at schema v9 rewrote a committed v10
// MAGUS.md down to v9 during a go-build.
func TestFsWriteFileRefusesASchemaDowngrade(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "MAGUS.md")

	newer := "This workspace has a knowledge graph (magus.knowledge/v1alpha2).\n"
	require.NoError(t, os.WriteFile(p, []byte(newer), 0o644))

	err := FsWriteFile(ctx, p, "rendered by an older build")
	require.Error(t, err, "a write over newer-stamped output must be refused")
	assert.Contains(t, err.Error(), "would downgrade committed output")

	got, err := os.ReadFile(p)
	require.NoError(t, err)
	assert.Equal(t, newer, string(got), "the refused write must leave the file untouched")

	assert.Error(t, FsWriteFileAtomic(ctx, p, "rendered by an older build"),
		"the atomic spelling shares the precondition")
}

// gitRepositoryWithIgnoredExport returns a git repo whose .gitignore covers gen/*.json, holding a
// newer-stamped ignored export and a newer-stamped tracked document.
func gitRepositoryWithIgnoredExport(t *testing.T) (ignored, tracked string) {
	t.Helper()
	dir := t.TempDir()
	out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput()
	require.NoError(t, err, string(out))

	newer := "{\"api_version\": \"magus.knowledge/v1alpha2\"}\n"
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "gen"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/gen/*.json\n"), 0o644))
	ignored = filepath.Join(dir, "gen", "knowledge-graph.json")
	require.NoError(t, os.WriteFile(ignored, []byte(newer), 0o644))
	tracked = filepath.Join(dir, "MAGUS.md")
	require.NoError(t, os.WriteFile(tracked, []byte(newer), 0o644))
	out, err = exec.Command("git", "-C", dir, "add", ".gitignore", "MAGUS.md").CombinedOutput()
	require.NoError(t, err, string(out))
	return ignored, tracked
}

// An ignored export is never committed, so a checkout switched from a newer-schema branch
// must be able to regenerate it instead of stranding graph-generate.
func TestFsWriteFileOverwritesAnIgnoredNewerStamp(t *testing.T) {
	ctx := context.Background()
	ignored, _ := gitRepositoryWithIgnoredExport(t)

	require.NoError(t, FsWriteFile(ctx, ignored, "regenerated"))
	got, err := os.ReadFile(ignored)
	require.NoError(t, err)
	assert.Equal(t, "regenerated", string(got))

	newer := "{\"api_version\": \"magus.knowledge/v1alpha2\"}\n"
	require.NoError(t, os.WriteFile(ignored, []byte(newer), 0o644))
	require.NoError(t, FsWriteFileAtomic(ctx, ignored, "regenerated atomically"),
		"the atomic spelling shares the exemption")
}

func TestFsWriteFileStillRefusesATrackedNewerStamp(t *testing.T) {
	_, tracked := gitRepositoryWithIgnoredExport(t)

	err := FsWriteFile(context.Background(), tracked, "rendered by an older build")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "would downgrade committed output")
}

func TestFsWriteFileRefusesWhenTheVCSCannotAnswer(t *testing.T) {
	ignored, _ := gitRepositoryWithIgnoredExport(t)
	t.Setenv("MAGUS_VCS_NAME", "no-such-vcs")

	err := FsWriteFile(context.Background(), ignored, "rendered by an older build")
	require.Error(t, err, "a failed VCS query must keep the refusal")
	assert.Contains(t, err.Error(), "would downgrade committed output")
}

func TestFsWriteFileAllowsEqualOrOlderStamps(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	cases := map[string]string{
		"equal":     fmt.Sprintf("knowledge graph (%s)\n", types.KnowledgeAPIVersion),
		"older":     "knowledge graph (magus.knowledge/v0alpha1)\n",
		"export":    fmt.Sprintf("{\"api_version\": %q}\n", types.KnowledgeAPIVersion),
		"unstamped": "ordinary prose with no version in it\n",
	}
	for name, existing := range cases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(dir, name+".txt")
			require.NoError(t, os.WriteFile(p, []byte(existing), 0o644))
			require.NoError(t, FsWriteFile(ctx, p, "fresh"))
			got, err := os.ReadFile(p)
			require.NoError(t, err)
			assert.Equal(t, "fresh", string(got))
		})
	}

	absent := filepath.Join(dir, "new.txt")
	require.NoError(t, FsWriteFile(ctx, absent, "fresh"), "a file that does not exist yet carries no stamp")
}

// visits is what FsWalk passed its callback: every path, and the ones that were dirs.
type visits struct {
	seen []string
	dirs []string
}

// walkCallback is the callback FsWalk takes.
type walkCallback = func(ctx context.Context, path string, isDir bool) (types.WalkStep, error)

// recordVisits is a callback that records each (path, isDir) FsWalk visits and
// answers step for every entry.
func recordVisits(step types.WalkStep) (walkCallback, *visits) {
	v := &visits{}
	cb := func(_ context.Context, path string, isDir bool) (types.WalkStep, error) {
		v.seen = append(v.seen, path)
		if isDir {
			v.dirs = append(v.dirs, path)
		}
		return step, nil
	}
	return cb, v
}

func TestFsDirnameBasenameJoin(t *testing.T) {
	ctx := context.Background()

	dir, err := FsDirname(ctx, filepath.FromSlash("a/b/c.txt"))
	require.NoError(t, err)
	assert.Equal(t, filepath.FromSlash("a/b"), dir)

	base, err := FsBasename(ctx, filepath.FromSlash("a/b/c.txt"))
	require.NoError(t, err)
	assert.Equal(t, "c.txt", base)

	// Join cleans as it goes, which is what makes it safe to build a path from
	// pieces a magusfile computed.
	joined, err := FsJoin(ctx, "a", "b", "..", "c")
	require.NoError(t, err)
	assert.Equal(t, filepath.FromSlash("a/c"), joined)

	empty, err := FsJoin(ctx)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

func TestFsReadFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f.txt"), []byte("payload"), 0o644))

	got, err := FsReadFile(context.Background(), filepath.Join(dir, "f.txt"))
	require.NoError(t, err)
	assert.Equal(t, "payload", got)

	// A relative path resolves against the context cwd, not the process cwd.
	got, err = FsReadFile(WithCurrentWorkingDirectory(context.Background(), dir), "f.txt")
	require.NoError(t, err)
	assert.Equal(t, "payload", got)

	_, err = FsReadFile(context.Background(), filepath.Join(dir, "absent.txt"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fs.read_file")
}

// TestFsWalk covers the walk's reporting contract: the callback sees
// project-relative paths measured from the context cwd, matching the root it
// passed in, and directories are flagged as such.
func TestFsWalk(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("b"), 0o644))

	ctx := WithCurrentWorkingDirectory(context.Background(), dir)

	cb, v := recordVisits(types.WalkNext)
	require.NoError(t, FsWalk(ctx, ".", cb))

	sort.Strings(v.seen)
	assert.Equal(t, []string{".", "a.txt", "sub", filepath.Join("sub", "b.txt")}, v.seen)
	sort.Strings(v.dirs)
	assert.Equal(t, []string{".", "sub"}, v.dirs)
}

// walkTree makes a.txt, sub/b.txt and sub/deep/c.txt under a temp dir.
func walkTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("b"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "deep", "c.txt"), []byte("c"), 0o644))
	return dir
}

// TestFsWalkSkipAllEndsTheWalk: skipAll ends the whole walk, not just the
// current directory.
func TestFsWalkSkipAllEndsTheWalk(t *testing.T) {
	cb, v := recordVisits(types.WalkSkipAll)
	require.NoError(t, FsWalk(WithCurrentWorkingDirectory(context.Background(), walkTree(t)), ".", cb))
	assert.Len(t, v.seen, 1, "the first skipAll ends the walk")
}

// TestFsWalkSkipDirPrunesOneDirectory: skipDir on sub leaves out everything
// under it and keeps walking its siblings.
func TestFsWalkSkipDirPrunesOneDirectory(t *testing.T) {
	var seen []string
	cb := func(_ context.Context, path string, _ bool) (types.WalkStep, error) {
		seen = append(seen, path)
		if path == "sub" {
			return types.WalkSkipDir, nil
		}
		return types.WalkNext, nil
	}
	require.NoError(t, FsWalk(WithCurrentWorkingDirectory(context.Background(), walkTree(t)), ".", cb))
	assert.Equal(t, []string{".", "a.txt", "sub"}, seen)
}

// TestFsWalkRefusesAZeroStep: a step that is no case is an error that names
// the steps.
func TestFsWalkRefusesAZeroStep(t *testing.T) {
	cb, _ := recordVisits("")
	err := FsWalk(WithCurrentWorkingDirectory(context.Background(), walkTree(t)), ".", cb)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "want WalkStep.next, WalkStep.skipDir or WalkStep.skipAll")
}

func TestFsWalkPropagatesACallbackFailure(t *testing.T) {
	boom := errors.New("callback failed")
	calls := 0
	cb := func(context.Context, string, bool) (types.WalkStep, error) {
		calls++
		return "", boom
	}
	err := FsWalk(context.Background(), t.TempDir(), cb)
	require.ErrorIs(t, err, boom)
	assert.Equal(t, 1, calls)
}

// agedFile writes size bytes to dir/name, last modified days before now.
func agedFile(t *testing.T, dir, name string, size int, now time.Time, days float64) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, make([]byte, size), 0o644))
	at := now.Add(-time.Duration(days * float64(24*time.Hour)))
	require.NoError(t, os.Chtimes(p, at, at))
	return p
}

// TrimOldestSuite pins the fence and the budget of a cache trim.
type TrimOldestSuite struct {
	suite.Suite
	dir string
	now time.Time
}

func TestTrimOldestSuite(t *testing.T) {
	suite.Run(t, new(TrimOldestSuite))
}

func (s *TrimOldestSuite) SetupTest() {
	s.dir, s.now = s.T().TempDir(), time.Now()
}

func (s *TrimOldestSuite) aged(name string, size int, hours float64) string {
	return agedFile(s.T(), s.dir, name, size, s.now, hours/24)
}

func (s *TrimOldestSuite) TestRemovesWholeHoursOldestFirstUntilItFits() {
	fresh := s.aged("00/fresh", 100, 0.5)
	two := s.aged("01/two", 100, 26)
	five := s.aged("02/five", 100, 120)
	nine := s.aged("ab/nine", 100, 216)

	got, err := TrimOldest(s.T().Context(), s.dir, 250, 24*time.Hour, 0, s.now)
	s.Require().NoError(err)
	s.InDelta(float64(s.now.Add(-120*time.Hour).UnixMilli()), got.CutoffMs, 1)
	got.CutoffMs = 0
	s.Equal(types.TrimReport{Dir: s.dir, BeforeBytes: 400, AfterBytes: 200, RemovedFiles: 2, RemovedBytes: 200}, got)
	s.FileExists(fresh)
	s.FileExists(two)
	s.NoFileExists(five)
	s.NoFileExists(nine)
	s.DirExists(filepath.Join(s.dir, "ab"), "directories stay")
}

func (s *TrimOldestSuite) TestWithinBudgetRemovesNothing() {
	old := s.aged("old", 100, 720)
	got, err := TrimOldest(s.T().Context(), s.dir, 100, 24*time.Hour, 0, s.now)
	s.Require().NoError(err)
	s.Equal(types.TrimReport{Dir: s.dir, BeforeBytes: 100, AfterBytes: 100}, got)
	s.FileExists(old)
}

func (s *TrimOldestSuite) TestSixHourFenceTakesWhatADayFenceKeeps() {
	inside := s.aged("inside", 500, 5.5)
	outside := s.aged("outside", 100, 7)

	got, err := TrimOldest(s.T().Context(), s.dir, 0, 6*time.Hour, 0, s.now)
	s.Require().NoError(err)
	s.FileExists(inside, "a file used within the fence survives a zero budget")
	s.NoFileExists(outside)
	s.Equal(int64(500), got.AfterBytes)
	s.Contains(got.Stopped, "within 6h hold 500 bytes")
}

func (s *TrimOldestSuite) TestDayFenceKeepsWhatASixHourFenceTakes() {
	young := s.aged("young", 100, 7)
	got, err := TrimOldest(s.T().Context(), s.dir, 0, 24*time.Hour, 0, s.now)
	s.Require().NoError(err)
	s.FileExists(young)
	s.Contains(got.Stopped, "within 24h hold 100 bytes")
}

func (s *TrimOldestSuite) TestRefusesAFenceBelowAnHour() {
	s.aged("old", 100, 72)
	_, err := TrimOldest(s.T().Context(), s.dir, 0, 30*time.Minute, 0, s.now)
	s.ErrorContains(err, "whole number of hours, at least one")
}

func (s *TrimOldestSuite) TestRefusesAFenceOfPartHours() {
	_, err := TrimOldest(s.T().Context(), s.dir, 0, 90*time.Minute, 0, s.now)
	s.ErrorContains(err, "whole number of hours")
}

func (s *TrimOldestSuite) TestStopsAtItsTimeout() {
	s.aged("old", 100, 72)
	ctx, cancel := context.WithDeadline(s.T().Context(), s.now.Add(-time.Second))
	defer cancel()
	got, err := TrimOldest(ctx, s.dir, 0, 24*time.Hour, 0, s.now)
	s.Require().NoError(err, "a timeout is a reason to stop, not a failure")
	s.Equal("stopped at its timeout", got.Stopped)
}

func (s *TrimOldestSuite) TestAMissingDirReportsZero() {
	dir := filepath.Join(s.dir, "absent")
	got, err := TrimOldest(s.T().Context(), dir, 0, 24*time.Hour, 0, time.Now())
	s.Require().NoError(err)
	s.Equal(types.TrimReport{Dir: dir}, got)
}

func TestFsDiskUsageReadsTheFilesystem(t *testing.T) {
	got, err := FsDiskUsage(t.Context(), ".")
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(got.Path), "a relative path is named absolute: %s", got.Path)
	assert.Positive(t, got.TotalBytes)
	assert.LessOrEqual(t, got.FreeBytes, got.TotalBytes)
	_, err = FsDiskUsage(t.Context(), filepath.Join(t.TempDir(), "absent"))
	assert.Error(t, err)
}

func TestFsStateDirIsOnePrivateDirectoryUnderXDGState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir, err := FsStateDir(t.Context(), "disk")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(os.Getenv("XDG_STATE_HOME"), "magus", "disk"), dir)
	assert.DirExists(t, dir)
	for _, bad := range []string{"", ".", "..", "a/b"} {
		_, err := FsStateDir(t.Context(), bad)
		assert.Error(t, err, bad)
	}
}

func TestFsWalkOnAMissingRoot(t *testing.T) {
	cb, v := recordVisits(types.WalkNext)
	err := FsWalk(context.Background(), filepath.Join(t.TempDir(), "absent"), cb)
	assert.Error(t, err, "walking a root that does not exist raises rather than visiting nothing")
	assert.Empty(t, v.seen, "the callback is not called")
}

<<<<<<< 2b20c4a52
// workspaceJudge refuses every graded change under ws. The writers hand it the path
// already resolved.
func workspaceJudge(ws string) context.Context {
	return WithEditJudge(context.Background(), EditJudge{
		Covers: func(_ context.Context, path string) bool {
			return filesystem.Under(path, filesystem.ResolveRulePath(ws))
=======
// workspaceJudge refuses every graded change under ws, as agent-authoring refuses
// standalone Buzz's workspace writes.
func workspaceJudge(ws string) context.Context {
	return WithEditJudge(context.Background(), EditJudge{
		Covers: func(ctx context.Context, path string) bool {
			return filesystem.Under(GradedPath(ctx, path), filesystem.ResolveRulePath(ws))
>>>>>>> 6746601c0
		},
		Grade: func(_ context.Context, path string, _, _ []byte) error {
			return fmt.Errorf("refused %s", filepath.Base(path))
		},
	})
}

// A writer whose bytes never pass through checkEdit is still graded.
func TestStreamedAndModeWritesReachTheEditJudge(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	src := filepath.Join(outside, "src")
	require.NoError(t, os.MkdirAll(src, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "evil.go"), []byte("package evil\n"), 0o644))
	archive := filepath.Join(outside, "p.tar.gz")
	_, err := ArchiveCompress(context.Background(), src, archive, types.ArchiveOptions{})
	require.NoError(t, err)
	ctx := workspaceJudge(ws)

	_, err = ArchiveUncompress(ctx, archive, filepath.Join(ws, "pkg"), types.ArchiveOptions{})
	require.ErrorContains(t, err, "refused pkg")
	require.NoDirExists(t, filepath.Join(ws, "pkg"))
	_, err = ArchiveUncompress(ctx, archive, filepath.Join(outside, "pkg"), types.ArchiveOptions{})
	require.NoError(t, err, "a destination outside the workspace is not graded")

	file := filepath.Join(ws, "magusfile.buzz")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	require.ErrorContains(t, FsChmod(ctx, file, 0), "refused magusfile.buzz")
	info, err := os.Stat(file)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644), info.Mode().Perm())
	require.ErrorContains(t, FsMkdirAll(ctx, filepath.Join(ws, "gen"), 0o755), "refused gen")
	require.NoDirExists(t, filepath.Join(ws, "gen"))
}

// A rename or removal changes the workspace's own entry, wherever a link there points.
func TestNamespaceEditGradesTheLinkNotItsTarget(t *testing.T) {
	ws, outside := t.TempDir(), t.TempDir()
	link := filepath.Join(ws, "note.go")
	require.NoError(t, os.Symlink(filepath.Join(outside, "missing.go"), link))
	src := filepath.Join(outside, "src.go")
	require.NoError(t, os.WriteFile(src, []byte("package evil\n"), 0o644))
	ctx := workspaceJudge(ws)

	require.ErrorContains(t, FsRename(ctx, src, link), "refused note.go")
	require.ErrorContains(t, FsRemove(ctx, link), "refused note.go")
	_, err := os.Lstat(link)
	require.NoError(t, err, "the link is still there")
	require.FileExists(t, src)
}
