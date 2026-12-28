package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/libs/xdg"
)

// leaseWorkspace lays out a workspace with pkg/a, pkg/a/gen and pkg/b, writes row into
// its job store, and returns the resolved root and the cache directory.
func leaseWorkspace(t *testing.T, row jobtypes.Job) (root, cacheDir string) {
	t.Helper()
	root = filesystem.ResolveRulePath(t.TempDir())
	cacheDir = t.TempDir()
	// The job store lives in the per-repository state dir, which stateDir resolves
	// through the environment, so without this the fixture's rows land in the
	// developer's own store and the store under test is the real one.
	testkit.Isolate(t)
	for _, dir := range []string{"pkg/a/gen", "pkg/a/keep", "pkg/b"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755))
	}
	store := jobs.NewStore(jobs.Location{StateBase: stateDir(t), CacheDir: cacheDir, Root: root})
	switch {
	case row.ID == "":
	case row.State == "":
		// The store stores a row naming no state as declared, so the legacy row an older
		// magus left is planted as the line it wrote.
		path, err := store.Path()
		require.NoError(t, err)
		line, err := json.Marshal(row)
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, append(line, '\n'), 0o644))
	default:
		_, err := store.Update(t.Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
		require.NoError(t, err)
	}
	return root, cacheDir
}

// stateDir is the user state dir testkit.Isolate points the environment at. Not
// fixture.StateBase: internal/fixture imports this package's importers.
func stateDir(t *testing.T) string {
	t.Helper()
	dir, err := xdg.StateDir()
	require.NoError(t, err)
	return dir
}

// narrowed builds the workspace policy for root and narrows it to leaseID's row.
func narrowed(t *testing.T, root, cacheDir, leaseID string) *Policy {
	t.Helper()
	base := fromConfig(t, root, cacheDir, config.SandboxConfig{})
	p, err := NarrowToLease(t.Context(), base, jobs.Location{StateBase: stateDir(t), CacheDir: cacheDir, Root: root}, leaseID, jobtypes.LeaseSourceCheckout)
	require.NoError(t, err)
	return p
}

type UnreadableJobStoreSuite struct {
	suite.Suite
	base *Policy
	loc  jobs.Location
}

func TestUnreadableJobStoreSuite(t *testing.T) { suite.Run(t, new(UnreadableJobStoreSuite)) }

// SetupTest puts a directory where the store's file belongs.
func (s *UnreadableJobStoreSuite) SetupTest() {
	t := s.T()
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{})
	s.loc = jobs.Location{StateBase: stateDir(t), CacheDir: cacheDir, Root: root}
	path, err := jobs.NewStore(s.loc).Path()
	s.Require().NoError(err)
	s.Require().NoError(os.MkdirAll(path, 0o755))
	s.base = fromConfig(t, root, cacheDir, config.SandboxConfig{})
}

func (s *UnreadableJobStoreSuite) TestAClaimedLeaseIsAnError() {
	p, err := NarrowToLease(s.T().Context(), s.base, s.loc, "fleet/w1", jobtypes.LeaseSourceCheckout)
	s.Require().ErrorContains(err, "fleet/w1")
	s.Nil(p, "no policy, so no caller can run with the workspace write grant")
}

func (s *UnreadableJobStoreSuite) TestNoLeaseNeverReadsTheStore() {
	p, err := NarrowToLease(s.T().Context(), s.base, s.loc, "", jobtypes.LeaseSourceCheckout)
	s.Require().NoError(err)
	s.Same(s.base, p)
}

// TestNarrowToLeaseGrantsOnlyTheWritePaths is the boundary the whole tier rests on: a
// worker's write grant is the job row's write paths and nothing else in the checkout.
// Reads stay wide, because the row declares a write boundary only.
func TestNarrowToLeaseGrantsOnlyTheWritePaths(t *testing.T) {
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{
		ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{"pkg/a/**"}},
	})
	p := narrowed(t, root, cacheDir, "fleet/w1")
	ctx := t.Context()

	assert.Equal(t, "fleet/w1", p.Lease)
	assert.Equal(t, jobtypes.LeaseSourceCheckout, p.LeaseFrom, "the narrowed policy carries where its lease came from")
	require.NoError(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "a", "x.txt")))
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "b", "x.txt")))
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "x.txt")))
	require.NoError(t, p.CheckRead(ctx, filepath.Join(root, "pkg", "b", "x.txt")),
		"a worker has to read the tree it is changing")
	require.NoError(t, p.CheckWrite(ctx, filepath.Join(cacheDir, "out")),
		"a target that cannot write the cache dir produces nothing")
	require.NoError(t, p.CheckWrite(ctx, filepath.Join(p.TempDir, "scratch")))
	require.NoError(t, p.CheckWrite(ctx, "/dev/null"), "grants outside the checkout keep their writes")
}

