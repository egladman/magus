package vcs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/testkit"
)

type ContentIDSuite struct {
	suite.Suite
	dir, head string
}

func TestContentIDs(t *testing.T) { suite.Run(t, new(ContentIDSuite)) }

func (s *ContentIDSuite) SetupTest() {
	s.dir = testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n", "dir/b.txt": "b\n", "gone.txt": "g\n"}).Root()
	s.head = gitTestOutput(s.T(), s.dir, "rev-parse", "HEAD")
}

func (s *ContentIDSuite) TestRevisionContentIDsNamesBlobsAndSkipsWhatTheRevisionLacks() {
	got, err := gitVCS{}.RevisionContentIDs(s.T().Context(), s.dir, s.head, []string{"a.txt", "dir/b.txt", "dir", "missing.txt"})
	s.Require().NoError(err)
	s.Equal(map[string]string{
		"a.txt":     gitTestOutput(s.T(), s.dir, "rev-parse", "HEAD:a.txt"),
		"dir/b.txt": gitTestOutput(s.T(), s.dir, "rev-parse", "HEAD:dir/b.txt"),
	}, got)
}

func (s *ContentIDSuite) TestEditedContentIDsNameTheIDACommitWouldStore() {
	writeRepositoryFile(s.T(), s.dir, "a.txt", "a2\n")
	writeRepositoryFile(s.T(), s.dir, "new.txt", "n\n")
	require.NoError(s.T(), os.Remove(filepath.Join(s.dir, "gone.txt")))
	require.NoError(s.T(), os.Symlink("a.txt", filepath.Join(s.dir, "link")))

	got, err := gitVCS{}.EditedContentIDs(s.T().Context(), s.dir, s.head)
	s.Require().NoError(err)

	gitRun(s.T(), s.dir, "add", "-A")
	gitRun(s.T(), s.dir, "commit", "-q", "-m", "edit")
	byPath := map[string]EditedPath{}
	for _, e := range got {
		byPath[e.Path] = e
	}
	assert.Equal(s.T(), EditedPath{Path: "a.txt", ID: gitTestOutput(s.T(), s.dir, "rev-parse", "HEAD:a.txt"), Present: true, Known: true}, byPath["a.txt"])
	assert.Equal(s.T(), EditedPath{Path: "new.txt", ID: gitTestOutput(s.T(), s.dir, "rev-parse", "HEAD:new.txt"), Present: true, Known: true}, byPath["new.txt"])
	assert.Equal(s.T(), EditedPath{Path: "gone.txt", Known: true}, byPath["gone.txt"])
	assert.Equal(s.T(), EditedPath{Path: "link", Present: true}, byPath["link"])
	assert.Len(s.T(), got, 4)
}

func (s *ContentIDSuite) TestEditedContentIDsOfACleanTreeAreNone() {
	got, err := gitVCS{}.EditedContentIDs(s.T().Context(), s.dir, s.head)
	s.Require().NoError(err)
	s.Empty(got)
}
