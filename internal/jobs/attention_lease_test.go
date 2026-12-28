package jobs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// attentionRoot isolates one test's queue: the store is keyed by repository identity under
// the user state dir, so without it a test would file requests into whatever repo the test
// binary happens to be running in. The location is where the checkout's binding is read.
func attentionRoot(t *testing.T) (root string, loc Location) {
	t.Helper()
	testkit.Isolate(t)
	t.Setenv(recorder.EnvBaggage, "")
	return t.TempDir(), Location{StateBase: t.TempDir(), CacheDir: t.TempDir()}
}

func blockedEvent(message string) types.Event {
	return types.Event{
		APIVersion: types.EventAPIVersion,
		Outcome:    types.OutcomeWaiting,
		Severity:   types.SeverityWarning,
		Source:     types.EventSource{Kind: "agent", Sub: "claude", ID: "sess-1"},
		Where:      &types.EventLocation{Workspace: types.Path{Value: "/repo", IsDir: true}},
		Message:    message,
	}
}

func fileRequest(t *testing.T, root string, loc Location, ev types.Event) (id string, held bool, err error) {
	t.Helper()
	place := func(root string) (Location, error) {
		loc.Root = root
		return loc, nil
	}
	return FileAttention(t.Context(), root, ev, job.Origin{EntryPoint: job.EntryPointCLI}, "test", place)
}

func fileBlockHeld(t *testing.T, root string, loc Location, ev types.Event) (bool, error) {
	t.Helper()
	_, held, err := fileRequest(t, root, loc, ev)
	return held, err
}

// unkeyedEvent is blockedEvent as a caller's own text arrives: with no source id.
func unkeyedEvent(message string) types.Event {
	ev := blockedEvent(message)
	ev.Source.ID = ""
	return ev
}

// keyedRequestID is the id ev gets when key stands in for its source id.
func keyedRequestID(key string, ev types.Event) string {
	return sessions.RequestID(key, sessions.AttentionOpen{
		Source:  sessions.SourceLabel(ev.Source.Kind, ev.Source.Sub),
		Where:   sessions.AttentionWhere(ev.Where),
		Message: ev.Message,
	})
}

func fileBlock(t *testing.T, root string, loc Location, ev types.Event) error {
	t.Helper()
	_, err := fileBlockHeld(t, root, loc, ev)
	return err
}

func openRequests(t *testing.T, root string) []sessions.AttentionRequest {
	t.Helper()
	dir, err := sessions.Dir(root)
	require.NoError(t, err)
	fold, err := session.ReadAll(t.Context(), dir)
	require.NoError(t, err)
	return sessions.AttentionQueue(fold)
}

// wantRequest is the request a hook files for blockedEvent under the given lease: every field
// the event or the lease decides, with the ones the store mints (id, invocation, clock) taken
// from got.
func wantRequest(got sessions.AttentionRequest, lease string, from job.LeaseSource) sessions.AttentionRequest {
	ev := blockedEvent("needs a decision")
	return sessions.AttentionRequest{
		ID:         got.ID,
		Invocation: got.Invocation,
		OpenedMs:   got.OpenedMs,
		Outcome:    string(ev.Outcome),
		Severity:   string(ev.Severity),
		Source:     "agent/claude",
		Where:      sessions.AttentionWhere(ev.Where),
		Lease:      lease,
		LeaseFrom:  from,
		Message:    ev.Message,
		Origin:     got.Origin,
	}
}

func openRequestIDs(t *testing.T, root string) []string {
	t.Helper()
	var ids []string
	for _, req := range openRequests(t, root) {
		ids = append(ids, req.ID)
	}
	return ids
}

// captureWarnings installs a slog handler for the duration of fn and returns what it
// logged. The producers here report a request they could NOT open through slog rather
// than an error (a non-zero exit from an agent hook interrupts the very session the
// notification exists to help), so the default logger is the only place to observe it.
func captureWarnings(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	fn()
	return buf.String()
}

