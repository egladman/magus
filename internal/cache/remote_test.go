package cache

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestExportArtifactStreamsBlobsWithoutFullyBuffering verifies exportArtifact
// does not hold a whole CAS blob in memory before writing it to the tar. Before
// the fix, addFile read each blob wholly via os.ReadFile (a single allocation
// the size of the blob) on the push path that runs at the end of every
// cacheable miss. TotalAlloc (cumulative bytes allocated, unaffected by GC
// timing) is measured across one export of a large blob and must stay well
// under the blob's size; a full-buffer implementation cannot avoid allocating
// at least that much in one shot.
func TestExportArtifactStreamsBlobsWithoutFullyBuffering(t *testing.T) {
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	out := touchOut(t, root)

	const blobSize = 128 << 20 // 128 MiB
	big := bytes.Repeat([]byte("x"), blobSize)

	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	result, err := c.Run(withResolver(context.Background()), step, func(context.Context) error {
		return os.WriteFile(out, big, 0o644)
	})
	require.NoError(t, err, "Run")
	require.False(t, result.Hit)
	big = nil // let the setup buffer go before measuring

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	require.NoError(t, c.exportArtifact(withResolver(context.Background()), step.ProjectPath, result.Hash, io.Discard))

	runtime.ReadMemStats(&after)
	delta := after.TotalAlloc - before.TotalAlloc

	assert.Less(t, delta, uint64(blobSize/2),
		"exportArtifact allocated %d bytes exporting a %d-byte blob: it must stream, not buffer the whole blob at once", delta, blobSize)
}

// TestRemoteBackendFSBuiltOnce verifies that two independent caches sharing a
// single FSRemoteBackend dedup builds: the first workspace misses (builds, pushes
// to remote); the second workspace for the same step gets a remote hit (fn
// never runs, output is replayed) — i.e. the second workspace restores instead
// of rebuilding.
func TestRemoteBackendFSBuiltOnce(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")

	openWithRemote := func(t *testing.T) (root string, c *Cache) {
		t.Helper()
		root = t.TempDir()
		c, err = Open(withResolver(t.Context()),
			filepath.Join(t.TempDir(), ".magus"),
			WithLocalWrite(true),
			WithRemoteBackend(remote),
			WithInsecureRemote(),
		)
		require.NoError(t, err, "cache.Open")
		return root, c
	}

	// workspace 1: local miss → build → push to remote
	root1, c1 := openWithRemote(t)
	writeMain(t, root1, "package main")
	out1 := touchOut(t, root1)
	spec1 := makeStep(root1)
	spec1.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	runs := 0
	r1, err := c1.Run(withResolver(context.Background()), spec1, func(_ context.Context) error {
		runs++
		return os.WriteFile(out1, []byte("built"), 0o644)
	})
	require.NoError(t, err, "Run c1")
	assert.False(t, r1.Hit, "c1: expected cache miss, got hit")
	assert.Equal(t, 1, runs, "c1: expected 1 fn call")

	// workspace 2: same sources, empty local cache → remote hit
	root2, c2 := openWithRemote(t)
	// Reproduce the same source content so the step hash matches.
	writeMain(t, root2, "package main")
	out2 := touchOut(t, root2)
	spec2 := makeStep(root2)
	spec2.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	r2, err := c2.Run(withResolver(context.Background()), spec2, func(_ context.Context) error {
		runs++ // must not be called
		return os.WriteFile(out2, []byte("built"), 0o644)
	})
	require.NoError(t, err, "Run c2")
	assert.True(t, r2.Hit, "c2: expected remote hit, got miss (fn ran again)")
	assert.Equal(t, 1, runs, "remote restore should have prevented a second build")

	got, err := os.ReadFile(out2)
	require.NoError(t, err, "c2: output not restored")
	assert.Equal(t, "built", string(got), "c2: output")
}

