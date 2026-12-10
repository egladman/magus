//go:build integration

package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/stretchr/testify/suite"
)

// IntegrationStandingCheckoutSuite forks an integration row into a checkout
// that stands ahead of the checkpoint the record names.
type IntegrationStandingCheckoutSuite struct {
	suite.Suite
	root, standing, checkoutHead string
	store                        *jobs.Store
}

func TestIntegrationStandingCheckoutSuite(t *testing.T) {
	suite.Run(t, new(IntegrationStandingCheckoutSuite))
}

func (s *IntegrationStandingCheckoutSuite) SetupTest() {
	t := s.T()
	resetOpenedWorkspaces(t)
	repo, cacheDir := execRepositoryFixture(t)
	s.root = repo.Root()
	s.store = jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: s.root})
	old := repo.Head()
	repo.Commit("land the earlier work", map[string]string{"landed.txt": "landed\n"})
	s.standing = filepath.Join(t.TempDir(), "integrator")
	repo.Git("worktree", "add", "-q", "-b", "integrator", s.standing)
	s.checkoutHead = repo.Head()
	repo.Commit("raise prices", map[string]string{"pricing.txt": "apples 2\n"})
	repo.Git("branch", "done")
	repo.Git("reset", "-q", "--hard", "HEAD~1")
	writeStdin(t, fmt.Sprintf(`{"api_version": %q, "id": "merge", "integrates": ["done"], "checkpoint": %q, "check": {"target": "test", "project": "."}}`, jobtypes.APIVersion, old))
	captureStdout(t, func() {
		s.Require().NoError(jobFork(t.Context(), s.root, []string{"--stdin", "--checkout", s.standing}))
	})
}

func (s *IntegrationStandingCheckoutSuite) row() jobtypes.Job {
	rows, err := s.store.List(s.T().Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	s.Require().NoError(err)
	i := slices.IndexFunc(rows, func(row jobtypes.Job) bool { return row.ID == "merge" })
	s.Require().GreaterOrEqual(i, 0)
	return rows[i]
}

func (s *IntegrationStandingCheckoutSuite) TestWritePathsAreWhatTheBranchChangedSinceTheCheckout() {
	s.Equal([]string{"pricing.txt"}, s.row().Paths.Write)
}

func (s *IntegrationStandingCheckoutSuite) TestTheCheckpointIsTheCheckoutsRevision() {
	s.Equal(s.checkoutHead, s.row().Checkpoint)
}
