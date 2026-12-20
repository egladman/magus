package selfupdate

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/egladman/magus/libs/testkit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlaceIntoGivesTheTargetANewInode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "magus")
	const running = "#!/bin/sh\necho ready\nread line\necho finished\n"
	require.NoError(t, os.WriteFile(target, []byte(running), 0o755))
	cmd := exec.CommandContext(t.Context(), target)
	in, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	scanner := bufio.NewScanner(out)
	require.True(t, scanner.Scan())
	require.Equal(t, "ready", scanner.Text())
	before, err := os.Stat(target)
	require.NoError(t, err)

	ctx := t.Context()
	install := func(body string, probe func(string) error) error {
		return placeInto(ctx, strings.NewReader(body), target, nil, probe)
	}
	err = install("bad", func(string) error { return os.ErrInvalid })
	require.ErrorIs(t, err, os.ErrInvalid)
	unchanged, err := os.Stat(target)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, unchanged))

	err = install("stale", func(string) error {
		return install("new body", func(path string) error {
			got, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, "new body", string(got))
			return nil
		})
	})
	require.ErrorContains(t, err, "changed during verification")
	retained, err := os.Stat(filepath.Join(dir, ".magus-upgrade", "magus"))
	require.NoError(t, err)
	require.True(t, os.SameFile(before, retained))
	require.NoError(t, in.Close())
	require.True(t, scanner.Scan())
	require.Equal(t, "finished", scanner.Text())
	require.False(t, scanner.Scan())
	require.NoError(t, scanner.Err())
	require.NoError(t, cmd.Wait())

	body, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "new body", string(body))
	after, err := os.Stat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), after.Mode().Perm())
	assert.NotEqual(t, inode(before), inode(after), "a replaced binary must be a new file, or macOS kills it")
}

func inode(fi os.FileInfo) uint64 {
	return fi.Sys().(*syscall.Stat_t).Ino
}

// shorthandFileName is what InstallShorthand writes on this platform.
func shorthandFileName() string {
	if runtime.GOOS == "windows" {
		return ShorthandName + ".exe"
	}
	return ShorthandName
}

func TestInstallShorthand(t *testing.T) {
	dir := t.TempDir()
	got, err := InstallShorthand(dir, false)
	require.NoError(t, err)
	assert.True(t, got.Created)

	target, err := RunningBinary()
	require.NoError(t, err)
	resolved, err := filepath.EvalSymlinks(filepath.Join(dir, shorthandFileName()))
	require.NoError(t, err)
	assert.Equal(t, target, resolved)
}

func TestInstallShorthandIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	_, err := InstallShorthand(dir, false)
	require.NoError(t, err)
	again, err := InstallShorthand(dir, false)
	require.NoError(t, err)
	assert.False(t, again.Created)
}

func TestInstallShorthandRefusesToClobberWithoutForce(t *testing.T) {
	w := testkit.NewWorkspace(t)
	dir := w.Root()
	occupied := w.WriteExecutable(shorthandFileName(), "not magus")

	_, err := InstallShorthand(dir, false)
	assert.ErrorContains(t, err, "already exists")
	content, err := os.ReadFile(occupied)
	require.NoError(t, err)
	assert.Equal(t, "not magus", string(content))

	_, err = InstallShorthand(dir, true)
	require.NoError(t, err)
	target, err := RunningBinary()
	require.NoError(t, err)
	resolved, err := filepath.EvalSymlinks(occupied)
	require.NoError(t, err)
	assert.Equal(t, target, resolved)
}