// TestRemoteImportRefusesCrossPlatform is TestRemoteBackendFSBuiltOnce's negative:
// the same two-workspace, one-remote setup, except workspace 2 runs on a
// different platform than workspace 1 pushed from. The whole point of
// Manifest.Platform is that src: lines are content hashes — darwin and linux
// compute the identical digest for the same commit — so without this gate
// workspace 2 would import and replay workspace 1's platform-specific result as
// its own. It must instead fall back to a genuine local rebuild.
func TestRemoteImportRefusesCrossPlatform(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")

	openWithRemote := func(t *testing.T, platform string) (root string, c *Cache) {
		t.Helper()
		root = t.TempDir()
		c, err = Open(withResolver(t.Context()),
			filepath.Join(t.TempDir(), ".magus"),
			WithLocalWrite(true),
			WithRemoteBackend(remote),
			WithInsecureRemote(),
			withPlatform(platform),
		)
		require.NoError(t, err, "cache.Open")
		return root, c
	}

	// workspace 1: builds on linux/amd64, pushes to the shared remote.
	root1, c1 := openWithRemote(t, "linux/amd64")
	writeMain(t, root1, "package main")
	out1 := touchOut(t, root1)
	spec1 := makeStep(root1)
	spec1.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	runs := 0
	r1, err := c1.Run(withResolver(context.Background()), spec1, func(_ context.Context) error {
		runs++
		return os.WriteFile(out1, []byte("built"), 0o644)
	})
	require.NoError(t, err, "Run c1")
	assert.False(t, r1.Hit, "c1: expected cache miss, got hit")
	assert.Equal(t, 1, runs, "c1: expected 1 fn call")

	// workspace 2: same sources but darwin/arm64, empty local cache, same remote.
	root2, c2 := openWithRemote(t, "darwin/arm64")
	writeMain(t, root2, "package main")
	out2 := touchOut(t, root2)
	spec2 := makeStep(root2)
	spec2.Outputs = types.MustParseGlobs("test/pkg/out.txt")

	r2, err := c2.Run(withResolver(context.Background()), spec2, func(_ context.Context) error {
		runs++
		return os.WriteFile(out2, []byte("built"), 0o644)
	})
	require.NoError(t, err, "Run c2")
	assert.False(t, r2.Hit, "c2: a linux-produced entry must not replay as a darwin hit")
	assert.Equal(t, 2, runs, "c2: must rebuild locally rather than import the other platform's entry")
}

// staticBackend serves one pre-built entry for a single (project, hash) and
// discards pushes. It lets a test feed importArtifact a hand-crafted (here:
// poisoned) entry through the real fetch-and-replay path.
type staticBackend struct {
	project, hash string
	entry         []byte
}

func (b *staticBackend) Name() string { return "staticbackend" }

func (b *staticBackend) Active(context.Context) bool { return true }

func (b *staticBackend) GetArtifact(_ context.Context, project, hash string) (io.ReadCloser, error) {
	if project != b.project || hash != b.hash {
		return nil, types.ErrCacheMiss
	}
	return io.NopCloser(bytes.NewReader(b.entry)), nil
}

func (b *staticBackend) PutArtifact(_ context.Context, _, _ string, r io.Reader) error {
	_, _ = io.Copy(io.Discard, r) // drain so the export pipe closes cleanly
	return nil
}

func (b *staticBackend) HasArtifact(context.Context, string, string) (bool, error) {
	return false, errors.ErrUnsupported
}

// flattenProject mirrors the cache's project→directory mapping for tar paths.
func flattenProject(p string) string {
	return strings.NewReplacer("/", "__", "\\", "__").Replace(p)
}

