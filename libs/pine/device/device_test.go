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

func (s *AbilitySuite) TestAFileThatDoesNotFitSaysWhatWould() {
	film := File{Name: "film.srt", Size: 5_000_001}
	s.Require().NoError(film.Fits(5_000_001))
	s.EqualError(film.Fits(5_000_000), "film.srt is larger than 5 MB")
	s.EqualError(film.Fits(2_450_000), "film.srt is larger than 2.4 MB")
	s.EqualError(film.Fits(64_000), "film.srt is larger than 64 KB")
	s.EqualError(film.Fits(12), "film.srt is larger than 12 bytes")
}
