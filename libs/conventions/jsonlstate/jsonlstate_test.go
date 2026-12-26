package jsonlstate

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
	"golang.org/x/tools/go/analysis/analysistest"
)

type AnalyzerSuite struct {
	suite.Suite
}

func TestAnalyzerSuite(t *testing.T) {
	suite.Run(t, new(AnalyzerSuite))
}

func (s *AnalyzerSuite) options() Options {
	return Options{
		StateRoots:    []string{"a.stateDir"},
		StateSegments: []string{".magus"},
		StateFields:   []string{"a.store.path"},
		Writers:       []string{"a.writeAtomic"},
		Marshalers:    []string{"a.mustMarshal"},
	}
}

// policy writes body as analyzers.yaml in a fresh working directory, where an
// analyzer with no module reads it. It returns the testdata directory it left.
func (s *AnalyzerSuite) policy(body string) string {
	testdata := analysistest.TestData()
	s.T().Chdir(s.T().TempDir())
	s.Require().NoError(os.WriteFile("analyzers.yaml", []byte(body), 0o600))
	return testdata
}

// TestReportsWholeDocumentWrites judges every function of the package, with no
// change to measure.
func (s *AnalyzerSuite) TestReportsWholeDocumentWrites() {
	testdata := s.policy("")
	analyzer, err := New(s.options())
	s.Require().NoError(err)
	analysistest.Run(s.T(), testdata, analyzer, "a")
}

func (s *AnalyzerSuite) TestABaselineRowAbsorbsAndAStaleOneIsReported() {
	testdata := s.policy(`jsonlstate:
  baseline:
    - {path: a/a.go, symbol: rewriteUnderRoot}
    - {path: a/a.go, symbol: gone}
    - {path: a/a.go, symbol: renameIntoPlace, count: 1}
`)
	analyzer, err := New(s.options())
	s.Require().NoError(err)
	var writes, stale, over int
	for _, r := range analysistest.Run(discard{}, testdata, analyzer, "a") {
		for _, d := range r.Diagnostics {
			if strings.Contains(d.Message, "renameIntoPlace holds 2 and its baseline row allows 1") {
				over++
			}
			switch {
			case strings.Contains(d.Message, "rewrites a whole JSON document"):
				writes++
			case strings.Contains(d.Message, "the baseline row for gone in a/a.go names nothing this rule reports"):
				stale++
			default:
				s.Fail("unexpected diagnostic", d.Message)
			}
		}
	}
	s.Equal(4, writes, "the six writes less rewriteUnderRoot's and one of renameIntoPlace's two")
	s.Equal(1, over)
	s.Equal(1, stale)
}

// discard drops analysistest's verdict: the want comments expect every write.
type discard struct{}

func (discard) Errorf(string, ...any) {}

func (s *AnalyzerSuite) TestNewNeedsAStatePath() {
	_, err := New(Options{})
	s.Require().ErrorContains(err, "no state-roots")
}

func (s *AnalyzerSuite) TestNewRejectsAMalformedRoot() {
	opts := s.options()
	opts.StateRoots = []string{"stateDir"}
	_, err := New(opts)
	s.Require().ErrorContains(err, "is not <import path>.<name>")
}

func (s *AnalyzerSuite) TestNewRejectsAMalformedField() {
	opts := s.options()
	opts.StateFields = []string{"a.store"}
	_, err := New(opts)
	s.Require().ErrorContains(err, "<import path>.<type>.<field>")
}

func (s *AnalyzerSuite) TestNewRejectsAnEmptySegment() {
	opts := s.options()
	opts.StateSegments = []string{""}
	_, err := New(opts)
	s.Require().ErrorContains(err, "empty state segment")
}