// Files are the subject, not a second identity. A re-fire that names a different
// path re-uses the id, and the row keeps the paths from the open that created it.
func TestFileAttentionKeepsTheIDWhenTheFilesChange(t *testing.T) {
	root, loc := attentionRoot(t)
	first := blockedEvent("needs a decision")
	first.Where.Files = []types.FileRef{{Value: "cmd/magus/notify.go"}}
	require.NoError(t, fileBlock(t, root, loc, first))
	ids := openRequestIDs(t, root)
	require.Len(t, ids, 1)

	again := blockedEvent("needs a decision")
	again.Where.Files = []types.FileRef{{Value: "some/other.go"}}
	held, err := fileBlockHeld(t, root, loc, again)
	require.NoError(t, err)
	assert.True(t, held)
	assert.Equal(t, ids, openRequestIDs(t, root))

	rows := openRequests(t, root)
	require.Len(t, rows, 1)
	assert.Equal(t, []types.FileRef{{Value: "cmd/magus/notify.go"}}, rows[0].Files, "a re-fire must not replace the subject of the open row")
}

// The lease is attribution, so changing it must not move the row a person is about to dispose of.
// Re-raising the same block under a new lease re-uses the id, and the queue still holds one row.
func TestFileAttentionKeepsTheIDWhenTheLeaseChanges(t *testing.T) {
	root, loc := attentionRoot(t)
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=fleet/f3")
	require.NoError(t, fileBlock(t, root, loc, blockedEvent("needs a decision")))
	first := openRequestIDs(t, root)
	require.Len(t, first, 1)

	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=fleet/f9")
	require.NoError(t, fileBlock(t, root, loc, blockedEvent("needs a decision")))

	assert.Equal(t, first, openRequestIDs(t, root), "a re-partitioned fleet must not re-key an open request")
}

// The store carries the lease and the source that answered it, not just the rendering: the
// console reads these records too. The checkout's binding outranks the BAGGAGE claim, as it
// does for every lease magus resolves.
func TestFileAttentionStoresTheClaimAlone(t *testing.T) {
	root, loc := attentionRoot(t)
	t.Setenv(recorder.EnvBaggage, fmt.Sprintf("%s=%s", recorder.BaggageLease, "fleet/f3"))
	require.NoError(t, fileBlock(t, root, loc, blockedEvent("needs a decision")))

	open := openRequests(t, root)
	require.Len(t, open, 1)
	assert.Equal(t, wantRequest(open[0], "fleet/f3", job.LeaseSourceEnvironment), open[0])
	assert.Equal(t, types.AttentionOrigin{Lease: &types.AttentionLease{Job: "fleet/f3", Source: "environment"}, Unverified: true}, open[0].Origin)
}

func TestFileAttentionStoresTheBindingAlone(t *testing.T) {
	root, loc := attentionRoot(t)
	require.NoError(t, NewStore(loc).Bind(Caller{}, "fleet/bound"))
	require.NoError(t, fileBlock(t, root, loc, blockedEvent("needs a decision")))

	open := openRequests(t, root)
	require.Len(t, open, 1)
	assert.Equal(t, wantRequest(open[0], "fleet/bound", job.LeaseSourceCheckout), open[0])
	assert.Equal(t, &types.AttentionLease{Job: "fleet/bound", Source: "checkout"}, open[0].Origin.Lease)
}

func TestFileAttentionStoresTheBindingOverADifferentClaim(t *testing.T) {
	root, loc := attentionRoot(t)
	require.NoError(t, NewStore(loc).Bind(Caller{}, "fleet/bound"))
	t.Setenv(recorder.EnvBaggage, fmt.Sprintf("%s=%s", recorder.BaggageLease, "fleet/f3"))
	require.NoError(t, fileBlock(t, root, loc, blockedEvent("needs a decision")))

	open := openRequests(t, root)
	require.Len(t, open, 1)
	assert.Equal(t, wantRequest(open[0], "fleet/bound", job.LeaseSourceContested), open[0])
	assert.Equal(t, &types.AttentionLease{Job: "fleet/bound", Contested: true}, open[0].Origin.Lease)
}

// An id that fails the rule attributes nothing rather than smuggling free text into a field the
// trail carries unredacted. internal/trail asserts the note that explains the drop.
func TestFileAttentionDropsAnInvalidLease(t *testing.T) {
	root, loc := attentionRoot(t)
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=not a lease id")
	require.NoError(t, fileBlock(t, root, loc, blockedEvent("needs a decision")))

	open := openRequests(t, root)
	require.Len(t, open, 1)
	assert.Empty(t, open[0].Lease)
}

