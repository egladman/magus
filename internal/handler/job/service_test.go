package job

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/egladman/magus/internal/auth"
	jobstore "github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/proc"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	activityv1 "github.com/egladman/magus/proto/gen/go/magus/activity/v1alpha1"
	jobv1 "github.com/egladman/magus/proto/gen/go/magus/job/v1alpha1"
	"github.com/egladman/magus/types"
)

func TestMain(m *testing.M) { testkit.Main(m) }

// seedFiled appends job id's first try, having filed result, to the
// attempts file beside store's rows. The job package files a result only
// through an exit; internal/guard keeps the same copy.
func seedFiled(t *testing.T, store *jobstore.Store, id string, result *job.Result) {
	t.Helper()
	path, err := store.Path()
	require.NoError(t, err)
	line, err := job.MarshalAttempt(job.Attempt{
		Job: id, N: 1, Status: job.AttemptStatus{Result: result},
	}, false)
	require.NoError(t, err)
	require.NoError(t, lines.Append(filepath.Join(filepath.Dir(path), "attempts.jsonl"), [][]byte{line}, 0o600))
}

// trailWorkspace is a workspace whose trail lives at dir, whose cache reports a fixed size,
// and which declares projects.
type trailWorkspace struct {
	dir        string
	cacheBytes int64
	projects   []*types.Project
}

func (f trailWorkspace) CacheDir() string      { return f.dir }
func (f trailWorkspace) CacheDiskBytes() int64 { return f.cacheBytes }
func (f trailWorkspace) Root() string          { return f.dir }
func (f trailWorkspace) All() []*types.Project { return f.projects }

// newTestService builds a Service with injected proc seams so no live server is needed.
func newTestService(ws workspace, submit func(context.Context, string, []string, string) (string, error), status func(context.Context, string) (*proc.StatusReply, error)) *Service {
	return &Service{
		ws:       ws,
		version:  "test",
		socket:   func() string { return "unix:///test.sock" },
		submitFn: submit,
		statusFn: status,
	}
}

func TestSubmit_NewJobIsSubmitted(t *testing.T) {
	ws := trailWorkspace{dir: t.TempDir(), cacheBytes: 4096}
	submit := func(context.Context, string, []string, string) (string, error) { return "inv-new", nil }
	status := func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil }
	s := newTestService(ws, submit, status)

	resp, err := s.RunJob(context.Background(), connect.NewRequest(&jobv1.RunJobRequest{Name: "jobs/clear-cache"}))
	require.NoError(t, err)
	require.Equal(t, jobv1.SubmitState_SUBMIT_STATE_SUBMITTED, resp.Msg.State)
	require.Equal(t, "inv-new", resp.Msg.InvocationId)
	require.Equal(t, "jobs/clear-cache", resp.Msg.Job.Name)
	require.False(t, resp.Msg.Job.Running)
	require.Equal(t, int64(4096), resp.Msg.Job.Target.SizeBytes) // clear-cache target is the cache size
}

func TestSubmit_CoalescedReportsRunningInvocation(t *testing.T) {
	ws := trailWorkspace{dir: t.TempDir()}
	submit := func(context.Context, string, []string, string) (string, error) { return "", nil } // coalesced
	// The server reports an identical rotate-activities job already in flight.
	status := func(context.Context, string) (*proc.StatusReply, error) {
		return &proc.StatusReply{Calls: []proc.Call{{Args: []string{"server", "rotate-activities"}, Inv: "inv-running"}}}, nil
	}
	s := newTestService(ws, submit, status)
	s.store = jobstore.NewStore(jobstore.Location{StateBase: t.TempDir(), CacheDir: ws.dir, Root: ws.dir})

	resp, err := s.RunJob(context.Background(), connect.NewRequest(&jobv1.RunJobRequest{Name: "jobs/rotate-activities"}))
	require.NoError(t, err)
	require.Equal(t, jobv1.SubmitState_SUBMIT_STATE_ALREADY_RUNNING, resp.Msg.State)
	require.Equal(t, "inv-running", resp.Msg.InvocationId)
	require.True(t, resp.Msg.Job.Running)
	rows, err := s.store.List(t.Context(), job.IncludingEnded())
	require.NoError(t, err)
	require.Empty(t, rows, "a coalesced reply must not write a running row")
}

