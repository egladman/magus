package file

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDigest(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.WriteFile(target, []byte("abc"), 0o644))
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(target, link))

	for _, path := range []string{target, link} {
		got, err := Digest(path)
		require.NoError(t, err)
		assert.Equal(t, "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", got)
	}

	_, err := Digest(filepath.Join(dir, "absent"))
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.IsType(t, &fs.PathError{}, err)

	_, err = Digest(dir)
	assert.ErrorContains(t, err, fmt.Sprintf("hash %s: ", dir))
}
