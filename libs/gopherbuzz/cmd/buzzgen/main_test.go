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

// module writes a Go module with one package and returns its folder.
func (s *CommandSuite) module() string {
	dir := s.T().TempDir()
	s.T().Setenv("GOWORK", "off")
	write := func(name, src string) {
		path := filepath.Join(dir, name)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(src), 0o644))
	}
	write("go.mod", "module example.com/m\n\ngo 1.24\n")
	write("internal/money/money.go", "package money\n\nfunc Double(n int) int { return n * 2 }\n\nfunc Later(f func()) { defer f() }\n")
	return dir
}

func (s *CommandSuite) TestRunWritesGenBesideEachPackage() {
	dir := s.module()

	s.Require().NoError(run(s.T().Context(), opts{dir: dir, patterns: []string{"./..."}}))

	module, err := os.ReadFile(filepath.Join(dir, "internal", "money", "gen", "money.buzz"))
	s.Require().NoError(err)
	s.Contains(string(module), "export fun Double(n: int) > int")
	s.Contains(string(module), "return n * 2;")
	s.Contains(string(module), "namespace money;")
	s.NotContains(string(module), "Later")
	refusals, err := os.ReadFile(filepath.Join(dir, "gen", "refusals.jsonl"))
	s.Require().NoError(err)
	s.Contains(string(refusals), `"decl":"Later"`)
	s.Contains(string(refusals), `"gap":"defer","lacks":"buzz"`)
}

func (s *CommandSuite) TestRootKeepsEachPackagesPath() {
	dir := s.module()
	root := filepath.Join(s.T().TempDir(), "mirror")

	s.Require().NoError(run(s.T().Context(), opts{dir: dir, root: root, patterns: []string{"./..."}}))

	s.FileExists(filepath.Join(root, "internal", "money", "gen", "money.buzz"))
	s.FileExists(filepath.Join(root, "gen", "refusals.jsonl"))
	s.NoDirExists(filepath.Join(dir, "internal", "money", "gen"))
}

func (s *CommandSuite) TestNamespaceKeepsPackagePaths() {
	dir := s.module()
	config := filepath.Join(dir, ".buzzgen.yaml")
	s.Require().NoError(os.WriteFile(config, []byte("version: v1alpha1\nnamespace: ledger\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "internal", "money", "slices.go"),
		[]byte("package money\nfunc Flags(n int) []bool { return make([]bool, n) }"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "totals.go"),
		[]byte("package totals\nfunc Half(n int) int { return n % 2 }"), 0o644))
	s.Require().NoError(run(s.T().Context(), opts{dir: dir, config: config, patterns: []string{"./..."}}))
	module, err := os.ReadFile(filepath.Join(dir, "internal", "money", "gen", "money.buzz"))
	s.Require().NoError(err)
	s.Contains(string(module), "namespace ledger;")
	s.Contains(string(module), `import "gen/shim"`)
	totals, err := os.ReadFile(filepath.Join(dir, "gen", "totals.buzz"))
	s.Require().NoError(err)
	s.Contains(string(totals), `import "gen/shim"`)
	helpers, err := os.ReadFile(filepath.Join(dir, "gen", "shim.buzz"))
	s.Require().NoError(err)
	s.Contains(string(helpers), "namespace ledger\\shim;")
	s.Contains(string(helpers), "fun makeSlice")
	s.Contains(string(helpers), "fun rem")
}

func (s *CommandSuite) TestShimCannotOverwritePackage() {
	dir := s.module()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, "shim.go"),
		[]byte("package shim\nfunc Flags(n int) []bool { return make([]bool, n) }"), 0o644))
	s.ErrorContains(run(s.T().Context(), opts{dir: dir, patterns: []string{"."}}), "multiple modules target gen/shim.buzz")
	s.NoFileExists(filepath.Join(dir, "gen", "shim.buzz"))
}

func (s *CommandSuite) TestRunNeedsPackages() {
	s.ErrorContains(run(s.T().Context(), opts{dir: "."}), "at least one package")
}
