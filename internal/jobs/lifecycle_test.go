package jobs

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// TestEndedReasonSaysWhichEnd: a read-only scout its holder finished, and a row the root
// ended for an isolated worker that filed nothing, both read as abandoned no_return with no
// reason (2026-10-14). Every no_return a write records now says which end it was.
func TestEndedReasonSaysWhichEnd(t *testing.T) {
	t.Parallel()
	check := &types.LeaseCheck{Target: "test", Project: "."}
	for _, tt := range []struct {
		name     string
		row      job.Job
		filed    bool
		byHolder bool
		want     string
	}{
		{"a read-only scout that filed nothing", job.Job{ID: "s", ReadOnly: true, Registered: 1}, false, true, "ended ungraded"},
		{"a result nobody verified", job.Job{ID: "w", Check: fixtureCheck(*check), Registered: 1}, true, false, "ended unverified"},
		{"a verified rejection", job.Job{ID: "w", Registered: 1, Rejection: &job.Rejection{Submission: 1}}, true, false, "ended after rejection"},
		{"an older rejection", job.Job{ID: "w", Registered: 1, Rejection: &job.Rejection{Submission: 2}}, true, false, "ended unverified"},
		{"a row nobody took", job.Job{ID: "w", Check: fixtureCheck(*check)}, false, false, "before any holder ran"},
		{"its holder giving it up", job.Job{ID: "w", Check: fixtureCheck(*check), Registered: 1}, false, true, "abandoned by its holder"},
		{"the root ending an isolated worker's row", job.Job{ID: "w", Check: fixtureCheck(*check), Registered: 1}, false, false, "ended by someone other than its holder"},
	} {
		var attempt job.Attempt
		if tt.filed {
			attempt.Status.Result = &job.Result{}
		}
		assert.Contains(t, endedReason(tt.row, attempt, tt.byHolder), tt.want, tt.name)
	}
}

// A read-only scout declaring no check or postcondition used to end no_return "returned ungraded"
// even when its holder filed a result. Nothing but that result can grade it, so filing one
// records pass; a scout with a script check still waits to be graded.
func TestExitPassesAReadOnlyRowNothingElseGrades(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	seed(t, s, job.Job{ID: "notes", ReadOnly: true, State: job.StateRunning, Registered: 1})
	seed(t, s, job.Job{ID: "probe", ReadOnly: true, State: job.StateRunning, Registered: 1, Check: fixtureCheck(types.LeaseCheck{Script: "probe.buzz"})})
	none := func(context.Context, string) (job.CapturedRun, error) { return job.CapturedRun{}, nil }

	notes, err := Exit(t.Context(), s, "notes", &job.Result{}, none)
	require.NoError(t, err)
	notes.Generation, notes.RegisteredBy, notes.ForkedIn = 0, job.Origin{}, ""
	notes.Created, notes.Updated, notes.PostconditionAttempts = 0, 0, nil
	assert.Equal(t, job.Job{ID: "notes", ReadOnly: true, State: job.StatePass, Registered: 1, EndReason: returnedReason}, notes,
		"the store's own stamps aside, a read-only row passes and changes nothing else")

	probe, err := Exit(t.Context(), s, "probe", &job.Result{}, none)
	require.NoError(t, err)
	assert.Equal(t, job.StateExited, probe.State, "a check grades it at wait")
	assert.Empty(t, probe.EndReason)
}

// Only the holder files a result. A row nobody took names `job exec`.
func TestExitRefusesAResultFromANonHolder(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	s := tempStore(t, root)
	seed(t, s, job.Job{ID: "untaken", ReadOnly: true, State: job.StateDeclared})
	seed(t, s, job.Job{ID: "mine", ReadOnly: true, State: job.StateRunning, Registered: 1, CheckoutRoot: root})
	none := func(context.Context, string) (job.CapturedRun, error) { return job.CapturedRun{}, nil }

	_, err := Exit(t.Context(), s, "untaken", &job.Result{}, none)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "job exec untaken")
	_, err = Exit(t.Context(), s, "mine", &job.Result{}, none)
	require.NoError(t, err, "the holder files its own result")
}

// observeClaim is an observer whose diff shows exactly what rep claims.
func observeClaim(rep job.Result) Observer {
	return func(context.Context, job.Job) (Observed, error) { return claimed(rep), nil }
}

// TestExitFilesEvidenceForAWaitInAnotherCheckout keeps the lifecycle at the Store
// boundary. The resolver is the worker checkout's output cache; the waiter deliberately
// has no resolver, proving Exit copied the portable attempt onto the repository-wide row.
func TestExitFilesEvidenceForAWaitInAnotherCheckout(t *testing.T) {
	t.Parallel()

	loc := declared(t, coveredRow())
	result := passingResult()
	attempt := passingRun
	attempt.Ref = result.Validation.OutputRef
	attempt.TimestampMs = 9_999_999_999_999
	resolver := func(_ context.Context, ref string) (job.CapturedRun, error) {
		assert.Equal(t, result.Validation.OutputRef, ref)
		return attempt, nil
	}

	exited, err := Exit(t.Context(), boundStore(loc, result.Job), result.Job, &result, resolver)
	require.NoError(t, err)
	assert.Equal(t, job.StateExited, exited.State)
	filed := liveTry(t, NewStore(loc), result.Job).Status.Result
	require.NotNil(t, filed)
	require.NotNil(t, exited.Attempt)
	attempt.ObservedGeneration, attempt.Check, attempt.Checkpoint = 1, exited.Check, exited.Checkpoint
	assert.Equal(t, attempt, *exited.Attempt, "the run is stamped with the generation, check and checkpoint it was filed at")
	assert.Equal(t, 1, filed.ObservedGeneration)

	status, err := Wait(t.Context(), NewStore(loc), result.Job, nil, nil, observeClaim(result), nil)
	require.NoError(t, err)
	// The primary check is LISTED, like any other gate: it is one, and reporting it only
	// when other gates existed is what let `describe job` say a check-only job had none.
	assert.True(t, status.Clean(), "a verified job carries no risk")
	status.Unresolved.Risks = nil
	assert.Equal(t, job.Status{
		Job:                result.Job,
		Verified:           true,
		Command:            result.Validation.Command,
		Gates:              []job.VerificationStatus{{ID: job.PrimaryPostconditionID, OutputRef: result.Validation.OutputRef, Verified: true}},
		ObservedGeneration: 1,
	}, status)

	rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, job.StatePass, rows[0].State)
}

func TestWaitIgnoresASoftPathNobodyWrote(t *testing.T) {
	t.Parallel()

	row := coveredRow()
	row.Paths.Write = append(row.Paths.Write, "docs/unwritten_test.go")
	row.Paths.Soft = []string{"docs/unwritten_test.go"}
	loc := declared(t, row)
	result := passingResult()
	attempt := passingRun
	attempt.Ref = result.Validation.OutputRef
	attempt.TimestampMs = 9_999_999_999_999
	resolver := func(context.Context, string) (job.CapturedRun, error) { return attempt, nil }

	_, err := Exit(t.Context(), boundStore(loc, result.Job), result.Job, &result, resolver)
	require.NoError(t, err)
	status, err := Wait(t.Context(), NewStore(loc), result.Job, nil, nil, observeClaim(result), nil)
	require.NoError(t, err)
	assert.True(t, status.Verified)
	assert.Empty(t, status.Violations, "an unwritten soft path is no violation")

	rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Empty(t, rows[0].Releases, "and the exit gave up no path it held")
}

func TestExitFilesEveryPostconditionForAWaitInAnotherCheckout(t *testing.T) {
	t.Parallel()

	row := postconditionRow()
	loc := declared(t, row)
	result := postconditionResult()
	attempts := map[string]job.CapturedRun{}
	for _, snapshot := range postconditionAttempts() {
		snapshot.Attempt.TimestampMs = 9_999_999_999_999
		attempts[snapshot.Attempt.Ref] = snapshot.Attempt
	}
	resolver := func(_ context.Context, ref string) (job.CapturedRun, error) { return attempts[ref], nil }

	exited, err := Exit(t.Context(), boundStore(loc, row.ID), row.ID, &result, resolver)
	require.NoError(t, err)
	require.Len(t, exited.PostconditionAttempts, 2)
	assert.Nil(t, exited.Attempt, "a gate-only job has no synthetic primary attempt")

	status, err := Wait(t.Context(), NewStore(loc), row.ID, nil, nil, observeClaim(result), nil)
	require.NoError(t, err)
	assert.True(t, status.Verified, status.Violations)
	require.Len(t, status.Gates, 2)
}

// coveredRow is acceptRow holding only what passingResult changes, so its exit narrows
// nothing and the spec keeps its generation.
func coveredRow() job.Job {
	row := acceptRow()
	row.Paths.Write = []string{"internal/ledger", "cmd/magus/ledger.go"}
	return row
}

// exitEvidenceSuite pins the evidence `job exit` files and refuses.
type exitEvidenceSuite struct {
	suite.Suite
}

func TestExitEvidence(t *testing.T) { suite.Run(t, new(exitEvidenceSuite)) }

func (s *exitEvidenceSuite) row() job.Job {
	row := acceptRow()
	row.Check = fixtureCheck(types.LeaseCheck{Target: "go::go-test", Project: "."})
	row.Validation = CheckCommand(checkIn(s.T(), row.Check))
	row.Postconditions = []job.Postcondition{job.Postcondition{ID: "lint", Check: fixtureCheck(types.LeaseCheck{Target: "lint", Project: "."})}.Resolve()}
	return row
}

func (s *exitEvidenceSuite) exit(row job.Job, result job.Result, attempt job.CapturedRun) (job.Job, error) {
	resolve := func(_ context.Context, ref string) (job.CapturedRun, error) {
		attempt.Found, attempt.Ref, attempt.Project = true, ref, "."
		attempt.TimestampMs = 9_999_999_999_999
		return attempt, nil
	}
	return Exit(s.T().Context(), boundStore(declared(s.T(), row), row.ID).InWorkspace(goCheckWorkspace(".")), row.ID, &result, resolve)
}

func (s *exitEvidenceSuite) TestOwedPostconditionNeedsNoRef() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Owed: OwedNoSeat}}

	exited, err := s.exit(row, result, job.CapturedRun{Target: "go-test"})

	s.Require().NoError(err)
	s.Equal(job.StateExited, exited.State)
	s.Empty(exited.PostconditionAttempts)
}

func (s *exitEvidenceSuite) TestOwedPostconditionCitingARefIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, Owed: OwedNoSeat}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Owed: OwedNoSeat, OutputRef: "out9"}}

	_, err := s.exit(row, result, job.CapturedRun{Target: "lint"})

	s.ErrorContains(err, `postcondition "lint" is filed as owed and cites output ref "out9"`)
}

func (s *exitEvidenceSuite) TestRefuseOwedReasonAcceptsRemoteCI() {
	result := passingResult()
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Owed: owedRemoteCI}}
	s.Require().NoError(refuseOwedReason(result))

	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Owed: "too slow"}}
	s.ErrorContains(refuseOwedReason(result), owedRemoteCI)
}

// lintDenial is the guard verdict the blocked tests store and cite.
const lintDenial = "denied: lint:rw outside the lease"

// verdictRef is the ref the guard verdict holding payload is stored under.
func (s *exitEvidenceSuite) verdictRef(payload string) string {
	return recorder.WritePayload(testkit.WithEnvResolver(s.T().Context()), s.T().TempDir(), journal.RefGuardVerdict, []byte(payload)).Ref
}

// blockedResult passes row's check and owes its lint postcondition as blocked by ref.
func blockedResult(row job.Job, ref string) job.Result {
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Owed: owedBlocked + ref}}
	return result
}

func blockedRun(_ context.Context, ref string) (job.CapturedRun, error) {
	return job.CapturedRun{Found: true, Ref: ref, Project: ".", Target: "go-test", TimestampMs: 9_999_999_999_999}, nil
}

// exitBlocked exits s.row() with its lint postcondition owed as blocked by ref, in a
// workspace whose trail stores the guard verdicts in stored.
func (s *exitEvidenceSuite) exitBlocked(ref string, stored ...string) (Location, error) {
	row := s.row()
	loc := declared(s.T(), row)
	for _, verdict := range stored {
		s.Require().NotEmpty(recorder.WritePayload(testkit.WithEnvResolver(s.T().Context()), loc.CacheDir, journal.RefGuardVerdict, []byte(verdict)).Ref)
	}
	result := blockedResult(row, ref)
	_, err := Exit(s.T().Context(), boundStore(loc, row.ID).InWorkspace(goCheckWorkspace(".")), row.ID, &result, blockedRun)
	return loc, err
}

func (s *exitEvidenceSuite) TestABlockNamingAStoredGuardVerdictIsFiled() {
	_, err := s.exitBlocked(s.verdictRef(lintDenial), lintDenial)

	s.NoError(err)
}

func (s *exitEvidenceSuite) TestABlockNamingAnUnstoredGuardVerdictIsRefused() {
	_, err := s.exitBlocked("grd0123456789abcdef")

	s.ErrorContains(err, `postcondition "lint" is owed as blocked by grd0123456789abcdef, and no guard verdict by that ref is stored under`)
}

func (s *exitEvidenceSuite) TestABlockNamingACatalogCodeIsRefused() {
	_, err := s.exitBlocked(string(types.GateNotRun))

	s.ErrorContains(err, fmt.Sprintf("%q names no guard verdict (grd and 16 hex characters)", types.GateNotRun))
}

func (s *exitEvidenceSuite) TestABlockNamingProseIsRefused() {
	_, err := s.exitBlocked("the guard said no")

	s.ErrorContains(err, `"the guard said no" names no guard verdict (grd and 16 hex characters)`)
}

func (s *exitEvidenceSuite) TestABlockNamingNothingIsRefused() {
	_, err := s.exitBlocked("")

	s.ErrorContains(err, `"" names no guard verdict (grd and 16 hex characters)`)
}

