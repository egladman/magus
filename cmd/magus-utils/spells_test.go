package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type SpellsSuite struct {
	suite.Suite
}

func TestSpellsSuite(t *testing.T) { suite.Run(t, new(SpellsSuite)) }

func (s *SpellsSuite) TestSpellsRequiresARoot() {
	s.Require().Error(scribe("spells")(nil))
}

func (s *SpellsSuite) TestSpellsWritesUnderTheRoot() {
	root := s.T().TempDir()
	for _, name := range []string{"json", "toml", "yaml"} {
		src, err := os.ReadFile(filepath.Join("..", "..", "libs", "spell", name, "spell.go"))
		s.Require().NoError(err)
		dir := filepath.Join(root, "libs", "spell", name)
		s.Require().NoError(os.MkdirAll(dir, 0o755))
		s.Require().NoError(os.WriteFile(filepath.Join(dir, "spell.go"), src, 0o644))
	}

	s.Require().NoError(scribe("spells")([]string{"-root", root}))

	s.FileExists(filepath.Join(root, "libs", "spell", "yaml", "gen", "yaml.buzz"))
	s.FileExists(filepath.Join(root, "libs", "spell", "gen", "catalog", "catalog.go"))
}
