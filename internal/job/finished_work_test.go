package job

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/job"
)

type finishedWorkSuite struct{ suite.Suite }

func TestFinishedWork(t *testing.T) { suite.Run(t, new(finishedWorkSuite)) }

func (s *finishedWorkSuite) TestSharedHeadCountsOnceAndKeepsBothJobs() {
	observations := withPlaces(job.ForkObservations{}, []workPlace{
		{Job: "first", Branch: "a", Head: "identical", Place: placeLocal, Commits: 2},
		{Job: "second", Branch: "b", Head: "identical", Place: placeLocal, Commits: 2},
	})
	s.Len(observations.FinishedBranches, 2)
	s.Len(finishedPlaces(observations.FinishedBranches), 1)
	s.Contains(ForkObservationsLine(observations), "first")
	s.Contains(ForkObservationsLine(observations), "second")
	s.Contains(observations.IntegrateRecord, "integrate-1-branches")
}

func (s *IntegratedByContentSuite) stackedWork() []job.Job {
	s.branch("parent", map[string]string{"parent.txt": "pending\n"})
	s.repo.Git("switch", "-q", "-c", "child", "parent")
	s.repo.Commit("child", map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	s.repo.Git("switch", "-q", s.main)
	rows := headed(s.repo, "parent", "child")
	rows[1].Checkpoint = tip(s.repo, "parent")
	return rows
}

func (s *IntegratedByContentSuite) pending(rows []job.Job) []Unintegrated {
	driver, why := resolveDriver(s.T().Context(), s.repo.Root())
	s.Require().NotNil(driver, why)
	placed, _, err := placeWith(s.T().Context(), driver, s.repo.Root(), rows, fresh(), time.Now())
	s.Require().NoError(err)
	return waitingIn(placed)
}

func (s *IntegratedByContentSuite) TestOnlyChildLanded() {
	rows := s.stackedWork()
	s.repo.Commit("squash child", map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	s.Equal([]Unintegrated{{Job: "parent", Branch: "parent", Commits: 1}}, s.pending(rows))
}

func (s *IntegratedByContentSuite) TestSameHeadWithDifferentCheckpoints() {
	rows := s.stackedWork()
	s.repo.Commit("child only", map[string]string{"a.txt": "a\n", "b.txt": "b\n"})
	s.Empty(s.pending(rows[1:]))
	s.forgetPlacedMain()
	rows[1].Checkpoint = ""
	s.Len(s.pending(rows[1:]), 1)
}

func (s *finishedWorkSuite) TestAnAncestorHeadFoldsIntoItsTip() {
	observations := withPlaces(job.ForkObservations{}, []workPlace{
		{Job: "parent", Branch: "parent", Head: "h1", Place: placeLocal, Commits: 1, CarriedBy: "h2"},
		{Job: "child", Branch: "child", Head: "h2", Place: placeLocal, Commits: 2},
	})
	places := finishedPlaces(observations.FinishedBranches)
	s.Len(places, 1)
	s.Contains(places[0], "child")
	s.Contains(places[0], "job child, parent")
	s.Contains(observations.IntegrateRecord, "integrate-1-branches")
}

func (s *finishedWorkSuite) TestUnrelatedHeadsStayTwoPlaces() {
	observations := withPlaces(job.ForkObservations{}, []workPlace{
		{Job: "first", Branch: "a", Head: "h1", Place: placeLocal, Commits: 1},
		{Job: "second", Branch: "b", Head: "h2", Place: placeLocal, Commits: 1},
	})
	s.Len(finishedPlaces(observations.FinishedBranches), 2)
}

func (s *finishedWorkSuite) TestShortHeadCollisionKeepsBothPlaces() {
	observations := withPlaces(job.ForkObservations{}, []workPlace{
		{Job: "first", Head: "123456789abc111", Place: placeLocal, Commits: 1},
		{Job: "second", Head: "123456789abc222", Place: placeLocal, Commits: 1},
	})
	s.Len(finishedPlaces(observations.FinishedBranches), 2)
}

func (s *IntegratedByContentSuite) TestPartialChildStillWaits() {
	rows := s.stackedWork()
	s.repo.Commit("partial", map[string]string{"a.txt": "a\n"})
	s.Len(s.pending(rows), 2)
}