func (s *exitEvidenceSuite) TestReapingAResultNamingAnUnstoredVerdictIsRefused() {
	row := s.row()
	result := blockedResult(row, "grd0123456789abcdef")

	_, err := Wait(s.T().Context(), NewStore(declared(s.T(), row)), row.ID, &result, blockedRun, nil, nil)

	s.ErrorContains(err, `postcondition "lint" is owed as blocked by grd0123456789abcdef, and no guard verdict by that ref is stored under`)
}

// A row whose only unmet checks the harness blocked stays exited for the root. An
// attention row tells the root, so it need not poll.
func (s *exitEvidenceSuite) TestARowOnlyTheHarnessBlockedWaitsForTheRoot() {
	ref := s.verdictRef(lintDenial)
	loc, err := s.exitBlocked(ref, lintDenial)
	s.Require().NoError(err)
	id := s.row().ID
	observe := observeClaim(blockedResult(s.row(), ref))

	status, err := Wait(s.T().Context(), NewStore(loc).InWorkspace(goCheckWorkspace(".")), id, nil, nil, observe, nil)

	s.Require().NoError(err)
	s.False(status.Verified)
	s.Require().Equal([]string{"lint"}, blockedGates(status), status.Violations)
	s.Contains(strings.Join(status.Notes, "\n"), id+" stays exited for the root: the harness blocked postcondition(s) lint")
	rows, err := NewStore(loc).List(s.T().Context(), job.IncludingEnded(), job.Swept())
	s.Require().NoError(err)
	s.Equal(job.StateExited, rows[slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == id })].State)
	queue := attentionRows(s.T(), loc.Root)
	s.Require().Len(queue, 1)
	got := queue[0]
	s.Contains(got.Message, id+" stays exited for the root")
	got.ID, got.Invocation, got.OpenedMs, got.Message = "", "", 0, ""
	got.Origin = types.AttentionOrigin{}
	s.Equal(sessions.AttentionRequest{
		Lease: id, Source: blockedSource, Outcome: string(types.OutcomeFailed), Severity: string(types.SeverityWarning),
	}, got)
}

func (s *exitEvidenceSuite) TestAFailedRunCitedWithNoFollowUpIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}

	_, err := s.exit(row, result, job.CapturedRun{Target: "go-test", Failed: true})

	s.ErrorContains(err, "output ref out1")
	s.ErrorContains(err, "follow_ups")
}

func (s *exitEvidenceSuite) TestAFailedGateCitedWithNoFollowUpIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, Owed: OwedNoSeat}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", OutputRef: "out2"}}

	_, err := s.exit(row, result, job.CapturedRun{Target: "lint", Failed: true})

	s.ErrorContains(err, "output ref out2")
}

func (s *exitEvidenceSuite) TestAFailedRunCitedWithAFollowUpIsFiled() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}
	result.FollowUps = []string{"the ledger test still fails, output ref out1"}

	exited, err := s.exit(row, result, job.CapturedRun{Target: "go-test", Failed: true})

	s.Require().NoError(err)
	s.Equal(job.StateExited, exited.State)
}

func (s *exitEvidenceSuite) TestAnUnrunPostconditionNeedsNoFollowUp() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Unrun: "no seat in this environment"}}

	_, err := s.exit(row, result, job.CapturedRun{Target: "go-test"})

	s.NoError(err)
}

func (s *exitEvidenceSuite) TestOwedCheckCitingARefIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, Owed: OwedNoSeat, OutputRef: "out9"}

	_, err := s.exit(row, result, job.CapturedRun{Target: "go-test"})

	s.ErrorContains(err, `files its check as owed and cites output ref "out9"`)
}

func (s *exitEvidenceSuite) TestPostconditionWithNeitherRefNorOwedIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint"}}

	_, err := s.exit(row, result, job.CapturedRun{Target: "go-test"})

	s.ErrorContains(err, `postcondition "lint" names none of output_ref, owed or unrun`)
}

func (s *exitEvidenceSuite) TestUnrunPostconditionNeedsNoRef() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Unrun: "node_modules is missing"}}

	exited, err := s.exit(row, result, job.CapturedRun{Target: "go-test"})

	s.Require().NoError(err)
	s.Equal(job.StateExited, exited.State)
	s.Empty(exited.PostconditionAttempts)
}

func (s *exitEvidenceSuite) TestUnrunPostconditionCitingARefIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Unrun: "disk under its floor", OutputRef: "out9"}}

	_, err := s.exit(row, result, job.CapturedRun{Target: "go-test"})

	s.ErrorContains(err, `postcondition "lint" is filed as unrun and cites output ref "out9"`)
}

func (s *exitEvidenceSuite) TestACheckBothOwedAndUnrunIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, Owed: OwedNoSeat, Unrun: "disk under its floor"}

	_, err := s.exit(row, result, job.CapturedRun{Target: "go-test"})

	s.ErrorContains(err, "files its check as both owed and unrun")
}

func (s *exitEvidenceSuite) TestPostconditionRefNamingAnotherCommandIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, Owed: OwedNoSeat}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", OutputRef: "out9"}}

	_, err := s.exit(row, result, job.CapturedRun{Target: "build"})

	s.ErrorContains(err, `postcondition "lint" cites output ref "out9"`)
	s.ErrorContains(err, "cite a run of that check, or file it as owed")
}

func (s *exitEvidenceSuite) TestCheckRefNamingAnotherCommandIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out9"}

	_, err := s.exit(row, result, job.CapturedRun{Target: "build"})

	s.ErrorContains(err, `postcondition "check" cites output ref "out9"`)
}

// exitOverCreated exits a row whose derived lint postcondition was forked over a.go alone,
// before the job created web/new.ts, citing a lint run forwarding args.
func (s *exitEvidenceSuite) exitOverCreated(args ...string) error {
	row := s.row()
	row.Paths.Write = []string{"a.go", "web/new.ts"}
	lint := job.Postcondition{ID: "lint", Derived: true, Check: fixtureCheck(types.LeaseCheck{Target: "lint", Project: ".", Args: []string{"a.go"}})}.Resolve()
	row.Postconditions = []job.Postcondition{lint}
	loc := declared(s.T(), row)
	for _, f := range []string{"a.go", "web/new.ts"} {
		full := filepath.Join(loc.Root, filepath.FromSlash(f))
		s.Require().NoError(os.MkdirAll(filepath.Dir(full), 0o755))
		s.Require().NoError(os.WriteFile(full, []byte("x\n"), 0o644))
	}
	result := passingResult()
	result.ChangedPaths = []string{"a.go", "web/new.ts"}
	result.Validation = job.ResultValidation{Command: row.Validation, Owed: OwedNoSeat}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", OutputRef: "out1"}}
	resolve := func(_ context.Context, ref string) (job.CapturedRun, error) {
		return job.CapturedRun{Found: true, Ref: ref, Project: ".", Target: "lint", ExtraArgs: args, TimestampMs: 9_999_999_999_999}, nil
	}
	_, err := Exit(s.T().Context(), boundStore(loc, row.ID).InWorkspace(goCheckWorkspace(".")), row.ID, &result, resolve)
	return err
}

func (s *exitEvidenceSuite) TestALintRunLeavingOutACreatedFileNamesTheCommandThatLintsIt() {
	err := s.exitOverCreated("a.go")

	s.ErrorContains(err, "lint . -- a.go web/new.ts`")
}

// exitDocs exits a row with a derived docs lint over one page, having changed the
// named files and linted that page. A store opened without the workspace cannot tell
// which files the docs lint reads.
func (s *exitEvidenceSuite) exitDocs(withWorkspace bool, changed ...string) error {
	row := s.row()
	row.Paths.Write = changed
	lint := job.Postcondition{ID: "lint", Derived: true, Check: fixtureCheck(types.LeaseCheck{Target: "lint", Project: "docs", Args: []string{"x.md"}})}.Resolve()
	row.Postconditions = []job.Postcondition{lint}
	loc := declared(s.T(), row)
	for _, f := range changed {
		full := filepath.Join(loc.Root, filepath.FromSlash(f))
		s.Require().NoError(os.MkdirAll(filepath.Dir(full), 0o755))
		s.Require().NoError(os.WriteFile(full, []byte("x\n"), 0o644))
	}
	ws := goCheckWorkspace(".")
	ws.Projects = append(ws.Projects,
		lintProject("docs", "**/*.md **/*.buzz **/*.yaml", "**/*.md", "**/*.yaml"),
		lintProject("docs/agents", "*.yaml"))
	result := passingResult()
	result.ChangedPaths = changed
	result.Validation = job.ResultValidation{Command: row.Validation, Owed: OwedNoSeat}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", OutputRef: "out1"}}
	resolve := func(_ context.Context, ref string) (job.CapturedRun, error) {
		return job.CapturedRun{Found: true, Ref: ref, Project: "docs", Target: "lint", ExtraArgs: []string{"x.md"}, TimestampMs: 9_999_999_999_999}, nil
	}
	store := boundStore(loc, row.ID)
	if withWorkspace {
		store = store.InWorkspace(ws)
	}
	_, err := Exit(s.T().Context(), store, row.ID, &result, resolve)
	return err
}

func (s *exitEvidenceSuite) TestAChangedFileTheDocsLintDoesNotReadIsNotItsToLint() {
	s.NoError(s.exitDocs(true, "docs/x.md", "docs/magusfile.buzz", "docs/agents/rules.yaml"))
}

func (s *exitEvidenceSuite) TestAChangedPageTheDocsLintLeftOutIsStillRefused() {
	s.ErrorContains(s.exitDocs(true, "docs/x.md", "docs/y.md"), "lint docs -- x.md y.md`")
}

func (s *exitEvidenceSuite) TestWithoutTheWorkspaceTheDocsLintAnswersForEveryFileAndSaysSo() {
	err := s.exitDocs(false, "docs/x.md", "docs/magusfile.buzz")

	s.ErrorContains(err, "its check runs `magus run lint docs -- x.md magusfile.buzz`")
	s.ErrorContains(err, "its lint was graded over every file under docs, since this door opened the job store without a workspace")
}

func (s *exitEvidenceSuite) TestALintRunOverACreatedFileIsTheDerivedCheck() {
	s.NoError(s.exitOverCreated("a.go", "web/new.ts"))
}

// exitUnderDefaults is exit in a workspace setting default_charms: [rw].
func (s *exitEvidenceSuite) exitUnderDefaults(row job.Job, attempt job.CapturedRun) (job.Job, error) {
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}
	result.VerificationEvidence = []job.VerificationEvidence{{GateID: "lint", Owed: OwedNoSeat}}
	loc := declared(s.T(), row)
	s.Require().NoError(os.WriteFile(filepath.Join(loc.Root, "magus.yaml"), []byte("default_charms: [rw]\n"), 0o644))
	resolve := func(_ context.Context, ref string) (job.CapturedRun, error) {
		attempt.Found, attempt.Ref, attempt.Project = true, ref, "."
		attempt.TimestampMs = 9_999_999_999_999
		return attempt, nil
	}
	return Exit(s.T().Context(), boundStore(loc, row.ID).InWorkspace(goCheckWorkspace(".")), row.ID, &result, resolve)
}

func (s *exitEvidenceSuite) TestRunUnderTheDefaultCharmsIsTheCheck() {
	_, err := s.exitUnderDefaults(s.row(), job.CapturedRun{Target: "go-test:rw"})

	s.NoError(err)
}

func (s *exitEvidenceSuite) TestRunSkippingTheDefaultCharmsIsRefused() {
	_, err := s.exitUnderDefaults(s.row(), job.CapturedRun{Target: "go-test"})

	s.ErrorContains(err, `postcondition "check" cites output ref "out1"`)
	s.ErrorContains(err, "go-test:rw")
}

func (s *exitEvidenceSuite) TestRunUnderDefaultsOfACheckOptingOutIsRefused() {
	row := s.row()
	check := checkIn(s.T(), row.Check)
	check.NoDefaultCharms = true
	row.Check = fixtureCheck(check)

	_, err := s.exitUnderDefaults(row, job.CapturedRun{Target: "go-test:rw"})

	s.ErrorContains(err, `postcondition "check" cites output ref "out1"`)
}

func (s *exitEvidenceSuite) TestRunOfACheckOptingOutOfDefaultsIsTheCheck() {
	row := s.row()
	check := checkIn(s.T(), row.Check)
	check.NoDefaultCharms = true
	row.Check = fixtureCheck(check)

	_, err := s.exitUnderDefaults(row, job.CapturedRun{Target: "go-test"})

	s.NoError(err)
}

func (s *exitEvidenceSuite) TestACharmWithNoDefaultsIsRefused() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}

	_, err := s.exit(row, result, job.CapturedRun{Target: "go-test:rw"})

	s.ErrorContains(err, `postcondition "check" cites output ref "out1"`)
}

func (s *exitEvidenceSuite) TestTestFilterStaysTheSameCommand() {
	row := s.row()
	result := passingResult()
	result.Validation = job.ResultValidation{Command: row.Validation, OutputRef: "out1"}

	_, err := s.exit(row, result, job.CapturedRun{Target: "go-test", ExtraArgs: []string{"-run", "TestX"}})

	s.NoError(err)
}

// rowKeepsItsPathsSuite pins a row's write paths through exit and re-take.
type rowKeepsItsPathsSuite struct {
	suite.Suite
}

func TestRowKeepsItsPaths(t *testing.T) { suite.Run(t, new(rowKeepsItsPathsSuite)) }

func (s *rowKeepsItsPathsSuite) resolver(result job.Result) AttemptResolver {
	return func(context.Context, string) (job.CapturedRun, error) {
		attempt := passingRun
		attempt.Ref, attempt.TimestampMs = result.Validation.OutputRef, 9_999_999_999_999
		return attempt, nil
	}
}

