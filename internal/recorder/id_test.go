package recorder

import (
	"testing"

	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/stretchr/testify/suite"
)

type InvocationIDSuite struct{ suite.Suite }

func TestInvocationIDSuite(t *testing.T) { suite.Run(t, new(InvocationIDSuite)) }

func (s *InvocationIDSuite) TestOrderAtCounterRollovers() {
	const ms = 1_800_000_000_000
	n := uint64(1)
	for range 12 { // 36^12 fits in a uint64, 36^13 overflows.
		n *= 36
		s.Less(invocationID(ms, n-1), invocationID(ms, n))
	}
	s.Less(invocationID(ms, ^uint64(0)), invocationID(ms+1, 1))
}

// One minted id names both a journal file and a session file, so the two
// validators must agree on it.
func (s *InvocationIDSuite) TestMintedIDPassesBothValidators() {
	id := NewInvocationID()
	s.True(journal.ValidInvocationID(id), id)
	s.True(session.ValidFileID(id), id)
	s.True(LooksLikeInvocationID(id), id)
}
