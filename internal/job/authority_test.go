package job

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

type AuthorityRulesSuite struct {
	suite.Suite
}

func TestAuthorityRulesSuite(t *testing.T) { suite.Run(t, new(AuthorityRulesSuite)) }

func (s *AuthorityRulesSuite) advance(actor job.Actor) verdict.Verdict {
	rules, err := authorityRules()
	s.Require().NoError(err)
	row := job.Job{ID: "w", State: job.StateRunning}
	integrator := job.Job{ID: "i", State: job.StateRunning, Integrates: []string{"w"}}
	v, err := rules.Authorize(s.T().Context(), advanceRequest{Principal: actor, Act: job.ActAdvance, Target: row, Detail: []job.Job{row, integrator}})
	s.Require().NoError(err)
	return v
}

func (s *AuthorityRulesSuite) TestTheRootAdvancesAnyRow() {
	s.Equal(verdict.Verdict{}, s.advance(job.Actor{}))
}

func (s *AuthorityRulesSuite) TestTheIntegratorAdvancesARowItLands() {
	s.Equal(verdict.Verdict{}, s.advance(job.Actor{Lease: "i"}))
}

func (s *AuthorityRulesSuite) TestAWorkerAdvancesNotEvenItsOwnRow() {
	v := s.advance(job.Actor{Lease: "w"})
	s.Equal(verdict.Deny, v.Decision)
	s.Equal("worker-advances", v.Rule)
	s.Contains(v.Reason, "only the root advances a row's authority, or the integrator that lands it")
	s.Equal("ask your orchestrator to make this write", v.Hint)
}

func (s *AuthorityRulesSuite) TestAnUnstampedCallerAdvancesNothing() {
	s.Equal(verdict.Deny, s.advance(job.Actor{Unstamped: true}).Decision)
}
