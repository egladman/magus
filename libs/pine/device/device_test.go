package device

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type AbilitySuite struct {
	suite.Suite
}

func TestAbilitySuite(t *testing.T) {
	suite.Run(t, new(AbilitySuite))
}

func (s *AbilitySuite) TestMissingNamesTheAbilityAndThePlatform() {
	s.EqualError(Device{Platform: "Linux"}.Missing("the clipboard"), "the clipboard is not available on Linux")
}
