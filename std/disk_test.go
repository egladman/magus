//go:build !wasm

package std

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/disk"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
)

func TestDiskRegisteredAtMagusPath(t *testing.T) {
	m, ok := Get("disk")
	require.True(t, ok)
	assert.Equal(t, "magus/io", m.ImportPath())
}

func TestDiskHistoryAndPending(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx := t.Context()
	path, err := diskStore(ctx, false)
	require.NoError(t, err)
	rows, err := DiskHistory(ctx, 1)
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.NoDirExists(t, filepath.Dir(path))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	const records = `{"at":1,"total_bytes":100,"free_bytes":2,"action":"sample"}
{"at":2,"total_bytes":100,"free_bytes":3,"action":"reclaimed","detail":"removed one"}
`
	require.NoError(t, os.WriteFile(path, []byte(records), 0o600))
	rows, err = DiskHistory(ctx, 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "removed one", rows[0].Detail)
	_, err = DiskHistory(ctx, 1441)
	require.Error(t, err)

	pending, err := DiskPending(ctx)
	require.NoError(t, err)
	assert.False(t, pending.Due)
	old := time.Now().Add(-2 * time.Minute)
	require.NoError(t, os.Chtimes(path, old, old))
	pending, err = DiskPending(ctx)
	require.NoError(t, err)
	assert.Equal(t, types.DiskPending{Due: true, Line: "removed one"}, pending)
	require.NoError(t, os.Chtimes(path, old, old))
	pending, err = DiskPending(ctx)
	require.NoError(t, err)
	assert.Equal(t, types.DiskPending{Due: true}, pending)
}

func TestDiskRespectsHostPermissions(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	allowed := filesystem.ResolveRulePath(t.TempDir())
	ctx := sandbox.WithPolicy(t.Context(), &sandbox.Policy{FS: filesystem.Ruleset{Rules: []filesystem.Rule{
		{Path: allowed, Read: true, Write: true},
	}}})
	_, err := DiskHistory(ctx, 1)
	require.ErrorIs(t, err, types.PathReadDenied)
	_, err = DiskPending(ctx)
	require.ErrorIs(t, err, types.PathReadDenied)
	_, err = DiskPlan(ctx, types.DiskPlanOptions{})
	require.Error(t, err)
	_, err = DiskTick(ctx, types.DiskTickOptions{Force: true})
	require.Error(t, err)
	_, _, err = diskGit(ctx, []string{"worktree", "remove", t.TempDir()}, allowed)
	require.ErrorIs(t, err, types.PathWriteDenied)
}

func TestDiskEndCheckoutsNeedsAWorkspace(t *testing.T) {
	removed, err := endDiskCheckouts(t.Context())
	require.ErrorContains(t, err, "no workspace on the context")
	assert.Zero(t, removed)
}

func TestDiskApplyRejectsEditedPreview(t *testing.T) {
	item := disk.Item{
		Kind: "worktree", Class: "keep", Name: "sample", Identity: "original",
		Reasons: []string{"recently used"}, Keys: []string{"recent"}, Caches: []disk.Cache{},
	}
	branch := disk.Item{Kind: "branch", Name: "agent-test", Branch: "agent-test", Class: "removable", Tip: "abcdef", Identity: "expected"}
	plan := diskReport(types.DiskPlan{Root: t.TempDir()}, []disk.Item{item, branch})
	require.Len(t, plan.Worktrees, 1)
	require.Len(t, plan.Branches, 1)
	lines, err := DiskRender(t.Context(), plan)
	require.NoError(t, err)
	assert.Contains(t, lines[2], "recently used")
	require.Equal(t, []disk.Item{item, branch}, diskItems(plan))
	plan.Seal, err = diskSeal(plan)
	require.NoError(t, err)
	// The Buzz decoder maps empty collections to nil.
	plan.Worktrees[0].Caches = nil
	seal, err := diskSeal(plan)
	require.NoError(t, err)
	require.Equal(t, plan.Seal, seal)
	_, err = DiskApply(t.Context(), plan)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "plan changed")
	plan.Options.Include = []string{t.TempDir()}
	_, err = DiskApply(t.Context(), plan)
	require.ErrorContains(t, err, "plan changed")
	plan.Options.Include = nil
	plan.Worktrees[0].Class = "removable"
	_, err = DiskApply(t.Context(), plan)
	require.ErrorContains(t, err, "plan changed")
}
