package vouch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
)

type IndexSuite struct {
	suite.Suite
	state string
}

func TestIndexSuite(t *testing.T) { suite.Run(t, new(IndexSuite)) }

func (s *IndexSuite) SetupTest() { s.state = s.T().TempDir() }

func (s *IndexSuite) index() *Index {
	x, err := Open(s.state)
	s.Require().NoError(err)
	return x
}

// placed writes content to a file and returns its path and hash.
func (s *IndexSuite) placed(content string) (path, digest string) {
	path = filepath.Join(s.T().TempDir(), "magus")
	s.Require().NoError(os.WriteFile(path, []byte(content), 0o755))
	sum := sha256.Sum256([]byte(content))
	return path, "sha256:" + hex.EncodeToString(sum[:])
}

func (s *IndexSuite) workspaceEntry(content string) Entry {
	path, digest := s.placed(content)
	return Entry{Inputs: "sha256:" + strings.Repeat("a", 64), Binary: digest, Path: path, Source: sourceWorkspace}
}

func (s *IndexSuite) TestALineRoundTripsKeepingAnUnknownMember() {
	line := `{"api_version":"magus.known-binary/v1alpha1","inputs":"sha256:1","binary":"sha256:2","path":"/m","source":"workspace","recorded":3,"later":[1]}`
	var e Entry
	s.Require().NoError(json.Unmarshal([]byte(line), &e))
	s.Equal(int64(3), e.Recorded)
	out, err := json.Marshal(e)
	s.Require().NoError(err)
	s.JSONEq(line, string(out))
}

func (s *IndexSuite) TestALineOfAnotherVersionIsRefused() {
	var e Entry
	s.ErrorContains(json.Unmarshal([]byte(`{"api_version":"magus.known-binary/v9"}`), &e), "magus.known-binary/v9")
}

func (s *IndexSuite) TestAnEmptyBaseIsRefused() {
	_, err := Open("")
	s.Error(err)
}

func (s *IndexSuite) TestInputsInNeitherFormAreRefused() {
	e := s.workspaceEntry("one")
	e.Inputs = "sha256:short"
	_, err := s.index().Record(s.T().Context(), e)
	s.ErrorContains(err, "neither")
}

func (s *IndexSuite) TestASourceThatDoesNotMatchItsFormIsRefused() {
	e := s.workspaceEntry("one")
	e.Source = sourceRelease
	_, err := s.index().Record(s.T().Context(), e)
	s.ErrorContains(err, "workspace digest")
}

func (s *IndexSuite) TestARelativePathIsRefused() {
	e := s.workspaceEntry("one")
	e.Path = "magus"
	_, err := s.index().Record(s.T().Context(), e)
	s.ErrorContains(err, "not absolute")
}

func (s *IndexSuite) TestNoneRecordedIsNotFound() {
	_, ok, err := s.index().Find("sha256:" + strings.Repeat("a", 64))
	s.Require().NoError(err)
	s.False(ok)
}

func (s *IndexSuite) TestAnUnreadableIndexIsAnError() {
	s.Require().NoError(os.MkdirAll(filepath.Join(s.state, "magus"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(s.state, "magus", fileName), []byte("not json\n"), 0o644))
	_, _, err := s.index().Find("sha256:" + strings.Repeat("a", 64))
	s.Error(err)
}

func (s *IndexSuite) TestTheStandingEntryWinsWhileItsFileHolds() {
	first := s.workspaceEntry("one")
	got, err := s.index().Record(s.T().Context(), first)
	s.Require().NoError(err)
	s.Equal(first.Binary, got.Binary)
	s.NotZero(got.Recorded)

	got, err = s.index().Record(s.T().Context(), s.workspaceEntry("two"))
	s.Require().NoError(err)
	s.Equal(first.Binary, got.Binary)
	found, ok, err := s.index().Find(first.Inputs)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Equal(first.Path, found.Path)
}

func (s *IndexSuite) TestAGoneFileIsReplacedAndTheLastLineWins() {
	first := s.workspaceEntry("one")
	_, err := s.index().Record(s.T().Context(), first)
	s.Require().NoError(err)
	s.Require().NoError(os.Remove(first.Path))

	second := s.workspaceEntry("two")
	got, err := s.index().Record(s.T().Context(), second)
	s.Require().NoError(err)
	s.Equal(second.Binary, got.Binary)
	found, _, err := s.index().Find(second.Inputs)
	s.Require().NoError(err)
	s.Equal(second.Path, found.Path)
}

func (s *IndexSuite) TestTwoWritersOfOneKeyGetOneEntry() {
	entries := []Entry{s.workspaceEntry("one"), s.workspaceEntry("two")}
	got := make([]Entry, len(entries))
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Go(func() {
			standing, err := s.index().Record(s.T().Context(), e)
			s.NoError(err)
			got[i] = standing
		})
	}
	wg.Wait()
	s.Equal(got[0].Binary, got[1].Binary)
}

func (s *IndexSuite) TestReleasesAreThisPlatformsFittingVersions() {
	for _, v := range []string{"v0.4.0", "v0.5.0"} {
		for _, platform := range []string{"linux/amd64", "darwin/arm64"} {
			path, digest := s.placed(v + platform)
			_, err := s.index().Record(s.T().Context(), Entry{Inputs: fmt.Sprintf("release:%s:%s", v, platform), Binary: digest, Path: path, Source: sourceRelease})
			s.Require().NoError(err)
		}
	}
	_, err := s.index().Record(s.T().Context(), s.workspaceEntry("built"))
	s.Require().NoError(err)

	got, err := s.index().Releases(">= 0.5.0", "linux/amd64")
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.Equal("release:v0.5.0:linux/amd64", got[0].Inputs)

	all, err := s.index().Releases("", "darwin/arm64")
	s.Require().NoError(err)
	s.Len(all, 2)
}

func (s *IndexSuite) TestAConstraintThatDoesNotParseIsAnError() {
	_, err := s.index().Releases(">= nope", "linux/amd64")
	s.Error(err)
}