// buildEntry assembles a gzip-tar cache entry in the on-disk format exportArtifact
// produces: one manifest plus the named CAS blobs. casBlobs maps a blob name (the
// value the manifest references) to the bytes actually stored under it — so a test
// can store bytes that do *not* hash to their name, simulating a store that serves
// content not matching its content-address.
func buildEntry(t *testing.T, project, hash, outPath, manifestBlob string, casBlobs map[string][]byte) []byte {
	t.Helper()
	m := Manifest{
		ProjectPath: project,
		Hash:        hash,
		Outputs:     []OutputRecord{{Path: outPath, Blob: manifestBlob, Mode: 0o644, Size: 5}},
		CreatedAt:   time.Now().UTC(),
	}
	mb, err := json.Marshal(m)
	require.NoError(t, err, "marshal manifest")

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name string, data []byte) {
		require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(data)), Mode: 0o644}), "tar header %s", name)
		_, err := tw.Write(data)
		require.NoError(t, err, "tar write %s", name)
	}
	add(fmt.Sprintf("manifests/%s/%s.json", flattenProject(project), hash), mb)
	for name, data := range casBlobs {
		add(fmt.Sprintf("cas/%s/%s", name[:2], name), data)
	}
	require.NoError(t, tw.Close(), "tar close")
	require.NoError(t, gz.Close(), "gzip close")
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// learnHash builds the canonical step once in a throwaway local cache to discover
// the content hash the remote entry must be keyed under.
func learnHash(t *testing.T) (project, hash string) {
	t.Helper()
	root, _, c := newMutableCache(t)
	writeMain(t, root, "package main")
	touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	out := filepath.Join(root, "test", "pkg", "out.txt")
	r, err := c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		return os.WriteFile(out, []byte("built"), 0o644)
	})
	require.NoError(t, err, "learnHash run")
	return step.ProjectPath, r.Hash
}

// runAgainst opens a fresh cache wired to backend, runs the canonical step, and
// reports whether it hit and what the output ended up as. The fn writes "built",
// so a genuine rebuild yields "built" while an accepted poisoned entry would yield
// the poisoned bytes.
func runAgainst(t *testing.T, backend types.CacheBackend) (hit bool, output string, ran bool) {
	t.Helper()
	root := t.TempDir()
	c, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"),
		WithLocalWrite(true), WithRemoteBackend(backend),
		WithInsecureRemote()) // integrity-only path: no trust set
	require.NoError(t, err, "cache.Open")
	writeMain(t, root, "package main")
	touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	out := filepath.Join(root, "test", "pkg", "out.txt")
	r, err := c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		ran = true
		return os.WriteFile(out, []byte("built"), 0o644)
	})
	require.NoError(t, err, "run")
	data, err := os.ReadFile(out)
	require.NoError(t, err, "read output")
	return r.Hit, string(data), ran
}

// TestRemoteRejectsPoisonedBlob is the core supply-chain defense: a store that
// serves a blob whose bytes do not hash to its content-address must never be
// replayed. The entry's manifest references blob=sha256("built") but the stored
// blob contains "EVIL!" — importArtifact must reject it, so the build falls back to
// a local rebuild instead of writing the poisoned bytes into the tree.
func TestRemoteRejectsPoisonedBlob(t *testing.T) {
	project, hash := learnHash(t)
	goodBlob := sha256Hex([]byte("built"))
	entry := buildEntry(t, project, hash, "test/pkg/out.txt", goodBlob,
		map[string][]byte{goodBlob: []byte("EVIL!")}) // stored bytes ≠ name

	hit, output, ran := runAgainst(t, &staticBackend{project: project, hash: hash, entry: entry})
	assert.False(t, hit, "poisoned entry was replayed as a cache hit; the store was trusted")
	assert.True(t, ran, "expected a local rebuild after rejecting the poisoned entry")
	assert.Equal(t, "built", output, "poisoned bytes must never reach the tree")
}

// TestRemoteRejectsMissingBlob covers the completeness check: a manifest that
// references a blob absent from the entry must be rejected (never committed), so a
// later replay can't read a dangling or substituted CAS path.
func TestRemoteRejectsMissingBlob(t *testing.T) {
	project, hash := learnHash(t)
	referenced := sha256Hex([]byte("built"))
	// Ship a self-consistent but unrelated blob; the referenced one is absent.
	decoy := sha256Hex([]byte("decoy"))
	entry := buildEntry(t, project, hash, "test/pkg/out.txt", referenced,
		map[string][]byte{decoy: []byte("decoy")})

	hit, output, ran := runAgainst(t, &staticBackend{project: project, hash: hash, entry: entry})
	assert.False(t, hit, "entry with a missing referenced blob was replayed as a hit")
	assert.True(t, ran, "expected local rebuild after rejecting the entry")
	assert.Equal(t, "built", output, "expected local rebuild to built")
}

func genKeypair(t *testing.T) (pub []byte, seed []byte) {
	t.Helper()
	pk, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err, "generate key")
	return pk, priv.Seed()
}

