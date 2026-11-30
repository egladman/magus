//go:build integration

package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/stretchr/testify/suite"
)

// IntegrationMergePathsSuite integrates a branch that changed merged.go.
type IntegrationMergePathsSuite struct {
	suite.Suite
	root string
	row  jobtypes.Job
}

func TestIntegrationMergePathsSuite(t *testing.T) {
	suite.Run(t, new(IntegrationMergePathsSuite))
}

func (s *IntegrationMergePathsSuite) git(args ...string) string {
	cmd := exec.Command("git", append([]string{"-C", s.root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	s.Require().NoError(err, "%s", out)
	return strings.TrimSpace(string(out))
}

func (s *IntegrationMergePathsSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.git("init", "-q", "-b", "landing")
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "merged.go"), []byte("package a\n"), 0o644))
	s.git("add", "merged.go")
	s.git("commit", "-q", "-m", "base")
	base := s.git("rev-parse", "HEAD")
	s.git("checkout", "-q", "-b", "job-a")
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "merged.go"), []byte("package a\nvar a = 1\n"), 0o644))
	s.git("commit", "-q", "-am", "a")
	s.git("checkout", "-q", "landing")
	s.row = claimLease("integration", "run.go")
	s.row.Checkpoint, s.row.Integrates = base, []string{"job-a", "job-gone"}
}

func (s *IntegrationMergePathsSuite) grade(rel string) (writeGrade, string) {
	return gradeClaimOutside(s.T().Context(), Dependencies{}, location{}, s.root, s.row, []jobtypes.Job{s.row}, nil, rel)
}

func (s *IntegrationMergePathsSuite) TestAPathABranchItIntegratesChangedIsInScope() {
	g, stop := s.grade("merged.go")
	s.Empty(stop)
	s.Equal(verdict.Advise, g.Decision)
	s.Contains(g.Context, "merged.go is in scope")
	s.Contains(g.Context, "job-a")
}

func (s *IntegrationMergePathsSuite) TestAPathNoBranchChangedStaysRefused() {
	g, stop := s.grade("other.go")
	s.Equal(writeGrade{}, g)
	s.Equal("integration integrates 2 branches, and none of them changed other.go", stop)
}
