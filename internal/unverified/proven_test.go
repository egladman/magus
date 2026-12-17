package unverified

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

// ProvenSuite pins the proof store a read keeps its clean answers in.
type ProvenSuite struct{ suite.Suite }

func TestProvenSuite(t *testing.T) { suite.Run(t, new(ProvenSuite)) }

func (s *ProvenSuite) TestAProofIsKeptOnceAndReadBack() {
	dir := s.T().TempDir()
	p := verdict{Workspace: ".", Revision: "r1", Base: "b1", TimestampMs: time.Now().UnixMilli()}
	s.Require().NoError(rememberProof(s.T().Context(), dir, p))
	s.Require().NoError(rememberProof(s.T().Context(), dir, p))

	got, err := readProven(dir)

	s.Require().NoError(err)
	s.Equal([]verdict{p}, got)
}

func (s *ProvenSuite) TestAnExpiredProofIsNotRead() {
	dir := s.T().TempDir()
	old := verdict{Workspace: ".", Revision: "r1", Base: "b1", TimestampMs: time.Now().Add(-provenAge - time.Hour).UnixMilli()}
	s.Require().NoError(rememberProof(s.T().Context(), dir, old))

	got, err := readProven(dir)

	s.Require().NoError(err)
	s.Empty(got)
}

func (s *ProvenSuite) TestAStoreNothingWroteHoldsNoProof() {
	got, err := readProven(s.T().TempDir())

	s.Require().NoError(err)
	s.Empty(got)
}