// openSigned opens a fresh cache wired to remote, optionally with a signing seed
// and/or a trust set.
func openSigned(t *testing.T, remote types.CacheBackend, seed []byte, trusted [][]byte) (root string, c *Cache) {
	t.Helper()
	root = t.TempDir()
	opts := []Option{WithLocalWrite(true), WithRemoteBackend(remote)}
	if seed != nil {
		opts = append(opts, WithSigningKey(seed))
	}
	if trusted != nil {
		opts = append(opts, WithTrustedKeys(trusted))
	} else {
		opts = append(opts, WithInsecureRemote()) // no trust set: unsigned-producer case
	}
	c, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"), opts...)
	require.NoError(t, err, "cache.Open")
	return root, c
}

// buildCanonical runs the canonical step in c against workspace root, writing
// "built" on a miss. It reports the result and whether fn actually ran.
func buildCanonical(t *testing.T, root string, c *Cache) (Result, bool) {
	t.Helper()
	writeMain(t, root, "package main")
	touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	out := filepath.Join(root, "test", "pkg", "out.txt")
	ran := false
	r, err := c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		ran = true
		return os.WriteFile(out, []byte("built"), 0o644)
	})
	require.NoError(t, err, "run")
	return r, ran
}

// TestRemoteSignedRoundTrip: an entry signed by a trusted key on push is accepted
// and replayed on a fresh machine that trusts that key.
func TestRemoteSignedRoundTrip(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")
	pub, seed := genKeypair(t)
	trusted := [][]byte{pub}

	// Producer: signs and pushes.
	root1, c1 := openSigned(t, remote, seed, trusted)
	r1, ran1 := buildCanonical(t, root1, c1)
	assert.False(t, r1.Hit, "producer: expected miss")
	assert.True(t, ran1, "producer: expected build")

	// Consumer: verifies and replays — fn must not run.
	root2, c2 := openSigned(t, remote, nil, trusted)
	r2, ran2 := buildCanonical(t, root2, c2)
	assert.True(t, r2.Hit, "consumer: expected a verified remote hit, got miss")
	assert.False(t, ran2, "consumer: fn ran; the signed entry should have replayed")
}

// TestRemoteRejectsUnsignedEntry: with a trust set configured, an unsigned entry
// (pushed by a producer with no signing key — e.g. a developer laptop) is refused
// and the consumer rebuilds locally.
func TestRemoteRejectsUnsignedEntry(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")
	pub, _ := genKeypair(t)

	// Producer without a signing key pushes an UNSIGNED entry.
	root1, c1 := openSigned(t, remote, nil, nil)
	_, ran := buildCanonical(t, root1, c1)
	require.True(t, ran, "producer: expected a build")

	// Consumer with a trust set must refuse the unsigned entry.
	root2, c2 := openSigned(t, remote, nil, [][]byte{pub})
	r2, ran2 := buildCanonical(t, root2, c2)
	assert.False(t, r2.Hit, "consumer replayed an unsigned entry despite a configured trust set")
	assert.True(t, ran2, "consumer: expected a local rebuild after refusing the unsigned entry")
}

// TestRemoteRejectsUntrustedSigner: an entry validly signed by key A is refused by
// a consumer that trusts only key B.
func TestRemoteRejectsUntrustedSigner(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")
	pubA, seedA := genKeypair(t)
	pubB, _ := genKeypair(t)

	// Producer signs with A.
	root1, c1 := openSigned(t, remote, seedA, [][]byte{pubA})
	_, ran := buildCanonical(t, root1, c1)
	require.True(t, ran, "producer: expected a build")

	// Consumer trusts only B → must refuse A's entry.
	root2, c2 := openSigned(t, remote, nil, [][]byte{pubB})
	r2, ran2 := buildCanonical(t, root2, c2)
	assert.False(t, r2.Hit, "consumer replayed an entry signed by an untrusted key")
	assert.True(t, ran2, "consumer: expected a local rebuild after refusing the untrusted entry")
}