func (s *rowKeepsItsPathsSuite) exit(loc Location, id string, result job.Result) job.Job {
	s.T().Helper()
	exited, err := Exit(s.T().Context(), boundStore(loc, id), id, &result, s.resolver(result))
	s.Require().NoError(err)
	return exited
}

func (s *rowKeepsItsPathsSuite) TestExitKeepsAPathTheResultDoesNotName() {
	row := acceptRow()
	loc := declared(s.T(), row)
	result := passingResult()

	exited := s.exit(loc, row.ID, result)

	s.Equal(row.Paths.Write, exited.Paths.Write)
	s.Empty(exited.Releases)

	status, err := Wait(s.T().Context(), NewStore(loc), row.ID, nil, nil, observeClaim(result), nil)
	s.Require().NoError(err)
	s.True(status.Verified, status.Violations)
}

func (s *rowKeepsItsPathsSuite) TestAbandonmentKeepsEveryPath() {
	kept := acceptRow()
	loc := declared(s.T(), kept)
	stored, err := Exit(s.T().Context(), boundStore(loc, kept.ID), kept.ID, nil, nil)
	s.Require().NoError(err)
	s.Equal(kept.Paths.Write, stored.Paths.Write)
}

func (s *rowKeepsItsPathsSuite) TestRejectionGivesUpOnlyAnUntouchedPathAnotherJobTook() {
	taker := job.Job{ID: "taker", Agent: job.Instructed("c"), Paths: job.Paths{Write: []string{"docs/reference/*.md"}}, State: job.StateRunning}
	row := acceptRow()
	loc := declared(s.T(), row, taker)
	result := passingResult()
	s.exit(loc, row.ID, result)

	empty := result
	empty.ChangedPaths = nil
	status, err := Wait(s.T().Context(), NewStore(loc), row.ID, &empty, s.resolver(result), nil, nil)
	s.Require().NoError(err)
	s.False(status.Verified)
	s.Contains(strings.Join(status.Notes, "\n"), "gave up what it never touched")
	s.Contains(strings.Join(status.Notes, "\n"), "docs/reference/*.md")

	rows, err := NewStore(loc).List(s.T().Context(), job.IncludingEnded(), job.Swept())
	s.Require().NoError(err)
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == row.ID })
	s.Equal(job.StateRunning, rows[i].State)
	s.Equal([]string{"internal/ledger", "cmd/magus/ledger.go"}, rows[i].Paths.Write)
}

func TestWaitKeepsARejectedJobOpen(t *testing.T) {
	t.Parallel()

	row := acceptRow()
	loc := declared(t, row)
	result := passingResult()
	result.ChangedPaths = nil // a writing job cannot be accepted on an empty claimed change set

	status, err := Wait(t.Context(), NewStore(loc), row.ID, &result, func(_ context.Context, _ string) (job.CapturedRun, error) {
		return passingRun, nil
	}, nil, nil)
	require.NoError(t, err)
	assert.False(t, status.Verified)
	assert.Contains(t, status.Violations, "job harness/ledger-accept is not read-only and the result claims no changed paths at all")

	rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, job.StateRunning, rows[0].State, "a rejected result is evidence to repair, not a terminal verdict")
}

// A rejection is recorded for the next attempt to read, in the verdict's write and with the
// row's heartbeat untouched; a pass clears it.
func TestWaitRecordsARejectionAndAPassClearsIt(t *testing.T) {
	t.Parallel()

	row := acceptRow()
	loc := declared(t, row)
	before, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	run := passingRun
	run.Ref, run.TimestampMs = passingResult().Validation.OutputRef, 9_999_999_999_999
	resolve := func(context.Context, string) (job.CapturedRun, error) { return run, nil }
	empty := passingResult()
	empty.ChangedPaths = nil

	_, err = Wait(t.Context(), NewStore(loc), row.ID, &empty, resolve, nil, nil)
	require.NoError(t, err)

	rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.NotNil(t, rows[0].Rejection)
	assert.Contains(t, rows[0].Rejection.Violations, "job harness/ledger-accept is not read-only and the result claims no changed paths at all")
	assert.Positive(t, rows[0].Rejection.At)
	assert.Equal(t, 1, rows[0].Rejection.ObservedGeneration)
	assert.Equal(t, before[0].Updated, rows[0].Updated, "the waiter is not the holder, so the heartbeat stays")

	result := passingResult()
	status, err := Wait(t.Context(), NewStore(loc), row.ID, &result, resolve, observeClaim(result), nil)
	require.NoError(t, err)
	require.True(t, status.Verified, status.Violations)
	rows, err = NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Nil(t, rows[0].Rejection)
}

// A spec change that leaves the check alone keeps the run filed for it, so the wait passes
// on it with no prior evidence.
func TestWaitKeepsTheRunOfACheckTheSpecChangeLeftAlone(t *testing.T) {
	t.Parallel()

	loc := declared(t, coveredRow())
	result := passingResult()
	attempt := passingRun
	attempt.Ref, attempt.TimestampMs = result.Validation.OutputRef, 9_999_999_999_999
	resolver := func(context.Context, string) (job.CapturedRun, error) { return attempt, nil }
	_, err := Exit(t.Context(), boundStore(loc, result.Job), result.Job, &result, resolver)
	require.NoError(t, err)
	respecced, err := NewStore(loc).Update(t.Context(), result.Job, func(u *job.Job) { u.Agent = job.Instructed("also cover the console") })
	require.NoError(t, err)
	require.Equal(t, 2, respecced.Generation)

	status, err := Wait(t.Context(), NewStore(loc), result.Job, nil, nil, observeClaim(result), nil)
	require.NoError(t, err)
	assert.True(t, status.Verified, status.Violations)
	assert.Zero(t, status.PriorGeneration)
}

// A run of a check the spec changed never passes a wait: the wait says which generation it
// came from and what to run again, and describe labels it prior.
func TestWaitNeverPassesOnEvidenceOfAnEarlierSpec(t *testing.T) {
	t.Parallel()

	loc := declared(t, coveredRow())
	result := passingResult()
	attempt := passingRun
	attempt.Ref, attempt.TimestampMs = result.Validation.OutputRef, 9_999_999_999_999
	resolver := func(context.Context, string) (job.CapturedRun, error) { return attempt, nil }
	_, err := Exit(t.Context(), boundStore(loc, result.Job), result.Job, &result, resolver)
	require.NoError(t, err)
	respecced, err := NewStore(loc).Update(t.Context(), result.Job, func(u *job.Job) {
		check := types.LeaseCheck{Target: "go::go-test", Project: ".", Args: []string{"-run", "Ledger|Console"}}
		u.Check, u.Validation = fixtureCheck(check), CheckCommand(check)
	})
	require.NoError(t, err)
	require.Equal(t, 2, respecced.Generation)

	described, _, err := GradeGates(t.Context(), NewStore(loc), result.Job, observeClaim(result))
	require.NoError(t, err)
	wantDescribed := described
	wantDescribed.PriorGeneration, wantDescribed.ObservedGeneration = 1, 2
	wantDescribed.Verified = false // the run of generation 1 no longer grades the check
	assert.Equal(t, wantDescribed, described)

	status, err := Wait(t.Context(), NewStore(loc), result.Job, nil, nil, observeClaim(result), nil)
	require.NoError(t, err)
	assert.False(t, status.Verified)
	assert.Equal(t, 1, status.PriorGeneration)
	i := slices.IndexFunc(status.Violations, func(v string) bool {
		return strings.HasPrefix(v, "the evidence is from generation 1 and the spec is now generation 2: run ")
	})
	require.GreaterOrEqual(t, i, 0, status.Violations)
	assert.Contains(t, status.Violations[i], "go-test", "the violation names the check to run again")
	rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, job.StateRunning, rows[0].State, "the rejection sends it back to rework")
	require.NotNil(t, rows[0].Rejection)
	assert.Equal(t, 2, rows[0].Rejection.ObservedGeneration)
}

// lineageRow is acceptRow renamed into a tree under parent.
func lineageRow(id, parent string) job.Job {
	row := acceptRow()
	row.ID, row.Parent = id, parent
	return row
}

// lineage is a worker's tree: its root, the worker, a sibling, a row outside the tree,
// and below the worker whatever the case adds.
func lineage(below ...job.Job) []job.Job {
	return append([]job.Job{
		lineageRow("root", ""),
		lineageRow("root/worker", "root"),
		lineageRow("root/sibling", "root"),
		lineageRow("other", ""),
	}, below...)
}

// waitAs waits on target as the worker leased to holder, with a result that verifies.
func waitAs(t *testing.T, loc Location, holder, target string) (job.Status, error) {
	t.Helper()
	result := passingResult()
	result.Job = target
	attempt := passingRun
	attempt.Ref = result.Validation.OutputRef
	attempt.TimestampMs = 9_999_999_999_999
	return Wait(t.Context(), boundStore(loc, holder), target, &result, func(context.Context, string) (job.CapturedRun, error) {
		return attempt, nil
	}, observeClaim(result), nil)
}

// jobStates maps each row in loc's store to its state.
func jobStates(t *testing.T, loc Location) map[string]job.State {
	t.Helper()
	rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	out := map[string]job.State{}
	for _, row := range rows {
		out[row.ID] = row.State
	}
	return out
}

func TestWaitLetsAHolderVerifyItsDescendants(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		rows   []job.Job
		target string
	}{
		"child": {
			rows:   lineage(lineageRow("root/worker/child", "root/worker")),
			target: "root/worker/child",
		},
		"grandchild": {
			rows: lineage(
				lineageRow("root/worker/child", "root/worker"),
				lineageRow("root/worker/child/leaf", "root/worker/child"),
			),
			target: "root/worker/child/leaf",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			loc := declared(t, tt.rows...)
			status, err := waitAs(t, loc, "root/worker", tt.target)
			require.NoError(t, err)
			assert.True(t, status.Verified, status.Violations)

			want := map[string]job.State{}
			for _, row := range tt.rows {
				want[row.ID] = job.StateRunning
			}
			want[tt.target] = job.StatePass
			assert.Equal(t, want, jobStates(t, loc))
		})
	}
}

func TestWaitRefusesAHolderOutsideItsDescendants(t *testing.T) {
	t.Parallel()

	for name, target := range map[string]string{
		"its own row": "root/worker",
		"a sibling":   "root/sibling",
		"an ancestor": "root",
		"unrelated":   "other",
		"undeclared":  "root/worker/ghost",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rows := lineage(lineageRow("root/worker/child", "root/worker"))
			loc := declared(t, rows...)
			_, err := waitAs(t, loc, "root/worker", target)
			require.EqualError(t, err, "jobs: this checkout holds the lease on root/worker and a holder does not verify its own work")

			want := map[string]job.State{}
			for _, row := range rows {
				want[row.ID] = job.StateRunning
			}
			assert.Equal(t, want, jobStates(t, loc), "a refused wait writes nothing")
		})
	}
}

// plant writes rows exactly as given, timestamps included, which no write door allows.
func plant(t *testing.T, s *Store, rows ...job.Job) {
	t.Helper()
	require.NoError(t, s.Rewrite(t.Context(), func(f *job.Rows) error {
		*f = job.Rows{Jobs: rows}
		return nil
	}))
}

// sweepStore is a temp store whose sweep runs at now with a fixed jobs.stale_after, its
// stderr lines captured.
func sweepStore(t *testing.T, now int64, staleAfter time.Duration) (*Store, *strings.Builder) {
	t.Helper()
	s := tempStore(t, t.TempDir())
	var notices strings.Builder
	s.clock = func() time.Time { return time.Unix(now, 0) }
	s.staleAfter = &staleAfter
	s.notices = &notices
	return s, &notices
}

func states(t *testing.T, s *Store) map[string]job.Job {
	t.Helper()
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	out := map[string]job.Job{}
	for _, r := range rows {
		out[r.ID] = r
	}
	return out
}

