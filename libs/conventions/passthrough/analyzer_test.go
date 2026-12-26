package passthrough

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
	analyzer, err := New(Options{MaxSites: 2, MaxRepeatedText: 20})
	s.Require().NoError(err)
	analysistest.RunWithSuggestedFixes(s.T(), testdata, analyzer, "calls")
}

func (s *AnalyzerSuite) TestAnExitExemptsAndAStaleOneIsReported() {
	testdata := s.policy(`passthrough:
  exits:
    - {path: exited/exited.go, symbol: a, reason: fixture}
    - {path: exited/exited.go, symbol: gone, reason: fixture}
`)
	analyzer, err := New(Options{MaxSites: 2})
	s.Require().NoError(err)
	analysistest.Run(s.T(), testdata, analyzer, "exited")
}

func (s *AnalyzerSuite) TestABaselineRowAbsorbsAndAStaleOneIsReported() {
	testdata := s.policy(`passthrough:
  baseline:
    - {path: exited/exited.go, symbol: a}
    - {path: exited/exited.go, symbol: gone}
`)
	analyzer, err := New(Options{MaxSites: 2})
	s.Require().NoError(err)
	analysistest.Run(s.T(), testdata, analyzer, "exited")
}

func (s *AnalyzerSuite) TestAHelperNoChangeTouchesIsReported() {
	testdata := s.policy("")
	analyzer, err := New(Options{MaxSites: 2})
	s.Require().NoError(err)
	analysistest.Run(s.T(), testdata, analyzer, "scoped")
}

func (s *AnalyzerSuite) TestNewRequiresMaxSites() {
	_, err := New(Options{})
	s.ErrorContains(err, "max-sites")
}
