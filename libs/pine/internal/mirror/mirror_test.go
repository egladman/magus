package mirror

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"
)

type RenderSuite struct {
	suite.Suite
}

func TestRenderSuite(t *testing.T) {
	suite.Run(t, new(RenderSuite))
}

func (s *RenderSuite) TestTheCommittedCopyIsUpToDate() {
	copied, err := os.ReadFile("../../draw/gen/draw.buzz")
	s.Require().NoError(err)
	text, err := Render()
	s.Require().NoError(err)
	s.Equal(string(copied), string(text))
}
