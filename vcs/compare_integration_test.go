//go:build integration

package vcs

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

// integrationMissingCommitsSuite reuses missingCommitsSuite's repository as a field rather
// than embedding it, so the default run's cases do not run a second time under the tag.
type integrationMissingCommitsSuite struct {
	suite.Suite
	fixture missingCommitsSuite
}

func TestIntegrationMissingCommits(t *testing.T) {
	suite.Run(t, new(integrationMissingCommitsSuite))
}

func (s *integrationMissingCommitsSuite) SetupTest() {
	s.fixture.SetT(s.T())
	s.fixture.SetupTest()
}

func (s *integrationMissingCommitsSuite) TestSquashReadsHeld() {
	f := &s.fixture
	f.repo.Git("switch", "-q", "-c", "other", f.main)
	f.repo.Commit("add other", map[string]string{"other.txt": "other\n"})
	f.repo.Git("switch", "-q", f.main)
	f.repo.Commit("integrate", map[string]string{
		"lock":      "one\n2\n3\n4\n5\n6\n7\n8\n9\n",
		"other.txt": "other\n",
	})
	f.repo.Commit("edit bottom", map[string]string{
		"lock":      "one\n2\n3\n4\n5\n6\n7\n8\nnine\n",
		"other.txt": "other\nmore\n",
	})

	s.Zero(f.missing())
	got, err := gitVCS{}.MissingCommits(s.T().Context(), f.repo.Root(), f.main, "other")
	s.Require().NoError(err)
	s.Zero(got)
}
