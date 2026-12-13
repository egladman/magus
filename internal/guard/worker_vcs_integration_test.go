//go:build integration

package guard

import (
	"context"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// LeasedMergeHookSuite drives a non-fast-forward merge of main through Judge, in a
// checkout whose branch and main have each moved on.
type LeasedMergeHookSuite struct {
	suite.Suite
	layers ctxLayers
	repo   worktreeRepo
	own    string
	worker jobtypes.Job
}

func TestLeasedMergeHookSuite(t *testing.T) { suite.Run(t, new(LeasedMergeHookSuite)) }

func (s *LeasedMergeHookSuite) testContext() context.Context { return s.layers.of(s.T()) }

func (s *LeasedMergeHookSuite) SetupTest() {
	s.repo = newWorktreeRepository(s.T())
	s.own = s.repo.add("lease-job")
	s.repo.commit(s.own)
	s.repo.commitFiles(s.repo.origin.Root(), map[string]string{"main.txt": "main\n"})
	s.repo.git(s.own, "fetch", "-q", "origin")
	s.worker = narrowLease()
	s.worker.ID = "lease-job"
	s.worker.Parent = "orchestrator"
	s.worker.Authority = "rev-a"
	s.worker.CheckoutRoot = s.own
	s.worker.Worktree = &jobtypes.Worktree{Root: s.own}
}

func (s *LeasedMergeHookSuite) ledger() {
	s.layers, _ = fleetLayers(s.T(), s.worker)
	s.layers = append(s.layers, snapshotLayer(jobs.Snapshot{Rows: []jobtypes.Job{s.worker}}))
}

func (s *LeasedMergeHookSuite) judge(lease, line string) verdict.Judgment {
	return Judge(s.testContext(), Dependencies{}, Request{Input: line, Dir: s.own, Session: "s", Host: "test-host", Form: "sh", Lease: lease})
}

func (s *LeasedMergeHookSuite) TestALeasedWorkerMergesItsBase() {
	s.ledger()
	got := s.judge(s.worker.ID, "git merge --no-edit origin/main")
	s.Require().NotEqual(verdict.Deny, got.Decision, got.Reason)
	s.repo.git(s.own, "merge", "--no-edit", "origin/main")
	s.Len(strings.Fields(s.repo.origin.Git("-C", s.own, "rev-list", "--parents", "-n1", "HEAD")), 3, "the merge did not fast-forward")
}

func (s *LeasedMergeHookSuite) TestALeasedIntegratorMergesABranchItIntegrates() {
	done := s.repo.add("done")
	s.repo.commit(done)
	s.worker.Integrates = []string{"done"}
	s.ledger()
	got := s.judge(s.worker.ID, "git merge --no-ff --no-edit done")
	s.Require().NotEqual(verdict.Deny, got.Decision, got.Reason)
}

func (s *LeasedMergeHookSuite) TestAnUnleasedSessionIsRefused() {
	s.ledger()
	got := s.judge("", "git merge --no-edit origin/main")
	s.Equal(ruledAs(verdict.Deny, string(denyRuleAgentAuthoring)), judgedAs(got), got.Reason)
}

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
