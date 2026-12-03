package cache

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runForProject runs c against a freshly created project at root/<projectPath>/
// whose single output file contains outContent. Two projects sharing
// outContent will land their outputs at the same CAS blob (content-addressed),
// which is the setup the shared-blob eviction tests rely on.
func runForProject(t *testing.T, c *Cache, root, projectPath, outContent string) {
	t.Helper()
	abs := filepath.Join(root, projectPath)
	require.NoError(t, os.MkdirAll(abs, 0o755), "mkdir %s", abs)
	src := filepath.Join(abs, "main.go")
	require.NoError(t, os.WriteFile(src, []byte("package "+filepath.Base(projectPath)), 0o644), "write source")
	out := filepath.Join(abs, "out.txt")
	step := Step{
		ProjectPath:   projectPath,
		Sources:       types.MustParseGlobs(filepath.Join(projectPath, "*.go")),
		Outputs:       types.MustParseGlobs(filepath.Join(projectPath, "out.txt")),
		WorkspaceRoot: root,
	}
	_, err := c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		return os.WriteFile(out, []byte(outContent), 0o644)
	})
	require.NoError(t, err, "Run %s", projectPath)
}

func listManifests(t *testing.T, cdir string) []Manifest {
	t.Helper()
	var ms []Manifest
	md := filepath.Join(cdir, "manifests")
	_ = filepath.WalkDir(md, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		data, rerr := os.ReadFile(p)
		require.NoError(t, rerr, "read %s", p)
		var m Manifest
		require.NoError(t, json.Unmarshal(data, &m), "unmarshal %s", p)
		ms = append(ms, m)
		return nil
	})
	return ms
}

func countBlobs(t *testing.T, cdir string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(filepath.Join(cdir, "cas"), func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		return nil
	})
	return n
}

// ageBlobs backdates every blob under cdir past blobGrace, as if no process had written
// or claimed one since.
func ageBlobs(t *testing.T, cdir string) {
	t.Helper()
	old := time.Now().Add(-2 * blobGrace)
	require.NoError(t, filepath.WalkDir(filepath.Join(cdir, "cas"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return os.Chtimes(p, old, old)
	}))
}

// assertReferencedBlobsExist checks the central invariant: every blob
// referenced by a surviving manifest must still exist on disk. This is
// the property that evictLRU and Prune used to violate by deleting
// shared blobs along with the older manifest.
func assertReferencedBlobsExist(t *testing.T, cdir string, manifests []Manifest) {
	t.Helper()
	casDir := filepath.Join(cdir, "cas")
	for _, m := range manifests {
		for _, out := range m.Outputs {
			if out.Blob == "" {
				continue
			}
			bp := filepath.Join(casDir, out.Blob[:2], out.Blob)
			_, err := os.Stat(bp)
			require.NoErrorf(t, err, "surviving manifest references missing blob %s", out.Blob)
		}
	}
}