func TestSubmit_ProcErrorIsInternal(t *testing.T) {
	submit := func(context.Context, string, []string, string) (string, error) { return "", errors.New("boom") }
	status := func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil }
	s := newTestService(trailWorkspace{dir: t.TempDir()}, submit, status)

	_, err := s.RunJob(context.Background(), connect.NewRequest(&jobv1.RunJobRequest{Name: "jobs/sync-graph"}))
	require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
}

// A name nobody registered is NotFound, not a SubmitState: the enum reports how a valid
// submission resolved, and this never became one. Reachable only now that the RPC takes a name.
// withSecrets gives the trail writers the resolver they refuse to run without.
func withSecrets(ctx context.Context) context.Context {
	return testkit.WithEnvResolver(ctx)
}

func TestRunJob_UnknownNameIsNotFound(t *testing.T) {
	s := newTestService(trailWorkspace{dir: t.TempDir()},
		func(context.Context, string, []string, string) (string, error) { return "x", nil },
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })

	_, err := s.RunJob(context.Background(), connect.NewRequest(&jobv1.RunJobRequest{Name: "jobs/not-a-job"}))
	require.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
}

func TestSubmit_NoSocketIsUnavailable(t *testing.T) {
	s := newTestService(trailWorkspace{dir: t.TempDir()},
		func(context.Context, string, []string, string) (string, error) { return "x", nil },
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	s.socket = func() string { return "" } // no server socket

	_, err := s.RunJob(context.Background(), connect.NewRequest(&jobv1.RunJobRequest{Name: "jobs/sync-graph"}))
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
}

func TestJobInfo_LastRunFromTrailAndTargetSize(t *testing.T) {
	dir := t.TempDir()
	// A completed rotate-activities job in the trail, plus two more events so Stat has a count of 3.
	start := time.UnixMilli(1_000_000).UnixMilli()
	recorder.AppendCall(withSecrets(t.Context()), dir, journal.Call{Time: time.UnixMilli(start), Kind: journal.CallKindServerActivity, Workspace: dir, Name: "server rotate-activities", Outcome: journal.OutcomeOK, Duration: 250 * time.Millisecond})
	recorder.AppendCall(withSecrets(t.Context()), dir, journal.Call{Time: time.UnixMilli(start + 1), Kind: journal.CallKindMCPTool, Name: "query", Outcome: journal.OutcomeOK})
	recorder.AppendCall(withSecrets(t.Context()), dir, journal.Call{Time: time.UnixMilli(start + 2), Kind: journal.CallKindMCPTool, Name: "explain", Outcome: journal.OutcomeOK})

	s := newTestService(trailWorkspace{dir: dir}, nil, nil)
	running := map[string]string{argvKey([]string{"server", "rotate-activities"}): "inv-live"}

	j, ok := jobstore.Lookup("rotate-activities")
	require.True(t, ok)
	got := s.job(t.Context(), j, running, job.Job{}, nil)

	require.Equal(t, "jobs/rotate-activities", got.Name)
	require.True(t, got.Running)
	require.Equal(t, int64(3), got.Target.ItemCount) // three trail events on disk
	require.Positive(t, got.Target.SizeBytes)

	wantRun := &jobv1.JobRun{
		EndTime:  timestamppb.New(time.UnixMilli(start + 250)),
		Duration: durationpb.New(250 * time.Millisecond),
		Ok:       true,
	}
	require.True(t, proto.Equal(wantRun, got.LastRun), "last_run = %v, want %v", got.LastRun, wantRun)
}

func TestListJobs_ReturnsEveryRegisteredJob(t *testing.T) {
	s := newTestService(trailWorkspace{dir: t.TempDir()}, nil,
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })

	resp, err := s.ListJobs(context.Background(), connect.NewRequest(&jobv1.ListJobsRequest{}))
	require.NoError(t, err)
	names := make([]string, 0, len(resp.Msg.Jobs))
	for _, j := range resp.Msg.Jobs {
		names = append(names, j.Name)
	}
	require.Equal(t, []string{
		"jobs/sync-graph", "jobs/rotate-activities", "jobs/rotate-logs", "jobs/prune-preserved",
		"jobs/clear-cache", "jobs/check-review", "jobs/check-drift",
	}, names)
}