func TestListEndsProvablyDeadJobs(t *testing.T) {
	const now = int64(100_000)
	fresh := now - 60
	old := now - int64((3 * time.Hour).Seconds())
	gone := filepath.Join(t.TempDir(), "removed-worktree")
	here := t.TempDir()
	notDir := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(notDir, nil, 0o644))

	tests := []struct {
		name       string
		staleAfter time.Duration
		rows       []job.Job
		ended      map[string]string
	}{
		{
			name: "a child of an ended parent ends with it",
			rows: []job.Job{
				{ID: "root", State: job.StatePass, Updated: fresh},
				{ID: "root/a", Parent: "root", State: job.StateRunning, Registered: fresh, Updated: fresh},
			},
			ended: map[string]string{"root/a": "parent root ended as pass, and its tree ends with it"},
		},
		{
			name: "the whole tree under an ended root ends, grandchildren included",
			rows: []job.Job{
				{ID: "root", State: job.StateNoReturn, Updated: fresh},
				{ID: "root/a", Parent: "root", State: job.StateRunning, Updated: fresh},
				{ID: "root/a/b", Parent: "root/a", State: job.StateExited, Updated: fresh},
			},
			ended: map[string]string{
				"root/a":   "parent root ended as no_return, and its tree ends with it",
				"root/a/b": "ancestor root ended as no_return, and its tree ends with it",
			},
		},
		{
			name: "a job taken in a checkout that no longer exists ends, and its children with it",
			rows: []job.Job{
				{ID: "w", State: job.StateDeclared, Registered: fresh, CheckoutRoot: gone, Updated: fresh},
				{ID: "w/c", Parent: "w", State: job.StateDeclared, Updated: fresh},
			},
			ended: map[string]string{
				"w":   fmt.Sprintf("taken in %s, which no longer exists", gone),
				"w/c": "parent w ended as no_return, and its tree ends with it",
			},
		},
		{
			name: "a checkout that is still there, one that cannot be read, and an exited holder all stay live",
			rows: []job.Job{
				{ID: "present", State: job.StateRunning, Registered: fresh, CheckoutRoot: here, Updated: old},
				{ID: "undecidable", State: job.StateRunning, Registered: fresh, CheckoutRoot: filepath.Join(notDir, "sub"), Updated: old},
				{ID: "returned", State: job.StateExited, Registered: fresh, CheckoutRoot: gone, Updated: old},
			},
		},
		{
			name:       "a declared job nobody took ends once it is older than stale_after",
			staleAfter: 2 * time.Hour,
			rows: []job.Job{
				{ID: "untaken", State: job.StateDeclared, Updated: old},
				{ID: "recent", State: job.StateDeclared, Updated: fresh},
				{ID: "taken", State: job.StateDeclared, Registered: old, Updated: old},
				{ID: "running", State: job.StateRunning, Updated: old},
				{ID: "maintenance", RegisteredBy: job.Origin{EntryPoint: job.EntryPointServer}, State: job.StateDeclared, Updated: old},
			},
			ended: map[string]string{"untaken": "declared and never taken, untouched for 3h0m0s (jobs.stale_after is 2h0m0s)"},
		},
		{
			name:       "a declared job waiting on a running dependency is queued, and an exited one starts its clock",
			staleAfter: 2 * time.Hour,
			rows: []job.Job{
				{ID: "first", State: job.StateRunning, Registered: fresh, Updated: fresh},
				{ID: "handed-back", State: job.StateExited, Registered: fresh, Updated: old},
				{ID: "just-handed-back", State: job.StateExited, Registered: fresh, Updated: fresh},
				{ID: "queued", State: job.StateDeclared, DependsOn: []string{"first"}, Updated: old},
				{ID: "queued-on-exited", State: job.StateDeclared, DependsOn: []string{"handed-back"}, Updated: old},
				{ID: "queued-on-just-exited", State: job.StateDeclared, DependsOn: []string{"just-handed-back"}, Updated: old},
			},
			ended: map[string]string{"queued-on-exited": "declared and never taken, untouched for 3h0m0s (jobs.stale_after is 2h0m0s)"},
		},
		{
			name:       "a waiter's clock starts when its last dependency ended",
			staleAfter: 2 * time.Hour,
			rows: []job.Job{
				{ID: "just-done", State: job.StatePass, Updated: fresh},
				{ID: "long-done", State: job.StatePass, Updated: old},
				{ID: "unblocked", State: job.StateDeclared, DependsOn: []string{"just-done", "long-done"}, Updated: old},
				{ID: "forgotten", State: job.StateDeclared, DependsOn: []string{"long-done"}, Updated: old - 60},
			},
			ended: map[string]string{"forgotten": "declared and never taken, untouched for 3h0m0s (jobs.stale_after is 2h0m0s)"},
		},
		{
			name:       "a checkout_root with no registration is not a holder",
			staleAfter: 2 * time.Hour,
			rows: []job.Job{
				{ID: "forked", State: job.StateDeclared, CheckoutRoot: here, Updated: old},
			},
			ended: map[string]string{"forked": "declared and never taken, untouched for 3h0m0s (jobs.stale_after is 2h0m0s)"},
		},
		{
			name: "a taken job past its deadline ends, and so does its tree; an untaken or returned one stays",
			rows: []job.Job{
				{ID: "late", State: job.StateRunning, Registered: fresh, Deadline: now - 600, Updated: fresh},
				{ID: "late/c", Parent: "late", State: job.StateRunning, Registered: fresh, Updated: fresh},
				{ID: "untaken", State: job.StateDeclared, Deadline: now - 600, Updated: fresh},
				{ID: "returned", State: job.StateExited, Registered: fresh, Deadline: now - 600, Updated: fresh},
				{ID: "in-time", State: job.StateRunning, Registered: fresh, Deadline: now + 600, Updated: fresh},
			},
			ended: map[string]string{
				"late":   "overdue: its deadline passed 10m0s ago",
				"late/c": "parent late ended as no_return, and its tree ends with it",
			},
		},
		{
			name: "a zero stale_after ends nothing for age",
			rows: []job.Job{{ID: "untaken", State: job.StateDeclared, Updated: 1}},
		},
		{
			name:       "an untaken root outlives its working children and ends after the last untaken one",
			staleAfter: 2 * time.Hour,
			rows: []job.Job{
				{ID: "busy", State: job.StateDeclared, Updated: old},
				{ID: "busy/w", Parent: "busy", State: job.StateRunning, Registered: fresh, Updated: fresh},
				{ID: "idle", State: job.StateDeclared, Updated: old},
				{ID: "idle/w", Parent: "idle", State: job.StateDeclared, Updated: old},
			},
			ended: map[string]string{
				"idle/w": "declared and never taken, untouched for 3h0m0s (jobs.stale_after is 2h0m0s)",
				"idle":   "declared and never taken, untouched for 3h0m0s (jobs.stale_after is 2h0m0s)",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, notices := sweepStore(t, now, tt.staleAfter)
			plant(t, s, tt.rows...)

			got := states(t, s)
			var lines []string
			for _, want := range tt.rows {
				row := got[want.ID]
				reason, ended := tt.ended[want.ID]
				wantRow := want
				if !ended {
					assert.Equal(t, wantRow, row, "%s stays as it was", want.ID)
					continue
				}
				wantRow.State, wantRow.EndReason, wantRow.Updated = job.StateNoReturn, reason, now
				assert.Equal(t, wantRow, row, "%s ends as no_return with its reason, and ending a row is its own transition", want.ID)
				lines = append(lines, fmt.Sprintf("ended %s: %s", want.ID, reason))
			}
			gotLines := strings.Split(strings.TrimSuffix(notices.String(), "\n"), "\n")
			if len(lines) == 0 {
				gotLines = nil
			}
			assert.ElementsMatch(t, lines, gotLines, "one stderr line per ended job")
		})
	}
}

// A sweep with nothing left to end writes nothing and prints nothing, so every read after
// the first is the lock-free read it always was.
func TestListSweepIsIdempotent(t *testing.T) {
	s, notices := sweepStore(t, 100_000, time.Hour)
	plant(t, s,
		job.Job{ID: "root", State: job.StateFail, Updated: 99_000},
		job.Job{ID: "root/a", Parent: "root", State: job.StateDeclared, Updated: 99_000},
	)
	first := states(t, s)
	require.Equal(t, job.StateNoReturn, first["root/a"].State)
	path, err := s.Path()
	require.NoError(t, err)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	notices.Reset()

	assert.Equal(t, first, states(t, s))
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
	assert.Empty(t, notices.String())
}

// Exec records where the job was taken, so removing that worktree ends the job.
func TestExecRecordsTheCheckoutAndItsRemovalEndsTheJob(t *testing.T) {
	checkout := execRepository(t).Root()
	s := tempStore(t, checkout)
	var notices strings.Builder
	s.notices = &notices
	seed(t, s, job.Job{ID: "w", State: job.StateDeclared, Checkpoint: "abc"})

	taken, err := s.Exec(t.Context(), "w")
	require.NoError(t, err)
	abs, err := filepath.Abs(checkout)
	require.NoError(t, err)
	assert.Equal(t, abs, taken.CheckoutRoot)

	seed(t, s, job.Job{ID: "w", State: job.StateDeclared, Checkpoint: "abc", Agent: job.Instructed("rewritten")})
	require.NoError(t, os.RemoveAll(checkout))

	rows := states(t, s)
	assert.Equal(t, stamped(job.Job{
		ID:           "w",
		Agent:        job.Instructed("rewritten"),
		Checkpoint:   "abc",
		State:        job.StateNoReturn,
		ReportedBase: taken.ReportedBase,
		BaseVerdict:  taken.BaseVerdict,
		Registered:   taken.Registered,
		CheckoutRoot: abs,
		EndReason:    fmt.Sprintf("taken in %s, which no longer exists", abs),
	}, rows["w"]), rows["w"], "a declaration carries the store's record forward")
	assert.Equal(t, fmt.Sprintf("ended w: taken in %s, which no longer exists\n", abs), notices.String())
}

// The guard appends to unattributed every time somebody else writes inside a job's paths.
// That is not the job doing anything, and moving updated for it made dead rows look alive.
func TestUnattributedWritesLeaveUpdatedAlone(t *testing.T) {
	root := t.TempDir()
	s := tempStore(t, root)
	plant(t, s, job.Job{ID: "w", State: job.StateRunning, Paths: job.Paths{Write: []string{"a.go"}}, Created: 50, Updated: 50})

	require.NoError(t, s.RecordUnattributedWrite(t.Context(), "w", "a.go"))

	row := states(t, s)["w"]
	require.Len(t, row.Unattributed, 1)
	assert.Equal(t, int64(50), row.Updated)
}

// The sweep reads jobs.stale_after from the workspace's own magus.yaml, where a written
// zero means never and an absent key is the 2h default.
func TestSweepReadsStaleAfterFromTheWorkspace(t *testing.T) {
	old := time.Now().Add(-3 * time.Hour).Unix()
	for _, tc := range []struct {
		name, yaml string
		ended      bool
	}{
		{name: "the default ends a row three hours old", ended: true},
		{name: "a written zero is never", yaml: "jobs:\n  stale_after: 0s\n"},
		{name: "a longer window keeps it", yaml: "jobs:\n  stale_after: 4h\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.yaml != "" {
				require.NoError(t, os.WriteFile(filepath.Join(root, config.Filename), []byte(tc.yaml), 0o644))
			}
			s := tempStore(t, root)
			s.notices = io.Discard
			plant(t, s, job.Job{ID: "untaken", State: job.StateDeclared, Updated: old})

			want := job.StateDeclared
			if tc.ended {
				want = job.StateNoReturn
			}
			assert.Equal(t, want, states(t, s)["untaken"].State)
		})
	}
}

// A magus.yaml the sweep cannot read is an error on the read, never a silent default.
func TestSweepRefusesAnUnreadableWorkspaceConfig(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, config.Filename), []byte("jobs:\n  stale_aftr: 1h\n"), 0o644))
	s := tempStore(t, root)
	plant(t, s, job.Job{ID: "untaken", State: job.StateDeclared, Updated: 1})

	_, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	assert.ErrorContains(t, err, "jobs.stale_after")
}

// Exit resolves a ref the caller's checkout never recorded in the checkout the job was
// taken in, so an orchestrator can file its worker's result; with no Outputs it refuses.
func TestExitResolvesARefFromTheJobsCheckout(t *testing.T) {
	t.Parallel()

	worker := t.TempDir()
	row := acceptRow()
	row.CheckoutRoot, row.Registered = worker, 1
	result := passingResult()
	here := func(context.Context, string) (job.CapturedRun, error) { return job.CapturedRun{}, nil }

	loc := declared(t)
	plant(t, NewStore(loc), row)
	_, err := Exit(t.Context(), NewStore(loc), row.ID, &result, here)
	require.EqualError(t, err, `jobs: the result's output ref "a1b2c3d4" names no run this checkout recorded`)

	var asked []string
	loc.Outputs = func(root string) AttemptResolver {
		return func(_ context.Context, ref string) (job.CapturedRun, error) {
			asked = append(asked, root)
			if root != worker {
				return job.CapturedRun{}, nil
			}
			found := passingRun
			found.Ref = ref
			return found, nil
		}
	}
	stored, err := Exit(t.Context(), NewStore(loc), row.ID, &result, here)
	require.NoError(t, err)
	assert.Equal(t, []string{worker}, asked)
	assert.Equal(t, job.StateExited, stored.State)
	require.NotNil(t, stored.Attempt)
	assert.Equal(t, "a1b2c3d4", stored.Attempt.Ref)
}

// postconditionSymbol is one symbol the postconditionGraph holds.
type postconditionSymbol struct {
	id, label, file, signature string
	refs                       int
}

// postconditionGraph resolves the way the knowledge graph does: Refs takes the first symbol whose
// id is ref or whose label CONTAINS it, so a bare name can land on a longer one.
type postconditionGraph []postconditionSymbol

func (g postconditionGraph) Refs(ref string) (types.KnowledgeRefsOutput, bool) {
	for _, s := range g {
		if s.id == ref || strings.Contains(s.label, ref) {
			return types.KnowledgeRefsOutput{Symbol: s.id, Label: s.label, RefCount: s.refs,
				Defs: []types.KnowledgeRefSite{{File: s.file}}}, true
		}
	}
	return types.KnowledgeRefsOutput{}, false
}

func (g postconditionGraph) Resolve(input string, _ int) []types.KnowledgeMatch {
	var out []types.KnowledgeMatch
	for _, s := range g {
		if strings.Contains(s.label, input) {
			out = append(out, types.KnowledgeMatch{ID: s.id, Kind: types.KindSymbol, Label: s.label})
		}
	}
	return out
}

// SignatureMatches compares text: the shape comparison is the knowledge graph's, tested there.
func (g postconditionGraph) SignatureMatches(id, declared string) (string, bool, bool) {
	for _, s := range g {
		if s.id == id && s.signature != "" {
			return s.signature, s.signature == declared, true
		}
	}
	return "", false, false
}

