package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

// `git reset --hard <rev>` in a clean checkout no live job was taken in is judged as `git
// switch` to that revision: neither discards anything there. A dirty tree, a live job, a
// reset with no revision or one relocated with -C stays whole-tree's.
func TestHardResetOnACleanUnboundTreeIsJudgedAsASwitch(t *testing.T) {
	r := newWorktreeRepository(t)
	judge := func(command string, rows ...jobtypes.Job) ShellVerdict {
		ctx := jobs.WithSnapshot(t.Context(), jobs.Snapshot{Rows: rows})
		at := location{cacheDir: t.TempDir(), workspace: r.main, dir: r.main}
		return judgeShellLine(ctx, Dependencies{}, at, r.main, command, DialectBash)
	}
	wholeTree := denyRule{Name: denyRuleWholeTree, Arg: "git reset --hard"}

	assert.Empty(t, judge("git reset --hard origin/main").Deny)
	assert.Empty(t, judge("git fetch -q && git reset --hard origin/main").Deny)
	assert.Equal(t, judge("git switch --detach origin/main"), judge("git reset --hard origin/main"))

	assert.Equal(t, wholeTree, judge("git reset --hard").Rule, "no revision")
	assert.Equal(t, wholeTree, judge(fmt.Sprintf("git -C %s reset --hard origin/main", r.main)).Rule, "relocated")
	assert.Equal(t, wholeTree, judge("git reset --hard origin/main", jobtypes.Job{ID: "w1", State: jobtypes.StateRunning, CheckoutRoot: r.main}).Rule, "a live job")
	assert.Empty(t, judge("git reset --hard origin/main", jobtypes.Job{ID: "w1", State: jobtypes.StatePass, CheckoutRoot: r.main}).Deny, "an ended job")

	require.NoError(t, os.WriteFile(filepath.Join(r.main, "a.txt"), []byte("edited\n"), 0o644))
	assert.Equal(t, wholeTree, judge("git reset --hard origin/main").Rule, "a dirty tree")
}
