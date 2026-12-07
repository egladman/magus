package guard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

// IntegrationResultSuite pins the root's fast-forward to the recorded result of a passed
// integration row. The checkout is detached at origin/main's tip, and result is one commit
// past it.
type IntegrationResultSuite struct {
	suite.Suite
	at     location
	rows   []jobtypes.Job
	err    error
	base   string
	result string
}

func TestIntegrationResultSuite(t *testing.T) { suite.Run(t, new(IntegrationResultSuite)) }

func (s *IntegrationResultSuite) SetupTest() {
	t := s.T()
	s.at, _ = orchestratorFixture(t)
	s.Require().NoError(os.Remove(filepath.Join(s.at.workspace, ".git")))
	s.base = commitCheckout(t, s.at.workspace)
	s.result = commitCheckout(t, s.at.workspace)
	fixtureGit(t, s.at.workspace, "update-ref", "refs/remotes/origin/main", s.base)
	fixtureGit(t, s.at.workspace, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	fixtureGit(t, s.at.workspace, "checkout", "-q", "--detach", s.base)
	s.err = nil
	s.rows = []jobtypes.Job{passedIntegration(s.T(), "integrate", s.result)}
}

// passedIntegration is an integrating row that passed on clean runs at revision. Attempt
// runs its check, and the declared lint postcondition has a run of its own.
func passedIntegration(t *testing.T, id, revision string) jobtypes.Job {
	run := jobtypes.CapturedRun{Found: true, Ref: "r-" + id, Revision: revision}
	lint := run
	return jobtypes.Job{
		ID: id, State: jobtypes.StatePass, Integrates: []string{"feat/a"}, Attempt: &run,
		Check: fixtureCheck(t, "test"),
		Postconditions: []jobtypes.Postcondition{{
			ID: "lint", Kind: jobtypes.PostconditionKindCheck, Expect: jobtypes.ExpectPassed,
			Check: fixtureCheck(t, "lint"), Accept: []jobtypes.Basis{jobtypes.BasisWitnessed},
		}},
		PostconditionAttempts: []jobtypes.PostconditionAttempt{{PostconditionID: "lint", Attempt: lint}},
	}
}

// fixtureCheck is a check running target on the root project.
func fixtureCheck(t *testing.T, target string) jobtypes.Check {
	t.Helper()
	c, err := jobtypes.NewCheck(map[string]string{"target": target, "project": "."})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (s *IntegrationResultSuite) refreshes(line string) bool {
	ctx := jobs.WithSnapshot(s.T().Context(), jobs.Snapshot{Rows: s.rows, Err: s.err})
	return refreshesCheckout(ctx, line, s.at, nil)
}

// child commits an empty child of parent and leaves HEAD where it was. Each message must
// differ: two empty children of one parent made in the same second share a hash.
func (s *IntegrationResultSuite) child(parent, message string) string {
	t := s.T()
	head := fixtureGit(t, s.at.workspace, "rev-parse", "HEAD")
	fixtureGit(t, s.at.workspace, "checkout", "-q", "--detach", parent)
	fixtureGit(t, s.at.workspace, "commit", "-q", "--allow-empty", "-m", message)
	made := fixtureGit(t, s.at.workspace, "rev-parse", "HEAD")
	fixtureGit(t, s.at.workspace, "checkout", "-q", "--detach", head)
	return made
}

func (s *IntegrationResultSuite) TestAFastForwardToAPassedIntegrationResultIsRootWork() {
	s.True(s.refreshes("git merge --ff-only " + s.result))
	s.True(s.refreshes("git merge --ff-only "+s.result[:9]), "an abbreviated revision")
	s.True(s.refreshes("git checkout --detach " + s.result))
}

func (s *IntegrationResultSuite) TestAnUnknownRevisionIsRefused() {
	s.False(s.refreshes("git merge --ff-only " + s.child(s.base, "unknown")))
	s.False(s.refreshes("git merge --ff-only deadbeef"), "names no commit")
}

func (s *IntegrationResultSuite) TestANonFastForwardIsRefused() {
	fixtureGit(s.T(), s.at.workspace, "checkout", "-q", "--detach", s.child(s.base, "sibling"))
	s.False(s.refreshes("git checkout --detach "+s.result), "the result does not descend from HEAD")
}

func (s *IntegrationResultSuite) TestAnUnreadableStoreIsRefused() {
	s.err = errors.New("job store: permission denied")
	s.False(s.refreshes("git merge --ff-only " + s.result))
	s.False(s.refreshes("git merge --ff-only origin/main"), "the tip waits on the store too")
}

func (s *IntegrationResultSuite) TestAFailedRowGradesNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.State = jobtypes.StateFail
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestARowThatMergesNothingGradesNoResult() {
	row := passedIntegration(s.T(), "work", s.result)
	row.Integrates = nil
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestADirtyRunGradesNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.Attempt.Dirty = true
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestRunsAtTwoRevisionsGradeNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.PostconditionAttempts[0].Attempt.Revision = s.base
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestAPostconditionRunThatCannotBeFoundGradesNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.PostconditionAttempts[0].Attempt = jobtypes.CapturedRun{Ref: "r-gone"}
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only " + s.result))
}

func (s *IntegrationResultSuite) TestADeclaredCheckWithNoRunGradesNoResult() {
	row := passedIntegration(s.T(), "integrate", s.result)
	row.PostconditionAttempts = nil
	s.rows = []jobtypes.Job{row}
	s.False(s.refreshes("git merge --ff-only "+s.result), "lint declares a check and has no run")
}
