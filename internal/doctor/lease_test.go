package doctor

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types/check"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// newWorkspaceLedger isolates the real user state directory and BAGGAGE, so a test run under a
// leased worker grades the row it planted rather than that worker's.
func newWorkspaceLedger(t *testing.T) (cacheDir, root string, store *jobs.Store) {
	t.Helper()
	root = testkit.NewWorkspace(t).Root()
	cacheDir, store = ledgerIn(t, root)
	return cacheDir, root, store
}

// ledgerIn is newWorkspaceLedger over a root the caller already has.
func ledgerIn(t *testing.T, root string) (cacheDir string, store *jobs.Store) {
	t.Helper()
	testkit.Isolate(t)
	cacheDir = t.TempDir()
	// Pinned unbound: these rows are the orchestrator's, and resolving the actor from
	// the environment would make every write depend on whether this run is leased.
	actor := jobtypes.Actor{}
	return cacheDir, jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: root, Actor: &actor})
}

// place is the Location the doctor's runner builds for a workspace at root.
func place(t *testing.T, cacheDir, root string) jobs.Location {
	return jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir, Root: root, Skew: contract.RefuseSkew}
}

// bindCheckout records id as the checkout's binding, as the guard does when a caller whose
// host names no session takes a job there.
func bindCheckout(t *testing.T, cacheDir, id string) {
	t.Helper()
	require.NoError(t, jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: cacheDir}).Bind(jobs.Caller{}, id))
}

// seed writes a row whole, the way a fixture means it: every field this test declared and
// nothing carried over from a previous one.
func seed(t *testing.T, s *jobs.Store, row jobtypes.Job) jobtypes.Job {
	t.Helper()
	stored, err := s.Update(context.Background(), row.ID, func(cur *jobtypes.Job) { *cur = row })
	require.NoError(t, err)
	return stored
}

// wireGuardHook plants the one host hook config shape guardHookConfigs looks for, so a
// case can separate "bound and registered" from "bound, registered and judged".
func wireGuardHook(t *testing.T, w *testkit.Workspace) {
	t.Helper()
	writeCheckpointHarness(t, w, guardedHarnessConfig())
}

func TestBoundLeasePassesWithNoLeaseBound(t *testing.T) {
	cacheDir, root, _ := newWorkspaceLedger(t)

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, root))

	require.Equal(t, check.Check{
		Name:    "bound-lease",
		Status:  check.OK,
		Message: "no lease bound; the guard advises only",
	}, got)
}

func TestBoundLeaseFailsWhenTheMarkerAndTheEnvironmentDisagree(t *testing.T) {
	cacheDir, root, _ := newWorkspaceLedger(t)
	bindCheckout(t, cacheDir, "adj/marker")
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=adj/from-env")

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, root))

	require.Equal(t, check.Check{
		Name:    "bound-lease",
		Status:  check.Fail,
		Message: `this checkout's marker binds lease "adj/marker" while the environment claims "adj/from-env"`,
		Details: []string{
			"the guard wrote the marker when a caller whose host names no session ran `magus job exec` here, so magus grades every write under adj/marker and ignores the claim: a record of where the work is beats an assertion a shell can rewrite",
			"unset BAGGAGE, or take the lease you mean here with `magus job exec adj/from-env`",
		},
	}, got)
}

// TestActingLeasePrefersTheMarkerOverTheEnvironment pins the precedence the check above
// reports on. The marker is written into a checkout by the guard on `job exec`; the
// environment member is a claim the worker makes about itself, and letting the claim win
// meant a worker bound to one job could be graded against another's write paths by
// exporting its id.
func TestActingLeasePrefersTheMarkerOverTheEnvironment(t *testing.T) {
	cacheDir, _, _ := newWorkspaceLedger(t)
	bindCheckout(t, cacheDir, "adj/marker")
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=adj/from-env")

	lease, from := jobs.ActingLease(place(t, cacheDir, ""), recorder.LeaseFromEnv())
	assert.Equal(t, "adj/marker", lease)
	assert.Equal(t, jobtypes.LeaseSourceContested, from)

	// With no marker the environment is the only answer there is, which stays true: a
	// checkout nobody bound is the unattributed case the guard fails open on.
	lease, from = jobs.ActingLease(place(t, t.TempDir(), ""), recorder.LeaseFromEnv())
	assert.Equal(t, "adj/from-env", lease)
	assert.Equal(t, jobtypes.LeaseSourceEnv, from)
}

func TestBoundLeaseReportsAnUnreadableLedgerAsUnknown(t *testing.T) {
	cacheDir, root, store := newWorkspaceLedger(t)
	bindCheckout(t, cacheDir, "adj/live")
	path, err := store.Path()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o644))

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, root))

	require.Equal(t, check.Check{Status: check.Fail, Evidence: check.EvidenceUnknown}, withoutWording(got))
	require.Contains(t, got.Message, "could not read the job store")
}