// TestRemoteRequiresTrustSetOrOptOut: the cache package enforces its own trust
// boundary — a remote backend with no trust set is refused at Open unless the
// caller explicitly opts into insecure (unsigned) mode.
func TestRemoteRequiresTrustSetOrOptOut(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")
	_, err = Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"),
		WithLocalWrite(true), WithRemoteBackend(remote))
	assert.Error(t, err, "Open accepted a remote backend with no trust set and no opt-out")
	_, err = Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"),
		WithLocalWrite(true), WithRemoteBackend(remote),
		WithInsecureRemote())
	require.NoError(t, err, "Open rejected remote + explicit opt-out")
}

type tarMember struct {
	name string
	data []byte
}

// buildRawEntry assembles a gzip-tar from an explicit member list, so a test can
// craft malformed archives (duplicates, reordering) the normal builder won't.
func buildRawEntry(t *testing.T, members []tarMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, m := range members {
		require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: m.name, Size: int64(len(m.data)), Mode: 0o644}), "tar header %s", m.name)
		_, err := tw.Write(m.data)
		require.NoError(t, err, "tar write %s", m.name)
	}
	require.NoError(t, tw.Close(), "tar close")
	require.NoError(t, gz.Close(), "gzip close")
	return buf.Bytes()
}

// TestRemoteRejectsDuplicateManifest: a tar carrying two manifest members is a
// malformed/hostile archive (it could shadow a signed manifest with a second one);
// importArtifact rejects it outright rather than letting the last one win.
func TestRemoteRejectsDuplicateManifest(t *testing.T) {
	project, hash := learnHash(t)
	good := sha256Hex([]byte("built"))
	mb, err := json.Marshal(Manifest{
		ProjectPath: project, Hash: hash,
		Outputs:   []OutputRecord{{Path: "test/pkg/out.txt", Blob: good, Mode: 0o644, Size: 5}},
		CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err, "marshal manifest")
	mPath := fmt.Sprintf("manifests/%s/%s.json", flattenProject(project), hash)
	entry := buildRawEntry(t, []tarMember{
		{mPath, mb},
		{fmt.Sprintf("cas/%s/%s", good[:2], good), []byte("built")},
		{mPath, mb}, // duplicate manifest — must be rejected
	})

	hit, output, ran := runAgainst(t, &staticBackend{project: project, hash: hash, entry: entry})
	assert.False(t, hit, "entry with a duplicate manifest was replayed")
	assert.True(t, ran, "expected a local rebuild")
	assert.Equal(t, "built", output, "expected a local rebuild to built")
}

// TestRemoteRejectsOversizedArchive: two blobs each under the import limit but
// together over it must be rejected — the cap is on the whole archive, not each
// member (a per-member cap would have let both through, the bomb this closes).
func TestRemoteRejectsOversizedArchive(t *testing.T) {
	project, hash := learnHash(t)
	blobA := bytes.Repeat([]byte("A"), 900)
	blobB := bytes.Repeat([]byte("B"), 900)
	hashA, hashB := sha256Hex(blobA), sha256Hex(blobB)
	mb, err := json.Marshal(Manifest{
		ProjectPath: project, Hash: hash,
		Outputs: []OutputRecord{
			{Path: "test/pkg/a", Blob: hashA, Mode: 0o644, Size: 900},
			{Path: "test/pkg/b", Blob: hashB, Mode: 0o644, Size: 900},
		},
		CreatedAt: time.Now().UTC(),
	})
	require.NoError(t, err, "marshal manifest")
	mPath := fmt.Sprintf("manifests/%s/%s.json", flattenProject(project), hash)
	entry := buildRawEntry(t, []tarMember{
		{mPath, mb},
		{fmt.Sprintf("cas/%s/%s", hashA[:2], hashA), blobA},
		{fmt.Sprintf("cas/%s/%s", hashB[:2], hashB), blobB},
	})

	root := t.TempDir()
	c, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"),
		WithLocalWrite(true),
		WithRemoteBackend(&staticBackend{project: project, hash: hash, entry: entry}),
		WithInsecureRemote(),
		WithMaxImportBytes(2000)) // fits manifest + one blob, not both
	require.NoError(t, err, "cache.Open")
	writeMain(t, root, "package main")
	touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	out := filepath.Join(root, "test", "pkg", "out.txt")
	ran := false
	r, err := c.Run(withResolver(context.Background()), step, func(_ context.Context) error {
		ran = true
		return os.WriteFile(out, []byte("built"), 0o644)
	})
	require.NoError(t, err, "run")
	assert.False(t, r.Hit, "oversized archive was imported as a hit")
	assert.True(t, ran, "expected a local rebuild after rejecting the oversized archive")
}