func TestFileAttentionOnlyForBlockedOutcomes(t *testing.T) {
	root, loc := attentionRoot(t)

	for _, outcome := range []types.EventOutcome{types.OutcomeFailed, types.OutcomeFinished, types.OutcomeDiagnostic, types.OutcomeUpdate, types.OutcomeOther} {
		ev := blockedEvent("something happened")
		ev.Outcome = outcome
		require.NoError(t, fileBlock(t, root, loc, ev))
	}
	assert.Empty(t, openRequestIDs(t, root), "only a stopped agent queues for a person; news does not")

	permission := blockedEvent("needs approval to push")
	permission.Outcome = types.OutcomePermission
	require.NoError(t, fileBlock(t, root, loc, permission))
	require.NoError(t, fileBlock(t, root, loc, blockedEvent("needs a decision")))
	assert.Len(t, openRequestIDs(t, root), 2)
}

func TestFileAttentionDedupesARefiredBlock(t *testing.T) {
	root, loc := attentionRoot(t)

	for range 3 {
		require.NoError(t, fileBlock(t, root, loc, blockedEvent("needs a decision")))
	}
	assert.Len(t, openRequestIDs(t, root), 1, "a hook that fires on every prompt must not queue one request per prompt")

	// Only the session and the three digested payload fields distinguish requests, so
	// the same block from a second agent session is a second block: a different agent
	// is waiting.
	other := blockedEvent("needs a decision")
	other.Source.ID = "sess-2"
	require.NoError(t, fileBlock(t, root, loc, other))
	assert.Len(t, openRequestIDs(t, root), 2)
}

// The caller reads its answer by this id. A re-fire hands back the id of the row the
// queue already holds.
func TestFileAttentionReturnsTheRequestID(t *testing.T) {
	root, loc := attentionRoot(t)

	id, held, err := fileRequest(t, root, loc, blockedEvent("needs a decision"))
	require.NoError(t, err)
	assert.False(t, held)
	assert.Equal(t, []string{id}, openRequestIDs(t, root))

	again, held, err := fileRequest(t, root, loc, blockedEvent("needs a decision"))
	require.NoError(t, err)
	assert.True(t, held)
	assert.Equal(t, id, again)

	news := blockedEvent("something happened")
	news.Outcome = types.OutcomeFailed
	none, held, err := fileRequest(t, root, loc, news)
	require.NoError(t, err)
	assert.False(t, held)
	assert.Empty(t, none, "news opens no request, so there is no id to hand back")
}

// A caller's own text carries no source id. The job it acts under stands in, so one job
// asking one question twice holds one row, and two jobs asking it hold two.
func TestFileAttentionKeysAnUnkeyedEventOnTheJob(t *testing.T) {
	root, loc := attentionRoot(t)
	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=fleet/f3")
	ev := unkeyedEvent("which name?")

	var id string
	logged := captureWarnings(t, func() {
		var err error
		id, _, err = fileRequest(t, root, loc, ev)
		require.NoError(t, err)
	})
	assert.Equal(t, keyedRequestID("fleet/f3", ev), id)
	assert.NotContains(t, logged, "keyed on the checkout", "a job answered, so nothing fell back")

	again, held, err := fileRequest(t, root, loc, ev)
	require.NoError(t, err)
	assert.True(t, held)
	assert.Equal(t, id, again)

	t.Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=fleet/f9")
	other, held, err := fileRequest(t, root, loc, ev)
	require.NoError(t, err)
	assert.False(t, held)
	assert.Equal(t, keyedRequestID("fleet/f9", ev), other)

	leases := map[string]string{}
	for _, req := range openRequests(t, root) {
		leases[req.ID] = req.Lease
	}
	assert.Equal(t, map[string]string{id: "fleet/f3", other: "fleet/f9"}, leases, "each row names the job that asked")
}

// With no job either, the checkout is the key and the caller is told. It is the widest
// key: every unbound caller there sending the same text shares it.
func TestFileAttentionKeysAnUnkeyedEventOnTheCheckoutAndSaysSo(t *testing.T) {
	root, loc := attentionRoot(t)
	ev := unkeyedEvent("which name?")

	var id string
	logged := captureWarnings(t, func() {
		var err error
		id, _, err = fileRequest(t, root, loc, ev)
		require.NoError(t, err)
	})

	assert.Equal(t, keyedRequestID(root, ev), id)
	assert.Equal(t, []string{id}, openRequestIDs(t, root))
	assert.Contains(t, logged, "keyed on the checkout "+root)
	assert.Contains(t, logged, recorder.BaggageLease, "and how to key it narrower")
}