// TestEvictAndPruneReclaimOutputs: stored outputs used to be exempt from both the
// size cap and Prune, so a workspace whose targets print a lot grew without bound.
// They now count toward the cap and are reclaimed with the entry that produced them.
func TestEvictAndPruneReclaimOutputs(t *testing.T) {
	_, cdir, c := newMutableCache(t)
	const key = "abcdefabcdefabcdefabcdef"
	require.NoError(t, os.MkdirAll(filepath.Join(cdir, "manifests", "p"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(cdir, "manifests", "p", key+".json"),
		[]byte(`{"project_path":"p","hash":"`+key+`","outputs":[],"created_at":"2020-01-01T00:00:00Z"}`), 0o644))
	_, err := c.outputs.Persist(withResolver(context.Background()), key, bytes.Repeat([]byte("x"), 4096),
		OutputDescriptor{Project: "p", Target: "build"})
	require.NoError(t, err)

	sized, _ := c.scanManifests()
	assert.Greater(t, sized, int64(4096), "stored outputs count toward the measured size")

	n, freed, err := c.Prune(withResolver(context.Background()), time.Now(), true) // dry run
	require.NoError(t, err)
	require.Equal(t, 1, n)
	assert.Greater(t, freed, int64(4096), "a dry run tallies the outputs it would reclaim")
	_, statErr := os.Stat(filepath.Join(cdir, "outputs", key))
	require.NoError(t, statErr, "a dry run deletes nothing")

	n, _, err = c.Prune(withResolver(context.Background()), time.Now(), false)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	_, statErr = os.Stat(filepath.Join(cdir, "outputs", key))
	assert.ErrorIs(t, statErr, fs.ErrNotExist, "pruning the entry reclaims its outputs")
}

// TestEvictReclaimsOrphanOutputs: a FAILING run stores output but is never
// snapshotted, so no manifest ever claims it. Those bytes count toward the cap, so
// eviction has to be able to reclaim them; otherwise it would delete every manifest
// chasing a floor it can never reach, and the failure residue would still be there.
func TestEvictReclaimsOrphanOutputs(t *testing.T) {
	root, cdir, c := newMutableCache(t)
	writeMain(t, root, "package main")
	touchOut(t, root)

	// A real, manifest-backed entry.
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	out := filepath.Join(root, "test", "pkg", "out.txt")
	_, err := c.Run(withResolver(context.Background()), step, func(context.Context) error {
		return os.WriteFile(out, []byte("built"), 0o644)
	})
	require.NoError(t, err)
	kept := listManifests(t, cdir)
	require.Len(t, kept, 1)

	// Orphan output: a stored execution whose key has no manifest (the failure shape).
	const orphanKey = "0000111122223333444455556666"
	_, err = c.outputs.Persist(withResolver(context.Background()), orphanKey, bytes.Repeat([]byte("x"), 8192),
		OutputDescriptor{Project: "test/pkg", Target: "test", Failed: true})
	require.NoError(t, err)

	total, _ := c.scanManifests()
	c.evictOldest(withResolver(context.Background()), total-4096) // must shed ~4KB

	_, statErr := os.Stat(filepath.Join(cdir, "outputs", orphanKey))
	assert.ErrorIs(t, statErr, fs.ErrNotExist, "the orphan output must be reclaimed")
	assert.Len(t, listManifests(t, cdir), 1, "the manifest-backed entry must survive: the orphan covered the deficit")
}

// TestEvictLRU_SharedBlobsSurvive: two manifests reference the same blob
// (identical output content). Eviction drops the older one. The shared
// blob must survive because the newer manifest still references it.
func TestEvictLRU_SharedBlobsSurvive(t *testing.T) {
	root := t.TempDir()
	cdir := filepath.Join(t.TempDir(), ".magus")
	c, err := Open(withResolver(t.Context()), cdir)
	require.NoError(t, err, "Open")

	runForProject(t, c, root, "a", "shared-content")
	// Distinct manifest mtimes: eviction orders by last use, and a same-instant
	// pair would make the test order-dependent on walk order.
	time.Sleep(5 * time.Millisecond)
	runForProject(t, c, root, "b", "shared-content")

	assert.Equal(t, 1, countBlobs(t, cdir), "setup: want 1 shared blob in CAS")
	require.Len(t, listManifests(t, cdir), 2, "setup: want 2 manifests")

	// Cap to `total - 1`: guarantees one eviction (the loop requires total > limit)
	// but stops after removing the oldest manifest file because subtracting its
	// size (≥ 1 byte) brings total to ≤ limit. The shared blob size is NOT
	// subtracted — blobRefs for the shared blob drops to 1, not 0 — so
	// eviction halts after one manifest, leaving the blob and newer manifest intact.
	total, _ := c.scanManifests()
	c.evictOldest(withResolver(context.Background()), total-1)

	surviving := listManifests(t, cdir)
	require.NotEmpty(t, surviving, "evictLRU removed every manifest; cap was too aggressive for the test")
	assertReferencedBlobsExist(t, cdir, surviving)
}

// TestPrune_SharedBlobsSurvive: same scenario, exercised through Prune
// instead of evictLRU.
func TestPrune_SharedBlobsSurvive(t *testing.T) {
	root := t.TempDir()
	cdir := filepath.Join(t.TempDir(), ".magus")
	c, err := Open(withResolver(t.Context()), cdir)
	require.NoError(t, err, "Open")

	runForProject(t, c, root, "a", "shared-content")
	cutoff := time.Now()
	time.Sleep(5 * time.Millisecond)
	runForProject(t, c, root, "b", "shared-content")

	assert.Equal(t, 1, countBlobs(t, cdir), "setup: want 1 shared blob in CAS")

	n, _, err := c.Prune(withResolver(context.Background()), cutoff, false)
	require.NoError(t, err, "Prune")
	assert.Equal(t, 1, n, "Prune: want 1 entry removed")

	surviving := listManifests(t, cdir)
	require.Len(t, surviving, 1, "want 1 surviving manifest")
	assertReferencedBlobsExist(t, cdir, surviving)
}

// TestEvictLRU_OrphanBlobsCollected: when no surviving manifest references
// an evicted entry's blobs, those blobs must be removed (gcBlobs runs at
// the end of evictLRU). This is the non-shared-blob case — it confirms
// the fix doesn't over-retain.
func TestEvictLRU_OrphanBlobsCollected(t *testing.T) {
	root := t.TempDir()
	cdir := filepath.Join(t.TempDir(), ".magus")
	c, err := Open(withResolver(t.Context()), cdir)
	require.NoError(t, err, "Open")

	runForProject(t, c, root, "a", "content-a")
	time.Sleep(5 * time.Millisecond)
	runForProject(t, c, root, "b", "content-b")

	assert.Equal(t, 2, countBlobs(t, cdir), "setup: want 2 distinct blobs")
	ageBlobs(t, cdir)

	// Cap to a tiny non-zero value: evictLRU will evict every manifest
	// since the cache is much larger than 1 byte.
	c.evictOldest(withResolver(context.Background()), 1)

	assert.Empty(t, listManifests(t, cdir), "want 0 surviving manifests")
	assert.Equal(t, 0, countBlobs(t, cdir), "want all blobs gc'd")
}

// TestGCSparesBlobsAnotherProcessHolds: every checkout of a repository shares one store,
// so a GC in one process must leave the blobs another process holds: one it wrote for a
// manifest it has not stored yet, and one it is replaying from an entry the GC evicts.
func TestGCSparesBlobsAnotherProcessHolds(t *testing.T) {
	store := t.TempDir()
	c, err := Open(withResolver(t.Context()), t.TempDir(), WithStoreDir(store))
	require.NoError(t, err)

	root := t.TempDir()
	out := filepath.Join(root, "p", "out.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(out), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "p", "main.go"), []byte("package p"), 0o644))
	step := Step{
		ProjectPath:   "p",
		Sources:       types.MustParseGlobs("p/*.go"),
		Outputs:       types.MustParseGlobs("p/out.txt"),
		WorkspaceRoot: root,
	}
	r, err := c.Run(withResolver(t.Context()), step, func(context.Context) error {
		return os.WriteFile(out, []byte("replayed"), 0o644)
	})
	require.NoError(t, err)
	ageBlobs(t, store)
	held, err := c.local.lookup(withResolver(t.Context()), &step, r.Hash)
	require.NoError(t, err)

	snapshot := func(content string) OutputRecord {
		abs := filepath.Join(t.TempDir(), content)
		require.NoError(t, os.WriteFile(abs, []byte(content), 0o644))
		rec, err := c.snapshotOne(abs, "p/"+content)
		require.NoError(t, err)
		return rec
	}
	pending := snapshot("pending")
	stale := snapshot("stale")
	old := time.Now().Add(-2 * blobGrace)
	require.NoError(t, os.Chtimes(c.blobPath(stale.Blob), old, old))

	collectInAnotherProcess(t, store)

	_, err = c.readManifest("p", r.Hash)
	require.Error(t, err, "setup: the other process evicts the held entry")
	assert.NoFileExists(t, c.blobPath(stale.Blob), "an unreferenced blob nobody holds is collected")
	assert.FileExists(t, c.blobPath(pending.Blob), "a blob written for a manifest not yet stored survives")
	require.NoError(t, os.Remove(out))
	_, err = c.replay(withResolver(t.Context()), held.manifest, root)
	require.NoError(t, err, "the replay of an entry looked up before the eviction completes")
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, "replayed", string(got))
}

// collectInAnotherProcess runs TestHelperCollectStore in a child process: another
// checkout's magus evicting every entry in the shared store and collecting its blobs.
func collectInAnotherProcess(t *testing.T, store string) {
	t.Helper()
	cmd := osexec.CommandContext(withResolver(t.Context()), os.Args[0], "-test.run=^TestHelperCollectStore$")
	cmd.Env = append(os.Environ(), "CACHETEST_STORE="+store)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
}

func TestHelperCollectStore(t *testing.T) {
	store := os.Getenv("CACHETEST_STORE")
	if store == "" {
		t.Skip("subprocess helper; not run directly")
	}
	c, err := Open(withResolver(t.Context()), t.TempDir(), WithStoreDir(store))
	require.NoError(t, err)
	c.evictOldest(withResolver(t.Context()), 1)
}