// buildWithStats runs the canonical step under run-scoped remote counters and returns
// them, mirroring how Magus.Run installs them for a real run.
func buildWithStats(t *testing.T, root string, c *Cache) (Result, bool, *remoteStats) {
	t.Helper()
	ctx := ContextWithRemoteStats(withResolver(t.Context()))
	r, ran := buildIn(t, ctx, root, c)
	return r, ran, remoteStatsFromContext(ctx)
}

// buildIn runs the canonical step under ctx, writing "built" on a miss.
func buildIn(t *testing.T, ctx context.Context, root string, c *Cache) (Result, bool) {
	t.Helper()
	writeMain(t, root, "package main")
	touchOut(t, root)
	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	out := filepath.Join(root, "test", "pkg", "out.txt")
	ran := false
	r, err := c.Run(ctx, step, func(_ context.Context) error {
		ran = true
		return os.WriteFile(out, []byte("built"), 0o644)
	})
	require.NoError(t, err, "run")
	return r, ran
}

// The counters exist to separate "the backend returned success" from "bytes moved",
// a distinction the old silent-on-success paths could not make.
func TestRemoteCountersRecordRealTransfer(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")
	pub, seed := genKeypair(t)
	trusted := [][]byte{pub}

	root1, producer := openSigned(t, remote, seed, trusted)
	_, ran, pStats := buildWithStats(t, root1, producer)
	require.True(t, ran, "producer: expected a build to store")

	assert.Equal(t, int64(1), pStats.stores.Load())
	assert.Positive(t, pStats.up.Load(), "stored bytes must be counted, not assumed")
	assert.Zero(t, pStats.fails.Load())

	root2, consumer := openSigned(t, remote, nil, trusted)
	res, ran2, cStats := buildWithStats(t, root2, consumer)
	require.True(t, res.Hit, "consumer: expected a remote hit")
	require.False(t, ran2, "consumer: the entry should have replayed")

	assert.Equal(t, int64(1), cStats.hits.Load())
	assert.Positive(t, cStats.down.Load(), "imported bytes must be counted")
	assert.Zero(t, cStats.fails.Load())
}

// A trust set with no signing key is the half-finished CI setup. The run header says
// why the remote tier is read-only, and the store stays empty. Asserted against the
// STORE, not just the counters, so the test still fails if the counters are never wired.
func TestRemoteStoresNothingWithoutASigningKey(t *testing.T) {
	store := t.TempDir()
	remote, err := NewFSRemoteBackend(store)
	require.NoError(t, err, "NewFSRemoteBackend")
	pub, _ := genKeypair(t)

	root, c := openSigned(t, remote, nil, [][]byte{pub})
	_, mode, _ := c.Description()
	assert.Equal(t, "read+write local, read-only remote; no signing key", mode)
	_, ran, stats := buildWithStats(t, root, c)
	require.True(t, ran, "expected a local build")

	entries, err := os.ReadDir(store)
	require.NoError(t, err, "read remote store")
	assert.Empty(t, entries, "a machine with no signing key must leave the store empty")
	assert.Zero(t, stats.stores.Load(), "and must not claim to have stored anything")
	assert.Zero(t, stats.fails.Load(), "declining to store is not a failure")
}

// The pull-request posture: the local tier keeps the entry for the next push, and the
// remote tier stays empty even though this machine could sign.
func TestRemoteTierWriteOffStillWritesTheLocalTier(t *testing.T) {
	store := t.TempDir()
	remote, err := NewFSRemoteBackend(store)
	require.NoError(t, err, "NewFSRemoteBackend")
	pub, seed := genKeypair(t)

	root := t.TempDir()
	c, err := Open(withResolver(t.Context()), filepath.Join(t.TempDir(), ".magus"),
		WithRemoteBackend(remote), WithSigningKey(seed), WithTrustedKeys([][]byte{pub}),
		WithRemoteWrite(false))
	require.NoError(t, err, "cache.Open")
	_, mode, _ := c.Description()
	assert.Equal(t, "read+write local, read-only remote; remote writes are off", mode)

	_, ran, stats := buildWithStats(t, root, c)
	require.True(t, ran, "first run builds")
	entries, err := os.ReadDir(store)
	require.NoError(t, err, "read remote store")
	assert.Empty(t, entries, "the remote tier stays empty")
	assert.Zero(t, stats.stores.Load())

	r, ran, _ := buildWithStats(t, root, c)
	assert.True(t, r.Hit, "the local tier answers the next run")
	assert.False(t, ran)
}

