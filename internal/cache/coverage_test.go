package cache

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type CoverageSuite struct {
	suite.Suite
	now int64
}

func TestCoverage(t *testing.T) { suite.Run(t, new(CoverageSuite)) }

func (s *CoverageSuite) SetupTest() { s.now = time.Now().UnixMilli() }

// dirty is a passing dirty run that ran for the ten seconds before now.
func (s *CoverageSuite) dirty() OutputDescriptor {
	return OutputDescriptor{Ref: "out1", Key: "k1", Project: ".", Target: "test", Revision: "r1", Dirty: true, TimestampMs: s.now, DurationMs: 10_000}
}

func (s *CoverageSuite) record(c *Cache, edited map[string]EditedFile, identified bool) []Coverage {
	s.Require().NoError(c.RecordCoverage(s.T().Context(), edited, identified))
	lines, err := ReadCoverage(c.store)
	s.Require().NoError(err)
	return lines
}

func (s *CoverageSuite) TestARunNamesTheContentOfEachEditItKeyedOn() {
	c := &Cache{store: s.T().TempDir()}
	c.queueCoverage(s.dirty(), []string{"src:a.go:sumA:0", "src:b.go:old:0"}, true)

	got := s.record(c, map[string]EditedFile{
		"a.go":     {ID: "idA", Sum: "sumA", Present: true, Known: true},
		"b.go":     {ID: "idB", Sum: "new", Present: true, Known: true, ModMs: s.now + 1},
		"gone.go":  {Known: true},
		"link":     {Present: true},
		"wrote.go": {ID: "idW", Sum: "w", Present: true, Known: true, ModMs: s.now - 5_000},
	}, true)

	s.Equal([]Coverage{{
		Ref: "out1", Project: ".", Target: "test", Key: "k1", Revision: "r1", Dirty: true,
		TimestampMs: s.now, DurationMs: 10_000,
		Edited:  map[string]string{"a.go": "idA", "gone.go": "", "wrote.go": "idW"},
		Unknown: []string{"b.go", "link"},
	}}, got, "b.go changed after the run read it; link has no id")
}

func (s *CoverageSuite) TestACleanRunRecordsNoEdits() {
	c := &Cache{store: s.T().TempDir()}
	d := s.dirty()
	d.Dirty = false
	c.queueCoverage(d, nil, true)

	got := s.record(c, map[string]EditedFile{"a.go": {ID: "x", Present: true, Known: true}}, true)
	s.Require().Len(got, 1)
	s.Empty(got[0].Edited)
	s.Empty(got[0].Unknown)
}

func (s *CoverageSuite) TestADirtyRunIsUnidentifiedWithoutIDsOrSettledKeyLines() {
	c := &Cache{store: s.T().TempDir()}
	c.queueCoverage(s.dirty(), nil, true)
	s.True(s.record(c, nil, false)[0].Unidentified, "the version control named no ids")

	moved := s.dirty()
	moved.Key = "k2"
	c.queueCoverage(moved, []string{"src:a.go:sumA:0"}, false)
	got := s.record(c, map[string]EditedFile{}, true)
	s.Require().Len(got, 2)
	s.True(got[1].Unidentified, "a source moved while the run read it")
}

func (s *CoverageSuite) TestAFailedRunRecordsNoEdits() {
	c := &Cache{store: s.T().TempDir()}
	d := s.dirty()
	d.Failed = true
	c.queueCoverage(d, []string{"src:a.go:sumA:0"}, true)

	got := s.record(c, map[string]EditedFile{
		"a.go": {ID: "idA", Sum: "sumA", Present: true, Known: true},
		"link": {Present: true},
	}, true)

	s.Equal([]Coverage{{
		Ref: "out1", Project: ".", Target: "test", Key: "k1", Revision: "r1", Dirty: true, Failed: true,
		TimestampMs: s.now, DurationMs: 10_000,
	}}, got)
}

func (s *CoverageSuite) TestARerunOfTheSameStateReplacesItsLine() {
	c := &Cache{store: s.T().TempDir()}
	c.queueCoverage(s.dirty(), nil, true)
	s.record(c, nil, false)
	failed := s.dirty()
	failed.Failed = true
	c.queueCoverage(failed, nil, true)

	got := s.record(c, nil, false)
	s.Require().Len(got, 1)
	s.True(got[0].Failed)
}

func (s *CoverageSuite) TestNothingQueuedWritesNothing() {
	c := &Cache{store: s.T().TempDir()}
	s.Empty(s.record(c, nil, true))
}
