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
	s.Equal(s.workerRefused(), s.advance(job.Actor{Lease: "w"}))
}

func (s *AuthorityRulesSuite) TestAnUnstampedCallerAdvancesNothing() {
	s.Equal(s.workerRefused(), s.advance(job.Actor{Unstamped: true}))
}

// workerRefused is the verdict every caller but the root and the integrator gets.
func (s *AuthorityRulesSuite) workerRefused() verdict.Verdict {
	return verdict.Verdict{
		Decision: verdict.Deny,
		Reason:   "only the root advances a row's authority, or the integrator that lands it, and a worker that moved its own would approve its own work",
		Rule:     "worker-advances",
		Hint:     "ask your orchestrator to make this write",
	}
}
