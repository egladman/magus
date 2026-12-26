package doctor

import (
	"fmt"
	"testing"

	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types/check"
	"github.com/stretchr/testify/suite"
)

type JobHeadsSuite struct {
	suite.Suite
	repo  *testkit.Repo
	loose string
}

func TestJobHeadsSuite(t *testing.T) {
	suite.Run(t, new(JobHeadsSuite))
}

// SetupTest makes a commit no ref reaches, as a removed checkout leaves one.
func (s *JobHeadsSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n"})
	s.loose = s.repo.Git("commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "job work")
}

func (s *JobHeadsSuite) check(rows ...jobtypes.Job) check.Check {
	_, store := ledgerIn(s.T(), s.repo.Root())
	for _, row := range rows {
		seed(s.T(), store, row)
	}
	return checkJobHeads(s.T().Context(), place(s.T(), "", s.repo.Root()))
}

func (s *JobHeadsSuite) TestAHeadNoRefHoldsFailsNamingTheJob() {
	got := s.check(jobtypes.Job{ID: "w", State: jobtypes.StateNoReturn, Head: s.loose})
	s.Equal(check.Fail, got.Status, got.Message)
	s.Contains(got.Message, "w at "+s.loose[:12])
	s.Contains(got.Details, fmt.Sprintf(`git update-ref refs/magus/jobs/w %s ""`, s.loose))
}

func (s *JobHeadsSuite) TestAPinnedHeadPasses() {
	s.repo.Git("update-ref", "refs/magus/jobs/w", s.loose)
	got := s.check(jobtypes.Job{ID: "w", State: jobtypes.StateNoReturn, Head: s.loose})
	s.Equal(check.OK, got.Status, got.Message)
}

func (s *JobHeadsSuite) TestAHeadTheStoreLostFails() {
	lost := "0123456789abcdef0123456789abcdef01234567"
	got := s.check(jobtypes.Job{ID: "w", State: jobtypes.StateNoReturn, Head: lost})
	s.Equal(check.Fail, got.Status, got.Message)
	s.Contains(got.Message, "w at 0123456789ab")
}

func (s *JobHeadsSuite) TestALandedRowIsNotAskedAfter() {
	_, store := ledgerIn(s.T(), s.repo.Root())
	seed(s.T(), store, jobtypes.Job{ID: "w", State: jobtypes.StateNoReturn, Head: s.loose})
	s.Require().NoError(store.Rewrite(s.T().Context(), func(f *jobtypes.Rows) error {
		f.Jobs[0].Landed = true
		return nil
	}))
	got := checkJobHeads(s.T().Context(), place(s.T(), "", s.repo.Root()))
	s.Equal(check.OK, got.Status, got.Message)
}

func (s *JobHeadsSuite) TestABranchHeadPasses() {
	got := s.check(jobtypes.Job{ID: "w", State: jobtypes.StateNoReturn, Head: s.repo.Head()})
	s.Equal(check.OK, got.Status, got.Message)
}
