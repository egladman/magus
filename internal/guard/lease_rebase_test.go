package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

// PausedRebaseSuite judges a worker whose rebase stopped on a conflict, leaving HEAD detached.
type PausedRebaseSuite struct{ workerRevert }

func TestPausedRebaseSuite(t *testing.T) { suite.Run(t, new(PausedRebaseSuite)) }

func (s *PausedRebaseSuite) SetupTest() {
	s.build()
	s.worker.ID = "lease-job"
	s.Require().NoError(os.MkdirAll(filepath.Join(s.wt, "cmd", "magus"), 0o755))
	s.repo.commitFiles(s.wt, map[string]string{"cmd/magus/x.go": "package mine\n"})
	s.repo.git(s.wt, "checkout", "-q", "-b", "theirs", "origin/main")
	s.Require().NoError(os.MkdirAll(filepath.Join(s.wt, "cmd", "magus"), 0o755))
	s.repo.commitFiles(s.wt, map[string]string{"cmd/magus/x.go": "package theirs\n"})
	s.repo.git(s.wt, "checkout", "-q", "lease-job")
	// The conflict is the point: the rebase exits non-zero and stays paused.
	_ = exec.Command("git", "-C", s.wt, "rebase", "theirs").Run()
	s.Require().NoError(os.WriteFile(filepath.Join(s.wt, "cmd", "magus", "x.go"), []byte("package merged\n"), 0o644))
	s.repo.git(s.wt, "add", "cmd/magus/x.go")
	s.ledger()
}

func (s *PausedRebaseSuite) TestContinuesAbortsAndSkipsItsOwnBranch() {
	for _, command := range []string{"git rebase --continue", "git rebase --abort", "git rebase --skip"} {
		s.Empty(s.judge(command), "%q", command)
	}
}

func (s *PausedRebaseSuite) TestCommitsMidRebase() {
	s.Empty(s.judge("git commit -m resolved"))
}

func (s *PausedRebaseSuite) TestIsRefusedAnotherJobsBranchMidRebase() {
	s.worker.ID = "other-job"
	s.ledger()
	got := s.judge("git rebase --continue")
	s.Contains(got, "It rebases lease-job")
	s.NotContains(got, "no branch checked out")
}

func (s *PausedRebaseSuite) TestARemovedCheckoutIsNamedAsRemoved() {
	s.Empty(removedCheckout(s.worker), "the checkout exists")
	s.worker.CheckoutRoot = filepath.Join(s.repo.parent, "gone")
	got := removedCheckout(s.worker)
	s.Contains(got, "which was removed")
	s.Contains(got, "job exec lease-job")
}
