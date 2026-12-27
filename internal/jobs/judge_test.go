package jobs

import (
	"os"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

type JudgeSuite struct {
	suite.Suite
	repo *testkit.Repo
	loc  Location
}

func TestJudgeSuite(t *testing.T) { suite.Run(t, new(JudgeSuite)) }

func (s *JudgeSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n"})
	s.loc = Location{StateBase: s.T().TempDir(), CacheDir: s.T().TempDir(), Root: s.repo.Root(), Actor: &job.Actor{}}
}

func (s *JudgeSuite) store() *Store { return NewStore(s.loc) }

func (s *JudgeSuite) record(judges ...judge) {
	record, err := s.store().judges()
	s.Require().NoError(err)
	s.Require().NoError(record.Update(s.T().Context(), func([]judge) []judge { return judges }))
}

func (s *JudgeSuite) TestALineRoundTripsKeepingAnUnknownMember() {
	line := `{"api_version":"magus.judge/v1alpha1","authority":"abc","binary":"sha256:1","path":"/j/magus","inputs":"sha256:2","recorded":7,"later":true}`
	var j judge
	s.Require().NoError(json.Unmarshal([]byte(line), &j))
	out, err := json.Marshal(j)
	s.Require().NoError(err)
	s.JSONEq(line, string(out))
}

func (s *JudgeSuite) TestALineOfAnotherVersionIsRefused() {
	var j judge
	s.ErrorContains(json.Unmarshal([]byte(`{"api_version":"magus.judge/v9","authority":"abc"}`), &j), "magus.judge/v9")
}

func (s *JudgeSuite) TestNoneRecordedIsNotFound() {
	_, ok, err := s.store().acceptedBuild(s.T().Context(), "abc")
	s.Require().NoError(err)
	s.False(ok)
}

func (s *JudgeSuite) TestTheLastLineWinsAndAPatchDigestIsIgnored() {
	s.record(judge{Authority: "abc", Binary: "sha256:old"})
	s.record(judge{Authority: "abc", Binary: "sha256:new"}, judge{Authority: "def", Binary: "sha256:other"})
	j, ok, err := s.store().acceptedBuild(s.T().Context(), "abc+0123abcd")
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Equal("sha256:new", j.Binary)
}

func (s *JudgeSuite) TestAnUnreadableRecordIsAnError() {
	record, err := s.store().judges()
	s.Require().NoError(err)
	s.record(judge{Authority: "abc"})
	s.Require().NoError(os.WriteFile(record.Path(), []byte("not json\n"), 0o644))
	_, _, err = s.store().acceptedBuild(s.T().Context(), "abc")
	s.Error(err)
}

func (s *JudgeSuite) TestRecordJudgeRefusesEveryRow() {
	_, err := s.store().recordJudge(s.T().Context(), job.Job{ID: "w", Authority: s.repo.Head()})
	s.Require().ErrorIs(err, types.BinaryUnvouched)
	s.ErrorContains(err, "no accepted build is recorded for "+ShortRevision(s.repo.Head()))
}

func (s *JudgeSuite) TestRecordJudgeNamesARowWithNoAuthority() {
	_, err := s.store().recordJudge(s.T().Context(), job.Job{ID: "w"})
	s.ErrorContains(err, "w records no authority")
}
