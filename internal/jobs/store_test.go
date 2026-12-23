package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/buildinfo"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/store/migrate"
	codecjson "github.com/egladman/magus/libs/codec/json"
	codeclines "github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/reagent/object"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// tempLocation places a ledger entirely under temp directories, so no test resolves the real
// user state directory. Two stores built from ONE returned value share a leases file;
// two calls never do, whatever roots they are given.
//
// The actor is pinned UNBOUND rather than resolved, so that a developer running the suite
// from a worktree bound to a lease, or under a BAGGAGE that names one, grades these
// fixtures the same way CI does. The rules that turn on a bound actor pass their own.
func tempLocation(t *testing.T, root string) Location {
	t.Helper()
	return Location{StateBase: t.TempDir(), CacheDir: t.TempDir(), Root: root, Actor: &job.Actor{}, Grader: func(context.Context, string, job.Job) CheckVerdict { return CheckVerdict{} }, Skew: func(string) error { return nil }}
}

// boundStore is a Store acting as the worker leased to id, sharing loc's ledger file.
func boundStore(loc Location, id string) *Store {
	loc.Actor = &job.Actor{Lease: id}
	return NewStore(loc)
}

func tempStore(t *testing.T, root string) *Store {
	t.Helper()
	return NewStore(tempLocation(t, root))
}

func lease(id string) job.Job {
	return job.Job{
		ID:         id,
		Agent:      &job.Agent{Instructions: "postcondition for " + id, Model: job.Model{Tier: "bounded"}, Worker: job.Worker{Type: job.WorkerTypeResumed}},
		Checkpoint: "abc123",
		Paths:      job.Paths{Write: []string{"internal/" + id}, Deny: []string{"MAGUS.md"}},
		Validation: "magus run test",
		State:      job.StateDeclared,
	}
}

// seed writes a row whole, the way a fixture means it: every field this test declared and
// nothing carried over from a previous one.
func seed(t *testing.T, s *Store, row job.Job) job.Job {
	t.Helper()
	stored, err := s.Update(t.Context(), row.ID, func(cur *job.Job) { *cur = row })
	require.NoError(t, err)
	return stored
}

func TestJobMutationAudit(t *testing.T) {
	loc := tempLocation(t, t.TempDir())
	s := NewStore(loc)
	ctx := t.Context() // An embedded caller may have no secrets resolver.
	cli := recorder.ContextWithEntryPoint(ctx, job.EntryPointCLI)
	mcp := recorder.ContextWithEntryPoint(ctx, job.EntryPointMCP)
	_, err := s.Update(cli, "target", func(row *job.Job) {
		*row = lease("target")
		row.Agent.Instructions = "private instructions"
	})
	require.NoError(t, err)
	_, err = s.As(job.Actor{Lease: "other"}).Delete(mcp, "target", false)
	require.Error(t, err)
	_, err = s.As(job.Actor{Unstamped: true}).Clear(mcp)
	require.Error(t, err)
	private := errors.New("private details")
	_, err = s.Mutate(ctx, "invalid id", job.AsClaim, func(*job.Job, bool, int64) error { return private })
	require.ErrorIs(t, err, private)
	require.NoError(t, s.Rewrite(ctx, func(*job.Rows) error { return job.ErrSkipWrite }))

	calls, err := recorder.RecentCalls(ctx, loc.CacheDir, 10)
	require.NoError(t, err)
	require.Len(t, calls, 4)
	slices.Reverse(calls)
	want := []journal.Call{
		{Origin: recorder.LocalOrigin(cli), Actor: "unbound", Name: "declare", Job: "target", Committed: true, Outcome: journal.OutcomeOK},
		{Origin: recorder.LocalOrigin(mcp), Actor: "bound", Lease: "other", Job: "target", Name: "delete", Outcome: journal.OutcomeError, Error: "authorization refused"},
		{Origin: recorder.LocalOrigin(mcp), Actor: "unstamped", Name: "clear", Outcome: journal.OutcomeError, Error: "authorization refused"},
		{Origin: recorder.LocalOrigin(ctx), Actor: "unbound", Name: "claim", Outcome: journal.OutcomeError, Error: "ledger write failed"},
	}
	for i, call := range calls {
		line, err := call.MarshalJSON()
		require.NoError(t, err)
		assert.NotContains(t, string(line), "private")
		want[i].Time = call.Time
		want[i].Kind = journal.CallKindJobMutation
		want[i].Workspace = loc.Root
	}
	assert.Equal(t, want, calls)
}

func TestJobMutationAuditFailureLeavesWriteIntact(t *testing.T) {
	s := tempStore(t, t.TempDir())
	var notices bytes.Buffer
	s.notices = &notices
	s.cacheDir = ""
	ctx := testkit.WithEnvResolver(t.Context())
	_, err := s.Update(ctx, "target", func(row *job.Job) { *row = lease("target") })
	require.NoError(t, err)
	assert.Contains(t, notices.String(), "could not record mutation")
	rows, err := s.Read(ctx)
	require.NoError(t, err)
	require.Len(t, rows.Jobs, 1)
}

type BuildRemedySuite struct {
	suite.Suite
	root string
}

func TestBuildRemedySuite(t *testing.T) {
	suite.Run(t, new(BuildRemedySuite))
}

func (s *BuildRemedySuite) SetupTest() {
	s.root = s.T().TempDir()
}

func (s *BuildRemedySuite) TestThisBinaryRunsTheDeclaredScriptOnTheCheckout() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, config.Filename), []byte("checkout:\n  bootstrap: tools/boot.buzz\n"), 0o644))
	exe, err := os.Executable()
	s.Require().NoError(err)
	s.Contains(buildRemedy(s.root), fmt.Sprintf("`%s buzz tools/boot.buzz -- -C %s`", exe, s.root))
}

func (s *BuildRemedySuite) TestNoDeclaredScriptSaysItFellBackToARelease() {
	remedy := buildRemedy(s.root)
	s.Contains(remedy, "declares no checkout.bootstrap script, so this falls back")
	s.Contains(remedy, "`magus self update`")
}

func (s *BuildRemedySuite) TestTheRemedyNamesNoPinOrAdvance() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, config.Filename), []byte("checkout:\n  bootstrap: tools/boot.buzz\n"), 0o644))
	for _, remedy := range []string{buildRemedy(s.root), buildRemedy(s.T().TempDir())} {
		s.NotContains(remedy, "job pin")
		s.NotContains(remedy, "job advance")
	}
}

func TestSoftPathsClaimNothingOfTheirOwn(t *testing.T) {
	t.Parallel()

	s := NewStore(tempLocation(t, t.TempDir()))
	soft := func(id string, hard, soft []string) job.Job {
		return job.Job{ID: id, State: job.StateRunning, Paths: job.Paths{Write: append(slices.Clone(hard), soft...), Soft: soft}}
	}
	seed(t, s, soft("A", []string{"a.go"}, []string{"a_test.go"}))
	seed(t, s, soft("B", []string{"b.go"}, []string{"a_test.go"}))
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Empty(t, job.NewList(rows).Overlaps, "two rows extending one test file overlap nowhere")

	seed(t, s, soft("C", []string{"a_test.go"}, nil))
	rows, err = s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	overlaps := job.NewList(rows).Overlaps
	assert.Empty(t, overlaps, "a hard claim on a soft path is no overlap either")

	seed(t, s, soft("D", []string{"a.go"}, nil))
	rows, err = s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Len(t, job.NewList(rows).Overlaps, 1, "hard against hard still overlaps")

	t.Run("dropping an unwritten soft path records no release", func(t *testing.T) {
		t.Parallel()
		kept, err := s.Update(t.Context(), "A", func(cur *job.Job) { cur.Paths.Write, cur.Paths.Soft = nil, nil })
		require.NoError(t, err)
		assert.Equal(t, []string{"a.go"}, releasedPaths(kept), "a.go was held; a_test.go never was")
	})
}

func releasedPaths(row job.Job) []string {
	out := make([]string, len(row.Releases))
	for i, r := range row.Releases {
		out[i] = r.Path
	}
	return out
}

// stamped copies the fields the store writes itself from got onto want, so a whole-row
// comparison covers every other field.
func stamped(want, got job.Job) job.Job {
	want.Requires, want.RegisteredBy, want.Created, want.Updated = got.Requires, got.RegisteredBy, got.Created, got.Updated
	want.Authority, want.ForkedIn = got.Authority, got.ForkedIn
	want.Generation = got.Generation
	return want
}

func TestStoreRoundTrip(t *testing.T) {
	t.Parallel()

	stamped := func(row job.Job, generation int) job.Job {
		row.Generation = generation
		return row
	}
	tests := []struct {
		name string
		puts []job.Job
		want []job.Job
	}{
		{
			name: "an unwritten ledger is empty, not an error",
		},
		{
			name: "rows come back in the order they were first recorded",
			puts: []job.Job{lease("a"), lease("b"), lease("c")},
			want: []job.Job{stamped(lease("a"), 1), stamped(lease("b"), 1), stamped(lease("c"), 1)},
		},
		{
			name: "a second put on the same id replaces the row in place",
			puts: []job.Job{
				lease("a"), lease("b"),
				{ID: "a", Agent: job.Instructed("revised"), State: job.StatePass},
			},
			want: []job.Job{
				// The replacement carries no write paths, so the row's paths were
				// released by it; see TestStorePutRecordsReleasedPaths.
				{
					ID: "a", Agent: job.Instructed("revised"), State: job.StatePass, Generation: 2,
					Releases: []job.Release{{Path: "internal/a", Digest: job.DigestAbsent}},
				},
				stamped(lease("b"), 1),
			},
		},
		{
			name: "a read-only row carries no paths by design",
			puts: []job.Job{{ID: "scout", Agent: job.Instructed("inventory"), ReadOnly: true, State: job.StateRunning}},
			want: []job.Job{{ID: "scout", Agent: job.Instructed("inventory"), ReadOnly: true, State: job.StateRunning, Generation: 1}},
		},
		{
			name: "no_return is stored as its own terminal state",
			puts: []job.Job{{ID: "a", State: job.StateNoReturn}},
			want: []job.Job{{ID: "a", State: job.StateNoReturn, Generation: 1}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := tempStore(t, t.TempDir())
			for _, u := range tt.puts {
				stored := seed(t, s, u)
				assert.NotZero(t, stored.Created, "the store stamps Created")
				assert.NotZero(t, stored.Updated, "the store stamps Updated")
			}
			got, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
			require.NoError(t, err)
			require.Len(t, got, len(tt.want))
			for i, w := range tt.want {
				// Timestamps are the store's, not the fixture's;
				// assert them separately and compare the declared facts here.
				assert.Equal(t, recorder.LocalOrigin(t.Context()), got[i].RegisteredBy, "the store records the OS account that created the row")
				w.Created, w.Updated, w.RegisteredBy, w.ForkedIn = got[i].Created, got[i].Updated, got[i].RegisteredBy, got[i].ForkedIn
				require.Len(t, got[i].Releases, len(w.Releases))
				for j := range w.Releases {
					w.Releases[j].ReleasedAt = got[i].Releases[j].ReleasedAt
				}
				assert.Equal(t, w, got[i])
			}
		})
	}
}

