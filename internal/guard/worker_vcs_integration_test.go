//go:build integration

package guard

import (
	"testing"

	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationMergeAllowsOnlyTheListedBranches(t *testing.T) {
	row := jobtypes.Job{ID: "integrate", Integrates: []string{"done-a", "done-b"}}
	merge := func(line string, row jobtypes.Job) bool {
		cmds, ok := ParseCommands(line)
		require.True(t, ok, line)
		require.Len(t, cmds, 1, line)
		return integrationMerge(cmds[0], row)
	}
	for _, line := range []string{"git merge --no-ff done-a", "git merge done-b --no-ff", "git merge --no-ff --no-edit done-a"} {
		assert.True(t, merge(line, row), line)
	}
	for _, line := range []string{
		// A fast-forward hides that the branch was integrated. An unlisted branch, an octopus
		// merge, a strategy option, a squash, a relocation or another verb widens what runs.
		"git merge --no-ff other", "git merge --no-ff done-a done-b",
		"git merge --no-ff -X theirs done-a", "git merge --no-ff --squash done-a",
		"git -C ../x merge --no-ff done-a", "git rebase --no-ff done-a", "hg merge --no-ff done-a",
	} {
		assert.False(t, merge(line, row), line)
	}
	assert.False(t, merge("git merge --no-ff done-a", jobtypes.Job{ID: "worker"}), "a row integrating nothing merges nothing")
}

func TestIntegrationMergeInALoop(t *testing.T) {
	worker := narrowLease()
	worker.Parent = "harness"
	worker.Integrates = []string{"done-a", "done-b"}
	ctx, _ := fleetFixture(t, worker)

	for _, command := range []string{
		"git merge --no-ff --no-edit done-a",
		`for b in done-a done-b; do git merge --no-ff --no-edit "$b"; done`,
		`for b in done-b; do git merge --no-ff --no-edit $b; done`,
	} {
		assert.Empty(t, denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, command), "%q", command)
	}

	for _, command := range []string{
		`for b in done-a other; do git merge --no-ff --no-edit "$b"; done`,
		`for b in $(git branch --list 'done-*'); do git merge --no-ff --no-edit "$b"; done`,
		`for b in done-*; do git merge --no-ff --no-edit "$b"; done`,
		`git merge --no-ff --no-edit "$b"`,
	} {
		assert.NotEmpty(t, denyLeaseScopedVCS(ctx, Dependencies{}, worker.ID, command), "%q", command)
	}
}

func TestIntegrationHolderMergesItsBranchesOnEveryPath(t *testing.T) {
	row := jobtypes.Job{ID: "integrate", Integrates: []string{"done-a"}}
	got := map[string]bool{}
	for _, operand := range []string{"done-a", "other"} {
		got[operand] = mergesBase(operand, "", row)
	}
	assert.Equal(t, map[string]bool{"done-a": true, "other": false}, got)
	assert.False(t, mergesBase("done-a", "", jobtypes.Job{ID: "worker"}), "a row integrating nothing merges nothing")
}
