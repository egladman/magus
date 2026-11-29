//go:build integration

package vcs

func (s *missingCommitsSuite) TestIntegrationSquashReadsHeld() {
	s.repo.Git("switch", "-q", "-c", "other", s.main)
	s.repo.Commit("add other", map[string]string{"other.txt": "other\n"})
	s.repo.Git("switch", "-q", s.main)
	s.repo.Commit("integrate", map[string]string{
		"lock":      "one\n2\n3\n4\n5\n6\n7\n8\n9\n",
		"other.txt": "other\n",
	})
	s.repo.Commit("edit bottom", map[string]string{
		"lock":      "one\n2\n3\n4\n5\n6\n7\n8\nnine\n",
		"other.txt": "other\nmore\n",
	})

	s.Zero(s.missing())
	got, err := gitVCS{}.MissingCommits(s.T().Context(), s.repo.Root(), s.main, "other")
	s.Require().NoError(err)
	s.Zero(got)
}
