package doctor

import (
	"strings"
	"testing"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types/check"
	"github.com/stretchr/testify/suite"
)

// guardWiringSuite pins guard-wiring for no declared host, an installed one, and a
// declared one not installed. A fresh clone is the last case: the installed files are
// ignored. So the pull request advisor installs before it asks.
type guardWiringSuite struct {
	suite.Suite
	w *testkit.Workspace
}

func TestGuardWiringSuite(t *testing.T) { suite.Run(t, new(guardWiringSuite)) }

func (s *guardWiringSuite) SetupTest() {
	s.w = testkit.NewWorkspace(s.T())
	s.w.WriteExecutable("magus", denyingProbeScript)
}

func (s *guardWiringSuite) check(wired ...string) check.Check {
	return checkGuardWiring(harnessProbeContext(), s.w.Root(), testProbeBudget, wired...)
}

func (s *guardWiringSuite) TestNoDeclaredHostAdvisesInWords() {
	c := s.check()
	s.Equal(check.Advice, c.Status)
	s.Contains(c.Message, "no harness descriptor found")
	s.Contains(strings.Join(c.Details, "\n"), "magus\\harness.provider")
}

func (s *guardWiringSuite) TestInstalledHostVerifies() {
	writeCheckpointHarness(s.T(), s.w, guardedHarnessConfig())
	c := s.check("test-host")
	s.Equal(check.OK, c.Status)
	s.Contains(c.Details, s.w.Path("host", "hooks.json"))
}

func (s *guardWiringSuite) TestDeclaredHostNotInstalledFails() {
	writeDoctorHarness(s.T(), s.w)
	s.Equal(check.Check{
		Name:    "guard-wiring",
		Status:  check.Fail,
		Message: "harness wiring is incomplete",
		Details: []string{"test-host harness is uncovered: harness config does not exist"},
	}, s.check("test-host"))
}

// The advisor's install clears the last case, so its comment agrees with a doctor run
// after the same install.
func (s *guardWiringSuite) TestInstallingTheDeclaredHostClearsTheFailure() {
	writeDoctorHarness(s.T(), s.w)
	ctx := agent.ContextWithWiredHarnesses(harnessProbeContext(), []string{"test-host"})
	plan, err := agent.PlanHarness(ctx, s.w.Root(), "test-host")
	s.Require().NoError(err)
	_, err = agent.ApplyHarnessInstallation(ctx, s.w.Root(), plan, false)
	s.Require().NoError(err)

	c := s.check("test-host")
	s.Equal(check.OK, c.Status, strings.Join(c.Details, "\n"))
}
