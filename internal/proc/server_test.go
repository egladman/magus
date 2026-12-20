package proc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egladman/magus/internal/proc/endpoint"
	"github.com/egladman/magus/internal/proc/environ"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newJobService(handler func(ctx context.Context, args []string) error) *service {
	return &service{
		handler:     handler,
		lim:         budget.NewLimiter(4),
		gateVersion: "test",
	}
}

func TestSubmitJobRunsAsync(t *testing.T) {
	ran := make(chan []string, 1)
	s := newJobService(func(_ context.Context, args []string) error {
		ran <- args
		return nil
	})

	var reply jobReply
	require.NoError(t, s.submitJob(t.Context(), jobRequest{Version: "test", Args: []string{"graph", "build"}}, &reply))
	assert.NotEmpty(t, reply.Inv, "an accepted job returns an invocation id")

	select {
	case got := <-ran:
		assert.Equal(t, []string{"graph", "build"}, got, "the handler runs with the submitted args")
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not run")
	}
}

func TestSubmitJobInvokesOnJobDone(t *testing.T) {
	type call struct {
		args []string
		err  error
	}
	done := make(chan call, 1)
	s := newJobService(func(context.Context, []string) error { return errors.New("boom") })
	s.onJobDone = func(_ context.Context, args []string, dur time.Duration, err error) {
		assert.GreaterOrEqual(t, dur, time.Duration(0))
		done <- call{args, err}
	}

	var reply jobReply
	require.NoError(t, s.submitJob(t.Context(), jobRequest{Version: "test", Args: []string{"reindex"}}, &reply))

	select {
	case got := <-done:
		assert.Equal(t, []string{"reindex"}, got.args, "onJobDone sees the job args")
		require.Error(t, got.err, "onJobDone sees the handler's error so the trail records it as error")
	case <-time.After(2 * time.Second):
		t.Fatal("onJobDone was not called for a background job")
	}
}

func TestSubmitJobCoalescesDuplicates(t *testing.T) {
	var mu sync.Mutex
	starts := 0
	release := make(chan struct{})
	s := newJobService(func(context.Context, []string) error {
		mu.Lock()
		starts++
		mu.Unlock()
		<-release // hold the first job in flight
		return nil
	})

	req := jobRequest{Version: "test", Args: []string{"graph", "build"}}
	var r1, r2 jobReply
	require.NoError(t, s.submitJob(t.Context(), req, &r1))
	// Give the first job's goroutine a moment to register as in-flight.
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, s.submitJob(t.Context(), req, &r2))

	assert.NotEmpty(t, r1.Inv, "the first identical job is accepted")
	assert.Empty(t, r2.Inv, "a duplicate in-flight job is coalesced, not re-run")

	close(release)
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, starts, "the handler ran once for two identical submissions")
}

// TestRunAdoptsClientAncestry pins the plumbing the server's re-entrancy check rests on.
// The server, not the client, takes the project locks for an adopted run, so without the
// client's ancestry on ctx it cannot tell a lock it holds for THIS client's parent (a
// deadlock it must refuse) from one it holds for an unrelated client (a wait that will
// end). The ancestry only reaches it over the wire.
func TestRunAdoptsClientAncestry(t *testing.T) {
	got := make(chan []string, 1)
	s := newJobService(func(ctx context.Context, _ []string) error {
		got <- types.InvocationAncestorsFromContext(ctx)
		return nil
	})

	var reply runReply
	want := []string{"inv-outer", "inv-nested"}
	require.NoError(t, s.run(t.Context(), runRequest{Version: "test", Args: []string{"run", "build"}, Ancestors: want}, &reply))
	assert.Equal(t, 0, reply.ExitCode)
	assert.Equal(t, want, <-got, "the handler must see the ancestry the client sent")
}

// TestRunAdoptsClientLease pins the other half of the same seam the ancestry uses. The
// server runs the work in its own process, so the lease it would read from the environment is
// whoever started the server; only the request carries the lease of the process that ASKED.
func TestRunAdoptsClientLease(t *testing.T) {
	got := make(chan string, 1)
	s := newJobService(func(ctx context.Context, _ []string) error {
		got <- job.LeaseFromContext(ctx)
		return nil
	})

	var reply runReply
	require.NoError(t, s.run(t.Context(), runRequest{Version: "test", Args: []string{"run", "build"}, Lease: "fleet/f3"}, &reply))
	assert.Equal(t, 0, reply.ExitCode)
	assert.Equal(t, "fleet/f3", <-got)
}

