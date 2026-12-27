package jobs

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type AuthorityModelSuite struct{ suite.Suite }

func TestAuthorityModelSuite(t *testing.T) { suite.Run(t, new(AuthorityModelSuite)) }

func (s *AuthorityModelSuite) TestEveryAuthorityIsRefused() {
	ws, err := authorityWorkspace(s.T().Context(), nil, "0123456789abcdef")
	s.Nil(ws)
	s.EqualError(err, "jobs: no workspace model is recorded for 0123456789ab")
}