// TestStoreIsPrivateToItsOwner pins the modes the first write creates: rows
// carry a repository's plan and its checkout paths.
func TestStoreIsPrivateToItsOwner(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	_, err := s.Update(t.Context(), "row", func(cur *job.Job) { cur.Agent = job.Instructed("private") })
	require.NoError(t, err)

	info, err := os.Stat(filepath.Dir(s.path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	info, err = os.Stat(s.path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestStorePutRequiresAnID(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := tempStore(t, t.TempDir())
	row := job.Job{Agent: job.Instructed("no id")}
	_, err := s.Update(ctx, row.ID, func(cur *job.Job) { *cur = row })
	require.ErrorIs(t, err, job.ErrNoID, "a row with no id could never be updated or referred to again")

	got, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Empty(t, got, "a rejected put writes nothing")
}

func TestStorePutPreservesCreatedOnUpdate(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	first := seed(t, s, lease("a"))

	second := seed(t, s, job.Job{ID: "a", State: job.StateFail})
	assert.Equal(t, first.Created, second.Created, "an update keeps the row's original creation time")

	// A caller-supplied timestamp is a fact about the caller's clock, so the store
	// ignores it rather than recording a time the row was not written at.
	third := seed(t, s, job.Job{ID: "a", Created: 1, Updated: 1})
	assert.Equal(t, first.Created, third.Created)
	assert.NotEqual(t, int64(1), third.Updated)
}

// TestStoreUpdateMergesUnderOneLock is what Update exists for. Two writers advancing
// different fields of one row (a state machine and a checkpoint recorder) each
// read-modify-write the same file, and a merge that reads with List and writes back the
// whole row releases the lock in between: the second write then reverts the first one's
// field.
func TestStoreUpdateMergesUnderOneLock(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := tempStore(t, t.TempDir())
	seed(t, s, lease("a"))

	const rounds = 25
	var wg sync.WaitGroup
	errs := make(chan error, 2*rounds)
	for _, apply := range []func(*job.Job){
		func(u *job.Job) { u.State = job.StatePass },
		func(u *job.Job) { u.Checkpoint = "deadbeef" },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				_, uerr := s.Update(ctx, "a", apply)
				errs <- uerr
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}

	got, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, job.StatePass, got[0].State, "the state advance survived the concurrent checkpoint write")
	assert.Equal(t, "deadbeef", got[0].Checkpoint, "and the checkpoint survived the concurrent state advance")
	assert.Equal(t, "postcondition for a", got[0].Instructions(), "neither merge erased the row it did not name")
}

// TestStoreUpdateSurvivesSeparateStores is the CROSS-PROCESS half, and the one the
// in-process mutex cannot cover: two Stores on one directory share no mutex, exactly as
// the CLI, the server, and a registering worker do not. Only the file lock stops their
// read-modify-writes from interleaving, and the symptom when it does is a DROPPED ROW:
// the loser read the ledger before the winner appended, so its write puts back a file
// that never held the winner's lease.
//
// Two Stores in one process is as close as a Go test gets to two processes: the flock is
// per open handle and each Store opens its own, so the kernel arbitrates between them the
// same way. What it cannot reproduce is a lock the OS declines to make exclusive within a
// process, which is why this is a regression test for the drop and not a proof of the
// lock.
func TestStoreUpdateSurvivesSeparateStores(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	loc := tempLocation(t, t.TempDir())

	const rounds = 30
	var wg sync.WaitGroup
	errs := make(chan error, 2*rounds)
	for w := range 2 {
		s := NewStore(loc)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range rounds {
				row := lease(fmt.Sprintf("w%d-%d", w, i))
				_, err := s.Update(ctx, row.ID, func(cur *job.Job) { *cur = row })
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}

	got, err := NewStore(loc).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	ids := make([]string, len(got))
	for i, u := range got {
		ids[i] = u.ID
	}
	assert.Len(t, ids, 2*rounds, "every row both writers appended is still there: %v", ids)
	for w := range 2 {
		for i := range rounds {
			assert.Contains(t, ids, fmt.Sprintf("w%d-%d", w, i))
		}
	}
}

// TestStoreUpdateCreatesTheRowItMerges keeps declaring a lease and advancing one the same
// call: a merge onto an id nothing has written yet starts from a zero row carrying the id.
func TestStoreUpdateCreatesTheRowItMerges(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := tempStore(t, t.TempDir())
	stored, err := s.Update(ctx, "fresh", func(u *job.Job) { u.State = job.StateRunning })
	require.NoError(t, err)
	assert.NotZero(t, stored.Created)
	assert.Equal(t, stamped(job.Job{ID: "fresh", State: job.StateRunning}, stored), stored)

	_, err = s.Update(ctx, "", func(*job.Job) {})
	require.ErrorIs(t, err, job.ErrNoID, "a merge with no id has no row to address")
}

// TestStorePutRecordsReleasedPaths is the early-release rule the skill
// teaches, seen from the store. A worker done with a contested path shrinks
// its paths.write. The row then says WHICH version of that path the waiting
// lease inherits. A release with no digest would leave the waiter guessing.
func TestStorePutRecordsReleasedPaths(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "kept.go"), []byte("package kept\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "released.go"), []byte("package released\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "pkg"), 0o755))

	s := tempStore(t, root)
	seed(t, s, job.Job{
		ID:    "u1",
		Paths: job.Paths{Write: []string{"kept.go", "released.go", "pkg", "gone.go"}},
		State: job.StateRunning,
	})
	before, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Empty(t, before[0].Releases, "declaring a lease releases nothing")

	stored := seed(t, s, job.Job{
		ID:    "u1",
		Paths: job.Paths{Write: []string{"kept.go"}},
		State: job.StateRunning,
	})

	require.Len(t, stored.Releases, 3, "every path the put dropped is recorded, in the order it was owned")
	assert.Equal(t, job.Release{
		Path:       "released.go",
		Digest:     "sha256:" + fileHash(t, filepath.Join(root, "released.go")),
		ReleasedAt: stored.Releases[0].ReleasedAt,
	}, stored.Releases[0], "the digest is the file's content at the moment it was released")
	assert.NotZero(t, stored.Releases[0].ReleasedAt)
	// A directory has no single content digest and a path with nothing on disk has no
	// content at all; both say so by name rather than by a hash-shaped value.
	assert.Equal(t, job.Release{
		Path: "pkg", Digest: job.DigestDir, ReleasedAt: stored.Releases[1].ReleasedAt,
	}, stored.Releases[1])
	assert.Equal(t, job.Release{
		Path: "gone.go", Digest: job.DigestAbsent, ReleasedAt: stored.Releases[2].ReleasedAt,
	}, stored.Releases[2])
	for _, r := range stored.Releases {
		assert.NotEqual(t, "kept.go", r.Path, "a path the lease still owns was not released")
	}
}

// Dropping one declaration claim releases that declaration, digested over the lines the
// footprint places in it now, so a later edit elsewhere in the file leaves it unchanged.
func TestStorePutReleasesADeclaration(t *testing.T) {
	t.Parallel()

	const src = "package run\n\nfunc A() {\n\ta()\n}\n\nfunc B() {\n\tb()\n}\n"
	root := testkit.NewRepository(t, map[string]string{".gitattributes": "*.go diff=golang\n", "run.go": src}).Root()
	s := tempStore(t, root)
	seed(t, s, job.Job{ID: "u1", Paths: job.Paths{Write: []string{"run.go#A", "run.go#B", "run.go#Gone"}}, State: job.StateRunning})

	stored := seed(t, s, job.Job{ID: "u1", Paths: job.Paths{Write: []string{"run.go#B"}}, State: job.StateRunning})

	require.Len(t, stored.Releases, 2)
	sum := sha256.Sum256([]byte("func A() {\n\ta()\n}\n\n"))
	assert.Equal(t, job.Release{Path: "run.go#A", Digest: "sha256:" + hex.EncodeToString(sum[:]), ReleasedAt: stored.Releases[0].ReleasedAt}, stored.Releases[0],
		"the declaration's own lines, the blank line git places in it included")
	assert.Equal(t, job.DigestAbsent, stored.Releases[1].Digest, "a declaration no line is placed in any more is absent")
}

// A release is the store's to say, not the caller's. A put that does not
// name paths.write releases nothing. One that owns a path again stops
// claiming to have released it.
func TestStoreReleasesFollowTheWriteSet(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte("one\n"), 0o644))

	s := tempStore(t, root)
	seed(t, s, job.Job{ID: "u1", Paths: job.Paths{Write: []string{"a.go"}}})

	released, err := s.Update(ctx, "u1", func(u *job.Job) { u.Paths.Write = nil })
	require.NoError(t, err)
	require.Len(t, released.Releases, 1)
	first := released.Releases[0].Digest

	advanced, err := s.Update(ctx, "u1", func(u *job.Job) { u.State = job.StateRunning })
	require.NoError(t, err)
	assert.Equal(t, released.Releases, advanced.Releases, "a state advance neither releases nor forgets anything")

	// Owned again, edited, released again: the row keeps ONE entry, carrying the version
	// the next agent actually inherits.
	_, err = s.Update(ctx, "u1", func(u *job.Job) { u.Paths.Write = []string{"a.go"} })
	require.NoError(t, err)
	reowned, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Empty(t, reowned[0].Releases, "a path the lease owns again is not a path it released")

	require.NoError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte("two\n"), 0o644))
	again, err := s.Update(ctx, "u1", func(u *job.Job) { u.Paths.Write = nil })
	require.NoError(t, err)
	require.Len(t, again.Releases, 1)
	assert.NotEqual(t, first, again.Releases[0].Digest, "the second release digests the file as it stands now")
}

func fileHash(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// What the store OBSERVED is not a caller's to send. A whole-row write that carried these
// would erase a registration nobody withdrew, or claim one that never happened.
func TestStoreKeepsItsOwnRecordAcrossAWholeRowWrite(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	repo := execRepository(t)
	head := repo.Head()
	s := tempStore(t, repo.Root())
	declared := lease("a")
	declared.Checkpoint = head
	seed(t, s, declared)
	_, err := s.Exec(ctx, "a")
	require.NoError(t, err)
	require.NoError(t, s.RecordUnattributedWrite(ctx, "a", "internal/a/store.go"))

	forged := declared
	forged.ReportedBase, forged.BaseVerdict, forged.Registered = "deadbeef", job.BaseDiverged, 1
	forged.Unattributed = []job.UnattributedWrite{{Path: "docs/forged.md"}}
	stored := seed(t, s, forged)

	assert.NotZero(t, stored.Registered)
	require.Len(t, stored.Unattributed, 1)
	assert.Equal(t, "internal/a/store.go", stored.Unattributed[0].Path)

	want := stamped(declared, stored)
	want.ReportedBase, want.BaseVerdict = head, job.BaseMatch
	want.Registered, want.CheckoutRoot, want.Unattributed = stored.Registered, stored.CheckoutRoot, stored.Unattributed
	assert.Equal(t, want, stored, "the forged registration is dropped and the one the store observed kept")
}

// A re-fork that only moves a live row's boundaries widens it in place: the holder's state
// and registration survive. One that changes anything else it declares, or no boundary at
// all, hands the job out again as declared.
func TestJobForkWidensALiveRowInPlace(t *testing.T) {
	t.Parallel()

	fork := func(criteria string, write, read []string) func(*job.Job) {
		return Declare(job.Declaration{
			ID: "a", Agent: job.Instructed(criteria), Checkpoint: "abc123", Paths: job.Paths{Write: write, Read: read}, State: job.StateDeclared,
		}, 0)
	}
	for _, tc := range []struct {
		name     string
		from     job.State
		criteria string
		write    []string
		read     []string
		want     job.State
		widened  int
	}{
		{name: "a running row widened keeps running", from: job.StateRunning, criteria: "postcondition", write: []string{"a.go", "b.go"}, want: job.StateRunning, widened: 1},
		{name: "an exited row given read paths stays exited", from: job.StateExited, criteria: "postcondition", write: []string{"a.go"}, read: []string{"docs"}, want: job.StateExited},
		{name: "a re-fork moving no boundary hands the job out again", from: job.StateExited, criteria: "postcondition", write: []string{"a.go"}, want: job.StateDeclared},
		{name: "a rewritten criteria hands the job out again", from: job.StateRunning, criteria: "new postcondition", write: []string{"a.go", "b.go"}, want: job.StateDeclared, widened: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			s := tempStore(t, execRepository(t).Root())
			_, err := s.Update(ctx, "a", fork("postcondition", []string{"a.go"}, nil))
			require.NoError(t, err)
			taken, err := s.Exec(ctx, "a")
			require.NoError(t, err)
			_, err = s.Update(ctx, "a", func(u *job.Job) { u.State = tc.from })
			require.NoError(t, err)

			stored, err := s.Update(ctx, "a", fork(tc.criteria, tc.write, tc.read))
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.write, stored.Paths.Write)
			assert.ElementsMatch(t, tc.read, stored.Paths.Read)
			assert.Equal(t, stamped(job.Job{
				ID:           "a",
				Agent:        job.Instructed(tc.criteria),
				Checkpoint:   "abc123",
				Paths:        job.Paths{Write: stored.Paths.Write, Read: stored.Paths.Read}, // order is not what this test pins
				State:        tc.want,
				ReportedBase: taken.ReportedBase,
				BaseVerdict:  taken.BaseVerdict,
				Registered:   taken.Registered,
				CheckoutRoot: taken.CheckoutRoot,
				Widenings:    tc.widened,
			}, stored), stored)
		})
	}
}

