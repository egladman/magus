package inlineliteral

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"
	"golang.org/x/tools/go/analysis/analysistest"
)

type AnalyzerSuite struct {
	suite.Suite
}

func TestAnalyzer(t *testing.T) { suite.Run(t, new(AnalyzerSuite)) }

// policy writes body as analyzers.yaml in a fresh working directory, where an
// analyzer with no module reads it. It returns the testdata directory it left.
func (s *AnalyzerSuite) policy(body string) string {
	testdata := analysistest.TestData()
	s.T().Chdir(s.T().TempDir())
	s.Require().NoError(os.WriteFile("analyzers.yaml", []byte(body), 0o600))
	return testdata
}

func (s *AnalyzerSuite) TestReportsAndInlinesEachSite() {
	testdata := s.policy("")
	analyzer, err := New(Options{MaxSites: 2})
	s.Require().NoError(err)
	analysistest.RunWithSuggestedFixes(s.T(), testdata, analyzer, "builders")
}

// TestAnExitExemptsAndAStaleOneIsReported also reports limit, a helper no
// change touches: the rule judges the whole package.
func (s *AnalyzerSuite) TestAnExitExemptsAndAStaleOneIsReported() {
	testdata := s.policy(`inlineliteral:
  exits:
    - {path: ledgered/ledgered.go, symbol: kept, reason: "named defaults"}
    - {path: ledgered/ledgered.go, symbol: gone, reason: "named defaults"}
`)
	analyzer, err := New(Options{MaxSites: 2})
	s.Require().NoError(err)
	analysistest.Run(s.T(), testdata, analyzer, "ledgered")
}

func (s *AnalyzerSuite) TestABaselineRowAbsorbsAndAStaleOneIsReported() {
	testdata := s.policy(`inlineliteral:
  baseline:
    - {path: ledgered/ledgered.go, symbol: kept}
    - {path: ledgered/ledgered.go, symbol: gone}
`)
	analyzer, err := New(Options{MaxSites: 2})
	s.Require().NoError(err)
	analysistest.Run(s.T(), testdata, analyzer, "ledgered")
}

func (s *AnalyzerSuite) TestNewRequiresMaxSites() {
	_, err := New(Options{})
	s.ErrorContains(err, "max-sites")
}
