package guard

import (
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/stretchr/testify/suite"
)

// LeasedSessionStopSuite pins a stop by a session that took a row with `job exec`.
// Its lease makes it a worker, so its stop is settled as a worker's.
type LeasedSessionStopSuite struct {
	suite.Suite
	store  *jobs.Store
	holder jobs.Caller
}

func TestLeasedSessionStopSuite(t *testing.T) {
	suite.Run(t, new(LeasedSessionStopSuite))
}

func (s *LeasedSessionStopSuite) SetupTest() {
	t := s.T()
	root := t.TempDir()
	commitCheckout(t, root)
	s.store = jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), Root: root, CacheDir: t.TempDir(), Actor: &jobtypes.Actor{}})
	_, err := s.store.Update(t.Context(), "w", func(row *jobtypes.Job) { *row = jobtypes.Job{ID: "w", State: jobtypes.StateDeclared} })
	s.Require().NoError(err)
	_, err = s.store.Exec(t.Context(), "w")
	s.Require().NoError(err)
	s.holder = jobs.Caller{Host: "claude-code", Session: "3d1f7c52-9a4b-4e0e-8c21-5b7f0e6a9d14"}
	s.Require().NoError(s.store.Bind(s.holder, "w"))
}

func (s *LeasedSessionStopSuite) holderStopped() int64 {
	rows, err := s.store.List(s.T().Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	s.Require().NoError(err)
	s.Require().Len(rows, 1)
	return rows[0].HolderStopped
}

func (s *LeasedSessionStopSuite) boundedRun() string {
	const search = `cd ~/.claude/projects; grep -rhoE 'denied' --include='*.jsonl' . | sort | uniq -c`
	const check = `./magus --root /repos/w job exec --timeout 30m -- ./magus run go-test .`
	return writeTranscript(s.T(), strings.Replace(bgSearchCall, search, check, 1), bgSearchResult)
}

func (s *LeasedSessionStopSuite) TestAStopWithNothingRunningIsStamped() {
	_, err := endStoppedSession(s.T().Context(), s.store, s.holder, rootStop(s.T(), writeTranscript(s.T())), "", verdict.Judgment{})
	s.Require().NoError(err)
	s.NotZero(s.holderStopped())
	s.False(s.store.Binding(s.holder).Gone, "a session's stop is a pause")
}

func (s *LeasedSessionStopSuite) TestAStopWaitingOnItsBoundedRunIsNotStamped() {
	_, err := endStoppedSession(s.T().Context(), s.store, s.holder, rootStop(s.T(), s.boundedRun()), "", verdict.Judgment{})
	s.Require().NoError(err)
	s.Zero(s.holderStopped())
}

func (s *LeasedSessionStopSuite) TestARefusedStopIsNotStamped() {
	_, err := endStoppedSession(s.T().Context(), s.store, s.holder, rootStop(s.T(), writeTranscript(s.T())), "", verdict.Judgment{Decision: verdict.Deny})
	s.Require().NoError(err)
	s.Zero(s.holderStopped())
}

func (s *LeasedSessionStopSuite) TestHolderStateReadsTheStopStamp() {
	now := time.Unix(1_800_000_000, 0)
	running := jobtypes.Job{ID: "w", State: jobtypes.StateRunning}
	s.Equal("working", HolderState("", running, now))

	running.HolderStopped = now.Unix()
	s.Equal("stopped at 2027-01-15T08:00:00Z with nothing filed", HolderState("", running, now))

	s.Equal("filed", HolderState("", jobtypes.Job{ID: "w", State: jobtypes.StateExited, HolderStopped: now.Unix()}, now))
}

func (s *LeasedSessionStopSuite) TestTheWaitNamesTheRunAndItsDeadline() {
	started := bgTime(s.T(), "2026-10-13T11:37:41.120Z")
	wait, ok := stopWait(rootStop(s.T(), s.boundedRun()), "", started.Add(time.Minute))
	s.Require().True(ok)
	s.Equal(started.Add(30*time.Minute), wait.Deadline)
	s.Contains(wait.String(), "job exec --timeout 30m")
}