// TestAForkNamingNoStateIsStoredDeclared pins every door that declares a row: a record
// naming no state is stored as declared, exactly as a flag fork is, because the guard
// reads an empty state as ended and would deny the holder every write.
func TestAForkNamingNoStateIsStoredDeclared(t *testing.T) {
	t.Parallel()

	check := types.LeaseCheck{Target: "go-test", Project: "."}
	for _, tc := range []struct {
		name  string
		fork  func(t *testing.T, s *Store, checkpoint string) (job.Job, error)
		proof job.WriteProof
		// validated says the door validates the whole record, which stamps the row.
		validated bool
	}{
		{name: "job fork --stdin", fork: func(t *testing.T, s *Store, checkpoint string) (job.Job, error) {
			row, _, err := decodeDeclaration(strings.NewReader(fmt.Sprintf(
				`{"api_version":%q,"id":"a","agent":{"instructions": "postcondition", "worker": {"type": "resumed"}},"checkpoint":%q,"paths":{"write":["a.go"]},"check":{"target":"go-test","project":"."}}`,
				job.APIVersion, checkpoint)))
			require.NoError(t, err)
			return s.Update(t.Context(), row.ID, Declare(row, 0))
		}},
		{name: "magus\\workspace().putJob", proof: job.WriteProofAlone, validated: true, fork: func(t *testing.T, s *Store, checkpoint string) (job.Job, error) {
			put, err := DecodePut(map[string]any{
				"agent": map[string]any{"instructions": "postcondition", "worker": map[string]any{"type": "resumed"}}, "checkpoint": checkpoint, "paths": map[string]any{"write": []any{"a.go"}}, "check": "go-test .",
			})
			require.NoError(t, err)
			merge, err := PutMerge(put)
			require.NoError(t, err)
			return ForkMerge(t.Context(), s, "a", merge, config.Jobs{}, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			repo := testkit.NewRepository(t, nil)
			head := repo.Head()
			stored, err := tc.fork(t, tempStore(t, repo.Root()), head)
			require.NoError(t, err)
			assert.Equal(t, tc.validated, stored.Validated != 0, "validated stamp")
			assert.Equal(t, job.Job{
				ID:           "a",
				Agent:        job.Instructed("postcondition"),
				Checkpoint:   head,
				Paths:        job.Paths{Write: []string{"a.go"}},
				Check:        fixtureCheck(check),
				Validation:   CheckCommand(check),
				State:        job.StateDeclared,
				WriteProof:   tc.proof,
				Generation:   1,
				Created:      stored.Created,
				Updated:      stored.Updated,
				Validated:    stored.Validated,
				RegisteredBy: stored.RegisteredBy,
				Authority:    head,
				ForkedIn:     repo.Root(),
			}, stored)
		})
	}
}

// plantRaw writes body as the store's file, byte for byte.
func plantRaw(t *testing.T, s *Store, body string) string {
	t.Helper()
	path, err := s.Path()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body+"\n"), 0o644))
	return path
}

// storedLines reads the store's file back as JSON, one object per line, not through the
// struct, so a member the struct does not declare is visible.
func storedLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(string(raw), "\n"), "every line of %s ends in a newline", path)
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
		var m map[string]any
		require.NoError(t, codecjson.Unmarshal([]byte(line), &m), "line %q", line)
		out = append(out, m)
	}
	return out
}

// storedRow is row id's last line in the file, its record whole.
func storedRow(t *testing.T, path, id string) map[string]any {
	t.Helper()
	var row map[string]any
	for _, line := range storedLines(t, path) {
		if meta, ok := line["metadata"].(map[string]any); ok && meta["name"] == id {
			row = line
		}
	}
	require.NotNil(t, row, "%s holds no row %s", path, id)
	return row
}

// storedSpec is the spec of row id's last line.
func storedSpec(t *testing.T, path, id string) map[string]any {
	t.Helper()
	spec, _ := storedRow(t, path, id)["spec"].(map[string]any)
	return spec
}

// storedStatus is the status of row id's last line.
func storedStatus(t *testing.T, path, id string) map[string]any {
	t.Helper()
	status, _ := storedRow(t, path, id)["status"].(map[string]any)
	return status
}

// recordLine is a Job record line for id, True in condition for reason,
// with the members spec and status add.
func recordLine(id, condition, reason, spec, status string) string {
	conditions := ""
	if condition != "" {
		conditions = fmt.Sprintf(`"conditions":[{"type":%q,"status":"True","last_transition_time":"1970-01-01T00:00:01Z","reason":%q,"message":""}],`, condition, reason)
	}
	return fmt.Sprintf(`{"api_version":%q,"kind":"Job","metadata":{"name":%q},"spec":{%s},"status":{%s"created":1,"updated":1%s}}`,
		job.APIVersion, id, spec, conditions, status)
}

// headerLine is the JobList line at this build's store version.
func headerLine(extra string) string {
	return fmt.Sprintf(`{"api_version":%q,"kind":"JobList"%s}`, currentStoreVersion(), extra)
}

// currentStoreVersion is the store version this build writes.
func currentStoreVersion() object.Version {
	return migrate.Store{Migrations: jobMigrations()}.Version()
}

// A row a newer magus wrote is an ordinary row to this one: updating it or any other row
// keeps the members this binary does not declare.
func TestStoreKeepsANewerRowWhole(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	future := recordLine("future", "Running", "Running", `"futureSpec":{"x":1}`, `,"futureStatus":2`)
	future = strings.Replace(future, `"spec"`, `"futureTop":true,"spec"`, 1)
	path := plantRaw(t, s, fmt.Sprintf("%s\n%s\n%s", headerLine(""), future, recordLine("other", "Running", "Running", "", "")))
	want := map[string]any{"x": float64(1)}
	kept := func(msg string) {
		t.Helper()
		assert.Equal(t, want, storedSpec(t, path, "future")["futureSpec"], msg)
		assert.InDelta(t, 2, storedStatus(t, path, "future")["futureStatus"], 0, msg)
		assert.Equal(t, true, storedRow(t, path, "future")["futureTop"], msg)
	}

	_, err := s.Update(t.Context(), "other", func(u *job.Job) { u.Agent = job.Instructed("moved") })
	require.NoError(t, err)
	kept("an update of another row keeps this row's unknown members")
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, []string{"futureTop", "spec.futureSpec", "status.futureStatus"}, rows[0].Unknown, "the row names them")

	_, err = s.Update(t.Context(), "future", func(u *job.Job) { u.State = job.StatePass })
	require.NoError(t, err)
	kept("an update of this row keeps its unknown members")
	conditions := storedStatus(t, path, "future")["conditions"].([]any)
	assert.Equal(t, "Complete", conditions[0].(map[string]any)["type"], "the field the update named was applied")

	// A whole-row replace cannot drop what the record carries.
	_, err = s.Update(t.Context(), "future", func(u *job.Job) { *u = job.Job{State: job.StateRunning} })
	require.NoError(t, err)
	kept("a whole-row replace keeps them")
}

// A row requiring a feature this magus lacks is listed and named, and only a write to it is
// refused: every other row stays writable, and the sweep leaves it alone.
func TestStoreDegradesARowItCannotActOn(t *testing.T) {
	t.Parallel()

	s, notices := sweepStore(t, 10_000, time.Hour)
	future := strings.Replace(recordLine("future", "Declared", "Declared", "", ""),
		`"metadata":{"name":"future"}`, `"metadata":{"name":"future","annotations":{"safetyscissors.job/requires":"never-implemented"}}`, 1)
	other := strings.ReplaceAll(recordLine("other", "Running", "Running", "", ""), `"created":1,"updated":1`, `"created":9999,"updated":9999`)
	path := plantRaw(t, s, fmt.Sprintf("%s\n%s\n%s", headerLine(""), future, other))
	before := storedRow(t, path, "future")

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 2, "the row is read, not hidden")
	assert.Empty(t, notices.String(), "the sweep does not end a row it may not write, stale as it is")
	assert.Equal(t, []job.ReadOnly{{Job: "future", Lacks: []string{"never-implemented"}}},
		job.NewList(rows).ReadOnly, "every listing names it")

	_, err = s.Update(t.Context(), "future", func(u *job.Job) { u.State = job.StatePass })
	require.ErrorIs(t, err, types.StoreRecordsNewer)
	assert.ErrorContains(t, err, fmt.Sprintf(`future requires "never-implemented", which this magus (%s) lacks: update magus`,
		job.APIVersion))
	_, err = s.Delete(t.Context(), "future", true)
	assert.ErrorContains(t, err, `requires "never-implemented"`, "a delete is a write to the row")

	_, err = s.Update(t.Context(), "other", func(u *job.Job) { u.State = job.StatePass })
	require.NoError(t, err, "every other row stays writable")
	after := storedRow(t, path, "future")
	for k, v := range before {
		assert.Equal(t, v, after[k], "the read-only row keeps %s as it was", k)
	}
}

// A requirement on the FILE is the one refusal wider than a row.
func TestStoreRefusesAFileItCannotActOn(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	path := plantRaw(t, s, `{"requires":["jobs-v2"]}`)

	_, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.ErrorIs(t, err, types.JobStoreWriterOlder)
	assert.ErrorContains(t, err, fmt.Sprintf(`%s requires "jobs-v2", which this magus (%s) lacks, update magus`,
		path, job.APIVersion))

	_, err = s.Update(t.Context(), "B", func(cur *job.Job) { *cur = lease("B") })
	require.ErrorIs(t, err, types.JobStoreWriterOlder, "a write refuses the same file")
}

// The file's own envelope survives a rewrite and a clear, like a row's.
func TestStoreKeepsTheFileEnvelope(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	s.clock = func() time.Time { return time.Unix(1_700_000_000, 0) }
	path := plantRaw(t, s, `{"plan":"p1"}`)
	seed(t, s, lease("a"))
	_, err := s.Clear(t.Context())
	require.NoError(t, err)
	commit, _ := buildinfo.Commit()

	assert.Equal(t, []map[string]any{{
		"api_version": string(currentStoreVersion()), "kind": "JobList", "migration": float64(len(jobMigrations())),
		"plan": "p1", "retained": float64(1_700_000_000), "writer": map[string]any{"version": buildinfo.UnknownVersion, "commit": commit},
	}}, storedLines(t, path), "a clear leaves the header's members alone, and the store's own retention and writer stamps ride in it")
}

