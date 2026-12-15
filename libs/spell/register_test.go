package spell

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type RegisterSuite struct {
	suite.Suite
}

func TestRegisterSuite(t *testing.T) { suite.Run(t, new(RegisterSuite)) }

func (s *RegisterSuite) TestRegistersByDirectory() {
	r := Registry{}
	entry := Entry{File: "c/register.go", Name: "native", Namespace: "c"}

	s.Require().NoError(r.register(entry))

	s.Equal(Registry{"c": entry}, r)
}

func (s *RegisterSuite) TestRefusesASecondSpellInOneDirectory() {
	r := Registry{}
	s.Require().NoError(r.register(Entry{File: "a/custom.buzz", Name: "tool"}))

	err := r.register(Entry{File: "a/register.go", Name: "duplicate"})

	s.Require().ErrorContains(err, "a/custom.buzz and a/register.go both declare the spell in a")
	s.Equal("a/custom.buzz", r["a"].File)
}

func (s *RegisterSuite) TestRefusesANilRegistry() {
	var r Registry

	s.Require().ErrorContains(r.register(Entry{File: "a/x.buzz", Name: "tool"}), "nil spell registry")
}

func (s *RegisterSuite) TestRefusesAnEntryWithoutANameOrRelativeFile() {
	r := Registry{}

	s.Require().Error(r.register(Entry{File: "a/x.buzz"}))
	s.Require().Error(r.register(Entry{File: ".", Name: "tool"}))
	s.Require().Error(r.register(Entry{File: "/abs/x.buzz", Name: "tool"}))
}

func (s *RegisterSuite) TestAGeneratedEntryRegistersForTheDirectoryAboveGen() {
	r := Registry{}

	s.Require().NoError(r.register(Entry{File: "json/gen/json.buzz", Name: "json", Namespace: "json"}))
	s.Contains(r, "json")
}

func (s *RegisterSuite) TestAGeneratedFileMustBeNamedForItsNamespace() {
	r := Registry{}

	err := r.register(Entry{File: "json/gen/other.buzz", Name: "json", Namespace: "json"})

	s.Require().ErrorContains(err, "generated name must match namespace")
}
