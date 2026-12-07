package buzzgen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

// agree lowers src, a package probe with a func Probe() string. Probe
// must return the same text in Buzz as in Go.
func (s *lowering) agree(src string) {
	modules := s.generate(map[string]string{"probe/probe.go": src}, "probe")
	s.Require().Empty(modules["probe"].Refusals)
	got := s.run(modules, "import \"probe/gen/probe\";\nexport final got = probe\\Probe();\n")
	s.Equal(s.goProbe(src), got, "%s", modules["probe"].Source)
}

// goProbe builds src with the Go toolchain and returns what Probe returns.
func (s *lowering) goProbe(src string) string {
	dir := s.T().TempDir()
	files := map[string]string{
		"go.mod":         "module example.com/m\n\ngo 1.24\n",
		"probe/probe.go": src,
		"main.go":        "package main\n\nimport (\n\t\"os\"\n\n\t\"example.com/m/probe\"\n)\n\nfunc main() { os.Stdout.WriteString(probe.Probe()) }\n",
	}
	for name, text := range files {
		path := filepath.Join(dir, name)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, []byte(text), 0o644))
	}
	cmd := exec.CommandContext(s.T().Context(), "go", "run", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	out, err := cmd.CombinedOutput()
	s.Require().NoError(err, "%s", out)
	return string(out)
}