// TestWaitGradesEveryPostcondition audits every postcondition kind and expectation: a real
// diff since the checkpoint, a real tree, a fuzzy graph. Each pair passes `job reap` when it
// holds and fails it otherwise.
//
// The work sits in the worker's checkout while reap runs in a clean one: grading the
// reaper's tree failed every writing job.
func TestWaitGradesEveryPostcondition(t *testing.T) {
	t.Parallel()

	repo := testkit.NewRepository(t, map[string]string{
		"api.go": "package a\n\nfunc Api() {}\n", "keep.go": "package a\n\nfunc Keep() {}\n",
		"legacy.go": "package a\n\nfunc Legacy() {}\n",
	})
	checkpoint := repo.Head()
	workerTree := repo.AddWorktree("worker")
	worker := workerTree.Root()
	workerTree.Write("api.go", "package a\n\nfunc Api() { Keep() }\n")
	require.NoError(t, os.Remove(filepath.Join(worker, "legacy.go")))
	workerTree.Write("new.go", "package a\n")
	changed := []string{"api.go", "legacy.go", "new.go"}

	// Legacy is gone and LegacyAdapter survives, which a fuzzy lookup of Legacy lands on.
	graph := postconditionGraph{
		{id: "symbol:go a/Api().", label: "Api", file: "api.go", signature: "func Api()"},
		{id: "symbol:go a/Keep().", label: "Keep", file: "keep.go", refs: 2},
		{id: "symbol:go a/Lonely().", label: "Lonely", file: "keep.go"},
		{id: "symbol:go a/LegacyAdapter().", label: "LegacyAdapter", file: "keep.go"},
	}
	paths := func(expect job.PostconditionExpect, p string) job.Postcondition {
		return job.Postcondition{ID: "postcondition", Kind: job.PostconditionKindPaths, Expect: expect, Paths: []string{p}}
	}
	symbol := func(expect job.PostconditionExpect, name string) job.Postcondition {
		return job.Postcondition{ID: "postcondition", Kind: job.PostconditionKindSymbol, Expect: expect, Symbols: []string{name}}
	}
	signature := func(name, declared string) job.Postcondition {
		return job.Postcondition{ID: "postcondition", Kind: job.PostconditionKindSymbol, Expect: job.ExpectSignature, Symbols: []string{name}, Signature: declared}
	}
	check := job.Postcondition{ID: "postcondition", Check: fixtureCheck(types.LeaseCheck{Target: "go-test", Project: "."})}
	run := job.CapturedRun{Found: true, Project: ".", Target: "go-test", Spell: "go", TimestampMs: 9_999_999_999_999}
	failed := run
	failed.Failed = true

	for _, tc := range []struct {
		name          string
		postcondition job.Postcondition
		checkpoint    string
		checkout      string
		blind         bool
		run           job.CapturedRun
		holds         bool
		why           string
	}{
		{name: "paths changed holds when the diff touches it", postcondition: paths("", "api.go"), holds: true},
		{name: "paths changed fails when it is untouched", postcondition: paths("", "keep.go"), why: `nothing matching "keep.go" changed`},
		{name: "paths changed fails when the diff is unreadable", postcondition: paths("", "api.go"), checkpoint: "0123456789abcdef0123456789abcdef01234567",
			why: "could not read what this job changed"},
		{name: "paths present holds when it is there", postcondition: paths(job.ExpectPresent, "new.go"), holds: true},
		{name: "paths present fails when it is gone", postcondition: paths(job.ExpectPresent, "legacy.go"), why: `nothing matching "legacy.go" is in the tree`},
		{name: "paths absent holds when it is gone", postcondition: paths(job.ExpectAbsent, "legacy.go"), holds: true},
		{name: "paths absent fails while it is there", postcondition: paths(job.ExpectAbsent, "keep.go"), why: `"keep.go" is still in the tree`},
		{name: "symbol changed holds when its definition changed", postcondition: symbol("", "Api"), holds: true},
		{name: "symbol changed fails when its definition is untouched", postcondition: symbol("", "Keep"), why: "none of that changed"},
		{name: "symbol changed fails when the graph is unreadable", postcondition: symbol("", "Api"), blind: true,
			why: "could not read the symbol graph"},
		{name: "symbol present holds while it resolves", postcondition: symbol(job.ExpectPresent, "Keep"), holds: true},
		{name: "symbol present fails on a longer name that survives", postcondition: symbol(job.ExpectPresent, "Legacy"),
			why: `"Legacy" is defined nowhere`},
		{name: "symbol absent holds once it resolves nowhere", postcondition: symbol(job.ExpectAbsent, "Legacy"), holds: true},
		{name: "symbol absent fails while it still resolves", postcondition: symbol(job.ExpectAbsent, "Keep"), why: `"Keep" is still defined in keep.go`},
		{name: "symbol unreferenced holds when nothing references it", postcondition: symbol(job.ExpectUnreferenced, "Lonely"), holds: true},
		{name: "symbol unreferenced fails while a reference remains", postcondition: symbol(job.ExpectUnreferenced, "Keep"),
			why: `2 place(s) still reference "Keep"`},
		{name: "symbol signature holds when the indexed declaration matches", postcondition: signature("Api", "func Api()"), holds: true},
		{name: "symbol signature fails when the declaration differs", postcondition: signature("Api", "func Api(n int)"),
			why: "\"Api\" is declared `func Api()`, and this postcondition expects `func Api(n int)`"},
		{name: "symbol signature fails when the index holds none", postcondition: signature("Keep", "func Keep()"),
			why: `the symbol index holds no signature for "Keep"`},
		{name: "symbol signature fails on a symbol defined nowhere", postcondition: signature("Legacy", "func Legacy()"),
			why: `"Legacy" is defined nowhere the graph can see`},
		{name: "symbol signature fails when the graph is unreadable", postcondition: signature("Api", "func Api()"), blind: true,
			why: "could not read the symbol graph"},
		{name: "symbol unreferenced fails once the definition is gone", postcondition: symbol(job.ExpectUnreferenced, "Legacy"),
			why: "cannot count what still names it"},
		{name: "check passed holds on a passing run", postcondition: check, run: run, holds: true},
		{name: "check passed fails on a failed run", postcondition: check, run: failed, why: "did not pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := job.Job{
				ID: "postcondition", Agent: job.Instructed("the postcondition holds"), Paths: job.Paths{Write: []string{"."}}, State: job.StateRunning, Created: 1,
				Checkpoint: cmp.Or(tc.checkpoint, checkpoint), CheckoutRoot: cmp.Or(tc.checkout, worker),
				Postconditions: []job.Postcondition{tc.postcondition.Resolve()},
			}
			loc := tempLocation(t, t.TempDir())
			plant(t, NewStore(loc), row)
			result := job.Result{Schema: job.Schema{Version: job.ResultAPIVersion}, Job: "postcondition", ChangedPaths: changed}
			if tc.run.Found {
				result.VerificationEvidence = []job.VerificationEvidence{{GateID: "postcondition", OutputRef: "ref"}}
			}
			read := GraphSymbols(graph)
			if tc.blind {
				read = nil
			}

			status, err := Wait(t.Context(), NewStore(loc), "postcondition", &result,
				func(context.Context, string) (job.CapturedRun, error) { return tc.run, nil },
				CheckpointObserver(repo.Root(), read), nil)
			require.NoError(t, err)
			require.Len(t, status.Gates, 1)
			rows, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
			require.NoError(t, err)
			if tc.holds {
				assert.True(t, status.Verified, "violations: %v", status.Violations)
				assert.Equal(t, job.StatePass, rows[0].State)
				return
			}
			assert.False(t, status.Gates[0].Verified)
			assert.Contains(t, strings.Join(status.Gates[0].Violations, "\n"), tc.why)
			assert.NotEqual(t, job.StatePass, rows[0].State, "an unmet postcondition never passes the job")
		})
	}
}

// The sweep ends a job whose checkout is gone, and a wait then answers that verdict
// rather than grade the waiter's tree in its place.
func TestWaitOnAJobWhoseCheckoutIsGoneAnswersItsEnd(t *testing.T) {
	t.Parallel()
	row := job.Job{
		ID: "gone", Agent: job.Instructed("the work is done"), Paths: job.Paths{Write: []string{"."}}, State: job.StateRunning, Created: 1,
		CheckoutRoot:   filepath.Join(t.TempDir(), "removed"),
		Postconditions: []job.Postcondition{{ID: "gone", Kind: job.PostconditionKindPaths, Paths: []string{"api.go"}}},
	}
	loc := tempLocation(t, t.TempDir())
	plant(t, NewStore(loc), row)
	result := job.Result{Schema: job.Schema{Version: job.ResultAPIVersion}, Job: "gone", ChangedPaths: []string{"api.go"}}

	status, err := Wait(t.Context(), NewStore(loc), "gone", &result,
		func(context.Context, string) (job.CapturedRun, error) { return job.CapturedRun{}, nil }, nil, nil)
	require.NoError(t, err)
	assert.False(t, status.Verified)
	assert.Empty(t, status.Gates, "nothing is graded again")
	require.Len(t, status.Violations, 1)
	assert.Contains(t, status.Violations[0], "that recorded verdict stands")

	described, _, err := GradeGates(t.Context(), NewStore(loc), row.ID, observeClaim(result))
	require.NoError(t, err)
	assert.Equal(t, status.Violations, described.Violations)
	assert.False(t, described.FootprintKnown)
	assert.Empty(t, described.Gates)
}

// pruneRows is a plan with one row for each reason prune ends a job and each it keeps one.
func pruneRows(now int64) []job.Job {
	fresh, old, deadline := now-60, now-int64((3*time.Hour).Seconds()), now-600
	return []job.Job{
		{ID: "exited", State: job.StateExited, Registered: old, Updated: old},
		{ID: "late", State: job.StateDeclared, Deadline: deadline, Updated: fresh},
		{ID: "late-held", State: job.StateRunning, Registered: fresh, Deadline: deadline, Updated: fresh},
		{ID: "late-idle", State: job.StateRunning, Registered: old, Deadline: deadline, Updated: old},
		{ID: "idle", State: job.StateRunning, Registered: old, Updated: old},
		{ID: "busy", State: job.StateRunning, Registered: fresh, Updated: fresh},
		{ID: "plan", State: job.StateDeclared, Updated: old},
		{ID: "plan/w", Parent: "plan", State: job.StateRunning, Registered: fresh, Updated: fresh},
		{ID: "old-plan", State: job.StateDeclared, Updated: old},
		{ID: "old-plan/w", Parent: "old-plan", State: job.StateRunning, Registered: old, Updated: old},
		{ID: "done", State: job.StateExited, Updated: fresh},
		{ID: "done/c", Parent: "done", State: job.StateDeclared, Updated: fresh},
		{ID: "fresh", State: job.StateDeclared, Updated: fresh},
		{ID: "maint", RegisteredBy: job.Origin{EntryPoint: job.EntryPointServer}, State: job.StateExited, Updated: old},
		{ID: "graded", State: job.StatePass, Updated: old},
	}
}

func TestJobPruneEndsOnlyRowsNobodyIsWorking(t *testing.T) {
	const now = int64(100_000)
	const exited = "exited 3h0m0s ago and nobody collected its result with `magus job reap`"
	const overdue = "overdue: its deadline passed 10m0s ago"
	const taken = "taken, then untouched for 3h0m0s (jobs.stale_after is 2h0m0s)"
	defaults := []Ending{
		{ID: "exited", Reason: exited},
		{ID: "late", Reason: overdue},
		{ID: "late-held", Reason: overdue},
		{ID: "late-idle", Reason: overdue},
		{ID: "done", Reason: "exited 1m0s ago and nobody collected its result with `magus job reap`"},
		{ID: "done/c", Reason: "parent done ended as no_return, and its tree ends with it"},
	}
	awaiting := Ending{ID: "done", Reason: "exited 1m0s ago, so it waits for `magus job reap done` until it is idle for jobs.stale_after (2h0m0s); naming it ends it now"}
	tests := []struct {
		name     string
		all      bool
		restated []string
		refused  string
		want     []Ending
		kept     []Ending
	}{
		{
			name: "the default keeps a job that exited within jobs.stale_after, and its tree, for its reap",
			want: defaults[:4],
			kept: []Ending{awaiting},
		},
		{name: "naming that job and its ancestor ends that tree alone", restated: []string{"done", "done/c"}, want: defaults[4:]},
		{name: "a named job scopes the prune to it", restated: []string{"exited"}, want: defaults[:1]},
		{
			name:     "a named job it would not end refuses it and ends nothing",
			restated: []string{"exited", "busy"},
			refused:  "prune would not end busy: nothing shows nobody is working it",
		},
		{
			name:     "a named descendant without its ending ancestor does not end",
			restated: []string{"done/c"},
			refused:  "prune would not end done/c",
		},
		{
			name:     "all also ends a taken job nobody touched, and the root above it",
			all:      true,
			restated: []string{"idle", "old-plan", "done", "done/c"},
			want: []Ending{
				{ID: "idle", Reason: taken},
				{ID: "old-plan", Reason: "declared and never taken, untouched for 3h0m0s (jobs.stale_after is 2h0m0s)"},
				{ID: "old-plan/w", Reason: taken},
				defaults[4], defaults[5],
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, notices := sweepStore(t, now, 2*time.Hour)
			s.landed = func(context.Context, job.Job) string { return "" }
			rows := pruneRows(now)
			plant(t, s, rows...)

			got, err := s.Prune(t.Context(), PruneOptions{All: tt.all}, tt.restated...)
			if tt.refused != "" {
				require.ErrorContains(t, err, tt.refused)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, Pruned{Ended: tt.want, Kept: tt.kept}, got)
			assert.Empty(t, notices.String(), "prune reports its endings to its caller, not as sweep notices")

			f, err := s.Read(t.Context())
			require.NoError(t, err)
			for i, row := range f.Jobs {
				at := slices.IndexFunc(tt.want, func(e Ending) bool { return e.ID == row.ID })
				if at < 0 {
					assert.Equal(t, rows[i].State, row.State, "%s is left as it was", row.ID)
					assert.Equal(t, rows[i].Updated, row.Updated, row.ID)
					assert.Empty(t, row.EndReason, row.ID)
					continue
				}
				assert.Equal(t, job.StateNoReturn, row.State, row.ID)
				assert.Equal(t, tt.want[at].Reason, row.EndReason, row.ID)
				assert.Equal(t, now, row.Updated, row.ID)
			}
		})
	}
}

