package guard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/workspace"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// ExitedHolderBindingSuite pins decision 127: a holder's own `job exit` keeps
// its binding, so the exited row still grades its writes. A wait that ends
// the row, and rm, release it.
type ExitedHolderBindingSuite struct {
	suite.Suite
	layers ctxLayers
	root   string
	at     location
	who    hookAttribution
	store  *jobs.Store
}

func TestExitedHolderBindingSuite(t *testing.T) {
	suite.Run(t, new(ExitedHolderBindingSuite))
}

const heldJob = "held-job"

func (s *ExitedHolderBindingSuite) SetupTest() {
	held := jobtypes.Job{ID: heldJob, Agent: jobtypes.Instructed("land the held package"), State: jobtypes.StateRunning, Paths: jobtypes.Paths{Write: []string{"internal/held/**"}},
		Checkpoint: "rev-a", ReportedBase: "rev-a", BaseVerdict: jobtypes.BaseMatch, Registered: 1}
	next := jobtypes.Job{ID: "next-job", Agent: jobtypes.Instructed("the next one"), State: jobtypes.StateDeclared, Paths: jobtypes.Paths{Write: []string{"internal/next/**"}}}
	s.layers, s.root = fleetLayers(s.T(), held, next)
	s.at = hookLocation(s.testContext(), Dependencies{})
	s.who = hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
	s.store = jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: s.at.cacheDir, Root: s.at.workspace})
	bindCaller(s.T(), s.testContext(), s.who, heldJob)
}

// judge runs command as the holder, or as its root session when byRoot.
func (s *ExitedHolderBindingSuite) judge(command string, byRoot bool) verdict.Judgment {
	by := s.who
	if byRoot {
		by.Agent = ""
	}
	return Judge(s.testContext(), Dependencies{}, Request{Input: bashCall(s.T(), by.Session, by.Agent, command), Host: by.Host})
}

func (s *ExitedHolderBindingSuite) setState(state jobtypes.State) {
	_, err := s.store.Update(s.testContext(), heldJob, func(cur *jobtypes.Job) { cur.State = state })
	s.Require().NoError(err)
}

// exitOwnJob files the holder's result and moves the row to exited, as the
// store does once the line runs.
func (s *ExitedHolderBindingSuite) exitOwnJob() {
	v := s.judge("./magus job exit held-job --stdin <<'EOF'\n{\"api_version\":\"safetyscissors.job-result/v1alpha2\",\"changed_paths\":[],\"unresolved\":{\"risks\":[]}}\nEOF", false)
	s.Require().NotEqual(verdict.Deny, v.Decision, v.Reason)
	s.setState(jobtypes.StateExited)
}

func (s *ExitedHolderBindingSuite) TestAnExecTheStoreRefusedBindsNobody() {
	root := s.who
	root.Agent = ""
	bindCaller(s.T(), s.testContext(), root, "next-job")
	s.Equal(jobs.Binding{}, boundJob(root, s.at))
	v := s.judge("./magus job fork other-job --instructions 'the other one'", true)
	s.NotEqual(string(denyRuleLeaseRebind), v.Rule, v.Reason)
}

func (s *ExitedHolderBindingSuite) TestASpawnedChildKeepsADeclaredRow() {
	child := s.who
	child.Agent = "d4e5f6"
	bindCaller(s.T(), s.testContext(), child, "next-job")
	s.Equal(jobs.Binding{Job: "next-job"}, boundJob(child, s.at))
}

func (s *ExitedHolderBindingSuite) TestOwnExitKeepsTheBinding() {
	s.exitOwnJob()
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestOwnClientExitKeepsTheBinding() {
	input := hookJSON(s.T(), map[string]any{"session_id": s.who.Session, "cwd": "/Users/dev/repo", "hook_event_name": "PreToolUse",
		"agent_id": s.who.Agent, "agent_type": "general-purpose",
		"tool_name": "mcp__magus__client", "tool_input": map[string]any{"script": `import "magus"; magus\job("held-job").exit();`}})
	v := Judge(s.testContext(), Dependencies{}, Request{Input: input, Host: s.who.Host})
	s.Require().NotEqual(verdict.Deny, v.Decision, v.Reason)
	s.setState(jobtypes.StateExited)
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(s.who, s.at))
}

// claiming judges a read as the holder, whose request claims lease.
func (s *ExitedHolderBindingSuite) claiming(lease string) verdict.Judgment {
	return Judge(s.testContext(), Dependencies{}, Request{Input: bashCall(s.T(), s.who.Session, s.who.Agent, "sed -n 1,5p x"), Host: s.who.Host, Claim: lease})
}

