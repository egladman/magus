package report

import (
	"context"
	"testing"
	"time"

	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/stretchr/testify/suite"
)

func run(r journal.Run) journal.Record { return journal.NewRecord(time.Now(), "inv1", r) }

type ResultRefsSuite struct{ suite.Suite }

func TestResultRefsSuite(t *testing.T) { suite.Run(t, new(ResultRefsSuite)) }

func (s *ResultRefsSuite) collect(records ...journal.Record) []RunRef {
	refs := &ResultRefs{}
	for _, r := range records {
		refs.Handle(context.Background(), r)
	}
	return refs.List()
}

func (s *ResultRefsSuite) TestNoResultsPrintNothing() {
	s.Empty(RefLines(s.collect()))
}

func (s *ResultRefsSuite) TestOneResultNamesItsRun() {
	refs := s.collect(run(journal.Run{Project: "libs/conventions", Target: "lint", Status: journal.StatusPass, Ref: "oute1d40e978ba1"}))
	s.Equal("[pass] lint libs/conventions  oute1d40e978ba1", RefLines(refs))
}

func (s *ResultRefsSuite) TestGroupsByTargetInFirstArrivalOrder() {
	refs := s.collect(
		run(journal.Run{Project: ".", Target: "go::golangci-lint", Status: journal.StatusPass, Ref: "out111111111111"}),
		run(journal.Run{Project: "console", Target: "eslint", Status: journal.StatusCached, Ref: "out222222222222"}),
		run(journal.Run{Project: "libs/termkit", Target: "go::golangci-lint", Status: journal.StatusCached, Ref: "out333333333333"}),
	)
	s.Equal(""+
		"[pass]   go::golangci-lint .             out111111111111\n"+
		"[cached] go::golangci-lint libs/termkit  out333333333333\n"+
		"\n"+
		"[cached] eslint console                  out222222222222",
		RefLines(refs))
}

func (s *ResultRefsSuite) TestARepeatedRefStaysUnderItsFirstRun() {
	refs := s.collect(
		run(journal.Run{Project: ".", Target: "build", Status: journal.StatusPass, Ref: "out111111111111"}),
		run(journal.Run{Project: ".", Target: "lint", Status: journal.StatusCached, Ref: "out111111111111"}),
	)
	s.Equal([]RunRef{{Target: "build", Project: ".", Status: "pass", Ref: "out111111111111"}}, refs)
}

func (s *ResultRefsSuite) TestSkipsEventsThatAreNotResultsOrCarryNoRef() {
	refs := s.collect(
		journal.NewRecord(time.Now(), "inv1", journal.Output{Text: "out333333333333"}),
		run(journal.Run{Project: ".", Target: "build"}),
	)
	s.Empty(refs)
}

func (s *ResultRefsSuite) TestANilCollectorListsNothing() {
	var refs *ResultRefs
	s.Nil(refs.List())
}

type ResultStatusesSuite struct{ suite.Suite }

func TestResultStatusesSuite(t *testing.T) { suite.Run(t, new(ResultStatusesSuite)) }

func (s *ResultStatusesSuite) record(target string, records ...journal.Record) *ResultStatuses {
	statuses := NewResultStatuses(target)
	for _, r := range records {
		statuses.Handle(context.Background(), r)
	}
	return statuses
}

func (s *ResultStatusesSuite) TestKeepsEachProjectsStatus() {
	statuses := s.record("ci",
		run(journal.Run{Project: "proto", Target: "ci", Status: journal.StatusPermitted}),
		run(journal.Run{Project: "console", Target: "ci", Status: journal.StatusCached}),
	)
	s.Equal(string(journal.StatusPermitted), statuses.Of("proto"))
	s.Equal(string(journal.StatusCached), statuses.Of("console"))
}

func (s *ResultStatusesSuite) TestMatchesACharmedStep() {
	statuses := s.record("bundle", run(journal.Run{Project: ".", Target: "bundle:rw", Status: journal.StatusPass}))
	s.Equal(string(journal.StatusPass), statuses.Of("."))
}

func (s *ResultStatusesSuite) TestLeavesOutADependencysResult() {
	statuses := s.record("ci", run(journal.Run{Project: "proto", Target: "lint", Status: journal.StatusFail}))
	s.Empty(statuses.Of("proto"))
}

func (s *ResultStatusesSuite) TestSkipsEventsThatAreNotResults() {
	statuses := s.record("ci", journal.NewRecord(time.Now(), "inv1", journal.Output{Project: "proto", Target: "ci"}))
	s.Empty(statuses.Of("proto"))
}

func (s *ResultStatusesSuite) TestANilCollectorReportsNothing() {
	var statuses *ResultStatuses
	s.Empty(statuses.Of("proto"))
}
