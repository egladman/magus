package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type InitSuite struct{ lowering }

func TestInit(t *testing.T) { suite.Run(t, new(InitSuite)) }

func (s *InitSuite) TestPackageInitRefuses() {
	s.refuses("var n int\n\nfunc init() { n = 1 }", gapInit, "package init")
}