func TestJobPruneKeepsAJobQueuedOnALiveDependency(t *testing.T) {
	const now = int64(100_000)
	old := now - int64((3 * time.Hour).Seconds())
	s, _ := sweepStore(t, now, 2*time.Hour)
	s.landed = func(context.Context, job.Job) string { return "" }
	plant(t, s,
		job.Job{ID: "first", State: job.StateRunning, Registered: now - 60, Updated: now - 60},
		job.Job{ID: "queued", State: job.StateDeclared, DependsOn: []string{"first"}, Updated: old},
	)

	got, err := s.Prune(t.Context(), PruneOptions{All: true})
	require.NoError(t, err)
	assert.Empty(t, got.Ended)
}

func TestJobPruneKeepsAnExitedJobForeverWhileStaleAfterIsZero(t *testing.T) {
	const now = int64(100_000)
	s, _ := sweepStore(t, now, 0)
	s.landed = func(context.Context, job.Job) string { return "" }
	plant(t, s, job.Job{ID: "done", State: job.StateExited, Registered: 1, Updated: 1})

	got, err := s.Prune(t.Context(), PruneOptions{})
	require.NoError(t, err)
	assert.Empty(t, got.Ended)
	require.Len(t, got.Kept, 1)
	assert.Contains(t, got.Kept[0].Reason, "while jobs.stale_after is 0")

	got, err = s.Prune(t.Context(), PruneOptions{}, "done")
	require.NoError(t, err)
	require.Len(t, got.Ended, 1, "naming it ends it")
	assert.Equal(t, "done", got.Ended[0].ID)
	assert.Empty(t, got.Kept)
}

func TestJobPruneDryRunEndsNothing(t *testing.T) {
	const now = int64(100_000)
	s, _ := sweepStore(t, now, 2*time.Hour)
	s.landed = func(context.Context, job.Job) string { return "" }
	plant(t, s, pruneRows(now)...)
	path, err := s.Path()
	require.NoError(t, err)
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	got, err := s.Prune(t.Context(), PruneOptions{DryRun: true})
	require.NoError(t, err)
	assert.Len(t, got.Ended, 4, "a dry run lists what a prune would end")
	assert.Len(t, got.Kept, 1, "and what it keeps for a reap")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}

// A dry-run store's read reports the rows its sweep would end, and writes nothing.
func TestDryRunListEndsRowsOnlyInWhatItReturns(t *testing.T) {
	const now = int64(100_000)
	s, notices := sweepStore(t, now, 2*time.Hour)
	s.landed = func(context.Context, job.Job) string { return "" }
	plant(t, s, job.Job{ID: "late", State: job.StateRunning, Registered: now - 60, Deadline: now - 600, Updated: now - 60})
	path, err := s.Path()
	require.NoError(t, err)
	dir := func() map[string]string {
		entries, err := os.ReadDir(filepath.Dir(path))
		require.NoError(t, err)
		out := map[string]string{}
		for _, e := range entries {
			body, err := os.ReadFile(filepath.Join(filepath.Dir(path), e.Name()))
			require.NoError(t, err)
			out[e.Name()] = string(body)
		}
		return out
	}
	before := dir()

	s.dryRun = true
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, job.StateNoReturn, rows[0].State)
	assert.Contains(t, rows[0].EndReason, overdueReasonPrefix)
	assert.Equal(t, before, dir())
	assert.Empty(t, notices.String())
}

func TestJobPruneRefusesABoundWorker(t *testing.T) {
	loc := declared(t, job.Job{ID: "w", State: job.StateExited})
	_, err := boundStore(loc, "w").Prune(t.Context(), PruneOptions{})
	var refused *job.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, job.StateExited, jobStates(t, loc)["w"])
}

// waiterEvidenceJob is a job its holder exited with the runs in holderRuns, in a checkout
// whose changed files the waiter's checkout (loc.Root) holds the same copy of.
type waiterEvidenceJob struct {
	loc            Location
	holder, waiter string
	row            job.Job
	result         job.Result
}

var (
	failedRun   = job.CapturedRun{Found: true, Ref: "holder", Project: ".", Target: "go-test", Spell: "go", Failed: true, TimestampMs: 9_999_999_999_999}
	passedHere  = job.CapturedRun{Found: true, Ref: "here", Project: ".", Target: "go-test", Spell: "go", TimestampMs: 9_999_999_999_999}
	otherChecks = job.CapturedRun{Found: true, Ref: "here", Project: ".", Target: "go-vet", Spell: "go", TimestampMs: 9_999_999_999_999}
)

func exitedWithRuns(t *testing.T, row job.Job, result job.Result, holderRuns map[string]job.CapturedRun) waiterEvidenceJob {
	t.Helper()
	return exitedWithRunsIn(t, t.TempDir(), row, result, holderRuns)
}

// withFollowUpForFailedRuns gives result a follow-up when one of runs failed, as exit
// requires of a result citing it.
func withFollowUpForFailedRuns(result job.Result, runs map[string]job.CapturedRun) job.Result {
	for _, run := range runs {
		if run.Failed && len(result.FollowUps) == 0 {
			result.FollowUps = []string{"what the failed run left"}
		}
	}
	return result
}

// exitedWithRunsIn is exitedWithRuns with waiter as the waiter's checkout.
func exitedWithRunsIn(t *testing.T, waiter string, row job.Job, result job.Result, holderRuns map[string]job.CapturedRun) waiterEvidenceJob {
	t.Helper()
	result = withFollowUpForFailedRuns(result, holderRuns)
	holder := t.TempDir()
	for _, changed := range result.ChangedPaths {
		for _, dir := range []string{holder, waiter} {
			p := filepath.Join(dir, filepath.FromSlash(changed))
			require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
			require.NoError(t, os.WriteFile(p, []byte("package a\n"), 0o644))
		}
	}
	row.CheckoutRoot = holder
	loc := tempLocation(t, waiter)
	seed(t, NewStore(loc), row)
	_, err := Exit(t.Context(), boundStore(loc, row.ID), row.ID, &result, func(_ context.Context, ref string) (job.CapturedRun, error) {
		return holderRuns[ref], nil
	})
	require.NoError(t, err)
	return waiterEvidenceJob{loc: loc, holder: holder, waiter: waiter, row: row, result: result}
}

// waitWithEvidence waits as the waiter, resolving refs in the waiter's own output store,
// against a diff that shows exactly what the holder claimed.
func (j waiterEvidenceJob) waitWithEvidence(t *testing.T, here map[string]job.CapturedRun, refs map[string]string) (job.Status, error) {
	t.Helper()
	return j.waitObserving(t, here, refs, observeClaim(j.result))
}

func (j waiterEvidenceJob) waitObserving(t *testing.T, here map[string]job.CapturedRun, refs map[string]string, observe Observer) (job.Status, error) {
	t.Helper()
	return Wait(t.Context(), NewStore(j.loc), j.row.ID, nil, func(_ context.Context, ref string) (job.CapturedRun, error) {
		return here[ref], nil
	}, observe, refs)
}

func (j waiterEvidenceJob) stored(t *testing.T) job.Job {
	t.Helper()
	rows, err := NewStore(j.loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	i := slices.IndexFunc(rows, func(r job.Job) bool { return r.ID == j.row.ID })
	require.GreaterOrEqual(t, i, 0)
	return rows[i]
}

// filed is the result the job's live try holds.
func (j waiterEvidenceJob) filed(t *testing.T) *job.Result {
	t.Helper()
	return liveTry(t, NewStore(j.loc), j.row.ID).Status.Result
}

// requireUnmoved asserts the wait recorded nothing: the job stays exited, with no waiter
// evidence beside it.
func (j waiterEvidenceJob) requireUnmoved(t *testing.T) {
	t.Helper()
	j.requireState(t, job.StateExited)
}

// requireReworked asserts the wait rejected the job back to rework, with no waiter evidence
// beside it.
func (j waiterEvidenceJob) requireReworked(t *testing.T) {
	t.Helper()
	j.requireState(t, job.StateRunning)
}

func (j waiterEvidenceJob) requireState(t *testing.T, state job.State) {
	t.Helper()
	row := j.stored(t)
	assert.Equal(t, state, row.State)
	assert.Nil(t, row.WaiterEvidence)
}

func failedPrimary(t *testing.T) waiterEvidenceJob {
	t.Helper()
	return exitedWithRuns(t, acceptRow(), passingResult(), map[string]job.CapturedRun{"a1b2c3d4": failedRun})
}

func TestWaitTakesWaiterEvidenceForAPostconditionTheHolderFailed(t *testing.T) {
	t.Parallel()

	j := failedPrimary(t)
	status, err := j.waitWithEvidence(t, map[string]job.CapturedRun{"here": passedHere}, map[string]string{job.PrimaryPostconditionID: "here"})
	require.NoError(t, err)
	require.True(t, status.Verified, status.Violations)

	row := j.stored(t)
	assert.Equal(t, job.StatePass, row.State)
	require.NotNil(t, row.Attempt)
	assert.True(t, row.Attempt.Failed, "the holder's own attempt stays beside the waiter's")
	filed := j.filed(t)
	require.NotNil(t, filed)
	assert.Equal(t, "a1b2c3d4", filed.Validation.OutputRef)
	require.NotNil(t, row.WaiterEvidence)
	assert.Equal(t, j.waiter, row.WaiterEvidence.Checkout)
	assert.NotZero(t, row.WaiterEvidence.At)
	assert.True(t, row.WaiterEvidence.Verified)
	assert.Equal(t, []job.VerificationStatus{{ID: job.PrimaryPostconditionID, Verified: true, OutputRef: "here"}}, row.WaiterEvidence.Gates)
}

func TestWaitTakesWaiterEvidenceForOneNamedPostconditionOnly(t *testing.T) {
	t.Parallel()

	attempts := map[string]job.CapturedRun{}
	for _, snapshot := range postconditionAttempts() {
		attempts[snapshot.Attempt.Ref] = snapshot.Attempt
	}
	attempts["unit-ref"] = failedRun
	docs := attempts["docs-ref"]
	docs.TimestampMs = 9_999_999_999_999
	attempts["docs-ref"] = docs
	j := exitedWithRuns(t, postconditionRow(), postconditionResult(), attempts)

	status, err := j.waitWithEvidence(t, map[string]job.CapturedRun{"here": passedHere}, map[string]string{"unit": "here"})
	require.NoError(t, err)
	require.True(t, status.Verified, status.Violations)

	row := j.stored(t)
	require.NotNil(t, row.WaiterEvidence)
	assert.Equal(t, []job.VerificationStatus{{ID: "unit", Verified: true, OutputRef: "here"}}, row.WaiterEvidence.Gates, "docs passed on the holder's evidence and took none")
	assert.Equal(t, "unit-ref", j.filed(t).VerificationEvidence[0].OutputRef)
	assert.True(t, row.PostconditionAttempts[0].Attempt.Failed)
}

func TestWaitEvidenceResolvesOnlyInTheWaitersCheckout(t *testing.T) {
	t.Parallel()

	j := failedPrimary(t)
	j.loc.Outputs = func(root string) AttemptResolver {
		return func(context.Context, string) (job.CapturedRun, error) { return passedHere, nil }
	}
	_, err := j.waitWithEvidence(t, nil, map[string]string{job.PrimaryPostconditionID: "here"})
	require.ErrorContains(t, err, `output ref "here" names no run this checkout recorded`)
	j.requireUnmoved(t)
}

func TestWaitEvidenceStillHasToVerify(t *testing.T) {
	t.Parallel()

	failedHere := passedHere
	failedHere.Failed = true
	for name, run := range map[string]job.CapturedRun{
		"a failed run":           failedHere,
		"a run of another check": otherChecks,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := failedPrimary(t)
			status, err := j.waitWithEvidence(t, map[string]job.CapturedRun{"here": run}, map[string]string{job.PrimaryPostconditionID: "here"})
			require.NoError(t, err)
			assert.False(t, status.Verified)
			j.requireReworked(t)
		})
	}
}

func TestWaitEvidenceRefusesAPostconditionItCannotTake(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		job  func(t *testing.T) waiterEvidenceJob
		refs map[string]string
		want string
	}{
		"a postcondition the job does not hold": {
			job: failedPrimary, refs: map[string]string{"nope": "here"}, want: `holds no postcondition "nope"`,
		},
		"a postcondition that is not a check": {
			job: func(t *testing.T) waiterEvidenceJob {
				row := acceptRow()
				row.Postconditions = []job.Postcondition{{ID: "api", Kind: job.PostconditionKindPaths, Paths: []string{"internal/ledger"}}}
				return exitedWithRuns(t, row, passingResult(), map[string]job.CapturedRun{"a1b2c3d4": failedRun})
			},
			refs: map[string]string{"api": "here"}, want: `postcondition "api" is a paths postcondition`,
		},
		"a postcondition the holder's evidence already passes": {
			job: func(t *testing.T) waiterEvidenceJob {
				ok := passingRun
				ok.TimestampMs = 9_999_999_999_999
				return exitedWithRuns(t, acceptRow(), passingResult(), map[string]job.CapturedRun{"a1b2c3d4": ok})
			},
			refs: map[string]string{job.PrimaryPostconditionID: "here"}, want: "already passes on the holder's own evidence",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := tc.job(t)
			_, err := j.waitWithEvidence(t, map[string]job.CapturedRun{"here": passedHere}, tc.refs)
			require.ErrorContains(t, err, tc.want)
			j.requireUnmoved(t)
		})
	}
}

