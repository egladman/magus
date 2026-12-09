package container

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type NetworkSuite struct{ suite.Suite }

func TestNetworkSuite(t *testing.T) { suite.Run(t, new(NetworkSuite)) }

func (s *NetworkSuite) TestNetworkUnsetIsRefused() {
	s.Require().ErrorIs(NetworkUnset.Check(), ErrNetworkUnset)
	s.Require().ErrorContains(Network("host").Check(), `"host"`)
	s.Require().NoError(NetworkNone.Check())
	s.Require().NoError(NetworkEgress.Check())
}
