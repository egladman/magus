package builtin

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

type AdvanceRulesSuite struct {
	suite.Suite
}

func TestAdvanceRulesSuite(t *testing.T) { suite.Run(t, new(AdvanceRulesSuite)) }

func (s *AdvanceRulesSuite) advance(actor job.Actor) verdict.Verdict {
	rules, err := AdvanceRules()
	s.Require().NoError(err)
	row := job.Job{ID: "w", State: job.StateRunning}
	integrator := job.Job{ID: "i", State: job.StateRunning, Integrates: []string{"w"}}
	v, err := rules.Authorize(s.T().Context(), advanceRequest{Principal: actor, Act: job.ActAdvance, Target: row, Detail: []job.Job{row, integrator}})
	s.Require().NoError(err)
	return v
}

func (s *AdvanceRulesSuite) TestTheRootAdvancesAnyRow() {
	s.Equal(verdict.Verdict{}, s.advance(job.Actor{}))
}

func (s *AdvanceRulesSuite) TestTheIntegratorAdvancesARowItLands() {
	s.Equal(verdict.Verdict{}, s.advance(job.Actor{Lease: "i"}))
}

func (s *AdvanceRulesSuite) TestTheIntegratorAdvancesNotItsOwnRowUnlessItIntegratesIt() {
	s.Equal(s.workerRefused(), s.advanceOwn([]string{"w"}))
}

func (s *AdvanceRulesSuite) TestTheIntegratorAdvancesItsOwnRowWhenItIntegratesIt() {
	s.Equal(verdict.Verdict{}, s.advanceOwn([]string{"w", "i"}))
}

// advanceOwn is the verdict on integrator i advancing its own row when its live row lists integrates.
func (s *AdvanceRulesSuite) advanceOwn(integrates []string) verdict.Verdict {
	rules, err := AdvanceRules()
	s.Require().NoError(err)
	own := job.Job{ID: "i", State: job.StateRunning, Integrates: integrates}
	v, err := rules.Authorize(s.T().Context(), advanceRequest{Principal: job.Actor{Lease: "i"}, Act: job.ActAdvance, Target: own, Detail: []job.Job{own}})
	s.Require().NoError(err)
	return v
}

func (s *AdvanceRulesSuite) TestAWorkerAdvancesNotEvenItsOwnRow() {
	s.Equal(s.workerRefused(), s.advance(job.Actor{Lease: "w"}))
}

func (s *AdvanceRulesSuite) TestAnUnstampedCallerAdvancesNothing() {
	s.Equal(s.workerRefused(), s.advance(job.Actor{Unstamped: true}))
}

// workerRefused is the verdict every caller but the root and the integrator gets.
func (s *AdvanceRulesSuite) workerRefused() verdict.Verdict {
	return verdict.Verdict{
		Decision: verdict.Deny,
		Reason:   "only the root advances a row's authority, or the integrator that lands it, and a worker that moved its own would approve its own work",
		Rule:     "worker-advances",
		Hint:     "ask your orchestrator to make this write",
	}
}