func TestWaitEvidenceRefusesChangedPathsThatDiffer(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		alter func(t *testing.T, j waiterEvidenceJob)
		want  string
	}{
		"a changed path that differs": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				require.NoError(t, os.WriteFile(filepath.Join(j.waiter, "cmd", "magus", "ledger.go"), []byte("package b\n"), 0o644))
			},
			want: "1 differ between",
		},
		"a changed path missing from the waiter's checkout": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				require.NoError(t, os.Remove(filepath.Join(j.waiter, "cmd", "magus", "ledger.go")))
			},
			want: "cmd/magus/ledger.go",
		},
		"a holder checkout that is gone": {
			alter: func(t *testing.T, j waiterEvidenceJob) { require.NoError(t, os.RemoveAll(j.holder)) },
			want:  "is not there to compare against",
		},
		"a symbolic link to a different target": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				for dir, target := range map[string]string{j.holder: "a", j.waiter: "b"} {
					p := filepath.Join(dir, "cmd", "magus", "ledger.go")
					require.NoError(t, os.Remove(p))
					require.NoError(t, os.Symlink(target, p))
				}
			},
			want: "1 differ between",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := failedPrimary(t)
			tc.alter(t, j)
			_, err := j.waitWithEvidence(t, map[string]job.CapturedRun{"here": passedHere}, map[string]string{job.PrimaryPostconditionID: "here"})
			require.ErrorContains(t, err, tc.want)
			j.requireUnmoved(t)
		})
	}
}

// The paths compared are the ones the job's diff shows, not only the ones its holder
// listed: a file the holder left out of its result still has to match.
func TestWaitEvidenceComparesTheObservedDiff(t *testing.T) {
	t.Parallel()

	j := failedPrimary(t)
	for dir, body := range map[string]string{j.holder: "package a\n", j.waiter: "package b\n"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "unlisted.go"), []byte(body), 0o644))
	}
	observed := claimed(j.result)
	observed.Changed = append(slices.Clone(observed.Changed), "unlisted.go")

	_, err := j.waitObserving(t, map[string]job.CapturedRun{"here": passedHere}, map[string]string{job.PrimaryPostconditionID: "here"},
		func(context.Context, job.Job) (Observed, error) { return observed, nil })

	require.ErrorContains(t, err, "unlisted.go")
	j.requireUnmoved(t)

	_, err = j.waitObserving(t, map[string]job.CapturedRun{"here": passedHere}, map[string]string{job.PrimaryPostconditionID: "here"},
		func(context.Context, job.Job) (Observed, error) { return Observed{}, nil })
	require.ErrorContains(t, err, "the job's diff could not be read", "an unread diff names nothing to compare")
	j.requireUnmoved(t)
}

// A run recorded before the job's files reached the waiter's checkout graded other files,
// even when the bytes match now.
func TestWaitEvidenceRefusesAFileChangedAfterTheRun(t *testing.T) {
	t.Parallel()

	j := failedPrimary(t)
	before := passedHere
	before.TimestampMs = time.Now().Add(-time.Hour).UnixMilli()

	_, err := j.waitWithEvidence(t, map[string]job.CapturedRun{"here": before}, map[string]string{job.PrimaryPostconditionID: "here"})

	require.ErrorContains(t, err, "did not change after it")
	assert.Contains(t, err.Error(), "cmd/magus/ledger.go")
	j.requireUnmoved(t)
}

// The holder's own passing run grades the files it read; a changed path written after it
// means the pass is for other files, and the job stays open.
func TestWaitRefusesAHolderRunTheJobWroteAfter(t *testing.T) {
	t.Parallel()

	// Dated within the range a file time holds, which passedHere's is not.
	run := passedHere
	run.TimestampMs = time.Now().Add(time.Minute).UnixMilli()
	j := exitedWithRuns(t, acceptRow(), passingResult(), map[string]job.CapturedRun{"a1b2c3d4": run})
	graded, _, err := GradeGates(t.Context(), NewStore(j.loc), j.row.ID, observeClaim(j.result))
	require.NoError(t, err)
	require.True(t, graded.Verified, "the control: a run after every write passes")

	later := time.UnixMilli(run.TimestampMs).Add(time.Hour)
	changed := j.result.ChangedPaths[0]
	require.NoError(t, os.Chtimes(filepath.Join(j.holder, filepath.FromSlash(changed)), later, later))

	status, err := Wait(t.Context(), NewStore(j.loc), j.row.ID, nil, nil, observeClaim(j.result), nil)
	require.NoError(t, err)
	assert.False(t, status.Verified)
	require.Len(t, status.Gates, 1)
	require.Len(t, status.Gates[0].Violations, 1, status.Gates[0].Violations)
	assert.Contains(t, status.Gates[0].Violations[0], "cannot verify the current tree")
	assert.Contains(t, status.Gates[0].Violations[0], changed)
	j.requireReworked(t)
}

func TestWaitEvidenceCountsARunAtTheCurrentKey(t *testing.T) {
	t.Parallel()

	run := passedHere
	run.TimestampMs = time.Now().Add(time.Minute).UnixMilli()
	j := exitedWithRuns(t, acceptRow(), passingResult(), map[string]job.CapturedRun{"a1b2c3d4": run})
	later := time.UnixMilli(run.TimestampMs).Add(time.Hour)
	changed := j.result.ChangedPaths[0]
	require.NoError(t, os.Chtimes(filepath.Join(j.holder, filepath.FromSlash(changed)), later, later))

	var asked []string
	current := func(_ context.Context, tree string, run job.CapturedRun) bool {
		asked = append(asked, fmt.Sprintf("%s %s", tree, run.Ref))
		return true
	}
	claimed := observeClaim(j.result)
	observe := func(ctx context.Context, row job.Job) (Observed, error) {
		seen, err := claimed(ctx, row)
		seen.CurrentRun = current
		return seen, err
	}
	status, err := Wait(t.Context(), NewStore(j.loc), j.row.ID, nil, nil, observe, nil)

	require.NoError(t, err)
	assert.True(t, status.Verified, "a run whose key is the one its check mints now read the files as they stand: %v", status.Gates)
	assert.NotEmpty(t, asked)
}

func TestSameContentComparesLinksWithoutFollowingThem(t *testing.T) {
	t.Parallel()

	left, right := t.TempDir(), t.TempDir()
	for _, dir := range []string{left, right} {
		require.NoError(t, os.Symlink(".", filepath.Join(dir, "loop")))
	}
	assert.True(t, sameContent(t.Context(), left, right), "a link to its own directory is compared by target, never walked")

	require.NoError(t, os.Remove(filepath.Join(right, "loop")))
	require.NoError(t, os.Symlink("..", filepath.Join(right, "loop")))
	assert.False(t, sameContent(t.Context(), left, right))
}

// Two checkouts of one submodule commit hold different .git files, each naming its own
// checkout's metadata; the commit checked out is what they share.
func TestSameContentComparesASubmoduleByItsHead(t *testing.T) {
	t.Parallel()

	origin := testkit.NewRepository(t, map[string]string{"x.go": "package x\n"})
	first := origin.Head()
	second := origin.Commit("same tree, another commit", nil)
	checkout := func(rev string) string {
		dir := filepath.Join(t.TempDir(), "sub")
		origin.Git("worktree", "add", "-q", "--detach", dir, rev)
		return dir
	}
	left, right, moved := checkout(first), checkout(first), checkout(second)
	l, err := os.ReadFile(filepath.Join(left, ".git"))
	require.NoError(t, err)
	r, err := os.ReadFile(filepath.Join(right, ".git"))
	require.NoError(t, err)
	require.NotEqual(t, string(l), string(r), "the control: each checkout's .git names its own metadata")

	assert.True(t, sameContent(t.Context(), left, right), "the same HEAD and the same files")
	assert.False(t, sameContent(t.Context(), left, moved), "the same files at another HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(right, "x.go"), []byte("package y\n"), 0o644))
	assert.False(t, sameContent(t.Context(), left, right), "the same HEAD with other files")
}

// ageTree dates root and everything beneath it at.
func ageTree(t *testing.T, root string, at time.Time) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, at, at)
	}))
}

// A run that started before the job's files changed graded other files, however late it
// ended: its record dates its end. The waiter's tree is dated two hours back and the run
// started one hour back, so only what happens after it reads as later.
func TestWaitEvidenceDatesARunByItsStart(t *testing.T) {
	t.Parallel()

	spanning := passedHere
	spanning.TimestampMs = time.Now().Add(time.Hour).UnixMilli()
	spanning.DurationMs = (2 * time.Hour).Milliseconds()
	tests := map[string]struct {
		extra string
		alter func(t *testing.T, j waiterEvidenceJob)
		want  string
	}{
		"nothing changed since it started": {},
		"a file written while it ran": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				for _, dir := range []string{j.holder, j.waiter} {
					require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "magus", "ledger.go"), []byte("package b\n"), 0o644))
				}
			},
			want: "cmd/magus/ledger.go",
		},
		"a top-level file deleted after it started": {
			extra: "tools.go",
			alter: func(t *testing.T, j waiterEvidenceJob) {
				require.NoError(t, os.Remove(filepath.Join(j.waiter, "tools.go")))
			},
			want: "tools.go (directory . modified)",
		},
		"a top-level directory deleted after it started": {
			extra: "legacy/old.go",
			alter: func(t *testing.T, j waiterEvidenceJob) {
				require.NoError(t, os.RemoveAll(filepath.Join(j.waiter, "legacy")))
			},
			want: "legacy/old.go (directory . modified)",
		},
		"a file renamed into place with its old time": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				staged := filepath.Join(j.waiter, "staged.go")
				for _, p := range []string{staged, filepath.Join(j.holder, "cmd", "magus", "ledger.go")} {
					require.NoError(t, os.WriteFile(p, []byte("package b\n"), 0o644))
				}
				old := time.Now().Add(-2 * time.Hour)
				require.NoError(t, os.Chtimes(staged, old, old))
				require.NoError(t, os.Rename(staged, filepath.Join(j.waiter, "cmd", "magus", "ledger.go")))
				require.NoError(t, os.Chtimes(j.waiter, old, old))
			},
			want: "cmd/magus/ledger.go (directory cmd/magus modified)",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := failedPrimary(t)
			observed := claimed(j.result)
			if tc.extra != "" {
				p := filepath.Join(j.waiter, filepath.FromSlash(tc.extra))
				require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
				require.NoError(t, os.WriteFile(p, []byte("package a\n"), 0o644))
				observed.Changed = append(slices.Clone(observed.Changed), tc.extra)
			}
			ageTree(t, j.waiter, time.Now().Add(-2*time.Hour))
			if tc.alter != nil {
				tc.alter(t, j)
			}

			status, err := j.waitObserving(t, map[string]job.CapturedRun{"here": spanning}, map[string]string{job.PrimaryPostconditionID: "here"},
				func(context.Context, job.Job) (Observed, error) { return observed, nil })

			if tc.want == "" {
				require.NoError(t, err)
				assert.True(t, status.Verified, status.Violations)
				return
			}
			require.ErrorContains(t, err, "did not change after it started")
			assert.Contains(t, err.Error(), tc.want)
			j.requireUnmoved(t)
		})
	}
}

// A run of a clean tree read its recorded revision, so a path has to read now as it does
// there, whenever the run ended; file times are not consulted.
func TestWaitEvidenceHoldsACleanRunToItsRevision(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		alter func(t *testing.T, j waiterEvidenceJob)
		want  string
	}{
		"nothing changed since the revision": {},
		"a file changed after the revision": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				for _, dir := range []string{j.holder, j.waiter} {
					require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "magus", "ledger.go"), []byte("package b\n"), 0o644))
				}
			},
			want: "cmd/magus/ledger.go",
		},
		"a top-level file deleted after the revision": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				for _, dir := range []string{j.holder, j.waiter} {
					require.NoError(t, os.Remove(filepath.Join(dir, "tools.go")))
				}
			},
			want: "tools.go",
		},
		"a file the revision lacks": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				for _, dir := range []string{j.holder, j.waiter} {
					require.NoError(t, os.WriteFile(filepath.Join(dir, "new.go"), []byte("package a\n"), 0o644))
				}
			},
			want: "new.go",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			repo := testkit.NewRepository(t, map[string]string{"tools.go": "package a\n"})
			j := exitedWithRunsIn(t, repo.Root(), acceptRow(), passingResult(), map[string]job.CapturedRun{"a1b2c3d4": failedRun})
			require.NoError(t, os.WriteFile(filepath.Join(j.holder, "tools.go"), []byte("package a\n"), 0o644))
			clean := passedHere
			clean.Revision = repo.Commit("the work", nil)
			observed := claimed(j.result)
			observed.Changed = append(slices.Clone(observed.Changed), "tools.go", "new.go")
			if tc.alter != nil {
				tc.alter(t, j)
			}

			status, err := j.waitObserving(t, map[string]job.CapturedRun{"here": clean}, map[string]string{job.PrimaryPostconditionID: "here"},
				func(context.Context, job.Job) (Observed, error) { return observed, nil })

			if tc.want == "" {
				require.NoError(t, err)
				assert.True(t, status.Verified, status.Violations)
				return
			}
			require.ErrorContains(t, err, "the clean revision run here read")
			assert.Contains(t, err.Error(), tc.want)
			j.requireUnmoved(t)
		})
	}
}

