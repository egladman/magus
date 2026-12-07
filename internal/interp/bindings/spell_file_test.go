package bindings

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/project"
	"github.com/egladman/magus/spells"
)

type SpellFileSuite struct {
	suite.Suite
	name string
}

func TestSpellFileSuite(t *testing.T) { suite.Run(t, new(SpellFileSuite)) }

func (s *SpellFileSuite) SetupTest() {
	s.name = "spell-file-probe"
	project.DefaultSpellRegistry().RegisterSpell(spells.NewSpell(s.name,
		spells.WithAssets(fstest.MapFS{"lint.yml": {Data: []byte("linters: {}\n")}})))
	s.T().Cleanup(func() { project.DefaultSpellRegistry().UnregisterSpell(s.name) })
}

func (s *SpellFileSuite) TestReadsAFileBesideTheSpell() {
	body, err := spellFile(s.name, "lint.yml")
	s.Require().NoError(err)
	s.Equal("linters: {}\n", string(body))
}

func (s *SpellFileSuite) TestReadsAFileABuiltInSpellShips() {
	body, err := spellFile("go", "golangci.yml")
	s.Require().NoError(err)
	s.Contains(string(body), "linters:")
}

func (s *SpellFileSuite) TestRefusesAnUnloadedSpell() {
	_, err := spellFile("no-such-spell", "lint.yml")
	s.ErrorContains(err, `no spell "no-such-spell" is loaded`)
}

func (s *SpellFileSuite) TestRefusesAPathOutsideTheSpell() {
	_, err := spellFile(s.name, "../lint.yml")
	s.ErrorContains(err, "is not a path inside spell")
}

func (s *SpellFileSuite) TestNamesAMissingFile() {
	_, err := spellFile(s.name, "absent.yml")
	s.ErrorContains(err, "absent.yml")
}