// An update appends the row's next line and leaves every other line as it was; the last
// line of a row is the row, in the place its first line put it.
func TestStoreUpdateAppendsTheRowsNextLine(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	seed(t, s, lease("a"))
	seed(t, s, lease("b"))
	path, err := s.Path()
	require.NoError(t, err)
	before := storedLines(t, path)

	_, err = s.Update(t.Context(), "a", func(u *job.Job) { u.Agent = job.Instructed("moved") })
	require.NoError(t, err)
	after := storedLines(t, path)
	require.Len(t, after, len(before)+1, "one line appended, nothing rewritten")
	assert.Equal(t, before, after[:len(before)])
	assert.Equal(t, "a", after[len(before)]["metadata"].(map[string]any)["name"])
	assert.Equal(t, map[string]any{"instructions": "moved", "worker": map[string]any{"type": "resumed"}},
		after[len(before)]["spec"].(map[string]any)["agent"], "enum values are their Go values on the record")

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, []string{rows[0].ID, rows[1].ID}, "a row keeps its first line's place")
	assert.Equal(t, "moved", rows[0].Instructions())
}

// The file is rewritten to one line per row once superseded lines make it codeclines.CompactDue.
func TestStoreCompactsPastTheBound(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	seed(t, s, lease("a"))
	path, err := s.Path()
	require.NoError(t, err)
	bound := 2 + codeclines.CompactSlack
	for i := range bound {
		_, err := s.Update(t.Context(), "a", func(u *job.Job) { u.Agent = job.Instructed(fmt.Sprint(i)) })
		require.NoError(t, err)
		assert.False(t, codeclines.CompactDue(len(storedLines(t, path)), 1))
	}
	lines := storedLines(t, path)
	assert.Less(t, len(lines), bound, "the bound was crossed and the file rewritten")
	assert.NotContains(t, lines[0], "id", "a rewrite puts the header first")

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, fmt.Sprint(bound-1), rows[0].Instructions())
}

// A delete drops the row's every line by rewriting the file.
func TestStoreDeleteRewritesWithoutTheRow(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	seed(t, s, lease("a"))
	seed(t, s, lease("b"))
	_, err := s.Update(t.Context(), "a", func(u *job.Job) { u.Agent = job.Instructed("moved") })
	require.NoError(t, err)
	_, err = s.Delete(t.Context(), "a", false)
	require.NoError(t, err)

	path, err := s.Path()
	require.NoError(t, err)
	lines := storedLines(t, path)
	require.Len(t, lines, 2, "the header and b")
	assert.Equal(t, "b", lines[1]["metadata"].(map[string]any)["name"])
}

// A reader catching an append mid-write waits for it; a line no writer finished stays an
// error to readers, and the next write drops it and says so.
func TestStoreHandlesALineNoWriterFinished(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	var notices strings.Builder
	s.notices = &notices
	seed(t, s, lease("a"))
	path, err := s.Path()
	require.NoError(t, err)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	require.NoError(t, err)
	_, err = f.WriteString(`{"id":"b","sta`)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	_, err = s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.ErrorContains(t, err, "ends in a line no writer finished")
	_, err = s.PinRefusal(t.Context(), "magus")
	require.ErrorContains(t, err, "ends in a line no writer finished")

	seed(t, s, lease("c"))
	assert.Contains(t, notices.String(), "ended in a line no writer finished; the rewrite dropped it")
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "c"}, []string{rows[0].ID, rows[1].ID})
}

// A plan an older magus kept as one JSON document is refused, never read as empty, and the
// error preserves it while an older checkout may still own its jobs.
func TestStoreRefusesTheOneDocumentPlan(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	path, err := s.Path()
	require.NoError(t, err)
	old := filepath.Join(filepath.Dir(path), "jobs.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(old, []byte(`{"jobs":[{"id":"a"}]}`+"\n"), 0o644))

	_, err = s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.ErrorIs(t, err, codeclines.ErrLegacyStore)
	require.ErrorIs(t, err, types.LegacyStorePresent)
	require.ErrorContains(t, err, "preserve it")
	require.ErrorContains(t, err, fmt.Sprintf("set it aside with `mv %s %s.old`", old, old), "the refusal names the move made below")
	_, err = s.Update(t.Context(), "a", func(*job.Job) {})
	require.ErrorIs(t, err, codeclines.ErrLegacyStore, "a write is refused too")
	raw, err := os.ReadFile(old)
	require.NoError(t, err)
	assert.Equal(t, "{\"jobs\":[{\"id\":\"a\"}]}\n", string(raw))
	assert.NoFileExists(t, path)

	require.NoError(t, os.Rename(old, old+".old"))
	seed(t, s, lease("a"))
}

func TestShellQuoteKeepsAPathOneWord(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "/state/jobs/jobs.json", shellQuote("/state/jobs/jobs.json"))
	assert.Equal(t, `'/my state/it'\''s/jobs.json'`, shellQuote("/my state/it's/jobs.json"))
}

func TestStoreClear(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s := tempStore(t, t.TempDir())
	dropped, err := s.Clear(ctx)
	require.NoError(t, err, "clearing a ledger that was never written is not an error")
	assert.Zero(t, dropped)

	seed(t, s, lease("a"))
	seed(t, s, lease("b"))

	dropped, err = s.Clear(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, dropped, "the count comes from inside the lock, so no door recomputes it")
	got, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Empty(t, got, "a fresh plan starts from an empty ledger")

	// One plan per repository: the rows are archived, not kept, so a put after a clear is
	// row one.
	seed(t, s, lease("c"))
	got, err = s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "c", got[0].ID)
}

// A cleared plan is still legible afterwards. The count a door prints back tells a caller
// it wiped somebody else's rows and gives them no way to read them again.
func TestClearArchivesWhatItDropped(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	seed(t, s, lease("adj/store"))
	path, err := s.Path()
	require.NoError(t, err)

	dropped, err := s.Clear(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, dropped)

	archives, err := filepath.Glob(filepath.Join(filepath.Dir(path), "jobs-*.jsonl"))
	require.NoError(t, err)
	require.Len(t, archives, 1)
	lines := storedLines(t, archives[0])
	require.Len(t, lines, 2, "the header and the row, in the ledger's own shape")
	assert.Equal(t, "adj/store", lines[1]["metadata"].(map[string]any)["name"])
}

func TestStorePersistsAcrossStores(t *testing.T) {
	t.Parallel()

	loc := tempLocation(t, t.TempDir())
	first := NewStore(loc)
	seed(t, first, lease("a"))

	// The point of the store: a plan outlives the process that declared it.
	second := NewStore(loc)
	got, err := second.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, stamped(lease("a"), got[0]), got[0])
}

// The split this move closes: an orchestrator declares a plan in one worktree and a
// worker in another reads the same rows. Two CHECKOUTS, one repository, one job store.
func TestLedgerIsSharedAcrossWorktreesOfOneRepository(t *testing.T) {
	t.Parallel()

	repo := t.TempDir()
	git := filepath.Join(repo, ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(git, "worktrees", "worker"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(git, "config"),
		[]byte("[remote \"origin\"]\n\turl = git@example.com:acme/widget.git\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(git, "worktrees", "worker", "commondir"), []byte("../..\n"), 0o644))
	worker := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(worker, ".git"),
		[]byte(fmt.Sprintf("gitdir: %s\n", filepath.Join(git, "worktrees", "worker"))), 0o644))

	base := t.TempDir()
	orchestrator := NewStore(Location{StateBase: base, CacheDir: t.TempDir(), Root: repo})
	seed(t, orchestrator, lease("plan/unit"))

	// A separate cache dir, which is what a second worktree actually has.
	got, err := NewStore(Location{StateBase: base, CacheDir: t.TempDir(), Root: worker}).List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "plan/unit", got[0].ID)
}

// A member neither this binary's struct nor this call introduced survives an update of the
// row that carries it.
func TestStoreUpdatePreservesAnUnknownMember(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	path := plantRaw(t, s, fmt.Sprintf(
		`{"id":"adj/store","api_version":%q,"state":"running","created":1,"updated":1,"woolgathering":7}`,
		job.APIVersion))

	_, err := s.Update(t.Context(), "adj/store", func(u *job.Job) { u.State = job.StatePass })
	require.NoError(t, err)

	assert.Equal(t, float64(7), storedRow(t, path, "adj/store")["woolgathering"],
		"a member this binary does not know survives an update to a field it does know")

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, job.StatePass, rows[0].State, "the field the update named was still applied")
}

func TestStoreListReturnsCopies(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	seed(t, s, lease("a"))

	got, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	got[0].Paths.Write[0] = "mutated"
	got[0].Agent = job.Instructed("mutated")

	again, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, stamped(lease("a"), again[0]), again[0], "a caller mutating a returned row cannot reach the store")
}

func TestStoreReportsAnUnreadableFile(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	path, err := s.Path()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("{not json\n"), 0o644))

	_, err = s.List(t.Context(), job.IncludingEnded(), job.Swept())
	assert.ErrorContains(t, err, path+":1: ", "a corrupt job store is reported, never silently read as empty")
	assert.ErrorIs(t, err, types.StoreLineUndecodable)
}

func TestStoreKeepsALineWithFieldsThisBuildLacks(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	path, err := s.Path()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	line := fmt.Sprintf("%s\n%s\n", headerLine(""), recordLine("a", "Running", "Running", `"postconditions":[{"newer_field":1}]`, ""))
	require.NoError(t, os.WriteFile(path, []byte(line), 0o644))

	_, err = s.Update(t.Context(), "a", func(j *job.Job) { j.Parent = "root" })
	require.Error(t, err)
	assert.ErrorIs(t, err, types.StoreRecordsNewer)
	assert.NotErrorIs(t, err, types.StoreLineUndecodable)
	assert.ErrorContains(t, err, "spec.postconditions[0].newer_field")
	assert.ErrorContains(t, err, path+":2")
	assert.ErrorContains(t, err, "The line is kept")
	assert.ErrorContains(t, err, "go build -trimpath -o magus ./cmd/magus")
	self, execErr := os.Executable()
	require.NoError(t, execErr)
	assert.ErrorContains(t, err, self)
	kept, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, line, string(kept))
}

func TestRecordUnattributedWrite(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644))
	s := tempStore(t, root)
	ctx := t.Context()

	seed(t, s, job.Job{ID: "worker-1", Paths: job.Paths{Write: []string{"a.go"}}})

	require.NoError(t, s.RecordUnattributedWrite(ctx, "worker-1", "a.go"))

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Len(t, rows[0].Unattributed, 1)
	got := rows[0].Unattributed[0]
	assert.Equal(t, "a.go", got.Path)
	assert.NotEmpty(t, got.Digest, "the digest is the whole signal: without it there is nothing to compare")
	assert.NotEqual(t, job.DigestAbsent, got.Digest)
	assert.NotZero(t, got.At)
}

// One row per path, newest wins. A person saves a file a dozen times while an agent works, and
// eleven superseded digests would bury the only one that describes the tree.
func TestRecordUnattributedWriteKeepsOneRowPerPath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.go")
	require.NoError(t, os.WriteFile(path, []byte("first\n"), 0o644))
	s := tempStore(t, root)
	ctx := t.Context()

	seed(t, s, job.Job{ID: "worker-1", Paths: job.Paths{Write: []string{"a.go"}}})
	require.NoError(t, s.RecordUnattributedWrite(ctx, "worker-1", "a.go"))

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	first := rows[0].Unattributed[0].Digest

	require.NoError(t, os.WriteFile(path, []byte("second\n"), 0o644))
	require.NoError(t, s.RecordUnattributedWrite(ctx, "worker-1", "a.go"))

	rows, err = s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows[0].Unattributed, 1, "one row per path")
	assert.NotEqual(t, first, rows[0].Unattributed[0].Digest, "the newest write is the one that describes the tree")
}

