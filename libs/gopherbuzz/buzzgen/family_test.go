package buzzgen

import (
	"go/ast"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// lowering is what a family's suite lowers and runs Go with.
type lowering struct {
	suite.Suite
}

// refuses lowers decls, the declarations of a package p, and requires a
// refusal of gap whose message holds message.
func (s *lowering) refuses(decls string, gap Gap, message string) {
	refusals := s.generate(map[string]string{"p/p.go": "package p\n\n" + decls + "\n"}, "p")["p"].Refusals
	var seen []string
	for _, r := range refusals {
		if r.Gap == gap && strings.Contains(r.Message, message) {
			return
		}
		seen = append(seen, r.String())
	}
	s.Failf("no such refusal", "want %q under %s, got:\n%s", message, gap.Name, strings.Join(seen, "\n"))
}

// probeDriver is the Buzz that runs a lowered Probe and exports its text.
const probeDriver = "import \"probe/gen/probe\";\nexport final got = probe\\Probe();\n"

// agree lowers src, a package probe with a func Probe() string. Probe
// must return the same text in Buzz as in Go.
func (s *lowering) agree(src string) {
	s.agreeAcross(map[string]string{"probe/probe.go": src}, "probe")
}

// agreeAcross is agree for pkgs, written as files, one of them probe.
func (s *lowering) agreeAcross(files map[string]string, pkgs ...string) {
	modules := s.generate(files, pkgs...)
	for _, pkg := range pkgs {
		s.Require().Empty(modules[pkg].Refusals, "%s", pkg)
	}
	got := s.run(modules, probeDriver)
	want, err := s.goRun(files)
	s.Require().NoError(err, "%s", want)
	s.Equal(want, got, "%s", modules["probe"].Source)
}

// goProbe builds src with the Go toolchain and returns what Probe returns.
func (s *lowering) goProbe(src string) string {
	out, err := s.goRun(map[string]string{"probe/probe.go": src})
	s.Require().NoError(err, "%s", out)
	return out
}

// goRun builds files, a module example.com/m with a package probe, and
// returns what Probe printed and how the run ended.
func (s *lowering) goRun(files map[string]string) (string, error) {
	dir := s.T().TempDir()
	all := map[string]string{
		"go.mod":  "module example.com/m\n\ngo 1.24\n",
		"main.go": "package main\n\nimport (\n\t\"os\"\n\n\t\"example.com/m/probe\"\n)\n\nfunc main() { os.Stdout.WriteString(probe.Probe()) }\n",
	}
	maps.Copy(all, files)
	for name, text := range all {
		path := filepath.Join(dir, name)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(text), 0o644))
	}
	cmd := exec.CommandContext(s.T().Context(), "go", "run", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

type FamilySuite struct {
	suite.Suite
}

func TestFamily(t *testing.T) { suite.Run(t, new(FamilySuite)) }

// A fan-out row is a family's own two files, so each family has both.
func (s *FamilySuite) TestEveryFamilyHasItsFileAndItsSuite() {
	for _, name := range familyNames() {
		s.FileExists(name + ".go")
		s.FileExists(name + "_test.go")
	}
}

func (s *FamilySuite) TestTwoFamiliesClaimingOneKeyPanic() {
	rule := func(*fn, *ast.CallExpr) (callText, error) { return callText{}, nil }
	s.Panics(func() {
		indexFamilies([]family{
			{name: "a", calls: map[string]stdRule{"x.Y": rule}},
			{name: "b", calls: map[string]stdRule{"x.Y": rule}},
		})
	})
}

func (s *FamilySuite) TestOneNameListedTwicePanics() {
	s.Panics(func() { indexFamilies([]family{{name: "a"}, {name: "a"}}) })
}

func (s *FamilySuite) TestSupportHoldsWhatIsUsedAndWhatThatNeeds() {
	src := supportSource(map[string]bool{"strconv": true})
	s.Contains(src, "fun atoi(")
	s.Contains(src, "object Error", "strconv's support raises errors")
	s.NotContains(src, "fun decodeRune(")
}

func (s *FamilySuite) TestSupportIsTheSameTextEveryTime() {
	used := map[string]bool{"runes": true, "fmt": true, "collections": true}
	s.Equal(supportSource(used), supportSource(used))
}
