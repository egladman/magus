package job

import (
	"testing"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/suite"
)

type ClaimCapSuite struct {
	suite.Suite
	defaults config.Jobs
}

func TestClaimCapSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ClaimCapSuite))
}

func (s *ClaimCapSuite) SetupTest() {
	s.defaults = config.Defaults().Jobs
}

func (s *ClaimCapSuite) TestDefaultIsTen() {
	s.Equal(10, s.defaults.MaxClaims)
}

func (s *ClaimCapSuite) TestJobWithNoCapTakesMagusDefault() {
	limit, err := claimCap(job.Job{ID: "a"}, s.defaults)
	s.Require().NoError(err)
	s.Equal(10, limit.Max)
	s.Equal("jobs.max_claims, magus's default of 10, since a sets no max_claims; raise it in magus.yaml", limit.Source)
}

func (s *ClaimCapSuite) TestJobWithNoCapTakesWorkspaceSetting() {
	limit, err := claimCap(job.Job{ID: "a"}, config.Jobs{MaxClaims: 25})
	s.Require().NoError(err)
	s.Equal(25, limit.Max)
	s.Equal("jobs.max_claims, since a sets no max_claims; raise it in magus.yaml", limit.Source)
}

func (s *ClaimCapSuite) TestJobCapWinsOverWorkspaceSetting() {
	limit, err := claimCap(job.Job{ID: "a", MaxClaims: 7}, config.Jobs{MaxClaims: 25})
	s.Require().NoError(err)
	s.Equal(claimLimit{Max: 7, Source: "max_claims on job a; raise it up to jobs.max_claims, 25"}, limit)
}

func (s *ClaimCapSuite) TestJobCapPastWorkspaceSettingIsRefused() {
	_, err := claimCap(job.Job{ID: "a", MaxClaims: 26}, config.Jobs{MaxClaims: 25})
	s.Require().Error(err)
	s.Equal("26 claims (max_claims on job a) is past the ceiling of 25 (jobs.max_claims in magus.yaml)", err.Error())
}

func (s *ClaimCapSuite) TestUnreadConfigIsRefusedNotUnlimited() {
	_, err := claimCap(job.Job{ID: "a", MaxClaims: 7}, config.Jobs{})
	s.Require().Error(err)
	s.Contains(err.Error(), "jobs.max_claims is 0, so nothing caps the claims of job a")
}

func (s *ClaimCapSuite) TestForkWithNoConfigLeavesTheRefusalToTheClaim() {
	s.Empty(claimCeilingProblems(job.Job{ID: "a", MaxClaims: 7}, config.Jobs{}))
}

func (s *ClaimCapSuite) TestForkPastCeilingIsAProblem() {
	s.Empty(claimCeilingProblems(job.Job{ID: "a", MaxClaims: 10}, s.defaults))
	s.Empty(claimCeilingProblems(job.Job{ID: "a"}, s.defaults))

	err := claimCeilingProblems(job.Job{ID: "a", MaxClaims: 11}, s.defaults).Error()
	s.Require().ErrorIs(err, types.JobForkLimitExceeded)
	s.Contains(err.Error(), "11 claims (max_claims on job a)")
	s.Contains(err.Error(), "ceiling of 10 (jobs.max_claims in magus.yaml)")
}