// Only the text tells one unkeyed block from the next. An empty one is no request:
// every such call would merge into one row that asks nothing.
func TestFileAttentionRefusesAnUnkeyedEventWithNoText(t *testing.T) {
	root, loc := attentionRoot(t)

	logged := captureWarnings(t, func() {
		id, held, err := fileRequest(t, root, loc, unkeyedEvent(" \n"))
		require.NoError(t, err, "an empty body must not fail the notification")
		assert.Empty(t, id)
		assert.False(t, held, "no row holds it, so the notification must still fire")
	})

	assert.Empty(t, openRequestIDs(t, root))
	assert.Contains(t, logged, "no attention request was opened")
	assert.Contains(t, logged, "stdin", "the note names where the question goes")
}

func TestFileAttentionSaysThereIsNoRepository(t *testing.T) {
	_, loc := attentionRoot(t)
	// An empty root: notify still notifies, and the request has nowhere durable to live
	// rather than landing in a store keyed on "".
	logged := captureWarnings(t, func() {
		id, held, err := fileRequest(t, "", loc, blockedEvent("needs a decision"))
		require.NoError(t, err)
		assert.Empty(t, id)
		assert.False(t, held)
	})
	assert.Contains(t, logged, "no attention request was opened")
	assert.Contains(t, logged, "--root", "the note names the fix")
}

// raiseStart is a caller a hook named, holding lease by its binding, or no job when lease
// is empty.
func raiseStart(lease string) session.InvocationStart {
	start := session.InvocationStart{Origin: job.Origin{EntryPoint: job.EntryPointHook, Harness: "claude-code", Session: "s1"}, Version: "test"}
	if lease != "" {
		start.Lease, start.LeaseFrom = lease, job.LeaseSourceBinding
	}
	return start
}

func TestRaiseAttentionFilesWhatTheRaiserSaid(t *testing.T) {
	root, _ := attentionRoot(t)
	loc := tempLocation(t, root)
	raise := types.AttentionRaise{
		Summary:  " Restore the dropped call here, or in its own change? ",
		Detail:   "two harnesses get no advisories without it",
		Options:  []types.AttentionOption{{Label: "own change", Means: "a separate pull request", Recommended: true}, {Label: "here"}},
		Evidence: []string{"out7d9854884403", "internal/guard/guard.go"},
	}

	got, err := raiseAttention(t.Context(), loc, raise, raiseStart(""))
	require.NoError(t, err)

	summary := "Restore the dropped call here, or in its own change?"
	assert.Equal(t, sessions.AttentionRequest{
		ID:         sessions.RequestID(root, sessions.AttentionOpen{Source: raiseSource, Where: root, Message: summary}),
		Invocation: got.Invocation,
		OpenedMs:   got.OpenedMs,
		Outcome:    string(types.OutcomeWaiting),
		Severity:   string(types.SeverityWarning),
		Source:     raiseSource,
		Where:      root,
		Message:    summary,
		Detail:     raise.Detail,
		Options:    raise.Options,
		Evidence:   raise.Evidence,
		Origin:     got.Origin,
	}, got)
	assert.Equal(t, []string{got.ID}, openRequestIDs(t, root))
}

func TestRaiseAttentionStampsTheJobItConcerns(t *testing.T) {
	root, _ := attentionRoot(t)
	loc := tempLocation(t, root)
	store := NewStore(loc)
	seed(t, store, job.Job{ID: "fleet", State: job.StateRunning})
	seed(t, store, job.Job{ID: "fleet/a", Parent: "fleet", State: job.StateRunning})
	seed(t, store, job.Job{ID: "fleet/b", State: job.StateDeclared, DependsOn: []string{"fleet/a"}})

	got, err := raiseAttention(t.Context(), loc, types.AttentionRaise{Summary: "which name?"}, raiseStart("fleet/a"))
	require.NoError(t, err)

	require.NotNil(t, got.Job)
	assert.Equal(t, types.AttentionJob{ID: "fleet/a", Parent: "fleet", Dependents: []string{"fleet/b"}, Checkpoint: got.Job.Checkpoint}, *got.Job)
	assert.Equal(t, sessions.RequestID(root, sessions.AttentionOpen{Source: raiseSource, Where: root, Message: "which name?"}), got.ID, "the raiser is handed this id before its job is known")
}