// The generation counts declared-spec changes only: a lifecycle move, a deadline and a
// caller's own count leave it where it was.
func TestStoreBumpsTheGenerationOnlyForASpecChange(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	row := lease("a")
	created := seed(t, s, row)
	wantCreated := created
	wantCreated.Generation = 1
	wantCreated.Requires = nil // a row carrying only its generation stays writable by an older magus
	assert.Equal(t, wantCreated, created)

	row.State = job.StateRunning
	row.Deadline = 1 << 40
	assert.Equal(t, 1, seed(t, s, row).Generation, "state and deadline are not the spec")

	require.NoError(t, s.RecordRework(t.Context(), "a"))
	row.Agent = job.Instructed("a sharper postcondition")
	assert.Equal(t, 2, seed(t, s, row).Generation)

	row.Generation = 9
	forged := seed(t, s, row)
	wantForged := forged
	wantForged.Generation = 2 // a caller's generation is replaced by the stored one
	assert.Equal(t, wantForged, forged)

	row.MaxAttempts = 3
	capped := seed(t, s, row)
	wantCapped := capped
	// max_attempts is spec, and an older magus would ignore the cap.
	wantCapped.Generation = 3
	wantCapped.Requires = []string{"job-generations"}
	assert.Equal(t, wantCapped, capped)
}

func TestStoreKeepsTheGenerationWhenWritePathsOnlyWiden(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	row := lease("a")
	row.Paths.Write = []string{"internal/job/plan.go"}
	assert.Equal(t, 1, seed(t, s, row).Generation)

	row.Paths.Write = []string{"internal/job/plan.go", "internal/job/plan_test.go"}
	assert.Equal(t, 1, seed(t, s, row).Generation, "an added path asks nothing the evidence did not answer")

	row.Paths.Write = []string{"internal/job"}
	assert.Equal(t, 1, seed(t, s, row).Generation, "a path replaced by one holding it widens")

	row.Paths.Write = []string{"cmd/magus/job.go"}
	assert.Equal(t, 2, seed(t, s, row).Generation, "narrowing or moving the paths is a new spec")

	row.Paths.Write = []string{"cmd/magus/job.go", "types/job.go"}
	row.Agent = job.Instructed("a sharper postcondition")
	assert.Equal(t, 3, seed(t, s, row).Generation, "a widening beside another change still counts")
}

// endAttempt ends row a as failed, its holder having run a failing check, been sent more
// work once and left a risk.
func endAttempt(t *testing.T, s *Store) {
	t.Helper()
	require.NoError(t, s.RecordRework(t.Context(), "a"))
	_, err := s.Update(t.Context(), "a", func(u *job.Job) {
		u.State = job.StateFail
		u.Attempt = &job.CapturedRun{Ref: "out1", Failed: true}
	})
	require.NoError(t, err)
	fileTry(t, s, "a", &job.Result{Unresolved: job.Unresolved{Risks: []string{"the second worktree was not tried"}}})
}

// A fork of an ended row is the job's next attempt, and the one that
// ended is folded for the next holder. The row's evidence and counters
// start over, so the next ending counts its own attempt alone.
func TestStoreForkOfAnEndedRowFoldsTheAttempt(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	row := lease("a")
	first := seed(t, s, row)
	endAttempt(t, s)

	again := seed(t, s, row)

	tries := triesIn(t, s)
	prior := tries.Prior("a")
	require.Len(t, prior, 1)
	got := prior[0]
	// The trail of this checkout is empty, so the fold read no denial.
	want := job.Attempt{Job: "a", N: 1, Status: job.AttemptStatus{
		Ended: got.Status.Ended, End: job.AttemptEndExit,
		Result: &job.Result{Unresolved: job.Unresolved{Risks: []string{"the second worktree was not tried"}}},
		State:  job.StateFail, ObservedGeneration: 1, Checkpoint: first.Checkpoint, ReworkRounds: 1,
		FailingRefs: []string{"out1"}, DenialsKnown: true, Retry: job.RetryVerdict{Retryable: true},
	}}
	assert.Equal(t, want, got)
	assert.Equal(t, 2, tries.LiveN("a"))
	assert.Nil(t, tries.Result("a"), "the next try has filed nothing")

	// An unchanged spec keeps its generation, the next attempt counts its
	// own rework rounds, and the tries are not on the row.
	wantAgain := first
	wantAgain.Updated = again.Updated
	assert.Equal(t, wantAgain, again)

	for range 3 {
		endAttempt(t, s)
		seed(t, s, row)
	}
	tries = triesIn(t, s)
	assert.Equal(t, 5, tries.LiveN("a"))
	var ns []int
	for _, p := range tries.Prior("a") {
		ns = append(ns, p.N)
	}
	assert.Equal(t, []int{1, 2, 3, 4}, ns, "every ended try is kept")
}

// max_attempts is checked at a fork of an ended row and nowhere else, against the cap the
// fork's own record carries.
func TestStoreRefusesAForkPastMaxAttempts(t *testing.T) {
	t.Parallel()

	s := tempStore(t, t.TempDir())
	row := lease("a")
	row.MaxAttempts = 2
	seed(t, s, row)
	row.Agent = job.Instructed("reworded while live")
	seed(t, s, row)
	endAttempt(t, s)
	seed(t, s, row)
	endAttempt(t, s)

	_, err := s.Update(t.Context(), "a", func(u *job.Job) { *u = row })
	require.ErrorIs(t, err, job.ErrMaxAttempts)
	assert.ErrorContains(t, err, "a used 2 of its 2 attempt(s)")
	assert.Equal(t, job.RetryAfterPerson, types.ClassifyRetry(err).Change)
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Equal(t, job.StateFail, rows[0].State, "a refused fork writes nothing")
	assert.Equal(t, 2, triesIn(t, s).LiveN("a"))

	row.MaxAttempts = 3
	seed(t, s, row)
	assert.Equal(t, 3, triesIn(t, s).LiveN("a"), "a record raising the cap forks past the old one")
}

// The guard records a holder's denials in the trail of the checkout it worked in, so the
// fold reads that trail and not the forker's.
func TestStoreFoldsTheDenialsFromTheHoldersCheckout(t *testing.T) {
	t.Parallel()

	holder, holderTrail := t.TempDir(), t.TempDir()
	deny := func(base, rule string) {
		recorder.AppendAgentCommand(testkit.WithEnvResolver(t.Context()), base, recorder.AgentCommand{
			Host: "claude-code", Session: "s1", Tool: "file.write", Path: "docs/x.md",
			Decision: "deny", Reason: "docs/x.md is no lease's", Rule: rule, Lease: "a",
		})
	}
	deny(holderTrail, "lease-write")
	ended := lease("a")
	ended.State, ended.CheckoutRoot, ended.Created, ended.Updated = job.StateFail, holder, 1, 2

	for _, tc := range []struct {
		name      string
		resolve   func(string) (string, error)
		known     bool
		rules     []string
		retryable bool
	}{
		{name: "the holder's checkout trail", resolve: func(root string) (string, error) {
			assert.Equal(t, holder, root)
			return holderTrail, nil
		}, known: true, rules: []string{"lease-write"}},
		{name: "no resolver for another checkout", known: false, retryable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc := tempLocation(t, t.TempDir())
			loc.ActivityBase = tc.resolve
			deny(loc.CacheDir, "raw-tool")
			s := NewStore(loc)
			plant(t, s, ended)

			seed(t, s, lease("a"))

			prior := triesIn(t, s).Prior("a")
			require.Len(t, prior, 1)
			var rules []string
			for _, d := range prior[0].Status.Denials {
				rules = append(rules, d.Rule)
			}
			assert.Equal(t, tc.rules, rules)
			assert.Equal(t, tc.known, prior[0].Status.DenialsKnown)
			assert.Equal(t, tc.retryable, prior[0].Status.Retry.Retryable)
		})
	}
}

