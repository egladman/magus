package guard

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type JudgeBuildSuite struct{ suite.Suite }

func TestJudgeBuildSuite(t *testing.T) { suite.Run(t, new(JudgeBuildSuite)) }

func (s *JudgeBuildSuite) TestEveryLeaseHasNoAcceptedJudge() {
	err := HookEnv{}.acceptedJudge(s.T().Context(), CallAuthority{Lease: "w", Revision: "abc"})
	s.ErrorIs(err, errNoAcceptedJudge)
	s.ErrorContains(err, "lease w")
}

func (s *JudgeBuildSuite) TestACallUnderNoLeaseIsNotHandedOn() {
	err := HookEnv{}.acceptedJudge(s.T().Context(), CallAuthority{})
	s.Require().Error(err)
	s.NotErrorIs(err, errNoAcceptedJudge)
}