func TestBoundLeaseFailsOnAnUnknownBoundID(t *testing.T) {
	cacheDir, root, _ := newWorkspaceLedger(t)
	bindCheckout(t, cacheDir, "adj/no-such-lease")

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, root))

	require.Equal(t, check.Check{
		Name:    "bound-lease",
		Status:  check.Fail,
		Message: `lease "adj/no-such-lease" is bound here, and no row declares it`,
		Details: []string{
			"the guard grades every write here as an unattributed edit: advisory, never denied",
			"declare the row under this id: " + hint.JobFork.With("adj/no-such-lease", "--instructions", "<instructions>"),
		},
	}, got)
}

func TestBoundLeaseFailsOnATerminalBoundRow(t *testing.T) {
	cacheDir, root, store := newWorkspaceLedger(t)
	seed(t, store, jobtypes.Job{ID: "adj/done", State: jobtypes.StatePass})
	bindCheckout(t, cacheDir, "adj/done")

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, root))

	require.Equal(t, check.Check{
		Name:    "bound-lease",
		Status:  check.Fail,
		Message: `lease "adj/done" is bound here and not live (pass), so its lease-scoped rules are inert`,
		Details: []string{"every write here grades as an unattributed edit until this checkout binds a live lease"},
	}, got)
}

// A row with no state can no longer be written through the store, which stores it as
// declared; one an older magus wrote is planted as the line it left.
func TestBoundLeaseFailsOnARowWithNoState(t *testing.T) {
	cacheDir, root, store := newWorkspaceLedger(t)
	path, err := store.Path()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(`{"id":"adj/stateless","created":1,"updated":1}`+"\n"), 0o644))
	bindCheckout(t, cacheDir, "adj/stateless")

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, root))

	require.Equal(t, check.Check{
		Name:    "bound-lease",
		Status:  check.Fail,
		Message: `lease "adj/stateless" is bound here and not live (no state), so its lease-scoped rules are inert`,
		Details: []string{"every write here grades as an unattributed edit until this checkout binds a live lease"},
	}, got)
}

func TestBoundLeaseFailsOnALiveRowWithNoRegisteredBase(t *testing.T) {
	cacheDir, root, store := newWorkspaceLedger(t)
	seed(t, store, jobtypes.Job{ID: "adj/live", State: jobtypes.StateRunning})
	bindCheckout(t, cacheDir, "adj/live")

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, root))

	require.Equal(t, check.Check{
		Name:    "bound-lease",
		Status:  check.Fail,
		Message: `lease "adj/live" is bound here and live, but has no registered base, so the guard denies every write until one is recorded`,
		Details: []string{fmt.Sprintf("record one: %s, then exec it on this lease", hint.VCSCheckpoint.With("-o", "name"))},
	}, got)
}

func TestBoundLeaseAdvisesWhenNothingInvokesTheGuard(t *testing.T) {
	cacheDir, w := registeredLease(t, "adj/unwired")

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, w.Root()))

	require.Equal(t, check.Check{
		Name:    "bound-lease",
		Status:  check.Advice,
		Message: `lease "adj/unwired" is bound here, live and registered, but no host hook config in this checkout invokes the guard`,
		Details: []string{"the guard-wiring check names what is missing; MCP calls are not checked here"},
	}, got)
}

func TestBoundLeasePassesOnALiveRegisteredRowAHostHookJudges(t *testing.T) {
	cacheDir, w := registeredLease(t, "adj/enforcing")
	wireGuardHook(t, w)

	got := checkBoundLease(harnessProbeContext(), place(t, cacheDir, w.Root()), "test-host")

	require.Equal(t, check.Check{
		Name:    "bound-lease",
		Status:  check.OK,
		Message: `lease "adj/enforcing" is bound here, live, registered, and a host hook is wired to judge it`,
	}, got)
}

// registeredLease seeds a live registered row and binds the checkout to it afterwards,
// which is the state every leg past the ledger reads. Seeding first keeps the writes the
// orchestrator's however the store resolves its actor.
func registeredLease(t *testing.T, id string) (cacheDir string, w *testkit.Workspace) {
	t.Helper()
	// A git checkout: exec reads the base from it.
	repo := testkit.NewRepository(t, nil)
	w = repo.Workspace
	cacheDir, store := ledgerIn(t, w.Root())
	seed(t, store, jobtypes.Job{ID: id, State: jobtypes.StateRunning, Checkpoint: repo.Head()})
	_, err := store.Exec(context.Background(), id)
	require.NoError(t, err)
	bindCheckout(t, cacheDir, id)
	return cacheDir, w
}