// A lease that ended between the grading and the record is nothing to report to anybody, and
// inventing a row for it would put a plan in the ledger nobody declared.
func TestRecordUnattributedWriteDoesNotInventARow(t *testing.T) {
	s := tempStore(t, t.TempDir())

	require.NoError(t, s.RecordUnattributedWrite(t.Context(), "never-declared", "a.go"))

	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// realSizedRows is n rows shaped like the store that made `magus job fork`
// take minutes under load. Half exited uncollected and a third ended.
// Each carries a criteria paragraph, aged across a month. Every row
// was taken in checkout, so each exited one is a landing candidate.
func realSizedRows(n int, now int64, checkout string) []job.Job {
	criteria := strings.Repeat("Address the findings in the plan's section and say which were deferred. ", 6)
	rows := make([]job.Job, n)
	for i := range rows {
		age := int64(i*2357) % (30 * 24 * 3600)
		row := job.Job{
			ID:           fmt.Sprintf("job-%04d", i),
			Agent:        &job.Agent{Instructions: criteria, Model: job.Model{ID: "sonnet"}, Worker: job.Worker{Type: job.WorkerTypeResumed}},
			Checkpoint:   "08566ec817db6ff7932f0a4d62d8a9ed08f8ca18",
			Validation:   "magus run test . -- -run Store",
			Registered:   now - age,
			CheckoutRoot: checkout,
			Created:      now - age,
			Updated:      now - age,
		}
		for p := range 8 {
			row.Paths.Write = append(row.Paths.Write, fmt.Sprintf("internal/p%d/file%d.go", i, p))
		}
		switch r := i % 100; {
		case r < 50:
			row.State = job.StateExited
		case r < 87:
			row.State = job.StateNoReturn
		case r < 95:
			row.State = job.StatePass
		case r < 98:
			row.State = job.StateRunning
		default:
			row.State = job.StateDeclared
		}
		if row.State.Terminal() && i > 0 && rows[i-1].State.Terminal() {
			row.Parent = rows[i-1].ID
		}
		rows[i] = row
	}
	return rows
}

// BenchmarkStoreAtRealSize reads and writes a store the size of the one that stalled
// forks: 1,100 rows as written, and the same rows after a retention pass. probes/op is the
// landing probes one read starts once the probe interval has passed, each a run of VCS
// subprocesses in a real checkout.
func BenchmarkStoreAtRealSize(b *testing.B) {
	now := time.Now().Unix()
	for _, tc := range []struct {
		name   string
		retain time.Duration
		// due fills the file with superseded lines up to the bound codeclines.CompactDue sets, the
		// most a read ever decodes.
		due bool
	}{
		{"as-written", 0, false},
		{"due", 0, true},
		{"retained", config.Defaults().Jobs.Retain, false},
	} {
		s := NewStore(Location{StateBase: b.TempDir(), CacheDir: b.TempDir(), Root: b.TempDir(), Actor: &job.Actor{}})
		s.retain = &tc.retain
		s.clock = func() time.Time { return time.Unix(now, 0) }
		stale := 2 * time.Hour
		s.staleAfter = &stale
		probes := 0
		s.landed = func(context.Context, job.Job) string { probes++; return "" }
		rows := realSizedRows(1100, now, b.TempDir())
		// A pass long overdue, so this write runs one, as the first write past the
		// interval does on a store that has grown this large.
		if err := s.Rewrite(b.Context(), func(f *job.Rows) error { f.Jobs, f.Retained = rows, 1; return nil }); err != nil {
			b.Fatal(err)
		}
		if tc.due {
			path, err := s.Path()
			if err != nil {
				b.Fatal(err)
			}
			var superseded [][]byte
			for len(rows)+1+len(superseded) < 2*len(rows)+codeclines.CompactSlack {
				line, err := codecjson.Marshal(rows[len(superseded)%len(rows)])
				if err != nil {
					b.Fatal(err)
				}
				superseded = append(superseded, line)
			}
			if err := codeclines.Append(path, superseded, 0o644); err != nil {
				b.Fatal(err)
			}
		}

		b.Run(tc.name+"/list", func(b *testing.B) {
			probes = 0
			var n int
			for b.Loop() {
				got, err := s.List(b.Context(), job.IncludingEnded(), job.Swept())
				if err != nil {
					b.Fatal(err)
				}
				n = len(got)
			}
			b.ReportMetric(float64(n), "rows")
			b.ReportMetric(float64(probes)/float64(b.N), "probes/op")
		})
		b.Run(tc.name+"/update", func(b *testing.B) {
			for b.Loop() {
				if _, err := s.Update(b.Context(), "job-0098", func(u *job.Job) { u.Agent.Instructions += "." }); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// atScaleRows is over ended rows followed by live rows, each sized like a real one. Half
// the live rows are exited in checkout, so the sweep may probe whether their work landed.
func atScaleRows(over, live int, now int64, checkout string) []job.Job {
	rows := realSizedRows(over+live, now, checkout)
	for i := range rows {
		rows[i].Parent = ""
		switch {
		case i < over && i%2 == 0:
			rows[i].State = job.StatePass
		case i < over:
			rows[i].State = job.StateNoReturn
		case i%2 == 0:
			rows[i].State, rows[i].Registered = job.StateExited, 0
		default:
			rows[i].State, rows[i].Registered = job.StateRunning, now-60
		}
	}
	return rows
}

// BenchmarkStoreListAtScale reads a store of 1000 rows, 990 of them over, as a hot caller
// does with and without the sweep. probes/op is the landing probes started.
func BenchmarkStoreListAtScale(b *testing.B) {
	now := time.Now().Unix()
	s := NewStore(Location{StateBase: b.TempDir(), CacheDir: b.TempDir(), Root: b.TempDir(), Actor: &job.Actor{}})
	var retain time.Duration
	stale := 2 * time.Hour
	s.retain, s.staleAfter = &retain, &stale
	s.clock = func() time.Time { return time.Unix(now, 0) }
	probes := 0
	s.landed = func(context.Context, job.Job) string { probes++; return "" }
	checkout := b.TempDir()
	require.NoError(b, s.Rewrite(b.Context(), func(f *job.Rows) error {
		f.Jobs = atScaleRows(990, 10, now, checkout)
		return nil
	}))

	for _, tc := range []struct {
		name string
		opt  job.ListOption
	}{{"including-ended", job.IncludingEnded()}, {"swept", job.Swept()}} {
		b.Run(tc.name, func(b *testing.B) {
			probes = 0
			var n int
			for b.Loop() {
				got, err := s.List(b.Context(), tc.opt)
				require.NoError(b, err)
				n = len(got)
			}
			b.ReportMetric(float64(n), "rows")
			b.ReportMetric(float64(probes)/float64(b.N), "probes/op")
		})
	}
}

// A store another commit stamped is this build's to write, however much newer that
// commit is: only a schema this magus cannot act on refuses (see
// TestStoreRefusesAFileItCannotActOn).
func TestStoreWritesAStoreANewerCommitStamped(t *testing.T) {
	s := tempStore(t, t.TempDir())
	plantRaw(t, s, fmt.Sprintf(`{"api_version":%q,"writer":{"commit":"8a9d","time":"2099-01-01T00:00:00Z"}}`, job.APIVersion))

	_, err := s.Update(t.Context(), "B", func(cur *job.Job) { *cur = lease("B") })
	require.NoError(t, err)
	rows, err := s.List(t.Context(), job.IncludingEnded(), job.Swept())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "B", rows[0].ID)
}

// migratingStore is a Store over a planted file, with migrations and its notices kept.
func (s *jobSuite) migratingStore(body string, migrations ...migrate.Migration) (*Store, string, *bytes.Buffer) {
	st := tempStore(s.T(), s.T().TempDir())
	notices := &bytes.Buffer{}
	st = st.withMigrations(migrations)
	st.notices = notices
	return st, plantRaw(s.T(), st, body), notices
}

// renamed is a migration to store version v1alpha<version> that renames one spec member
// of every row carrying it.
func renamed(version int, from, to string) migrate.Migration {
	return migrate.Migration{Name: fmt.Sprintf("%s to %s", from, to), To: storeVersion(version), Up: func(e migrate.Entry) (migrate.Entry, error) {
		var spec map[string]codecjson.RawMessage
		if err := codecjson.Unmarshal(e["spec"], &spec); err != nil {
			return nil, err
		}
		if v, ok := spec[from]; ok {
			delete(spec, from)
			spec[to] = v
		}
		var err error
		e["spec"], err = codecjson.Marshal(spec)
		return e, err
	}}
}

// unmigrated is a header behind every migration, naming no store version, and row a
// running with spec member name.
func unmigrated(name string) string {
	return fmt.Sprintf("{\"kind\":\"JobList\"}\n%s", recordLine("a", "Running", "Running", fmt.Sprintf(`%q:"ship it"`, name), ""))
}

// headerAt is the JobList line at store version version.
func headerAt(version object.Version) string {
	return fmt.Sprintf("{\"api_version\":%q,\"kind\":\"JobList\"}", version)
}

func (s *jobSuite) TestTheJobStoreMigratesOneVersionOnce() {
	st, path, notices := s.migratingStore(unmigrated("postcondition"), renamed(1, "postcondition", "parent"))
	notice := fmt.Sprintf("job: no version control holds %s, so no base judged this magus before it migrated job store %s\n", st.root, path) +
		fmt.Sprintf("job: migrated job store %s from unversioned to %s (1 entries)\n", path, storeVersion(1))

	f, err := st.Read(s.T().Context())
	s.Require().NoError(err)
	s.Require().Len(f.Jobs, 1)
	s.Equal("ship it", f.Jobs[0].Parent, "the row reads under the name the migration gave it")
	s.Equal(string(storeVersion(1)), storedLines(s.T(), path)[0]["api_version"], "the header records the version")
	s.Equal(notice, notices.String())

	_, err = st.Read(s.T().Context())
	s.Require().NoError(err)
	s.Equal(notice, notices.String(), "a second read migrates nothing")
}

func (s *jobSuite) TestTheJobStoreMigratesSeveralVersionsFromWhereItStands() {
	s.Run("a live writer finishes before cutover", func() {
		ctx := s.T().Context()
		chain := jobMigrations()[:11]
		ledger := fmt.Sprintf("%s\n%s\n", headerAt(storeVersion(11)), recordLine("build", "Running", "Running", "", ""))
		old, path, _ := s.migratingStore(ledger, chain...)
		before, err := os.ReadFile(path)
		s.Require().NoError(err)
		next := old.withMigrations(append(slices.Clone(chain), renamed(12, "aim", "parent")))
		_, err = next.Read(ctx)
		s.Require().ErrorContains(err, "job build is running")
		got, err := os.ReadFile(path)
		s.Require().NoError(err)
		s.Equal(before, got)
		_, err = old.Update(ctx, "build", func(row *job.Job) { row.State = job.StatePass })
		s.Require().NoError(err)
		rows, err := next.Read(ctx)
		s.Require().NoError(err)
		s.Require().Len(rows.Jobs, 1)
		s.Equal(job.StatePass, rows.Jobs[0].State)
		s.Equal(storeVersion(12), rows.Version)
		_, err = old.Update(ctx, "build", func(row *job.Job) { row.State = job.StateRunning })
		s.Require().Error(err)
	})

	body := strings.Replace(unmigrated("aim"), `{"kind":"JobList"}`, headerAt(storeVersion(1)), 1)
	st, path, _ := s.migratingStore(body, renamed(1, "postcondition", "aim"), renamed(2, "aim", "intent"), renamed(3, "intent", "parent"))

	_, err := st.Update(s.T().Context(), "a", func(u *job.Job) { u.Checkpoint = "abc123" })
	s.Require().NoError(err)
	spec := storedSpec(s.T(), path, "a")
	s.Equal("ship it", spec["parent"], "migrations 2 and 3 ran, in order, before the write")
	s.Equal("abc123", spec["checkpoint"])
	s.Equal(string(storeVersion(3)), storedLines(s.T(), path)[0]["api_version"])
}

// liveAtUpgrade is a store at version 11 holding job build running, its header carrying
// writer. It returns the store one injected migration past that, over the same file.
func (s *jobSuite) liveAtUpgrade(writer string) (*Store, string) {
	chain := jobMigrations()[:11]
	header := fmt.Sprintf("%s%s}", strings.TrimSuffix(headerAt(storeVersion(11)), "}"), writer)
	old, path, _ := s.migratingStore(fmt.Sprintf("%s\n%s\n", header, recordLine("build", "Running", "Running", "", "")), chain...)
	return old.withMigrations(append(slices.Clone(chain), renamed(12, "aim", "parent"))), path
}

func (s *jobSuite) TestAnUpgradeOverALiveJobNamesTheWriterThatFinishesIt() {
	s.Run("a release names its install line", func() {
		next, path := s.liveAtUpgrade(`,"writer":{"version":"v0.4.3","commit":"0123456789abcdef"}`)
		before, err := os.ReadFile(path)
		s.Require().NoError(err)

		_, err = next.Read(s.T().Context())

		s.Require().ErrorContains(err, fmt.Sprintf("job build is running: finish it before this magus upgrades the job store from %s, with magus v0.4.3 (commit 0123456789ab), which wrote it last: install that release with `magus self update --version v0.4.3` (this workspace declares no checkout.bootstrap script to build commit 0123456789ab with)", storeVersion(11)))
		got, err := os.ReadFile(path)
		s.Require().NoError(err)
		s.Equal(before, got, "nothing was migrated")
	})

	s.Run("a declared checkout.bootstrap is the other way to that build", func() {
		next, _ := s.liveAtUpgrade(`,"writer":{"version":"v0.4.3","commit":"0123456789abcdef"}`)
		s.Require().NoError(os.WriteFile(filepath.Join(next.root, "magus.yaml"), []byte("checkout:\n  bootstrap: hack/bootstrap.buzz\n"), 0o600))

		_, err := next.Read(s.T().Context())

		s.Require().ErrorContains(err, "install that release with `magus self update --version v0.4.3`, or run `")
		s.ErrorContains(err, " buzz hack/bootstrap.buzz -- -C .` in a checkout at commit 0123456789ab")
	})

	s.Run("a header with no writer says it names none", func() {
		next, _ := s.liveAtUpgrade("")

		_, err := next.Read(s.T().Context())

		s.Require().ErrorContains(err, fmt.Sprintf("job build is running: finish it before this magus upgrades the job store from %s, but its header names no writer, so nothing names the magus that can finish it", storeVersion(11)))
	})
}

func (s *jobSuite) TestTheJobStoreAtItsVersionIsLeftAlone() {
	body := fmt.Sprintf("%s\n%s", headerAt(storeVersion(1)), recordLine("a", "Running", "Running", "", ""))
	st, path, notices := s.migratingStore(body, migrate.Migration{Name: "never", To: storeVersion(1), Up: func(migrate.Entry) (migrate.Entry, error) {
		return nil, errors.New("ran")
	}})

	_, err := st.Read(s.T().Context())
	s.Require().NoError(err)
	raw, err := os.ReadFile(path)
	s.Require().NoError(err)
	s.Equal(body+"\n", string(raw))
	s.Empty(notices.String())
}

func (s *jobSuite) TestTheJobStoreRefusesAStorePastItsMigrations() {
	body := fmt.Sprintf("%s\n%s", headerAt(storeVersion(3)), recordLine("a", "Running", "Running", "", ""))
	st, path, _ := s.migratingStore(body, renamed(1, "postcondition", "parent"))

	_, err := st.Read(s.T().Context())
	s.Require().ErrorIs(err, types.JobStoreWriterOlder)
	s.ErrorContains(err, fmt.Sprintf("job store %s is at %s, newer than this magus knows (%s): update magus", path, storeVersion(3), storeVersion(1)))
	_, err = st.Update(s.T().Context(), "b", func(cur *job.Job) { *cur = lease("b") })
	s.Require().ErrorIs(err, types.JobStoreWriterOlder, "a write refuses it too")
	raw, err := os.ReadFile(path)
	s.Require().NoError(err)
	s.Equal(body+"\n", string(raw))
}

func (s *jobSuite) TestAnInterruptedJobStoreMigrationLeavesTheFileIntact() {
	body := unmigrated("postcondition")
	st, path, notices := s.migratingStore(body, renamed(1, "postcondition", "parent"), migrate.Migration{Name: "fail", To: storeVersion(2), Up: func(migrate.Entry) (migrate.Entry, error) {
		return nil, errors.New("disk on fire")
	}})

	_, err := st.Read(s.T().Context())
	s.Require().ErrorContains(err, "migration 2 (fail): disk on fire")
	raw, err := os.ReadFile(path)
	s.Require().NoError(err)
	s.Equal(body+"\n", string(raw), "the first migration's work never reached the file")
	s.NotContains(notices.String(), "job: migrated job store")
}

func (s *jobSuite) TestAFreshJobStoreIsWrittenAtItsVersion() {
	st := tempStore(s.T(), s.T().TempDir())
	st = st.withMigrations([]migrate.Migration{renamed(1, "postcondition", "parent"), renamed(2, "aim", "parent")})
	seed(s.T(), st, lease("a"))

	path, err := st.Path()
	s.Require().NoError(err)
	s.Equal(string(storeVersion(2)), storedLines(s.T(), path)[0]["api_version"], "a new store needs no migration")
}

// behindStore is a store at root, behind its one migration, holding row a running.
func behindStore(t *testing.T, root string) (*Store, string, *bytes.Buffer) {
	t.Helper()
	st := tempStore(t, root)
	line, err := job.MarshalRecord(job.Job{ID: "a", State: job.StateRunning, Created: 1, Updated: 1}, nil)
	require.NoError(t, err)
	var row map[string]any
	require.NoError(t, codecjson.Unmarshal(line, &row))
	row["spec"].(map[string]any)["postcondition"] = "ship it"
	line, err = codecjson.Marshal(row)
	require.NoError(t, err)
	notices := &bytes.Buffer{}
	st = st.withMigrations([]migrate.Migration{renamed(1, "postcondition", "parent")})
	st.notices = notices
	return st, plantRaw(t, st, fmt.Sprintf("{\"kind\":\"JobList\"}\n%s", line)), notices
}

// agentSectionSuite pins the migration that moves a row's flat model,
// criteria and fresh_reason under agent.
type agentSectionSuite struct {
	suite.Suite
}

func TestAgentSectionMigration(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(agentSectionSuite))
}

// migrated is the row line after the job store's own migrations ran over it.
func (s *agentSectionSuite) migrated(line string) job.Job {
	st := tempStore(s.T(), s.T().TempDir())
	st.notices = &bytes.Buffer{}
	path := plantRaw(s.T(), st, fmt.Sprintf("%s\n%s", `{"kind":"JobList"}`, line))
	f, err := st.Read(s.T().Context())
	s.Require().NoError(err)
	s.Require().Len(f.Jobs, 1)
	row := storedRow(s.T(), path, f.Jobs[0].ID)
	for _, key := range []string{"criteria", "model", "fresh_reason"} {
		s.NotContains(row, key, "the migration keeps no flat member")
	}
	return f.Jobs[0]
}

func (s *agentSectionSuite) TestCriteriaAndATierNameMoveUnderAgent() {
	row := s.migrated(`{"id":"a","state":"running","created":1,"updated":1,"criteria":"ship it","model":"principal",` +
		`"model_tier":{"name":"principal","rank":2,"skills":"short","source":"row"}}`)
	s.Equal(&job.Agent{
		Instructions: "ship it",
		Model:        job.Model{Tier: "design"},
		Worker:       job.Worker{Type: job.WorkerTypeResumed},
	}, row.Agent)
	s.Require().NotNil(row.ModelTier)
	s.Equal("design", row.ModelTier.Name, "the resolved tier stays on the row, respelled by the four-tier migration")
}

func (s *agentSectionSuite) TestAModelTheTierMappedBecomesAnID() {
	row := s.migrated(`{"id":"a","state":"running","created":1,"updated":1,"model":"opus",` +
		`"model_tier":{"name":"principal","rank":2,"skills":"short","source":"row","model":"opus"}}`)
	s.Equal(job.Model{ID: "opus"}, row.Agent.Model)
}

func (s *agentSectionSuite) TestAModelWithNoTierRecordedBecomesAnID() {
	row := s.migrated(`{"id":"a","state":"running","created":1,"updated":1,"model":"principal"}`)
	s.Equal(job.Model{ID: "principal"}, row.Agent.Model)
}

func (s *agentSectionSuite) TestFreshReasonStartsANewWorker() {
	row := s.migrated(`{"id":"a","state":"declared","created":1,"updated":1,"follows":"b","fresh_reason":"b read the old limiter"}`)
	s.Equal(&job.Agent{Worker: job.Worker{Type: job.WorkerTypeNew, Reason: "b read the old limiter"}}, row.Agent)
}

func (s *agentSectionSuite) TestAServerRowTakesNoSection() {
	row := s.migrated(`{"id":"rotate","holder":"server","state":"pass","created":1,"updated":1,"criteria":"rotate the trail"}`)
	s.Nil(row.Agent)
}

func (s *agentSectionSuite) TestARowWithNoAgentMemberTakesNoSection() {
	s.Nil(s.migrated(`{"id":"a","state":"running","created":1,"updated":1}`).Agent)
}

// workerResumedSuite pins the migration that respells a stored worker type
// "resume" as "resumed".
type workerResumedSuite struct {
	suite.Suite
}

func TestWorkerResumedMigration(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(workerResumedSuite))
}

// migrated is the row after the job store's migrations ran over a file
// already at the store version migration 1 converts to.
func (s *workerResumedSuite) migrated(line string) (job.Job, map[string]any) {
	st := tempStore(s.T(), s.T().TempDir())
	st.notices = &bytes.Buffer{}
	path := plantRaw(s.T(), st, fmt.Sprintf("%s\n%s", `{"api_version":"safetyscissors.job/v1alpha1"}`, line))
	f, err := st.Read(s.T().Context())
	s.Require().NoError(err)
	s.Require().Len(f.Jobs, 1)
	return f.Jobs[0], storedSpec(s.T(), path, f.Jobs[0].ID)
}

func (s *workerResumedSuite) TestAResumeWorkerBecomesResumed() {
	row, stored := s.migrated(`{"id":"a","state":"running","created":1,"updated":1,` +
		`"agent":{"instructions":"ship it","worker":{"type":"resume"}}}`)
	s.Equal(&job.Agent{Instructions: "ship it", Worker: job.Worker{Type: job.WorkerTypeResumed}}, row.Agent)
	s.Equal(map[string]any{"type": "resumed"}, stored["agent"].(map[string]any)["worker"], "the file holds the new spelling")
}

func (s *workerResumedSuite) TestANewWorkerKeepsItsReason() {
	row, _ := s.migrated(`{"id":"a","state":"declared","created":1,"updated":1,` +
		`"agent":{"worker":{"type":"new","reason":"b read the old limiter"}}}`)
	s.Equal(job.Worker{Type: job.WorkerTypeNew, Reason: "b read the old limiter"}, row.Agent.Worker)
}

func (s *workerResumedSuite) TestARowWithNoAgentIsUntouched() {
	row, stored := s.migrated(`{"id":"a","state":"running","created":1,"updated":1}`)
	s.Nil(row.Agent)
	s.NotContains(stored, "agent")
}

type StaleStampSuite struct {
	suite.Suite
	store *Store
}

func TestStaleStamp(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(StaleStampSuite))
}

func (s *StaleStampSuite) SetupTest() {
	s.store = tempStore(s.T(), s.T().TempDir())
}

func (s *StaleStampSuite) TestRefusesAnIntegerRow() {
	plantRaw(s.T(), s.store, `{"id":"a","schema_version":13,"state":"running","created":1,"updated":1}`)
	_, err := s.store.List(s.T().Context(), job.IncludingEnded(), job.Swept())
	s.ErrorContains(err, "record carries no api_version")
	s.ErrorContains(err, fmt.Sprintf("move %s aside, or delete it, and fork the jobs again", s.store.path))
}

func (s *StaleStampSuite) TestRefusesAMalformedVersion() {
	plantRaw(s.T(), s.store, `{"id":"a","api_version":"13","state":"running","created":1,"updated":1}`)
	_, err := s.store.List(s.T().Context(), job.IncludingEnded(), job.Swept())
	s.ErrorContains(err, fmt.Sprintf("move %s aside, or delete it", s.store.path))
}

// authoritySuite pins ADR 0045's Authority: computed by the store at a fork
// from who forked, and moved later only by the root.
type authoritySuite struct {
	suite.Suite
	repo *testkit.Repo
	loc  Location
}

func TestAuthority(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(authoritySuite))
}

func (s *authoritySuite) SetupTest() {
	s.repo = execRepository(s.T())
	s.loc = tempLocation(s.T(), s.repo.Root())
	rules, err := builtin.AdvanceRules()
	s.Require().NoError(err)
	s.loc.Authorizer = rules
}

func (s *authoritySuite) fork(st *Store, row job.Job) (job.Job, error) {
	return st.Update(s.T().Context(), row.ID, func(cur *job.Job) { *cur = row })
}

func (s *authoritySuite) TestARootForkRecordsTheRootCheckoutsCommittedRevision() {
	stored, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}})
	s.Require().NoError(err)
	s.Equal(s.repo.Head(), stored.Authority)
}

