package buzzgen

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type InterfacesSuite struct{ lowering }

func TestInterfaces(t *testing.T) { suite.Run(t, new(InterfacesSuite)) }

func (s *InterfacesSuite) TestInterfaceDeclarationRefuses() {
	s.refuses("type Shape interface{ Area() int }", gapInterfaceType, "interface Shape")
}