// leasedAs is v as judged under lease, answered by from. The rest of v is not what these
// tests are about.
func leasedAs(v verdict.Judgment, lease string, from jobtypes.LeaseSource) verdict.Judgment {
	v.Lease, v.LeaseFrom = lease, string(from)
	return v
}

func (s *ExitedHolderBindingSuite) TestABindingInFlightOutranksARequestsClaim() {
	v := s.claiming("next-job")
	s.Equal(leasedAs(v, heldJob, jobtypes.LeaseSourceContested), v)
}

func (s *ExitedHolderBindingSuite) TestARequestsClaimReplacesAnExitedBinding() {
	s.exitOwnJob()
	v := s.claiming("next-job")
	s.Equal(leasedAs(v, "next-job", jobtypes.LeaseSourceEnvironment), v)
}

func (s *ExitedHolderBindingSuite) TestPassedWaitReleasesTheBinding() {
	s.Require().NotEqual(verdict.Deny, s.judge("./magus job reap held-job", true).Decision)
	s.setState(jobtypes.StatePass)
	s.NotEqual(verdict.Deny, s.judge("sed -n 1,5p x", false).Decision)
	s.Equal(jobs.Binding{}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestFailedWaitReleasesTheBinding() {
	s.Require().NotEqual(verdict.Deny, s.judge("./magus job reap held-job", true).Decision)
	s.setState(jobtypes.StateFail)
	s.NotEqual(verdict.Deny, s.judge("sed -n 1,5p x", false).Decision)
	s.Equal(jobs.Binding{}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestRejectedWaitKeepsTheBinding() {
	s.Require().NotEqual(verdict.Deny, s.judge("./magus job reap held-job", true).Decision)
	s.setState(jobtypes.StateExited)
	s.NotEqual(verdict.Deny, s.judge("sed -n 1,5p x", false).Decision)
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestRmReleasesTheBinding() {
	s.Require().NotEqual(verdict.Deny, s.judge("magus job rm held-job --force", false).Decision)
	_, err := s.store.Delete(s.testContext(), heldJob, true)
	s.Require().NoError(err)
	s.Equal(jobs.Binding{}, boundJob(s.who, s.at))
}

// The 10-29 trail lost the lease at a `job exit --schema` read, which only
// prints the schema.
func (s *ExitedHolderBindingSuite) TestExitSchemaReadKeepsTheBinding() {
	s.Require().NotEqual(verdict.Deny, s.judge("./magus job exit held-job --schema", false).Decision)
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestBareExitSchemaReadKeepsTheBinding() {
	releaseOnEnd(s.at, s.who, "./magus job exit --schema")
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestWaitHelpKeepsTheBinding() {
	releaseOnEnd(s.at, s.who, "./magus job reap held-job --help")
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestRmDryRunKeepsTheBinding() {
	releaseOnEnd(s.at, s.who, "./magus job rm held-job --force --dry-run")
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestGlobalDryRunWaitKeepsTheBinding() {
	releaseOnEnd(s.at, s.who, "./magus --dry-run job reap held-job")
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestExecOfANewJobAfterOwnExitRebinds() {
	s.exitOwnJob()
	v := s.judge("./magus job exec next-job", false)
	s.Require().NotEqual(verdict.Deny, v.Decision, v.Reason)
	s.Equal(jobs.Binding{Job: "next-job"}, boundJob(s.who, s.at))
}

func (s *ExitedHolderBindingSuite) TestRootSessionsOwnExitReleasesTheBinding() {
	root := hookAttribution{Host: s.who.Host, Session: s.who.Session}
	bindCaller(s.T(), s.testContext(), root, heldJob)
	releaseOnEnd(s.at, root, "./magus job exit held-job --stdin")
	s.Equal(jobs.Binding{}, boundJob(root, s.at))
}

func (s *ExitedHolderBindingSuite) TestRootSessionsExitSchemaKeepsTheBinding() {
	root := hookAttribution{Host: s.who.Host, Session: s.who.Session}
	bindCaller(s.T(), s.testContext(), root, heldJob)
	releaseOnEnd(s.at, root, "./magus job exit held-job --schema")
	s.Equal(jobs.Binding{Job: heldJob}, boundJob(root, s.at))
}

// BindOnExecSuite pins that a binding follows an exec the store would take.
type BindOnExecSuite struct {
	suite.Suite
	layers ctxLayers
	at     location
	who    hookAttribution
	store  *jobs.Store
	here   string
}

func TestBindOnExecSuite(t *testing.T) {
	suite.Run(t, new(BindOnExecSuite))
}

func (s *BindOnExecSuite) SetupTest() {
	elsewhere := s.T().TempDir()
	s.here = s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(s.here, "magus.yaml"), []byte("{}\n"), 0o644))
	var err error
	s.here, err = workspace.FindRoot(s.here)
	s.Require().NoError(err)
	commitCheckout(s.T(), s.here)
	ended := jobtypes.EndReasonSessionEnded
	rows := []jobtypes.Job{
		{ID: "owned-elsewhere", State: jobtypes.StateDeclared, Worktree: &jobtypes.Worktree{Root: elsewhere, Made: true}},
		{ID: "held-elsewhere", State: jobtypes.StateRunning, CheckoutRoot: elsewhere, Registered: 1},
		{ID: "passed", State: jobtypes.StatePass, CheckoutRoot: s.here, Registered: 1},
		{ID: "free", State: jobtypes.StateDeclared},
		{ID: "paused", State: jobtypes.StateDeclared, Paused: 1},
		{ID: "stopped-here", State: jobtypes.StateRunning, CheckoutRoot: s.here, Registered: 1, HolderStopped: 1},
		{ID: "ended-here", State: jobtypes.StateNoReturn, EndReason: ended, CheckoutRoot: s.here, Registered: 1},
		{ID: "ended-elsewhere", State: jobtypes.StateNoReturn, EndReason: ended, CheckoutRoot: elsewhere, Registered: 1},
	}
	s.layers, _ = fleetLayers(s.T())
	s.layers = append(s.layers, snapshotLayer(jobs.Snapshot{Rows: rows}))
	s.at = hookLocation(s.testContext(), Dependencies{})
	s.who = hookAttribution{Host: "claude-code", Session: "8f2c6a1e"}
	s.store = jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: s.at.cacheDir, Root: s.at.workspace})
}

func (s *BindOnExecSuite) bind(id string) jobs.Binding {
	bindOnExec(s.testContext(), s.at, s.who, fmt.Sprintf("cd %s && ./magus job exec %s", s.here, id))
	return s.store.Binding(s.who.caller())
}

func (s *BindOnExecSuite) TestARowOwnedElsewhereDoesNotBind() {
	s.Equal(jobs.Binding{}, s.bind("owned-elsewhere"))
}

func (s *BindOnExecSuite) TestARowHeldElsewhereDoesNotBind() {
	s.Equal(jobs.Binding{}, s.bind("held-elsewhere"))
}

func (s *BindOnExecSuite) TestAPassedRowDoesNotBind() {
	s.Equal(jobs.Binding{}, s.bind("passed"))
}

func (s *BindOnExecSuite) TestAPausedRowDoesNotBind() {
	s.Equal(jobs.Binding{}, s.bind("paused"))
}

func (s *BindOnExecSuite) TestARowEndedWithItsSessionElsewhereDoesNotBind() {
	s.Equal(jobs.Binding{}, s.bind("ended-elsewhere"))
}

func (s *BindOnExecSuite) TestARowInACheckoutWithNoRevisionDoesNotBind() {
	bare := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(bare, "magus.yaml"), []byte("{}\n"), 0o644))
	bindOnExec(s.testContext(), s.at, s.who, fmt.Sprintf("cd %s && ./magus job exec free", bare))
	s.Equal(jobs.Binding{}, s.store.Binding(s.who.caller()))
}

func (s *BindOnExecSuite) TestAFreeRowBinds() {
	s.Equal(jobs.Binding{Job: "free"}, s.bind("free"))
}

// Decision 250: a stop keeps the row running, so its holder retakes it.
func (s *BindOnExecSuite) TestAStoppedRowRetakenHereBinds() {
	s.Equal(jobs.Binding{Job: "stopped-here"}, s.bind("stopped-here"))
}

// Exec takes the row back, though it reads terminal until the line runs.
func (s *BindOnExecSuite) TestARowEndedWithItsSessionHereBinds() {
	s.Equal(jobs.Binding{Job: "ended-here"}, s.bind("ended-here"))
}

// The cost decision 127 accepted: still bound, the exited holder's fork
// outside its row's tree is refused until it takes another job.
func (s *ExitedHolderBindingSuite) TestForkOutsideTheTreeAfterOwnExitIsRefused() {
	s.exitOwnJob()
	v := s.judge("magus job fork other-job --parent other --read-only", false)
	s.Equal(verdict.Deny, v.Decision)
}

func (s *ExitedHolderBindingSuite) testContext() context.Context { return s.layers.of(s.T()) }

func (s *BindOnExecSuite) testContext() context.Context { return s.layers.of(s.T()) }