// The wire is not a trusted channel: any local process may dial the socket, and a lease id is
// exempt from the trail's redaction. Validating server-side is what stops a forwarded value
// carrying a credential onto an event line; the client's own check is not the server's.
func TestRunRefusesAnInvalidClientLease(t *testing.T) {
	refused := func(id string) {
		t.Helper()
		ran := false
		s := newJobService(func(context.Context, []string) error {
			ran = true
			return nil
		})

		var reply runReply
		err := s.run(t.Context(), runRequest{Version: "test", Args: []string{"run", "build"}, Lease: id}, &reply)

		var invalid *job.InvalidLeaseError
		require.ErrorAs(t, err, &invalid, "%q", id)
		assert.False(t, ran, "a refused lease runs nothing under no lease")
	}
	refused("not a lease id")
	refused("fleet/f3\nsecret=hunter2")
	refused(strings.Repeat("a", job.MaxIDLen+1))
}

// TestRunRequestLeaseCrossesTheWire pins the field on the encoded body rather than on the
// struct: a tag typo would leave every assertion above green while the server still saw
// nothing. A body with no lease decodes to "" rather than failing.
func TestRunRequestLeaseCrossesTheWire(t *testing.T) {
	raw, err := json.Marshal(runRequest{Args: []string{"run", "build"}, Cwd: "/w", Lease: "fleet/f3"})
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"lease":"fleet/f3"`)
	var got runRequest
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, "fleet/f3", got.Lease)

	var none runRequest
	require.NoError(t, json.Unmarshal([]byte(`{"args":["run","build"],"cwd":"/w"}`), &none))
	assert.Empty(t, none.Lease)
}

// TestSandboxFloorCrossesTheWire: a client running sandboxed says under which mode, and
// the adopted handler sees it, so it can decline rather than run the work under less.
// Each run also gets an env overlay of its own.
func TestSandboxFloorCrossesTheWire(t *testing.T) {
	srv, err := New(t.Context(), Options{Limiter: budget.NewLimiter(4), Handler: func(ctx context.Context, args []string) error {
		if environ.From(ctx) == nil {
			return errors.New("no env overlay on the adopted run")
		}
		if got, want := SandboxFloorFromContext(ctx), types.SandboxMode(args[len(args)-1]); got != want {
			return fmt.Errorf("floor = %v, want %v", got, want)
		}
		return nil
	}})
	require.NoError(t, err)
	defer srv.Close()
	require.NoError(t, srv.Start(t.Context()))
	t.Setenv(SocketEnv, srv.Addr())

	code, err := Forward(WithSandboxFloor(t.Context(), types.SandboxModeRequired), []string{"run", "build", "required"}, "", "")
	require.NoError(t, err)
	assert.Equal(t, 0, code)
	code, err = Forward(t.Context(), []string{"run", "build", "off"}, "", "")
	require.NoError(t, err)
	assert.Equal(t, 0, code)
}

// TestRunWithholdsReportedError pins that a failure the handler already explained does not
// come back as its sentinel's text. The client PRINTS runReply.Err, so a dispatch that
// printed a diagnostic and returned a bare "silent exit" would have that phrase reported
// to the user as the reason their run failed.
func TestRunWithholdsReportedError(t *testing.T) {
	var reply runReply
	s := newJobService(func(context.Context, []string) error { return reportedErr{} })
	require.NoError(t, s.run(t.Context(), runRequest{Version: "test", Args: []string{"run", "build"}}, &reply))
	assert.Equal(t, 1, reply.ExitCode, "the run still failed")
	assert.Empty(t, reply.Err, "an already-reported failure must not ship its placeholder text")

	// An ordinary error is the other half: its message IS the only account of the failure
	// an adopted client gets, so it must cross.
	reply = runReply{}
	s = newJobService(func(context.Context, []string) error { return errors.New("no such target") })
	require.NoError(t, s.run(t.Context(), runRequest{Version: "test", Args: []string{"run", "nope"}}, &reply))
	assert.Equal(t, runReply{ExitCode: 1, Err: "no such target"}, reply)
}

// reportedErr stands in for cmd/magus's errSilent, which proc cannot import.
type reportedErr struct{}

func (reportedErr) Error() string         { return "silent exit" }
func (reportedErr) AlreadyReported() bool { return true }

// misuseErr stands in for cmd/magus's errUsage: a command-line misuse, documented as 2.
type misuseErr struct{}

func (misuseErr) Error() string { return "no such target" }
func (misuseErr) ExitCode() int { return 2 }

// TestRunHonorsTheErrorsOwnExitCode pins the 1-vs-2 split through adoption. Every
// non-ExitError failure used to reply 1, so a misuse reported 2 with no server running
// and 1 with one.
func TestRunHonorsTheErrorsOwnExitCode(t *testing.T) {
	var reply runReply
	s := newJobService(func(context.Context, []string) error { return misuseErr{} })
	require.NoError(t, s.run(t.Context(), runRequest{Version: "test", Args: []string{"run", "bogus-target"}}, &reply))
	assert.Equal(t, runReply{ExitCode: 2, Err: "no such target"}, reply,
		"a misuse stays a misuse when the server adopts it, and it still says why")
}

// A graceful stop keeps status available through the last completion callback.
func TestUpgradeDrainsAdoptedWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	work, release := context.WithCancel(ctx)
	record, finish := context.WithCancel(ctx)
	started := make(chan struct{}, 2)
	result := make(chan error, 1)
	var calls atomic.Int32
	srv, err := New(ctx, Options{
		Limiter: budget.NewLimiter(4),
		Version: "v1.0.0",
		Handler: func(ctx context.Context, _ []string) error {
			if calls.Add(1) > 2 {
				return errors.New("unexpected dispatch")
			}
			started <- struct{}{}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-work.Done():
				return nil
			}
		},
		OnJobDone: func(_ context.Context, _ []string, _ time.Duration, err error) {
			result <- err
			<-record.Done()
		},
	})
	defer release()
	defer finish()
	require.NoError(t, err)
	defer srv.Close()
	require.NoError(t, srv.Start(ctx))
	t.Setenv(SocketEnv, srv.Addr())
	args := []string{"run", "build"}
	inv, err := SubmitJob(ctx, srv.Addr(), args, "v1.0.0")
	require.NoError(t, err)
	require.NotEmpty(t, inv)
	forwarded := make(chan error, 1)
	go func() {
		code, err := Forward(ctx, args, "v1.0.0", "")
		if err == nil && code != 0 {
			err = fmt.Errorf("exit code %d", code)
		}
		forwarded <- err
	}()
	for range 2 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("expected both handlers to start")
		}
	}

	_, err = Forward(ctx, args, "v2.0.0", "")
	require.ErrorIs(t, err, ErrVersionMismatch)
	_, err = SubmitJob(ctx, srv.Addr(), args, "v2.0.0")
	require.ErrorIs(t, err, ErrVersionMismatch, "refuse before coalescing across builds")
	_, err = roundTrip[jobReply](ctx, srv.Addr(), jobExchange, jobRequest{Args: args})
	require.ErrorIs(t, err, ErrVersionMismatch, "a missing identity cannot bypass admission")
	duplicate, err := SubmitJob(ctx, srv.Addr(), args, "v1.0.0")
	require.NoError(t, err)
	require.Empty(t, duplicate)

	require.NoError(t, Shutdown(ctx, srv.Addr()))
	_, err = Forward(ctx, args, "v1.0.0", "")
	require.ErrorIs(t, err, ErrNotAdoptable)
	_, err = SubmitJob(ctx, srv.Addr(), args, "v1.0.0")
	require.ErrorIs(t, err, ErrNotAdoptable)
	status, err := QueryStatus(ctx, srv.Addr())
	require.NoError(t, err)
	require.Len(t, status.Calls, 2)

	release()
	select {
	case err := <-forwarded:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("lost the forwarded result")
	}
	select {
	case err := <-result:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("lost the background result")
	}
	status, err = QueryStatus(ctx, srv.Addr())
	require.NoError(t, err)
	require.Len(t, status.Calls, 1)
	assert.Equal(t, inv, status.Calls[0].Inv)
	finish()
	select {
	case <-srv.Done():
	case <-ctx.Done():
		t.Fatal("server never retired")
	}
	assert.Equal(t, int32(2), calls.Load())
}

// TestShutdownClosesServer pins the fix for the silent `server stop` no-op: a shutdown RPC
// must actually tear the server down, not just acknowledge. It asserts the observable
// signals a blocking server loop and `server stop`'s verification rely on (Done() closing
// and the socket going dead), because the shutdown handler cancels only the listener's own
// context, and a caller cannot see that from the reply alone.
func TestShutdownClosesServer(t *testing.T) {
	srv, err := New(t.Context(), Options{Limiter: budget.NewLimiter(4), Handler: func(context.Context, []string) error { return nil }})
	require.NoError(t, err)
	defer srv.Close()
	require.NoError(t, srv.Start(t.Context()))

	addr := srv.Addr()
	require.True(t, SocketLive(context.Background(), addr), "server should be live before shutdown")

	// Done must not have fired yet; the server loop would still be blocked here.
	select {
	case <-srv.Done():
		t.Fatal("Done fired before shutdown was requested")
	default:
	}

	require.NoError(t, Shutdown(context.Background(), addr))

	// The blocking server loop wakes on Done(); it must close after the RPC shutdown.
	select {
	case <-srv.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done did not close after shutdown; the server process would keep running")
	}

	// And the socket must actually stop answering, which is what `server stop` polls to
	// verify the server is gone instead of trusting the shutdown reply.
	require.Eventually(t, func() bool {
		return !SocketLive(context.Background(), addr)
	}, 2*time.Second, 20*time.Millisecond, "socket kept answering after shutdown")
}

// TestSocketLiveFalseForBogusAddr guards the negative path the stop/start probes depend on:
// an address with no server (or a malformed one) reports not-live rather than erroring, so a
// stop against nothing exits cleanly non-zero and a start does not think a server exists.
func TestSocketLiveFalseForBogusAddr(t *testing.T) {
	assert.False(t, SocketLive(context.Background(), "unix:///nonexistent/magus-server.sock"))
	assert.False(t, SocketLive(context.Background(), "not-a-valid-endpoint::::"))
}

// TestForwardVersionGate drives the adoption gate end-to-end through Forward: the server is
// built with one display version, the client forwards under another, and the outcome is
// asserted from both the call (adopted -> exit 0, no error; refused -> ErrVersionMismatch,
// classified NotAdopted) and whether the handler ran. Both ends run adoptionIdentity over
// the SAME test binary, so the two "unknown" cases fingerprint identically and adopt; the
// release cases exercise the exact-match and mismatch halves.
func TestForwardVersionGate(t *testing.T) {
	cases := []struct {
		name          string
		serverVersion string
		clientVersion string
		wantAdopt     bool
	}{
		{"same release adopts", "v1.0.0", "v1.0.0", true},
		{"different release refuses", "v1.0.0", "v2.0.0", false},
		{"release server refuses dev client", "v1.0.0", devVersionSentinel, false},
		{"unversioned server refuses another build", "", "v1.0.0", false},
		{"unversioned client cannot skip the gate", "v1.0.0", "", false},
		{"same dev build adopts (identical fingerprint)", devVersionSentinel, devVersionSentinel, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var called atomic.Bool
			srv, err := New(t.Context(), Options{
				Limiter: budget.NewLimiter(4),
				Version: tc.serverVersion,
				Handler: func(context.Context, []string) error { called.Store(true); return nil },
			})
			require.NoError(t, err)
			defer srv.Close()
			require.NoError(t, srv.Start(t.Context()))
			t.Setenv(SocketEnv, srv.Addr())

			code, err := Forward(context.Background(), []string{"run", "build", "x"}, tc.clientVersion, "")
			if tc.wantAdopt {
				require.NoError(t, err)
				assert.Equal(t, 0, code)
				assert.True(t, called.Load(), "an adopted call runs the handler")
				return
			}
			require.Error(t, err, "a version mismatch surfaces as an error")
			assert.True(t, errors.Is(err, ErrVersionMismatch), "got %v", err)
			assert.True(t, NotAdopted(err), "the server explicitly declined the call")
			assert.False(t, called.Load(), "a refused call must not run the handler")
		})
	}
}

// TestForwardDevDifferentFingerprintRefused proves the core fix at the wire level: a dev
// server (identity fingerprinted from its build) refuses a forwarded run whose version is a
// DIFFERENT dev fingerprint. Two distinct dev builds can't coexist in one test process, so
// the mismatching client request is hand-crafted with a fabricated "dev-*" identity that
// cannot equal this binary's own. This is the stale-server incident in miniature.
func TestForwardDevDifferentFingerprintRefused(t *testing.T) {
	var called atomic.Bool
	srv, err := New(t.Context(), Options{
		Limiter: budget.NewLimiter(4),
		Version: devVersionSentinel, // gateVersion = this binary's real dev fingerprint
		Handler: func(context.Context, []string) error { called.Store(true); return nil },
	})
	require.NoError(t, err)
	defer srv.Close()
	require.NoError(t, srv.Start(t.Context()))

	ep, err := endpoint.Parse(srv.Addr())
	require.NoError(t, err)
	// A dev identity that provably differs from any real fingerprint of this binary.
	body := `{"args":["run","build","x"],"version":"dev-0000000000000000deadbeef","cwd":"/tmp"}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, socketURL(pathRun), strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set(tokenHeader, srv.Token())
	resp, err := socketClient(ep).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	var refusal errorReply
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&refusal))
	assert.Equal(t, http.StatusConflict, resp.StatusCode, "a not-adopted refusal is a 409")
	assert.Equal(t, ErrVersionMismatch.Error(), refusal.Message, "a mismatched dev fingerprint is refused as a version mismatch")
	assert.False(t, called.Load(), "the refused run must not execute")
}

// TestSubmitJobVersionGate confirms the job gate uses the same identity as run: a background
// job carrying a mismatched version is refused before the handler runs.
func TestSubmitJobVersionGate(t *testing.T) {
	t.Run("mismatched version refused", func(t *testing.T) {
		var reply jobReply
		s := &service{gateVersion: "v1.0.0"}
		err := s.submitJob(t.Context(), jobRequest{Version: "v2.0.0", Args: []string{"graph", "build"}}, &reply)
		assert.ErrorIs(t, err, ErrVersionMismatch)
		assert.Empty(t, reply.Inv, "a refused job returns no invocation id")
	})
}