// A person may answer from another worktree, once the raiser's own is gone.
func TestRaiseAttentionKeysOnTheCheckoutItWasRaisedIn(t *testing.T) {
	root, _ := attentionRoot(t)
	start := raiseStart("")
	start.Workspace = "/gone/worktree"

	got, err := raiseAttention(t.Context(), tempLocation(t, root), types.AttentionRaise{Summary: "which name?"}, start)
	require.NoError(t, err)

	assert.Equal(t, sessions.RequestID("/gone/worktree", sessions.AttentionOpen{Source: raiseSource, Where: "/gone/worktree", Message: "which name?"}), got.ID)
}

func TestRaiseAttentionRefusesWhatAPersonCouldNotAnswer(t *testing.T) {
	root, _ := attentionRoot(t)
	loc := tempLocation(t, root)
	two := []types.AttentionOption{{Label: "here", Recommended: true}, {Label: "there", Recommended: true}}

	for _, raise := range []types.AttentionRaise{
		{Summary: "  "},
		{Summary: "which?", Options: []types.AttentionOption{{Means: "no label"}}},
		{Summary: "which?", Options: []types.AttentionOption{{Label: "here"}, {Label: "Here"}}},
		{Summary: "which?", Options: two},
	} {
		_, err := raiseAttention(t.Context(), loc, raise, raiseStart(""))
		require.ErrorIs(t, err, errBadRaise, "%+v", raise)
	}
	assert.Empty(t, openRequestIDs(t, root))
}

// A withdrawal is filed only once what it cites resolves. That is a ref a run recorded,
// a path in the checkout, or a row of the job store.
func TestWithdrawAttentionResolvesWhatItCites(t *testing.T) {
	root, _ := attentionRoot(t)
	loc := tempLocation(t, root)
	seed(t, NewStore(loc), job.Job{ID: "fleet/a", State: job.StateRunning})
	require.NoError(t, os.WriteFile(filepath.Join(root, "answer.md"), []byte("yes"), 0o600))
	run := func(_ context.Context, ref string) (job.CapturedRun, error) {
		return job.CapturedRun{Found: ref == "out7d9854884403"}, nil
	}
	raised, err := raiseAttention(t.Context(), loc, types.AttentionRaise{Summary: "which name?"}, raiseStart("fleet/a"))
	require.NoError(t, err)

	for _, why := range []types.AttentionReason{
		{Evidence: []string{"out000000000000"}},
		{Evidence: []string{"missing.md"}},
		{Evidence: []string{"../outside.md"}},
		{Job: "fleet/none"},
		{Job: "fleet/a"},
	} {
		_, err := withdrawAttention(t.Context(), loc, raised.ID, why, raiseStart("fleet/a"), run)
		require.ErrorIs(t, err, errUnresolved, "%+v", why)
	}
	assert.Equal(t, []string{raised.ID}, openRequestIDs(t, root), "a refused withdrawal leaves the request open")

	got, err := withdrawAttention(t.Context(), loc, raised.ID, types.AttentionReason{Evidence: []string{"out7d9854884403", "answer.md"}}, raiseStart("fleet/a"), run)
	require.NoError(t, err)
	assert.True(t, got.Closed())
	assert.False(t, got.Disposed, "a withdrawal is never an answer")
	assert.Empty(t, openRequestIDs(t, root))
}

// The SOURCE column and the request id read the same label, so a producer that renders
// one way in the listing cannot key another way in the digest.
func TestFileAttentionLabelsTheProducer(t *testing.T) {
	root, loc := attentionRoot(t)
	ev := blockedEvent("needs a decision")
	require.NoError(t, fileBlock(t, root, loc, ev))

	queue := openRequests(t, root)
	require.Len(t, queue, 1)

	got := queue[0]
	assert.Equal(t, sessions.AttentionRequest{
		ID: sessions.RequestID(ev.Source.ID, sessions.AttentionOpen{
			Source:  sessions.SourceLabel(ev.Source.Kind, ev.Source.Sub),
			Where:   sessions.AttentionWhere(ev.Where),
			Message: ev.Message,
		}),
		Invocation: got.Invocation, // minted by the hook invocation and its clock
		OpenedMs:   got.OpenedMs,
		Outcome:    string(ev.Outcome),
		Severity:   string(ev.Severity),
		Source:     "agent/claude",
		Where:      sessions.AttentionWhere(ev.Where),
		Lease:      got.Lease, // answered by the checkout and the environment
		LeaseFrom:  got.LeaseFrom,
		Message:    ev.Message,
		Origin:     got.Origin,
	}, got)
}
