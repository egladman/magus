package deviation

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"
)

type LedgerSuite struct {
	suite.Suite
}

func TestLedger(t *testing.T) { suite.Run(t, new(LedgerSuite)) }

const file = `inlineliteral:
  exits:
    - {path: a/b.go, symbol: defaults, reason: "a named defaults literal"}
    - {path: a/b.go, symbol: config, reason: "read by a table"}
noThrow:
  anything: [1, 2]
`

// policy writes body as analyzers.yaml in a fresh working directory.
func (s *LedgerSuite) policy(body string) {
	s.T().Chdir(s.T().TempDir())
	s.Require().NoError(os.WriteFile(analyzersFile, []byte(body), 0o600))
}

func (s *LedgerSuite) TestReadsOneAnalyzersKey() {
	s.policy(file)
	l, err := load("inlineliteral", ".", false)
	s.Require().NoError(err)
	s.True(l.Accepts("a/b.go", "defaults"))
	s.False(l.Accepts("a/c.go", "defaults"))
	s.Equal([]Exit{
		{Path: "a/b.go", Symbol: "config", Reason: "read by a table"},
		{Path: "a/b.go", Symbol: "defaults", Reason: "a named defaults literal"},
	}, l.In("a/b.go"))
}

func (s *LedgerSuite) TestAnExitWithoutAReasonIsRefused() {
	s.policy("inlineliteral:\n  exits:\n    - {path: a.go, symbol: f}\n")
	_, err := load("inlineliteral", ".", false)
	s.ErrorContains(err, "the exit for f in a.go gives no reason")
}

func (s *LedgerSuite) TestAnUnknownFieldIsRefused() {
	s.policy("inlineliteral:\n  exits:\n    - {path: a.go, symbol: f, resaon: x}\n")
	_, err := load("inlineliteral", ".", false)
	s.ErrorContains(err, "field resaon not found")
}

func (s *LedgerSuite) TestABaselineRowIsAccepted() {
	s.policy("inlineliteral:\n  baseline:\n    - {path: a.go, symbol: f}\n")
	l, err := load("inlineliteral", ".", false)
	s.Require().NoError(err)
	s.True(l.Accepts("a.go", "f"))
	s.Equal([]Row{{Path: "a.go", Symbol: "f", Count: 1}}, l.Baseline("a.go"))
	s.Empty(l.In("a.go"))
}

func (s *LedgerSuite) TestABaselineRowKeepsItsCount() {
	s.policy("inlineliteral:\n  baseline:\n    - {path: a.go, symbol: f, count: 3}\n")
	l, err := load("inlineliteral", ".", false)
	s.Require().NoError(err)
	s.Equal([]Row{{Path: "a.go", Symbol: "f", Count: 3}}, l.Baseline("a.go"))
}

func (s *LedgerSuite) TestABaselineCountBelowOneIsRefused() {
	s.policy("inlineliteral:\n  baseline:\n    - {path: a.go, symbol: f, count: 0}\n")
	_, err := load("inlineliteral", ".", false)
	s.ErrorContains(err, "the baseline row for f in a.go counts 0: a count is 1 or more")
}

func (s *LedgerSuite) TestABaselineRowNamesASymbol() {
	s.policy("inlineliteral:\n  baseline:\n    - {path: a.go}\n")
	_, err := load("inlineliteral", ".", false)
	s.ErrorContains(err, "a baseline row needs a path and a symbol")
}

func (s *LedgerSuite) TestABaselineRowCarriesNoReason() {
	s.policy("inlineliteral:\n  baseline:\n    - {path: a.go, symbol: f, reason: later}\n")
	_, err := load("inlineliteral", ".", false)
	s.ErrorContains(err, "field reason not found")
}

func (s *LedgerSuite) TestARowBothExitAndBaselineIsRefused() {
	s.policy("inlineliteral:\n  exits:\n    - {path: a.go, symbol: f, reason: kept}\n  baseline:\n    - {path: a.go, symbol: f}\n")
	_, err := load("inlineliteral", ".", false)
	s.ErrorContains(err, "f in a.go is both an exit and a baseline row")
}

func (s *LedgerSuite) TestADuplicateBaselineRowIsRefused() {
	s.policy("inlineliteral:\n  baseline:\n    - {path: a.go, symbol: f}\n    - {path: a.go, symbol: f}\n")
	_, err := load("inlineliteral", ".", false)
	s.ErrorContains(err, "f in a.go is listed twice")
}

func (s *LedgerSuite) TestNoFileHoldsNoExits() {
	s.T().Chdir(s.T().TempDir())
	l, err := load("inlineliteral", ".", false)
	s.Require().NoError(err)
	s.Empty(l.In("a/b.go"))
}

func (s *LedgerSuite) TestNoKeyHoldsNoExits() {
	s.policy("passthrough: {}\n")
	l, err := load("inlineliteral", ".", false)
	s.Require().NoError(err)
	s.Empty(l.In("a/b.go"))
}

func (s *LedgerSuite) TestAnExitNamingAMissingFileIsALoadError() {
	s.policy(file)
	_, err := load("inlineliteral", ".", true)
	s.ErrorContains(err, "the exit for defaults names a/b.go, which is not a file under .")
}

func (s *LedgerSuite) TestABaselineRowNamingAMissingFileIsALoadError() {
	s.policy("inlineliteral:\n  baseline:\n    - {path: a/b.go, symbol: f}\n")
	_, err := load("inlineliteral", ".", true)
	s.ErrorContains(err, "the baseline row for f names a/b.go, which is not a file under .")
}