// TestListJobs_ReturnsCatalogAndDelegatedJobs is the listing the merge exists for: the
// server's own catalog beside the jobs a session holds, in one response with one state
// vocabulary, so a reader never asks which door to knock on for which kind.
func TestListJobs_ReturnsCatalogAndDelegatedJobs(t *testing.T) {
	dir := t.TempDir()
	store := jobstore.NewStore(jobstore.Location{StateBase: t.TempDir(), CacheDir: dir, Root: dir})
	_, err := store.Update(t.Context(), "wave3/merge", func(row *job.Job) {
		row.State = job.StateRunning
		row.Agent = &job.Agent{Model: job.Model{ID: "opus"}, Worker: job.Worker{Type: job.WorkerTypeResumed}}
		row.Paths.Write = []string{"internal/handler"}
	})
	require.NoError(t, err)

	s := newTestService(trailWorkspace{dir: dir}, nil,
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	s.store = store

	resp, err := s.ListJobs(t.Context(), connect.NewRequest(&jobv1.ListJobsRequest{}))
	require.NoError(t, err)
	byID := make(map[string]*jobv1.Job, len(resp.Msg.Jobs))
	for _, j := range resp.Msg.Jobs {
		byID[j.Id] = j
	}

	catalog := byID["sync-graph"]
	require.NotNil(t, catalog, "the server's own job is missing from the listing")
	require.Equal(t, jobv1.JobHolder_JOB_HOLDER_SERVER, catalog.Holder)
	require.Equal(t, string(job.StateDeclared), catalog.State, "a catalog job nobody has run yet is declared")

	delegated := byID["wave3/merge"]
	require.NotNil(t, delegated, "the delegated job is missing from the listing")
	require.Equal(t, jobv1.JobHolder_JOB_HOLDER_SESSION, delegated.Holder)
	require.Equal(t, string(job.StateRunning), delegated.State)
	require.Equal(t, "opus", delegated.GetAgent().GetModel().GetId())
	require.Equal(t, []string{"internal/handler"}, delegated.GetPaths().GetWrite())
}

// TestListJobs_ServesTheStoredRowVerbatim pins what a reader of a delegated row cannot work
// without: the join key, the state it reached, the tree it was handed, its own heartbeat,
// and what it released for whoever comes next.
func TestListJobs_ServesTheStoredRowVerbatim(t *testing.T) {
	dir := t.TempDir()
	store := jobstore.NewStore(jobstore.Location{StateBase: t.TempDir(), CacheDir: dir, Root: dir})
	_, err := store.Update(t.Context(), "job-a", func(row *job.Job) {
		row.Agent = job.Instructed("ship the store")
		row.Checkpoint = "60dc9151"
		row.Paths.Write = []string{"internal/job", "types/job.go"}
		row.State = job.StateRunning
		row.Postconditions = []job.Postcondition{
			{
				ID:     "lint",
				Kind:   job.PostconditionKindCheck,
				Expect: job.ExpectPassed,
				Check:  rawCheck(t, types.LeaseCheck{Target: "lint", Project: "."}),
			},
			{
				ID:     "store-touched",
				Kind:   job.PostconditionKindPaths,
				Expect: job.ExpectChanged,
				Paths:  []string{"internal/job/store.go"},
			},
			{
				ID:        "store-shape",
				Kind:      job.PostconditionKindSymbol,
				Expect:    job.ExpectSignature,
				Symbols:   []string{"Update"},
				Signature: "func (Store).Update(ctx context.Context, id string) error",
			},
		}
	})
	require.NoError(t, err)
	seedFiled(t, store, "job-a", &job.Result{
		ChangedPaths: []string{"internal/job/store.go"},
		Unresolved:   job.Unresolved{Risks: []string{"schema churn"}},
		Descendants:  []string{"job-b"},
	})
	// The store derives a release from a claim that shrinks, so giving up types/job.go is
	// the only way to get one onto the wire.
	stored, err := store.Update(t.Context(), "job-a", func(row *job.Job) {
		row.Paths.Write = []string{"internal/job"}
	})
	require.NoError(t, err)
	_, err = store.Update(t.Context(), "scout", func(row *job.Job) {
		row.ReadOnly = true
		row.State = job.StateNoReturn
	})
	require.NoError(t, err)

	s := newTestService(trailWorkspace{dir: dir}, nil,
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	s.store = store

	resp, err := s.ListJobs(t.Context(), connect.NewRequest(&jobv1.ListJobsRequest{}))
	require.NoError(t, err)
	byID := make(map[string]*jobv1.Job, len(resp.Msg.Jobs))
	for _, j := range resp.Msg.Jobs {
		byID[j.Id] = j
	}

	got := byID["job-a"]
	require.NotNil(t, got, "the delegated row is missing from the listing")
	require.Equal(t, "ship the store", got.GetAgent().GetInstructions())
	require.Equal(t, "60dc9151", got.Checkpoint)
	require.Equal(t, []string{"internal/job"}, got.GetPaths().GetWrite())
	require.Equal(t, stored.Updated, got.Updated, "the row's own stamp, not the moment it was read")
	require.Len(t, got.Releases, 1)
	require.Equal(t, "types/job.go", got.Releases[0].Path)
	require.NotEmpty(t, got.Releases[0].Digest, "a release says which version of the path the next worker inherits")

	require.Len(t, got.Postconditions, 3)
	require.Equal(t, "lint", got.Postconditions[0].Id)
	require.Equal(t, "check", got.Postconditions[0].Kind)
	require.Equal(t, "passed", got.Postconditions[0].Expect)
	require.Equal(t, "magus run lint .", got.Postconditions[0].Check, "check is rendered as the command that runs it")
	require.Equal(t, "store-touched", got.Postconditions[1].Id)
	require.Equal(t, []string{"internal/job/store.go"}, got.Postconditions[1].Paths)
	require.Empty(t, got.Postconditions[1].Check, "a paths gate carries no check to render")
	require.Equal(t, "signature", got.Postconditions[2].Expect)
	require.Equal(t, []string{"Update"}, got.Postconditions[2].Symbols)
	require.Equal(t, "func (Store).Update(ctx context.Context, id string) error", got.Postconditions[2].Signature)
	require.Empty(t, got.Postconditions[1].Signature, "only a signature postcondition carries one")

	require.NotNil(t, got.Result)
	require.Equal(t, []string{"internal/job/store.go"}, got.Result.ChangedPaths)
	require.Equal(t, []string{"schema churn"}, got.Result.Unresolved.Risks)
	require.Equal(t, []string{"job-b"}, got.Result.Descendants)

	scout := byID["scout"]
	require.NotNil(t, scout, "the abbreviated row is missing from the listing")
	require.True(t, scout.ReadOnly)
	require.Equal(t, string(job.StateNoReturn), scout.State)
}

// TestListJobs_ReportsOverlappingWritePaths pins that the pairs are derived on the read and
// stored nowhere, so the listing reports one without either row saying anything about the
// other. A fact for the reader, not a verdict: nothing is blocked or reordered on account of it.
func TestListJobs_ReportsOverlappingWritePaths(t *testing.T) {
	dir := t.TempDir()
	store := jobstore.NewStore(jobstore.Location{StateBase: t.TempDir(), CacheDir: dir, Root: dir})
	for _, row := range []job.Job{
		{ID: "job-a", Paths: job.Paths{Write: []string{"internal/job"}}, State: job.StateRunning},
		{ID: "job-b", Paths: job.Paths{Write: []string{"internal/job/store.go"}}, State: job.StateDeclared},
		{ID: "job-done", Paths: job.Paths{Write: []string{"internal/job"}}, State: job.StatePass},
	} {
		_, err := store.Update(t.Context(), row.ID, func(cur *job.Job) {
			cur.Paths.Write, cur.State = row.Paths.Write, row.State
		})
		require.NoError(t, err)
	}

	s := newTestService(trailWorkspace{dir: dir}, nil,
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	s.store = store

	resp, err := s.ListJobs(t.Context(), connect.NewRequest(&jobv1.ListJobsRequest{}))
	require.NoError(t, err)
	require.Len(t, resp.Msg.Overlaps, 1, "the finished job is not competing for anything")
	require.Equal(t, "job-a", resp.Msg.Overlaps[0].JobA)
	require.Equal(t, "job-b", resp.Msg.Overlaps[0].JobB)
	// Each side's own declaration, kept apart: a reader who cannot tell which job claimed
	// which has nothing to act on.
	require.Equal(t, []string{"internal/job"}, resp.Msg.Overlaps[0].PathsA)
	require.Equal(t, []string{"internal/job/store.go"}, resp.Msg.Overlaps[0].PathsB)
}

// TestListJobs_EmptyStoreServesEmptyList pins the shape both read doors promise: a workspace
// where nobody has handed out a job yet lists the catalog and nothing else, never null.
func TestListJobs_EmptyStoreServesEmptyList(t *testing.T) {
	dir := t.TempDir()
	s := newTestService(trailWorkspace{dir: dir}, nil,
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	s.store = jobstore.NewStore(jobstore.Location{StateBase: t.TempDir(), CacheDir: dir, Root: dir})

	resp, err := s.ListJobs(t.Context(), connect.NewRequest(&jobv1.ListJobsRequest{}))
	require.NoError(t, err)
	require.NotNil(t, resp.Msg.Jobs)
	require.Len(t, resp.Msg.Jobs, len(jobstore.All()), "an unwritten store handed the listing a row")
	require.NotNil(t, resp.Msg.Overlaps)
	require.Empty(t, resp.Msg.Overlaps)
}

// TestDelegatedJob_CarriesEveryStoredFact pins that a delegated row reaches the wire whole:
// the facts the store computes (why it ended, what fork could prove, the base the worker
// landed on, who declared it, who wrote into it, the integrator's verdict) are what a
// reader watching the plan needs, and `magus ls jobs` already prints every one.
func TestDelegatedJob_CarriesEveryStoredFact(t *testing.T) {
	by := job.Origin{
		User: "eli", UID: "501", EntryPoint: job.EntryPointHook, Harness: "mac", Session: "s1", Agent: "a1",
		Credential: job.Credential{Kind: auth.KindOperator, ID: "deadbeef"},
	}
	row := job.Job{
		ID:           "api/store",
		State:        job.StateNoReturn,
		EndReason:    "its checkout no longer exists",
		WriteProof:   job.WriteProofDisjoint,
		ReportedBase: "94d434ac0",
		BaseVerdict:  job.BaseDiverged,
		CheckoutRoot: "/w/agent-1",
		Registered:   1700000100,
		RegisteredBy: by,
		Attempt: &job.CapturedRun{
			Found: true, Ref: "out1", TimestampMs: 5, Project: "api", Target: "go-test", Failed: true,
			AttemptID: "att-1", DurationMs: 1200, Revision: "94d434ac0", Dirty: true,
			Lease: "api/store", ExtraArgs: []string{"-run", "TestStore"},
		},
		Releases:              []job.Release{{Path: "api/old.go", Digest: "sha", ReleasedAt: 6, Revoked: true}},
		PostconditionAttempts: []job.PostconditionAttempt{{PostconditionID: "lint", Attempt: job.CapturedRun{Found: true, Ref: "out2"}}},
		Unattributed:          []job.UnattributedWrite{{Path: "api/store.go", Digest: "sha", At: 7}},
		Entries:               []job.Entry{{Path: "api/new.go", By: by, At: 8, Consumed: 9}},
		Integration: &job.Integration{
			Checkout: "/w", At: 10, Verified: true,
			Gates: []job.VerificationStatus{{ID: "lint", Verified: false, OutputRef: "out3", Violations: []string{"red"}}},
		},
		WaiterEvidence: &job.Integration{
			Checkout: "/waiter", At: 12, Verified: true,
			Gates: []job.VerificationStatus{{ID: "lint", Verified: true, OutputRef: "out4"}},
		},
	}
	result := &job.Result{
		Validation:           job.ResultValidation{Command: "magus run go-test api", OutputRef: "out1"},
		VerificationEvidence: []job.VerificationEvidence{{GateID: "lint", OutputRef: "out2"}},
	}
	row.Requires = []string{"claims"}
	row.Breaks = []string{"--old-flag", "api.Open"}
	row.ModelTier = &tier.Assignment{
		Name: "economy", Rank: 0, Skills: tier.SkillVariantFull, Source: tier.SourceMatrix,
		Reason: "small checked job", Site: "magusfile.buzz:20", Model: "haiku",
	}
	row.ReworkRounds, row.Widenings = 2, 1

	got := delegatedJob(row, result)

	require.True(t, proto.Equal(&jobv1.JobModelTier{
		Name: "economy", Rank: 0, Skills: "full", Source: "matrix",
		Reason: "small checked job", Site: "magusfile.buzz:20", Model: "haiku",
	}, got.ModelTier), "model_tier: %v", got.ModelTier)
	require.Equal(t, int32(2), got.ReworkRounds)
	require.Equal(t, int32(1), got.Widenings)

	require.Equal(t, []string{"--old-flag", "api.Open"}, got.Breaks)
	require.Equal(t, "its checkout no longer exists", got.EndReason)
	require.Equal(t, "disjoint", got.WriteProof)
	require.Equal(t, "94d434ac0", got.ReportedBase)
	require.Equal(t, "diverged", got.BaseVerdict)
	require.Equal(t, "/w/agent-1", got.CheckoutRoot)
	require.Equal(t, int64(1700000100), got.Registered)
	require.Equal(t, string(job.APIVersion), got.ApiVersion)
	require.Equal(t, []string{"claims"}, got.Requires)

	wantBy := &jobv1.JobOrigin{
		User: "eli", Uid: "501", EntryPoint: "hook", Host: "mac", Session: "s1", Agent: "a1",
		Credential: &activityv1.Credential{Class: "operator", Id: "deadbeef"},
	}
	require.True(t, proto.Equal(wantBy, got.RegisteredBy), "registered_by: %v", got.RegisteredBy)

	require.True(t, proto.Equal(&jobv1.JobAttempt{
		Found: true, Ref: "out1", TimestampMs: 5, Project: "api", Target: "go-test", Failed: true,
		AttemptId: "att-1", DurationMs: 1200, Revision: "94d434ac0", Dirty: true,
		Lease: "api/store", ExtraArgs: []string{"-run", "TestStore"},
	}, got.Attempt))
	require.True(t, proto.Equal(&jobv1.JobRelease{Path: "api/old.go", Digest: "sha", ReleasedAt: 6, Revoked: true}, got.Releases[0]))
	require.True(t, proto.Equal(&jobv1.JobIntegration{
		Checkout: "/waiter", At: 12, Verified: true,
		Gates: []*jobv1.JobVerificationStatus{{Id: "lint", Verified: true, OutputRef: "out4"}},
	}, got.WaiterEvidence))
	require.Len(t, got.PostconditionAttempts, 1)
	require.Equal(t, "lint", got.PostconditionAttempts[0].PostconditionId)
	require.Equal(t, "out2", got.PostconditionAttempts[0].Attempt.GetRef())
	require.True(t, proto.Equal(&jobv1.JobUnattributedWrite{Path: "api/store.go", Digest: "sha", At: 7}, got.Unattributed[0]))
	require.Len(t, got.Entries, 1)
	require.Equal(t, int64(9), got.Entries[0].Consumed)
	require.True(t, proto.Equal(wantBy, got.Entries[0].By))
	require.True(t, proto.Equal(&jobv1.JobIntegration{
		Checkout: "/w", At: 10, Verified: true,
		Gates: []*jobv1.JobVerificationStatus{{Id: "lint", OutputRef: "out3", Violations: []string{"red"}}},
	}, got.Integration))
	require.Equal(t, "magus run go-test api", got.Result.ValidationCommand)
	require.Equal(t, "out1", got.Result.ValidationOutputRef)
	require.True(t, proto.Equal(&jobv1.JobVerificationEvidence{GateId: "lint", OutputRef: "out2"}, got.Result.VerificationEvidence[0]))

	bare := delegatedJob(job.Job{ID: "old", State: job.StatePass}, nil)
	require.Nil(t, bare.RegisteredBy, "a row from before origins were recorded has no origin to report")
	require.Nil(t, bare.Attempt)
	require.Nil(t, bare.Integration)
	require.Nil(t, bare.WaiterEvidence)
	require.Nil(t, bare.ModelTier, "a workspace that declared no tiers assigned none")
}

// TestListJobs_ServesTheStoresReport pins that the listing's flags are the ones the store's
// report derives, the same report `magus ls jobs` prints, so the console and the CLI
// cannot disagree about which jobs are overdue or blocked.
func TestListJobs_ServesTheStoresReport(t *testing.T) {
	dir := t.TempDir()
	store := jobstore.NewStore(jobstore.Location{StateBase: t.TempDir(), CacheDir: dir, Root: dir})
	for _, row := range []job.Job{
		{ID: "late", State: job.StateRunning, Deadline: 1},
		{ID: "waiter", State: job.StateDeclared, DependsOn: []string{"never-declared"}},
		{ID: "a", State: job.StateRunning, Paths: job.Paths{Write: []string{"run.go#RunCI"}}},
		{ID: "b", State: job.StateRunning, Paths: job.Paths{Write: []string{"run.go#executeStages"}}},
	} {
		_, err := store.Update(t.Context(), row.ID, func(cur *job.Job) {
			cur.State, cur.Deadline, cur.DependsOn, cur.Paths.Write = row.State, row.Deadline, row.DependsOn, row.Paths.Write
		})
		require.NoError(t, err)
	}

	s := newTestService(trailWorkspace{dir: dir}, nil,
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	s.store = store

	resp, err := s.ListJobs(t.Context(), connect.NewRequest(&jobv1.ListJobsRequest{}))
	require.NoError(t, err)
	staleAfter, err := store.StaleAfter()
	require.NoError(t, err)
	want, err := store.Report(t.Context(), time.Now().Unix(), staleAfter)
	require.NoError(t, err)

	require.Equal(t, []string{"late"}, resp.Msg.Overdue)
	require.Equal(t, want.Overdue, resp.Msg.Overdue)
	require.Equal(t, want.Orphans, resp.Msg.Orphans)
	require.Equal(t, want.Stale, resp.Msg.Stale)
	require.Len(t, resp.Msg.Blocked, 1)
	require.True(t, proto.Equal(&jobv1.JobBlock{Job: "waiter", On: "never-declared"}, resp.Msg.Blocked[0]))
	require.Len(t, resp.Msg.Overlaps, 1)
	require.Equal(t, job.ClaimsDisjoint, resp.Msg.Overlaps[0].Claims, "different declarations of one file are disjoint claims")
	require.Equal(t, want.Overlaps[0].Claims, resp.Msg.Overlaps[0].Claims)
}

// listJobsSuite pins that the console's listing scopes overlaps by the served workspace,
// as `magus ls jobs` and magus\workspace().jobs do.
type listJobsSuite struct {
	suite.Suite
}

func TestListJobsSuite(t *testing.T) { suite.Run(t, new(listJobsSuite)) }

// overlaps lists two live jobs holding gen/decode.go, from one checkout or two, through a
// service over a workspace declaring projects.
func (s *listJobsSuite) overlaps(oneCheckout bool, projects []*types.Project) []*jobv1.JobOverlap {
	dir := s.T().TempDir()
	a, b := s.T().TempDir(), s.T().TempDir()
	if oneCheckout {
		b = a
	}
	store := jobstore.NewStore(jobstore.Location{StateBase: s.T().TempDir(), CacheDir: dir, Root: dir})
	for id, checkout := range map[string]string{"a": a, "b": b} {
		_, err := store.Update(s.T().Context(), id, func(cur *job.Job) {
			cur.State, cur.Paths.Write, cur.CheckoutRoot = job.StateRunning, []string{"gen/decode.go"}, checkout
		})
		s.Require().NoError(err)
	}
	svc := newTestService(trailWorkspace{dir: dir, projects: projects}, nil,
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	svc.store = store
	resp, err := svc.ListJobs(s.T().Context(), connect.NewRequest(&jobv1.ListJobsRequest{}))
	s.Require().NoError(err)
	return resp.Msg.Overlaps
}

func (s *listJobsSuite) TestDropsAGeneratedOutputHeldInAnotherCheckout() {
	s.Empty(s.overlaps(false, []*types.Project{{Path: ".", TargetOutputs: map[string][]types.OutputRef{"generate": {{Glob: "gen/**"}}}}}))
}

func (s *listJobsSuite) TestKeepsAGeneratedOutputHeldInOneCheckout() {
	s.Len(s.overlaps(true, []*types.Project{{Path: ".", TargetOutputs: map[string][]types.OutputRef{"generate": {{Glob: "gen/**"}}}}}), 1)
}

// An empty list would tell the reader that no job holds anything.
func (s *listJobsSuite) TestAnUnreadableStoreIsAnError() {
	t := s.T()
	dir := t.TempDir()
	store := jobstore.NewStore(jobstore.Location{StateBase: t.TempDir(), CacheDir: dir, Root: dir})
	_, err := store.Update(t.Context(), "job-a", func(row *job.Job) { row.State = job.StateRunning })
	require.NoError(t, err)
	path, err := store.Path()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("not json\n"), 0o600))

	svc := newTestService(trailWorkspace{dir: dir}, nil,
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	svc.store = store

	_, err = svc.ListJobs(t.Context(), connect.NewRequest(&jobv1.ListJobsRequest{}))
	require.Error(t, err)
	require.Equal(t, connect.CodeInternal, connect.CodeOf(err))
}

// The job is already queued when submit reads the store, so the reads report the
// failure and the call still succeeds.
func (s *listJobsSuite) TestSubmitSurvivesAnUnreadableStore() {
	t := s.T()
	dir := t.TempDir()
	store := jobstore.NewStore(jobstore.Location{StateBase: t.TempDir(), CacheDir: dir, Root: dir})
	_, err := store.Update(t.Context(), "job-a", func(row *job.Job) { row.State = job.StateRunning })
	require.NoError(t, err)
	path, err := store.Path()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte("not json\n"), 0o600))
	// Attempts live beside the rows, in a file of their own.
	attempts := filepath.Join(filepath.Dir(path), "attempts.jsonl")
	require.NoError(t, os.WriteFile(attempts, []byte("not json\n"), 0o600))

	svc := newTestService(trailWorkspace{dir: dir},
		func(context.Context, string, []string, string) (string, error) { return "inv-new", nil },
		func(context.Context, string) (*proc.StatusReply, error) { return &proc.StatusReply{}, nil })
	svc.store = store

	_, err = svc.attempts(t.Context())
	require.Error(t, err)
	_, err = svc.row(t.Context(), "clear-cache")
	require.Error(t, err)

	resp, err := svc.RunJob(t.Context(), connect.NewRequest(&jobv1.RunJobRequest{Name: "jobs/clear-cache"}))
	require.NoError(t, err)
	require.Equal(t, "inv-new", resp.Msg.InvocationId)
}

func (s *listJobsSuite) TestKeepsThePairWhenTheWorkspaceListsNoProjects() {
	s.Len(s.overlaps(false, nil), 1, "with no projects the scope check cannot run, so the hold stays")
}

// rawCheck is c as a row stores it.
func rawCheck(t *testing.T, c types.LeaseCheck) job.Check {
	t.Helper()
	raw, err := types.EncodeLeaseCheck(c)
	require.NoError(t, err)
	return raw
}