func (s *authoritySuite) TestAForkFromADirtyTreeRecordsTheRevisionAndPatchDigest() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.repo.Root(), "dirty.txt"), []byte("x\n"), 0o644))
	stored, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}})
	s.Require().NoError(err)
	revision, digest := types.ParseCheckpointToken(stored.Authority)
	s.Equal(s.repo.Head(), revision)
	s.NotEmpty(digest)
}

func (s *authoritySuite) TestNeitherADeclaredCheckpointNorASentAuthoritySetsIt() {
	head := s.repo.Head()
	s.repo.Commit("later", map[string]string{"b.txt": "b\n"})
	stored, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Checkpoint: head, Authority: "forged"})
	s.Require().NoError(err)
	s.Equal(s.repo.Head(), stored.Authority)
}

func (s *authoritySuite) TestAWorkersChildTakesItsParentsAuthority() {
	parent, err := s.fork(NewStore(s.loc), job.Job{ID: "p", Paths: job.Paths{Write: []string{"a.go"}}, State: job.StateRunning})
	s.Require().NoError(err)
	worktree := s.repo.AddWorktree("p")
	worktree.Commit("the worker's own", map[string]string{"a.go": "package a\n"})
	worker := s.loc
	worker.Root, worker.Actor = worktree.Root(), &job.Actor{Lease: "p"}

	child, err := s.fork(NewStore(worker), job.Job{ID: "p/c", Parent: "p", Paths: job.Paths{Write: []string{"a.go"}}})
	s.Require().NoError(err)
	s.Equal(parent.Authority, child.Authority, "the child's checkout HEAD is the worker's commit, never its authority")
}

