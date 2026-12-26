package blankerror

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	"golang.org/x/tools/go/analysis/analysistest"
)

type AnalyzerSuite struct {
	suite.Suite
}

func TestBlankError(t *testing.T) {
	suite.Run(t, new(AnalyzerSuite))
}

// finding is one diagnostic by line.
type finding struct {
	line    int
	message string
}

// run analyzes testdata/src/a with body as the analyzers.yaml of a fresh
// working directory.
func (s *AnalyzerSuite) run(body string) []finding {
	testdata, err := filepath.Abs("testdata")
	s.Require().NoError(err)
	s.T().Chdir(s.T().TempDir())
	s.Require().NoError(os.WriteFile("analyzers.yaml", []byte(body), 0o600))
	analyzer, err := New(Options{})
	s.Require().NoError(err)
	var got []finding
	for _, r := range analysistest.Run(discard{}, testdata, analyzer, "a") {
		for _, d := range r.Diagnostics {
			got = append(got, finding{line: r.Pass.Fset.Position(d.Pos).Line, message: d.Message})
		}
	}
	return got
}

// flagged lists the lines of a.go that drop an error with no reason, except
// those inside the functions skip names.
func (s *AnalyzerSuite) flagged(skip ...string) []int {
	src, err := os.ReadFile(filepath.Join("testdata", "src", "a", "a.go"))
	s.Require().NoError(err)
	var want []int
	skipping := false
	for i, line := range strings.Split(string(src), "\n") {
		if strings.HasPrefix(line, "func ") {
			skipping = false
			for _, name := range skip {
				skipping = skipping || strings.HasPrefix(line, "func "+name+"(")
			}
		}
		if !skipping && strings.Contains(line, `"flagged"`) {
			want = append(want, i+1)
		}
	}
	return want
}

func lines(fs []finding) []int {
	var out []int
	for _, f := range fs {
		out = append(out, f.line)
	}
	return out
}

func (s *AnalyzerSuite) TestEveryReasonlessBlankErrorIsReported() {
	s.Equal(s.flagged(), lines(s.run("")))
}

func (s *AnalyzerSuite) TestABaselineRowAbsorbsAndAStaleOneIsReported() {
	want := s.flagged("untouched")
	got := s.run(`blankerror:
  baseline:
    - {path: a/a.go, symbol: untouched}
    - {path: a/a.go, symbol: gone}
`)
	s.Require().NotEmpty(got)
	s.Equal(1, got[len(got)-1].line)
	s.Contains(got[len(got)-1].message, "the baseline row for gone in a/a.go names nothing this rule reports")
	s.Equal(want, lines(got[:len(got)-1]))
}

// discard takes analysistest's verdict out of the run: a want comment would
// share the line with the site and count as its reason.
type discard struct{}

func (discard) Errorf(string, ...any) {}
