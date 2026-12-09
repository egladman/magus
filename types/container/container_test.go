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

type DialectSuite struct{ suite.Suite }

func TestDialectSuite(t *testing.T) { suite.Run(t, new(DialectSuite)) }

func (s *DialectSuite) TestDialectUnsetIsRefused() {
	s.Require().ErrorIs(DialectUnset.Check(), ErrDialectUnset)
	s.Require().ErrorContains(Dialect("bats").Check(), `"bats"`)
	s.Equal([]string{"posix", "bash", "mksh", "zsh"}, DialectUnset.Values())
	for _, d := range []Dialect{DialectPosix, DialectBash, DialectMksh, DialectZsh} {
		s.Require().NoError(d.Check(), d)
	}
}