func TestCheckJobTreeEndsOrphansAndFlagsStaleJobs(t *testing.T) {
	_, root, store := newWorkspaceLedger(t)
	seed(t, store, jobtypes.Job{ID: "root", State: jobtypes.StatePass})
	seed(t, store, jobtypes.Job{ID: "root/orphan", Parent: "root", State: jobtypes.StateRunning})
	seed(t, store, jobtypes.Job{ID: "live", State: jobtypes.StateRunning})

	now := time.Now().Unix()
	got := checkJobTree(t.Context(), place(t, "", root), config.Jobs{}, now)
	assert.Equal(t, check.OK, got.Status, "the read ended the orphan, so nothing is left to report: %s", got.Message)
	rows, err := store.List(t.Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	require.NoError(t, err)
	orphan := rows[slices.IndexFunc(rows, func(r jobtypes.Job) bool { return r.ID == "root/orphan" })]
	assert.Equal(t, jobtypes.StateNoReturn, orphan.State)
	assert.NotEmpty(t, orphan.EndReason)

	stale := checkJobTree(t.Context(), place(t, "", root), config.Jobs{StaleAfter: time.Minute}, now+3600)
	require.Equal(t, check.Advice, stale.Status)
	assert.Contains(t, strings.Join(stale.Details, "\n"), hint.JobExit.With("live"))
	assert.Contains(t, stale.Message, "jobs.stale_after")
}

func TestCheckJobTreePassesAHealthyPlan(t *testing.T) {
	_, root, store := newWorkspaceLedger(t)
	seed(t, store, jobtypes.Job{ID: "live", State: jobtypes.StateRunning})

	got := checkJobTree(t.Context(), place(t, "", root), config.Jobs{StaleAfter: time.Hour}, time.Now().Unix())
	assert.Equal(t, check.OK, got.Status, got.Message)
}

func TestCheckJobTreeNamesJobsBlockedOnAnEndedDependency(t *testing.T) {
	_, root, store := newWorkspaceLedger(t)
	seed(t, store, jobtypes.Job{ID: "dep", State: jobtypes.StateFail})
	seed(t, store, jobtypes.Job{ID: "waiter", State: jobtypes.StateDeclared, DependsOn: []string{"dep"}, Paths: jobtypes.Paths{Write: []string{"internal/job"}}})
	seed(t, store, jobtypes.Job{ID: "queued", State: jobtypes.StateDeclared, DependsOn: []string{"live"}})
	seed(t, store, jobtypes.Job{ID: "live", State: jobtypes.StateRunning})

	got := checkJobTree(t.Context(), place(t, "", root), config.Jobs{}, time.Now().Unix())
	require.Equal(t, check.Advice, got.Status, got.Message)
	assert.Contains(t, got.Message, "waiter is blocked on dep which is fail")
	assert.NotContains(t, got.Message, "queued", "a dependency still running is a plan in order, not a finding")
}

type staleContractSuite struct {
	suite.Suite

	cacheDir, root string
	store          *jobs.Store
}

func TestStaleContract(t *testing.T) {
	suite.Run(t, new(staleContractSuite))
}

// SetupTest gives the workspace a contract no binary was built with.
func (s *staleContractSuite) SetupTest() {
	s.cacheDir, s.root, s.store = newWorkspaceLedger(s.T())
	lock := filepath.Join(s.root, "internal", "commands", "testdata", "api.lock")
	s.Require().NoError(os.MkdirAll(filepath.Dir(lock), 0o755))
	s.Require().NoError(os.WriteFile(lock, []byte("another contract\n"), 0o644))
	s.Require().Error(contract.RefuseSkew(s.root))
}

// written is every byte under the user state dir and the cache dir.
func (s *staleContractSuite) written() map[string]string {
	out := map[string]string{}
	for _, dir := range []string{fixture.StateBase(s.T()), s.cacheDir} {
		s.Require().NoError(filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			body, err := os.ReadFile(path)
			out[path] = string(body)
			return err
		}))
	}
	return out
}

func (s *staleContractSuite) TestJobTreeWritesNothingForARowTheSweepEnds() {
	seed(s.T(), s.store, jobtypes.Job{ID: "root", State: jobtypes.StatePass})
	seed(s.T(), s.store, jobtypes.Job{ID: "root/orphan", Parent: "root", State: jobtypes.StateRunning})
	before := s.written()

	got := checkJobTree(s.T().Context(), place(s.T(), s.cacheDir, s.root), config.Jobs{}, time.Now().Unix())

	s.Equal(check.Check{Name: "job-tree", Status: check.OK, Message: "every live job has a live root and a recent update"}, got)
	s.Equal(before, s.written())
}

func (s *staleContractSuite) TestJobTreeDoesNotConvertAnOlderStore() {
	path, err := s.store.Path()
	s.Require().NoError(err)
	s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
	older := `{"id":"adj/stateless","created":1,"updated":1}` + "\n"
	s.Require().NoError(os.WriteFile(path, []byte(older), 0o644))

	got := checkJobTree(s.T().Context(), place(s.T(), s.cacheDir, s.root), config.Jobs{}, time.Now().Unix())

	s.Equal(check.Check{Name: "job-tree", Status: check.Fail, Evidence: check.EvidenceUnknown}, withoutWording(got))
	s.Contains(got.Message, "MGS1021")
	after, err := os.ReadFile(path)
	s.Require().NoError(err)
	s.Equal(older, string(after))
}
