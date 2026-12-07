package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type CommandSuite struct {
	suite.Suite
}

func TestCommand(t *testing.T) { suite.Run(t, new(CommandSuite)) }

func (s *CommandSuite) TestRunWritesModulesAndRefusals() {
	dir := s.T().TempDir()
	s.T().Setenv("GOWORK", "off")
	write := func(name, src string) {
		path := filepath.Join(dir, name)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(src), 0o644))
	}
	write("go.mod", "module example.com/m\n\ngo 1.24\n")
	write("internal/money/money.go", "package money\n\nfunc Double(n int) int { return n * 2 }\n\nfunc Later(f func()) { defer f() }\n")
	out := filepath.Join(s.T().TempDir(), "out")

	s.Require().NoError(run(s.T().Context(), opts{dir: dir, out: out, patterns: []string{"./..."}}))

	module, err := os.ReadFile(filepath.Join(out, "internal", "money.buzz"))
	s.Require().NoError(err)
	s.Contains(string(module), "export fun Double(n: int) > int {\n    return n * 2;\n}")
	s.NotContains(string(module), "Later")
	refusals, err := os.ReadFile(filepath.Join(out, refusalsFile))
	s.Require().NoError(err)
	s.Contains(string(refusals), `"decl":"Later"`)
	s.Contains(string(refusals), `"gap":"defer","lacks":"buzz"`)
}

func (s *CommandSuite) TestRunNeedsOutAndPackages() {
	s.ErrorContains(run(s.T().Context(), opts{dir: ".", patterns: []string{"./..."}}), "--out")
	s.ErrorContains(run(s.T().Context(), opts{dir: ".", out: s.T().TempDir()}), "at least one package")
}