func (s *authoritySuite) TestALaterWriteCarriesTheAuthorityForward() {
	first, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}})
	s.Require().NoError(err)
	s.repo.Commit("later", map[string]string{"b.txt": "b\n"})
	again, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go", "b.go"}}})
	s.Require().NoError(err)
	s.Equal(first.Authority, again.Authority)
}

func (s *authoritySuite) TestAForkOfTheNextAttemptRecordsTheRootsHeadThen() {
	_, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}, State: job.StateFail})
	s.Require().NoError(err)
	later := s.repo.Commit("later", map[string]string{"b.txt": "b\n"})
	again, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}, State: job.StateDeclared})
	s.Require().NoError(err)
	s.Equal(later, again.Authority)
}

func (s *authoritySuite) TestAForkWhereNoVersionControlAnswersRecordsNone() {
	stored, err := s.fork(tempStore(s.T(), s.T().TempDir()), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}})
	s.Require().NoError(err)
	s.Empty(stored.Authority)
}

func (s *authoritySuite) TestTheRootAdvancesARowsAuthority() {
	_, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}})
	s.Require().NoError(err)
	later := s.repo.Commit("merged", map[string]string{"b.txt": "b\n"})
	advanced, err := NewStore(s.loc).AdvanceAuthority(s.T().Context(), "a")
	s.Require().NoError(err)
	s.Equal(later, advanced.Authority)
}

func (s *authoritySuite) TestALeasedCallerCannotAdvanceItsOwnAuthority() {
	first, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}, State: job.StateRunning})
	s.Require().NoError(err)
	s.repo.Commit("the worker's own", map[string]string{"b.txt": "b\n"})
	_, err = boundStore(s.loc, "a").AdvanceAuthority(s.T().Context(), "a")
	var refused *job.RefusedError
	s.Require().ErrorAs(err, &refused)
	s.Contains(err.Error(), "only the root advances a row's authority")
	rows, err := NewStore(s.loc).List(s.T().Context(), job.IncludingEnded(), job.Swept())
	s.Require().NoError(err)
	s.Equal(first.Authority, rows[0].Authority)
}

func (s *authoritySuite) TestAStoreWithNoAuthorizerRefusesTheRootsAdvance() {
	first, err := s.fork(NewStore(s.loc), job.Job{ID: "a", Paths: job.Paths{Write: []string{"a.go"}}})
	s.Require().NoError(err)
	s.repo.Commit("merged", map[string]string{"b.txt": "b\n"})
	bare := s.loc
	bare.Authorizer = nil
	_, err = NewStore(bare).AdvanceAuthority(s.T().Context(), "a")
	var refused *job.RefusedError
	s.Require().ErrorAs(err, &refused)
	s.Contains(err.Error(), "no Authorizer grades an advance")
	rows, err := NewStore(s.loc).List(s.T().Context(), job.IncludingEnded(), job.Swept())
	s.Require().NoError(err)
	s.Equal(first.Authority, rows[0].Authority)
}

func (s *authoritySuite) TestAdvancingAnUndeclaredRowFails() {
	_, err := NewStore(s.loc).AdvanceAuthority(s.T().Context(), "nobody")
	s.ErrorContains(err, "nobody is not declared")
}

type checkArgvSuite struct{ suite.Suite }

func TestCheckArgv(t *testing.T) { suite.Run(t, new(checkArgvSuite)) }

func (s *checkArgvSuite) TestATargetCheckRunsThroughMagusRun() {
	got := checkArgv(types.LeaseCheck{Target: "test", Args: []string{"-run", "TestA B"}, NoDefaultCharms: true})

	s.Equal([]string{hint.BinaryName(), "run", "test", ".", "--no-default-charms", "--", "-run", "TestA B"}, got)
}

func (s *checkArgvSuite) TestAScriptCheckRunsRecordedOrItsTests() {
	s.Equal([]string{hint.BinaryName(), "buzz", "--record", "probe.buzz"}, checkArgv(types.LeaseCheck{Script: "probe.buzz"}))
	s.Equal([]string{hint.BinaryName(), "buzz", "-t", "probe.buzz", "--", "x"}, checkArgv(types.LeaseCheck{Script: "probe.buzz", Test: true, Args: []string{"x"}}))
}

func (s *checkArgvSuite) TestAStoreWithNoCheckoutHasNoCommand() {
	_, _, err := (&Store{}).checkCommand(job.Job{}, job.Postcondition{})

	s.ErrorContains(err, "no checkout")
}

// fenceSuite pins the job store's write fence: Location.Skew refuses a stale binary's
// write before anything is written, and a Store with no Skew writes and says so once.
type fenceSuite struct {
	suite.Suite
	loc Location
}

func TestFence(t *testing.T) { suite.Run(t, new(fenceSuite)) }

// SetupTest roots the store in a committed repository, since Grade digests the tree
// before its append reaches the fence.
func (s *fenceSuite) SetupTest() {
	root, _ := committedRepository(s.T())
	s.loc = tempLocation(s.T(), root)
}

func (s *fenceSuite) TestStaleBinaryWritesNothing() {
	stale := types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "built from another contract")
	var judged []string
	s.loc.Skew = func(root string) error {
		judged = append(judged, root)
		return stale
	}
	st := NewStore(s.loc)
	err := st.Rewrite(s.T().Context(), func(f *job.Rows) error {
		f.Jobs = append(f.Jobs, lease("fenced"))
		return nil
	})
	refused, ok := errors.AsType[*staleWriterError](err)
	s.Require().True(ok, "got %v", err)
	s.Equal(s.loc.Root, refused.Root)
	diag, ok := errors.AsType[*types.DiagnosticError](err)
	s.Require().True(ok)
	s.Equal(types.WorkspaceNeedsNewerMagus, diag.Code)
	s.Equal([]string{s.loc.Root}, judged)
	path, err := st.Path()
	s.Require().NoError(err)
	s.NoFileExists(path)
}

// storeFiles is every file beside the store's rows, by name, as bytes.
func (s *fenceSuite) storeFiles(st *Store) map[string]string {
	path, err := st.Path()
	s.Require().NoError(err)
	entries, err := os.ReadDir(filepath.Dir(path))
	s.Require().NoError(err)
	files := map[string]string{}
	for _, e := range entries {
		body, err := os.ReadFile(filepath.Join(filepath.Dir(path), e.Name()))
		s.Require().NoError(err)
		files[e.Name()] = string(body)
	}
	return files
}

// refusedStale asserts err is the fence's refusal and the store's files are before.
func (s *fenceSuite) refusedStale(st *Store, before map[string]string, err error) {
	_, ok := errors.AsType[*staleWriterError](err)
	s.True(ok, "got %v", err)
	s.Equal(before, s.storeFiles(st), "nothing was written")
}

func (s *fenceSuite) TestStaleBinaryAppendsToNoLog() {
	ctx := s.T().Context()
	var stale error
	s.loc.Skew = func(string) error { return stale }
	st := NewStore(s.loc)
	plant(s.T(), st, lease("a"))
	s.Require().NoError(st.RecordAttempt(ctx, job.Attempt{Job: "a", N: 1, Status: job.AttemptStatus{Started: 1, Ended: 2, End: job.AttemptEndExit}}))
	_, err := st.Grant(ctx, "a", "rule", 0)
	s.Require().NoError(err)
	before := s.storeFiles(st)
	stale = types.DiagnosticErrorf(types.WorkspaceNeedsNewerMagus, "built from another contract")

	s.Run("RecordAttempt", func() {
		s.refusedStale(st, before, st.RecordAttempt(ctx, job.Attempt{Job: "a", N: 2, Status: job.AttemptStatus{Started: 3, Ended: 4, End: job.AttemptEndExit}}))
	})
	s.Run("Grant", func() {
		_, err := st.Grant(ctx, "a", "other", 0)
		s.refusedStale(st, before, err)
	})
	s.Run("Revoke", func() {
		_, err := st.Revoke(ctx, "a", "rule")
		s.refusedStale(st, before, err)
	})
	s.Run("ConsumeGrant", func() {
		_, err := st.ConsumeGrant(ctx, lease("a"), "rule")
		s.refusedStale(st, before, err)
	})
	s.Run("Grade", func() {
		_, err := st.Grade(ctx, "a", nil)
		s.refusedStale(st, before, err)
	})
	s.Run("ChangeLiveAttempt", func() {
		_, err := st.ChangeLiveAttempt(ctx, "a", func(a *job.Attempt) bool {
			a.Status.Ended = 3
			return true
		})
		s.refusedStale(st, before, err)
	})
	s.Run("a swept List", func() {
		_, _ = st.List(ctx, job.IncludingEnded(), job.Swept())
		s.Equal(before, s.storeFiles(st), "nothing was written")
	})
}

func (s *fenceSuite) TestNoSkewSaysSoOnce() {
	s.loc.Skew = nil
	st := NewStore(s.loc)
	var notices strings.Builder
	st.notices = &notices
	plant(s.T(), st, lease("first"))
	plant(s.T(), st.As(job.Actor{}), lease("second"))
	path, err := st.Path()
	s.Require().NoError(err)
	s.Equal(fmt.Sprintf("job: this magus fills no contract check into its job store, so nothing judged it against the contract %s carries before it wrote %s\n", s.loc.Root, path), notices.String())
}

// StoreHookPinSuite proves the store's own end and delete writes pin a row's work first,
// which every reap verdict and `magus job rm` goes through.
type StoreHookPinSuite struct {
	suite.Suite
	work  heldWork
	store *Store
}

func TestStoreHookPinSuite(t *testing.T) {
	suite.Run(t, new(StoreHookPinSuite))
}

func (s *StoreHookPinSuite) SetupTest() {
	s.work = newHeldWork(s.T())
	s.store = NewStore(tempLocation(s.T(), s.work.repo.Root()))
}

func (s *StoreHookPinSuite) TestAVerdictEndingARowPinsTheWork() {
	plant(s.T(), s.store, s.work.row("w"))
	ended, err := s.store.Update(s.T().Context(), "w", func(r *job.Job) { r.State = job.StateFail })
	s.Require().NoError(err)
	s.Equal(job.StateFail, ended.State)
	s.work.requireKept(s.T(), "w")
}

func (s *StoreHookPinSuite) TestDeletingARowPinsTheWork() {
	row := s.work.row("w")
	row.State = job.StateNoReturn
	plant(s.T(), s.store, row)
	_, err := s.store.Delete(s.T().Context(), "w", true)
	s.Require().NoError(err)
	s.work.requireKept(s.T(), "w")
}

func (s *StoreHookPinSuite) TestARowWhoseWorkCannotBePinnedIsNotDeleted() {
	dir := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(dir, ".git"), fmt.Appendf(nil, "gitdir: %s\n", filepath.Join(dir, "missing")), 0o644))
	row := s.work.row("w")
	row.State, row.CheckoutRoot = job.StateNoReturn, dir
	plant(s.T(), s.store, row)
	_, err := s.store.Delete(s.T().Context(), "w", true)
	s.Require().ErrorContains(err, "row stays")
	rows, err := s.store.List(s.T().Context(), job.IncludingEnded())
	s.Require().NoError(err)
	s.Len(rows, 1)
}
