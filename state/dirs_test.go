package state

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDirSharesOneStoreAcrossIdentitiesAndAdoptsTheLegacyKey(t *testing.T) {
	base := t.TempDir()
	const id, legacyID = "github.com/egladman/magus", "/work/magus"

	legacy := LegacyDir(base, "sessions", legacyID)
	require.NoError(t, os.MkdirAll(legacy, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "kept.jsonl"), []byte("{}\n"), 0o644))

	dir, err := Dir(base, "sessions", id, legacyID)
	require.NoError(t, err)
	again, err := Dir(base, "sessions", id, "/work/magus-clone")
	require.NoError(t, err)

	assert.Equal(t, dir, again, "two checkouts with one identity, one store")
	assert.FileExists(t, filepath.Join(dir, "kept.jsonl"), "the legacy store came with it")
	assert.NoDirExists(t, legacy)
	assert.Contains(t, dir, filepath.Join(base, "magus", "sessions"))
}

func TestDirWorkspaceLayoutGroupsSameNamedRepositories(t *testing.T) {
	base := t.TempDir()
	store := func(id string) string {
		t.Helper()
		dir, err := Dir(base, "workspaces", id, "/checkout/"+filepath.Base(id))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(base, "magus", "workspaces", "my-api"), filepath.Dir(dir))
		assert.Regexp(t, "^[0-9a-f]{12}$", filepath.Base(dir))
		return dir
	}
	a := store("github.com/one/my-api")
	assert.Equal(t, a, store("github.com/one/my-api"))
	assert.NotEqual(t, a, store("github.com/two/my-api"))
}

// Two kinds of state never share a directory, or one store's listing reads the other's
// records.
func TestDirSeparatesKinds(t *testing.T) {
	base := t.TempDir()

	sessions, err := Dir(base, "sessions", "github.com/egladman/magus", "/work/magus")
	require.NoError(t, err)
	memory, err := Dir(base, "memory", "github.com/egladman/magus", "/work/magus")
	require.NoError(t, err)

	assert.NotEqual(t, sessions, memory)
}

func TestDirNameIsDeterministicAndScopedToOneSegment(t *testing.T) {
	name := dirName("github.com/egladman/magus")

	assert.Equal(t, name, dirName("github.com/egladman/magus"))
	assert.NotEqual(t, name, dirName("github.com/someone/magus"), "the digest separates same-named repos")
	assert.NotContains(t, name, string(os.PathSeparator), "a name is one directory, never a path")
	assert.True(t, filepath.IsLocal(name), "a name can never escape the store directory")
}

// filepath.Base answers "/" and "." for these, and neither may be joined onto the store
// directory. The digest still separates them.
func TestDirNameSurvivesAnUnnameableIdentity(t *testing.T) {
	for _, id := range []string{"/", "", "."} {
		name := dirName(id)
		assert.True(t, filepath.IsLocal(name), "identity %q produced %q", id, name)
	}
	assert.NotEqual(t, dirName("/"), dirName(""))
}

func TestAdoptCarriesALegacyStoreForward(t *testing.T) {
	base := t.TempDir()
	legacy, dir := filepath.Join(base, "old"), filepath.Join(base, "new")
	require.NoError(t, os.MkdirAll(legacy, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "record.md"), []byte("kept"), 0o644))

	require.NoError(t, Adopt(legacy, dir))

	body, err := os.ReadFile(filepath.Join(dir, "record.md"))
	require.NoError(t, err)
	assert.Equal(t, "kept", string(body))
	assert.NoDirExists(t, legacy)
}

func TestAdoptLeavesAnExistingStoreAlone(t *testing.T) {
	base := t.TempDir()
	legacy, dir := filepath.Join(base, "old"), filepath.Join(base, "new")
	require.NoError(t, os.MkdirAll(legacy, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "record.md"), []byte("legacy"), 0o644))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "record.md"), []byte("current"), 0o644))

	require.NoError(t, Adopt(legacy, dir))

	body, err := os.ReadFile(filepath.Join(dir, "record.md"))
	require.NoError(t, err)
	assert.Equal(t, "current", string(body), "the newer store wins")
	assert.DirExists(t, legacy, "and the older one is left for a human to reconcile")
}

func TestAdoptIsANoOpWithNothingToMove(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "new")

	require.NoError(t, Adopt(filepath.Join(base, "absent"), dir))
	require.NoError(t, Adopt(dir, dir))
	assert.NoDirExists(t, dir, "adoption never creates a store; the store's own writer does")
}