// A remote-tier lookup that finds nothing is counted and named, so a run that asked the
// remote tier reads differently from one that never did. The debug digests go through
// the same masking as stored key inputs.
func TestRemoteTierMissIsCountedAndNamed(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")
	pub, _ := genKeypair(t)
	root, c := openSigned(t, remote, nil, [][]byte{pub})
	var buf bytes.Buffer
	c.log = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	r, ran, stats := buildWithStats(t, root, c)
	require.True(t, ran)
	assert.Equal(t, int64(1), stats.misses.Load())
	assert.Zero(t, stats.fails.Load())

	miss := logRecord(t, &buf, "cache.remote.miss")
	assert.Equal(t, "test/pkg", miss["project"])
	assert.Equal(t, r.Hash, miss["hash"])
	assert.Equal(t, PortableRef(r.Hash), miss["ref"], "the ref the producing run printed for this key")

	step := makeStep(root)
	step.Outputs = types.MustParseGlobs("test/pkg/out.txt")
	var lines []string
	_, err = c.hashStepInputs(withResolver(t.Context()), &step, &lines)
	require.NoError(t, err)
	masked, err := MaskKeyInputs(withResolver(t.Context()), lines)
	require.NoError(t, err)
	for _, d := range ClassDigests(masked) {
		assert.Equal(t, fmt.Sprintf("%s (%d)", d.Digest, d.Count), miss["inputs."+d.Class], "class %s", d.Class)
	}
}

// Digests describe the key they were computed for: a recomputed key that differs means
// the inputs moved, and its lines would explain a different miss.
func TestRemoteTierMissSkipsDigestsForAMovedKey(t *testing.T) {
	root, _, c := newMutableCache(t)
	var buf bytes.Buffer
	c.log = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	writeMain(t, root, "package main")
	step := makeStep(root)
	c.logRemoteMiss(withResolver(t.Context()), &step, strings.Repeat("0", 64))

	miss := logRecord(t, &buf, "cache.remote.miss")
	for k := range miss {
		assert.False(t, strings.HasPrefix(k, "inputs."), "digest %s for a key the inputs no longer hash to", k)
	}
}

// logRecord returns the last JSON log record named msg.
func logRecord(t *testing.T, buf *bytes.Buffer, msg string) map[string]any {
	t.Helper()
	var rec map[string]any
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.Contains(line, fmt.Sprintf("\"msg\":\"%s\"", msg)) {
			rec = nil
			require.NoError(t, json.Unmarshal([]byte(line), &rec))
		}
	}
	require.NotNil(t, rec, "no %s record in: %s", msg, buf.String())
	return rec
}

// errRemote is active and fails every call, standing in for an unreachable store.
type errRemote struct{ gets *atomic.Int64 }

func (errRemote) Name() string                { return "err" }
func (errRemote) Active(context.Context) bool { return true }
func (errRemote) PutArtifact(context.Context, string, string, io.Reader) error {
	return errors.New("unreachable")
}

func (e errRemote) GetArtifact(context.Context, string, string) (io.ReadCloser, error) {
	if e.gets != nil {
		e.gets.Add(1)
	}
	return nil, errors.New("unreachable")
}

func (errRemote) HasArtifact(context.Context, string, string) (bool, error) {
	return false, errors.New("unreachable")
}

// Called on every run, and most runs have no remote at all.
func TestRemoteSummaryToleratesNoBackendAndNoStats(t *testing.T) {
	c := testCacheDir(t)
	_, ok := c.RemoteSummary(ContextWithRemoteStats(withResolver(t.Context())))
	assert.False(t, ok, "local-only run: backend nil")
	_, ok = c.RemoteSummary(withResolver(t.Context()))
	assert.False(t, ok, "no stats on ctx: a caller outside Magus.Run")
}