// A cached run is dirty whenever its tree held any uncommitted file. A path that reads as
// the run's revision does was read as it stands, whatever its file time says.
func TestWaitEvidenceHoldsADirtyRunToItsRevisionWherePathsMatch(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		alter func(t *testing.T, j waiterEvidenceJob)
		want  string
	}{
		"every path reads as the revision does": {},
		"a path differing from the revision, dated after the run started": {
			alter: func(t *testing.T, j waiterEvidenceJob) {
				for _, dir := range []string{j.holder, j.waiter} {
					require.NoError(t, os.WriteFile(filepath.Join(dir, "cmd", "magus", "ledger.go"), []byte("package b\n"), 0o644))
				}
			},
			want: "cmd/magus/ledger.go",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			repo := testkit.NewRepository(t, map[string]string{"tools.go": "package a\n"})
			j := exitedWithRunsIn(t, repo.Root(), acceptRow(), passingResult(), map[string]job.CapturedRun{"a1b2c3d4": failedRun})
			require.NoError(t, os.WriteFile(filepath.Join(j.holder, "tools.go"), []byte("package a\n"), 0o644))
			cached := passedHere
			cached.Revision, cached.Dirty = repo.Commit("the work", nil), true
			cached.TimestampMs, cached.DurationMs = time.Now().Add(time.Hour).UnixMilli(), (2 * time.Hour).Milliseconds()
			observed := claimed(j.result)
			observed.Changed = append(slices.Clone(observed.Changed), "tools.go")
			if tc.alter != nil {
				tc.alter(t, j)
			}

			status, err := j.waitObserving(t, map[string]job.CapturedRun{"here": cached}, map[string]string{job.PrimaryPostconditionID: "here"},
				func(context.Context, job.Job) (Observed, error) { return observed, nil })

			if tc.want == "" {
				require.NoError(t, err)
				assert.True(t, status.Verified, status.Violations)
				return
			}
			require.ErrorContains(t, err, "did not change after it started")
			assert.Contains(t, err.Error(), tc.want)
			j.requireUnmoved(t)
		})
	}
}

// A ref may name a step, which its next run answers for; the job records the execution
// the ref resolved to.
func TestWaitEvidenceRecordsTheAttemptTheRefResolvedTo(t *testing.T) {
	t.Parallel()

	j := failedPrimary(t)
	run := passedHere
	run.AttemptID = "1a2b3c4d5e6f"
	status, err := j.waitWithEvidence(t, map[string]job.CapturedRun{"here": run}, map[string]string{job.PrimaryPostconditionID: "here"})
	require.NoError(t, err)
	require.True(t, status.Verified, status.Violations)

	row := j.stored(t)
	require.NotNil(t, row.WaiterEvidence)
	assert.Equal(t, []job.VerificationStatus{{ID: job.PrimaryPostconditionID, Verified: true, OutputRef: "1a2b3c4d5e6f"}}, row.WaiterEvidence.Gates)
}

func TestWaitEvidenceNeedsTheFiledResult(t *testing.T) {
	t.Parallel()

	j := failedPrimary(t)
	supplied := j.result
	_, err := Wait(t.Context(), NewStore(j.loc), j.row.ID, &supplied, func(context.Context, string) (job.CapturedRun, error) {
		return passedHere, nil
	}, observeClaim(supplied), map[string]string{job.PrimaryPostconditionID: "here"})
	require.ErrorContains(t, err, "starts from the result filed with the job")
}

func TestWaitEvidenceFollowsWhoMayVerify(t *testing.T) {
	t.Parallel()

	j := failedPrimary(t)
	_, err := Wait(t.Context(), boundStore(j.loc, j.row.ID), j.row.ID, nil, func(context.Context, string) (job.CapturedRun, error) {
		return passedHere, nil
	}, observeClaim(j.result), map[string]string{job.PrimaryPostconditionID: "here"})
	require.ErrorContains(t, err, "a holder does not verify its own work")
}

func TestStaleRunsLeaveOutGeneratedPaths(t *testing.T) {
	t.Parallel()

	ws := Workspace{Projects: []*types.Project{{Path: ".", TargetOutputs: map[string][]types.OutputRef{
		"index-generate": {{Glob: "MAGUS.md"}},
		"gen":            {{Glob: "gen/*.go", Except: []string{"gen/*_test.go"}}},
	}}}}
	s := NewStore(tempLocation(t, t.TempDir())).InWorkspace(ws)
	assert.True(t, s.generated("MAGUS.md"))
	assert.True(t, s.generated("gen/a.go"))
	assert.True(t, s.generated(".gitattributes"), "a file magus maintains itself is regenerated beside the change too")
	assert.False(t, s.generated("gen/a_test.go"), "an output's exception is written by hand")
	assert.False(t, s.generated("internal/job/verify.go"))
	assert.False(t, tempStore(t, t.TempDir()).generated("MAGUS.md"), "a store opened without a workspace knows no declared output")
}

// A person pruning a row by name places its work first, since only its holder's own end
// may leave work waiting.
type namedPruneSuite struct {
	suite.Suite
	store *Store
	repo  *testkit.Repo
	main  string
	head  string
}

func TestNamedPrune(t *testing.T) { suite.Run(t, new(namedPruneSuite)) }

func (s *namedPruneSuite) SetupTest() {
	s.store, _, s.repo = worktreeStore(s.T())
	window := time.Hour
	s.store.staleAfter = &window
	s.main = strings.TrimSpace(s.repo.Git("symbolic-ref", "--short", "HEAD"))
	s.repo.Git("switch", "-q", "-c", "w", s.main)
	s.repo.Commit("w", map[string]string{"w.txt": "w\n"})
	s.head = s.repo.Head()
	s.repo.Git("switch", "-q", s.main)
	plant(s.T(), s.store, job.Job{ID: "w", State: job.StateExited, Registered: 1, Head: s.head,
		CheckoutRoot: s.T().TempDir(), Updated: time.Now().Unix()})
}

func (s *namedPruneSuite) TestALocalOnlyHeadRefusesAndNamesTheApply() {
	_, err := s.store.Prune(s.T().Context(), PruneOptions{}, "w")

	s.Require().Error(err)
	s.ErrorContains(err, "reads local")
	s.ErrorContains(err, "merge it, or set it aside with `magus job apply --stdin`")
	s.ErrorContains(err, `"id":"w","left_unmerged":"<why, or superseded by <id>>"`)
	s.Equal(job.StateExited, states(s.T(), s.store)["w"].State)
}

func (s *namedPruneSuite) TestAHeadABaseHoldsEndsLanded() {
	s.repo.Git("merge", "-q", "--no-ff", "-m", "merge w", "w")

	pruned, err := s.store.Prune(s.T().Context(), PruneOptions{}, "w")

	s.Require().NoError(err)
	s.Require().Len(pruned.Ended, 1)
	s.Contains(pruned.Ended[0].Reason, fmt.Sprintf("a base holds its head %s, so its work landed", s.head[:12]))
	row := states(s.T(), s.store)["w"]
	s.Equal(job.StateNoReturn, row.State)
	s.True(row.Landed)
	s.Contains(row.EndReason, "so its work landed")
}

// BackfillPinSuite proves a sweep pins the heads rows recorded before ending pinned them.
type BackfillPinSuite struct {
	suite.Suite
	repo  *testkit.Repo
	store *Store
	loose string
}

func TestBackfillPinSuite(t *testing.T) {
	suite.Run(t, new(BackfillPinSuite))
}

// SetupTest makes a commit no ref reaches, as a removed checkout leaves one.
func (s *BackfillPinSuite) SetupTest() {
	s.repo = testkit.NewRepository(s.T(), map[string]string{"a.txt": "a\n"})
	s.loose = s.commit("job work")
	s.store = NewStore(tempLocation(s.T(), s.repo.Root()))
	s.store.notices = io.Discard
}

func (s *BackfillPinSuite) commit(message string) string {
	return s.repo.Git("commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", message)
}

func (s *BackfillPinSuite) ended(id, head string) job.Job {
	return job.Job{ID: id, State: job.StateNoReturn, Head: head}
}

func (s *BackfillPinSuite) sweep() {
	_, err := s.store.List(s.T().Context(), job.Swept(), job.IncludingEnded())
	s.Require().NoError(err)
}

func (s *BackfillPinSuite) refs() string {
	return s.repo.Git("for-each-ref", "--format=%(refname) %(objectname)", "refs/magus")
}

func (s *BackfillPinSuite) TestASweepPinsAnEndedHead() {
	plant(s.T(), s.store, s.ended("w", s.loose))
	s.sweep()
	s.Equal("refs/magus/jobs/w "+s.loose, s.refs())
}

func (s *BackfillPinSuite) TestAHeadListedAsPinnedIsNotReadAgain() {
	plant(s.T(), s.store, s.ended("w", s.loose))
	s.sweep()
	s.repo.Git("update-ref", "-d", "refs/magus/jobs/w")
	s.sweep()
	s.Empty(s.refs())
}

func (s *BackfillPinSuite) TestAPinHoldingOtherWorkStaysWhereItIs() {
	other := s.commit("other work")
	s.repo.Git("update-ref", "refs/magus/jobs/w", other)
	plant(s.T(), s.store, s.ended("w", s.loose))
	s.sweep()
	s.Equal(fmt.Sprintf("refs/magus/heads/%s %s\nrefs/magus/jobs/w %s", s.loose, s.loose, other), s.refs())
}

func (s *BackfillPinSuite) TestAnIDUnderAPinnedIDIsStillHeld() {
	child := s.commit("child work")
	plant(s.T(), s.store, s.ended("a", s.loose), s.ended("a/b", child))
	s.sweep()
	s.Equal(fmt.Sprintf("refs/magus/heads/%s %s\nrefs/magus/jobs/a %s", child, child, s.loose), s.refs())
}

func (s *BackfillPinSuite) TestALostHeadDoesNotStopTheRest() {
	plant(s.T(), s.store, s.ended("gone", "0123456789abcdef0123456789abcdef01234567"), s.ended("w", s.loose))
	s.sweep()
	s.Equal("refs/magus/jobs/w "+s.loose, s.refs())
}

func (s *BackfillPinSuite) TestALandedRowPinsNothing() {
	row := s.ended("w", s.loose)
	row.Landed = true
	plant(s.T(), s.store, row)
	s.sweep()
	s.Empty(s.refs())
}

func (s *BackfillPinSuite) TestADryRunPinsNothing() {
	plant(s.T(), s.store, s.ended("w", s.loose))
	s.store.dryRun = true
	s.sweep()
	s.Empty(s.refs())
}

// EndPinSuite proves each way a person or a sweep ends a row pins its work first.
type EndPinSuite struct {
	suite.Suite
	work  heldWork
	store *Store
}

func TestEndPinSuite(t *testing.T) {
	suite.Run(t, new(EndPinSuite))
}

const pinSuiteNow = int64(100_000)

func (s *EndPinSuite) SetupTest() {
	s.work = newHeldWork(s.T())
	s.store = NewStore(tempLocation(s.T(), s.work.repo.Root()))
	s.store.clock = func() time.Time { return time.Unix(pinSuiteNow, 0) }
	s.store.landed = func(context.Context, job.Job) string { return "" }
	s.store.notices = io.Discard
}

func (s *EndPinSuite) staleAfter(d time.Duration) {
	s.store.staleAfter = &d
}

// unpinnable is a checkout whose version control cannot answer.
func (s *EndPinSuite) unpinnable() string {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, ".git"), fmt.Appendf(nil, "gitdir: %s\n", filepath.Join(dir, "missing")), 0o644))
	return dir
}

func (s *EndPinSuite) TestAnExitWithNoResultPinsTheWork() {
	plant(s.T(), s.store, s.work.row("w"))
	ended, err := Exit(s.T().Context(), s.store, "w", nil, nil)
	s.Require().NoError(err)
	s.Equal(job.StateNoReturn, ended.State)
	s.work.requireKept(s.T(), "w")
}

func (s *EndPinSuite) TestAnExitWhoseWorkCannotBePinnedEndsNothing() {
	row := s.work.row("w")
	row.CheckoutRoot = s.unpinnable()
	plant(s.T(), s.store, row)
	_, err := Exit(s.T().Context(), s.store, "w", nil, nil)
	s.Require().Error(err)
	s.Equal(job.StateRunning, states(s.T(), s.store)["w"].State)
}

func (s *EndPinSuite) TestANamedPrunePinsTheWork() {
	s.staleAfter(0)
	row := s.work.row("w")
	row.State = job.StateExited
	// A named prune refuses work left waiting, so the row's is set aside.
	row.LeftUnmerged = "the approach was dropped"
	plant(s.T(), s.store, row)
	got, err := s.store.Prune(s.T().Context(), PruneOptions{}, "w")
	s.Require().NoError(err)
	s.Require().Len(got.Ended, 1)
	s.work.requireKept(s.T(), "w")
}

func (s *EndPinSuite) TestAnUnnamedPrunePinsTheWork() {
	s.staleAfter(time.Hour)
	plant(s.T(), s.store, s.work.row("w"))
	got, err := s.store.Prune(s.T().Context(), PruneOptions{All: true})
	s.Require().NoError(err)
	s.Require().Len(got.Ended, 1)
	s.work.requireKept(s.T(), "w")
}

func (s *EndPinSuite) TestAPruneWhoseWorkCannotBePinnedEndsNothing() {
	s.staleAfter(time.Hour)
	row := s.work.row("w")
	row.CheckoutRoot = s.unpinnable()
	plant(s.T(), s.store, row)
	_, err := s.store.Prune(s.T().Context(), PruneOptions{All: true})
	s.Require().ErrorContains(err, "nothing was pruned")
	s.Equal(job.StateRunning, states(s.T(), s.store)["w"].State)
}

func (s *EndPinSuite) TestASweepPinsTheWorkOfARowItEnds() {
	child := s.work.row("root/a")
	child.Parent = "root"
	plant(s.T(), s.store, job.Job{ID: "root", State: job.StatePass, Updated: 1}, child)
	s.Equal(job.StateNoReturn, states(s.T(), s.store)["root/a"].State)
	s.work.requireKept(s.T(), "root/a")
}

func (s *EndPinSuite) TestASweepKeepsLiveARowWhoseWorkCannotBePinned() {
	child := s.work.row("root/a")
	child.Parent, child.CheckoutRoot = "root", s.unpinnable()
	plant(s.T(), s.store, job.Job{ID: "root", State: job.StatePass, Updated: 1}, child)
	s.Equal(job.StateRunning, states(s.T(), s.store)["root/a"].State)
	s.work.requireUnpinned(s.T(), "root/a")
}
