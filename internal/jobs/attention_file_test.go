package jobs

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

type attentionFileSuite struct {
	suite.Suite
	loc Location
}

func TestAttentionFile(t *testing.T) { suite.Run(t, new(attentionFileSuite)) }

func (s *attentionFileSuite) SetupTest() {
	root, _ := attentionRoot(s.T())
	s.loc = tempLocation(s.T(), root)
}

func (s *attentionFileSuite) TestFileEmittedStubKeepsTheEmission() {
	_, err := EmitAttention(s.T().Context(), s.loc, Emission{Raise: &types.AttentionRaise{Summary: "which name?"}}, io.Discard)
	s.Require().NoError(err)
	before, err := PendingAttention(s.T().Context(), s.loc.Root)
	s.Require().NoError(err)
	s.Require().Len(before, 1)
	run := func(context.Context, string) (job.CapturedRun, error) { return job.CapturedRun{}, nil }
	by := AttentionCaller{Origin: job.Origin{EntryPoint: job.EntryPointHook}, Lease: "fleet/a", LeaseFrom: job.LeaseSourceBinding}

	_, err = FileEmitted(s.T().Context(), s.loc, before[0].Nonce, by, run)

	s.Require().EqualError(err, "filing an emission is not built yet, so it stays listed as unverified")
	after, err := PendingAttention(s.T().Context(), s.loc.Root)
	s.Require().NoError(err)
	s.Equal(before, after)
	s.Empty(openRequestIDs(s.T(), s.loc.Root))
}