// An artifact the manifest already turns away (a drift gate's outputs no longer read as
// it recorded them) is abandoned before its blobs land: nothing it carried is written.
func TestImportTurnedAwayByItsManifestWritesNothing(t *testing.T) {
	remote, err := NewFSRemoteBackend(t.TempDir())
	require.NoError(t, err, "NewFSRemoteBackend")
	pub, seed := genKeypair(t)
	trusted := [][]byte{pub}
	rootA, cA := openSigned(t, remote, seed, trusted)
	rA, _ := buildCanonical(t, rootA, cA)
	raw, err := os.ReadFile(findBackendArtifact(t, remote, "test__pkg"))
	require.NoError(t, err)

	_, cB := openSigned(t, remote, nil, trusted)
	var seen *Manifest
	_, err = cB.importArtifact(withResolver(t.Context()), bytes.NewReader(raw), cB.dir, importRequest{project: "test/pkg", hash: rA.Hash, accept: func(m *Manifest) bool {
		seen = m
		return false
	}})
	require.ErrorIs(t, err, errTierMiss)
	require.NotNil(t, seen)
	require.NotEmpty(t, seen.Outputs)
	assert.NoFileExists(t, cB.blobPath(seen.Outputs[0].Blob), "the blob after the manifest is never written")
	_, err = cB.readManifest("test/pkg", rA.Hash)
	require.ErrorIs(t, err, os.ErrNotExist, "the manifest is not committed")
}

// makeTar writes a gzip-compressed tar containing one file of size n bytes.
func makeTar(t *testing.T, name string, size int64) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     name,
		Typeflag: tar.TypeReg,
		Size:     size,
	}), "tar header")
	_, err := io.Copy(tw, io.LimitReader(zeroReader{}, size))
	require.NoError(t, err, "tar body")
	require.NoError(t, tw.Close(), "tar close")
	require.NoError(t, gw.Close(), "gzip close")
	return &buf
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// TestImportMaxBytesCapsTarBomb verifies that a tar entry larger than
// WithMaxImportBytes is rejected rather than silently truncated. Import
// accepts arbitrary input from CI/S3; a truncated write that still returns
// success would commit a corrupt blob that Replay never re-verifies (see
// snapshot.go's replayBlob, which just reflinks/copies by name).
func TestImportMaxBytesCapsTarBomb(t *testing.T) {
	t.Parallel()

	cdir := t.TempDir()
	c, err := Open(withResolver(t.Context()), cdir, WithMaxImportBytes(1024))
	require.NoError(t, err, "Open")

	// Create a "bomb": a single entry that would be 1 MiB without the cap.
	const entrySize = 1 << 20
	archive := makeTar(t, "manifests/test/entry", entrySize)

	err = c.Import(withResolver(context.Background()), archive)
	require.Error(t, err, "Import must reject an oversized entry rather than truncating it")
	assert.ErrorIs(t, err, errImportTooLarge)

	// No truncated (corrupt) file must be left behind at the destination.
	dest := filepath.Join(cdir, "manifests", "test", "entry")
	_, statErr := os.Stat(dest)
	assert.True(t, os.IsNotExist(statErr), "oversized entry must not leave a truncated file on disk")
}

// TestImportDefaultCapApplied ensures Import works normally when no cap
// option is set — the default cap must be large enough for real archives.
func TestImportDefaultCapApplied(t *testing.T) {
	t.Parallel()

	cdir := t.TempDir()
	c, err := Open(withResolver(t.Context()), cdir)
	require.NoError(t, err, "Open")

	// A small legitimate entry — must pass through untruncated.
	const entrySize = 4096
	archive := makeTar(t, "manifests/test/small", entrySize)

	require.NoError(t, c.Import(withResolver(context.Background()), archive), "Import")

	dest := filepath.Join(cdir, "manifests", "test", "small")
	fi, err := os.Stat(dest)
	require.NoError(t, err, "stat")
	assert.Equal(t, int64(entrySize), fi.Size())
}