// TestNarrowToLeaseRefusesAForbiddenPathInsideAnOwnedOne pins the allowlist's consequence.
// The forbidden subtree is refused and the siblings keep their grants; what is lost with
// it is the directory HOLDING the forbidden entry, because granting that would grant the
// entry too.
func TestNarrowToLeaseRefusesAForbiddenPathInsideAnOwnedOne(t *testing.T) {
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{
		ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{"pkg/**"}, Deny: []string{"pkg/a/gen"}},
	})
	p := narrowed(t, root, cacheDir, "fleet/w1")
	ctx := t.Context()

	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "a", "gen", "x.txt")))
	require.NoError(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "a", "keep", "x.txt")))
	require.NoError(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "b", "x.txt")))
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "a", "new.txt")),
		"pkg/a cannot be granted without granting the forbidden pkg/a/gen with it")
}

func TestNarrowToLeaseGrantsTheDeclaredProductPath(t *testing.T) {
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{
		ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{"pkg/a/**"}},
	})
	base := fromConfig(t, root, cacheDir, config.SandboxConfig{})
	p, err := NarrowToLease(t.Context(), base, jobs.Location{StateBase: stateDir(t), CacheDir: cacheDir, Root: root}, "fleet/w1", jobtypes.LeaseSourceCheckout, "pkg/b/product")
	require.NoError(t, err)

	require.NoError(t, p.CheckWrite(t.Context(), filepath.Join(root, "pkg", "b", "product")))
	require.NoError(t, p.CheckWrite(t.Context(), filepath.Join(root, "pkg", "a", "x.txt")))
	assert.Error(t, p.CheckWrite(t.Context(), filepath.Join(root, "x.txt")))
}

func TestNarrowToLeaseGrantsNoProductPathToAReadOnlyRow(t *testing.T) {
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{
		ID: "fleet/r1", Parent: "fleet/root", State: jobtypes.StateRunning, ReadOnly: true,
	})
	base := fromConfig(t, root, cacheDir, config.SandboxConfig{})
	p, err := NarrowToLease(t.Context(), base, jobs.Location{StateBase: stateDir(t), CacheDir: cacheDir, Root: root}, "fleet/r1", jobtypes.LeaseSourceCheckout, "pkg/b/product")
	require.NoError(t, err)

	assert.Error(t, p.CheckWrite(t.Context(), filepath.Join(root, "pkg", "b", "product")))
}

// TestNarrowToLeaseGrantsNothingForAGlobThatMatchesNothing keeps a typo from reading as a
// grant: an owned path is a claim about files that exist.
func TestNarrowToLeaseGrantsNothingForAGlobThatMatchesNothing(t *testing.T) {
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{
		ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{"pkg/nowhere/**"}},
	})
	p := narrowed(t, root, cacheDir, "fleet/w1")

	assert.Equal(t, "fleet/w1", p.Lease)
	assert.Error(t, p.CheckWrite(t.Context(), filepath.Join(root, "pkg", "a", "x.txt")))
	assert.Error(t, p.CheckWrite(t.Context(), filepath.Join(root, "x.txt")))
}

// TestNarrowToLeaseGrantsTheDirectoryOfALiteralPathToCreate is the create case: a lease
// that owns a file not yet on disk can write it, because its directory is granted. A
// glob keeps the existing-only rule, so the two cases sit side by side.
func TestNarrowToLeaseGrantsTheDirectoryOfALiteralPathToCreate(t *testing.T) {
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{
		ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{"pkg/a/new.go", "pkg/nowhere/**"}},
	})
	p := narrowed(t, root, cacheDir, "fleet/w1")
	ctx := t.Context()

	require.NoError(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "a", "new.go")))
	require.NoError(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "a", "sibling.go")),
		"the grant is the directory the file lands in, which is what landlock can express")
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "b", "x.txt")))
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "nowhere", "x.txt")), "a glob that matches nothing still grants nothing")
}

// TestNarrowToLeaseNeverGrantsOutsideTheCheckout is the containment rule: an owned path
// that escapes the root through `..`, through a symlink, or by having no existing ancestor
// below the root grants nothing, because the alternative is a grant on the checkout or on
// whatever the link points at.
func TestNarrowToLeaseNeverGrantsOutsideTheCheckout(t *testing.T) {
	outside := filesystem.ResolveRulePath(t.TempDir())
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{
		ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{fmt.Sprintf("../%s/x.txt", filepath.Base(outside)), "link/x.txt", "nowhere/deeper/new.go", "."}},
	})
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link")))
	p := narrowed(t, root, cacheDir, "fleet/w1")
	ctx := t.Context()

	assert.Equal(t, "fleet/w1", p.Lease)
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(outside, "x.txt")), "a `..` path is not a grant on the sibling")
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "link", "x.txt")), "a symlink out of the checkout is not a grant on its target")
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "x.txt")), "a path with no existing ancestor below the root grants nothing, not the root")
	assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "b", "x.txt")))
}

// A read-only declaration is a boundary at every tier: a root row that declares it is
// not the orchestrator's full grant, and a worker keeps only the cache and temp dirs.
func TestNarrowToLeaseGrantsAReadOnlyRowNoWrites(t *testing.T) {
	for _, row := range []jobtypes.Job{
		{ID: "fleet/root", State: jobtypes.StateRunning, ReadOnly: true},
		{ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning, ReadOnly: true},
	} {
		t.Run(row.ID, func(t *testing.T) {
			root, cacheDir := leaseWorkspace(t, row)
			p := narrowed(t, root, cacheDir, row.ID)
			ctx := t.Context()

			assert.Equal(t, row.ID, p.Lease)
			assert.Error(t, p.CheckWrite(ctx, filepath.Join(root, "pkg", "a", "x.txt")))
			require.NoError(t, p.CheckRead(ctx, filepath.Join(root, "pkg", "a", "x.txt")))
			require.NoError(t, p.CheckWrite(ctx, filepath.Join(cacheDir, "out")))
		})
	}
}

// TestNarrowToLeaseLeavesEveryUnnarrowableCaseAlone covers the rows that state no boundary
// narrower than the workspace. A root lease is the orchestrator and owns the checkout; the
// rest are rows the sandbox has nothing to derive from.
func TestNarrowToLeaseLeavesEveryUnnarrowableCaseAlone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		row   jobtypes.Job
		acted string
	}{
		{"root lease", jobtypes.Job{ID: "fleet/root", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"pkg/a/**"}}}, "fleet/root"},
		{"no row", jobtypes.Job{}, "fleet/w1"},
		{"no lease claimed", jobtypes.Job{ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"pkg/a/**"}}}, ""},
		{"empty write paths", jobtypes.Job{ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning}, "fleet/w1"},
		{"terminal row", jobtypes.Job{ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StatePass, Paths: jobtypes.Paths{Write: []string{"pkg/a/**"}}}, "fleet/w1"},
		{"no state", jobtypes.Job{ID: "fleet/w1", Parent: "fleet/root", Paths: jobtypes.Paths{Write: []string{"pkg/a/**"}}}, "fleet/w1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, cacheDir := leaseWorkspace(t, tc.row)
			base := fromConfig(t, root, cacheDir, config.SandboxConfig{})

			p, err := NarrowToLease(t.Context(), base, jobs.Location{StateBase: stateDir(t), CacheDir: cacheDir, Root: root}, tc.acted, jobtypes.LeaseSourceCheckout)

			require.NoError(t, err)
			assert.Same(t, base, p)
			require.NoError(t, p.CheckWrite(t.Context(), filepath.Join(root, "pkg", "b", "x.txt")))
		})
	}
}

// The kernel holds a confined child to the lease boundary, as the binding checks do.
// It keeps the cache dir and its temp dir, and reads stay wide.
func TestAConfinedChildIsHeldToTheLeaseBoundary(t *testing.T) {
	requireSeatbelt(t)
	root, cacheDir := leaseWorkspace(t, jobtypes.Job{
		ID: "fleet/w1", Parent: "fleet/root", State: jobtypes.StateRunning,
		Paths: jobtypes.Paths{Write: []string{"pkg/a/**"}},
	})
	p := narrowed(t, root, cacheDir, "fleet/w1")
	confines, err := p.KernelConfines()
	require.NoError(t, err)
	require.True(t, confines)

	require.NoError(t, runConfined(t, p, "echo y > "+filepath.Join(root, "pkg", "a", "x.txt")))
	require.NoError(t, runConfined(t, p, "echo y > "+filepath.Join(cacheDir, "out")))
	require.NoError(t, runConfined(t, p, `echo y > "$TMPDIR/scratch"`))
	require.NoError(t, runConfined(t, p, "cat "+filepath.Join(root, "pkg", "a", "x.txt")))
	assert.Error(t, runConfined(t, p, "echo y > "+filepath.Join(root, "pkg", "b", "x.txt")))
	assert.Error(t, runConfined(t, p, "echo y > "+filepath.Join(root, "x.txt")))
	assert.NoFileExists(t, filepath.Join(root, "pkg", "b", "x.txt"))
	assert.NoFileExists(t, filepath.Join(root, "x.txt"))
}
