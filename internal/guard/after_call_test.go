package guard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// afterCallSuite runs the shell command's --after-call form in one checkout and keeps what
// it logged.
type afterCallSuite struct {
	suite.Suite
	root     string
	cacheDir string
	out      bytes.Buffer
	logged   bytes.Buffer
}

func TestAfterCall(t *testing.T) { suite.Run(t, new(afterCallSuite)) }

func (s *afterCallSuite) SetupTest() {
	testkit.Isolate(s.T())
	s.out.Reset()
	s.logged.Reset()
	s.root, s.cacheDir = s.checkout(), s.T().TempDir()
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&s.logged, nil)))
	s.T().Cleanup(func() { slog.SetDefault(prev) })
}

// checkout is a new workspace root.
func (s *afterCallSuite) checkout() string {
	root := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(root, "magus.yaml"), nil, 0o600))
	return root
}

func (s *afterCallSuite) at() context.Context {
	return WithLocation(s.T().Context(), s.cacheDir, s.root, "")
}

func (s *afterCallSuite) store() *jobs.Store {
	return jobs.NewStore(hookLocation(s.at(), Dependencies{}).jobs())
}

const askLine = "./magus buzz ask.buzz"

// emission is what running line's one magus call in the checkout's root emits.
func (s *afterCallSuite) emission(line string) jobs.Emission {
	return jobs.Emission{Dir: s.root, Argv: strings.Fields(line), Raise: &types.AttentionRaise{Summary: "which name?"}}
}

// emit leaves e waiting, made when the clock reads at, and returns its nonce.
func (s *afterCallSuite) emit(e jobs.Emission, at time.Time) string {
	_, err := jobs.EmitAttention(s.T().Context(), jobs.Location{Root: s.root, Clock: func() time.Time { return at }}, e)
	s.Require().NoError(err)
	pending := s.pending()
	s.Require().NotEmpty(pending)
	return pending[len(pending)-1].Nonce
}

func (s *afterCallSuite) pending() []jobs.Emission {
	pending, err := jobs.PendingAttention(s.T().Context(), s.root)
	s.Require().NoError(err)
	return pending
}

func (s *afterCallSuite) requests() []sessions.AttentionRequest {
	dir, err := sessions.Dir(s.root)
	s.Require().NoError(err)
	fold, err := session.ReadAll(s.T().Context(), dir)
	s.Require().NoError(err)
	return sessions.Attention(fold)
}

// finished is the envelope of a Bash call by agent of session that ran line and printed
// the marker of nonce.
func (s *afterCallSuite) finished(sessionID, agent, line, nonce string) map[string]any {
	return map[string]any{
		"hook_event_name": "PostToolUse", "session_id": sessionID, "agent_id": agent, "cwd": s.root,
		"tool_name": "Bash", "tool_input": map[string]any{"command": line},
		"tool_response": map[string]any{"stdout": "", "stderr": fmt.Sprintf("hint: magus:attention-emitted %s\n", nonce)},
	}
}

// hook hands envelope to the after-call hook, which must neither fail nor print.
func (s *afterCallSuite) hook(envelope map[string]any, flags ...string) {
	s.T().Helper()
	args := append([]string{"--after-call", "--agent-name", "claude-code", "-o", "json"}, flags...)
	s.Require().NoError(hookStdin(s.at(), strings.NewReader(hookJSON(s.T(), envelope)), &s.out, args))
	s.Empty(s.out.String(), "it prints no verdict")
}

// filed is the one request in the store, which nothing is left waiting beside.
func (s *afterCallSuite) filed() sessions.AttentionRequest {
	s.T().Helper()
	requests := s.requests()
	s.Require().Len(requests, 1, s.logged.String())
	s.Empty(s.pending())
	return requests[0]
}

// unfiled asserts that nothing was filed and one emission still waits.
func (s *afterCallSuite) unfiled() {
	s.T().Helper()
	s.Empty(s.requests())
	s.Len(s.pending(), 1)
	s.Contains(s.logged.String(), "stays unverified")
}

func (s *afterCallSuite) TestADryRunFilesNothing() {
	nonce := s.emit(s.emission(askLine), time.Now())
	envelope := hookJSON(s.T(), s.finished("s1", "", askLine, nonce))
	call := HookCall{Flags: flags.ShellFlags{AfterCall: true, AgentName: "claude-code"}, DryRun: true}

	s.Require().NoError(testHookEnv().RunHook(s.at(), call, strings.NewReader(envelope), &s.out, io.Discard))

	s.unfiled()
}

func (s *afterCallSuite) TestAfterCallNeverDenies() {
	s.hook(s.finished("s1", "", "git stash", strings.Repeat("0", 32)))

	events, err := loggedCalls(s.at(), s.cacheDir, 1)
	s.Require().NoError(err)
	s.Empty(events, "it records nothing")
}

func (s *afterCallSuite) TestAfterCallNeverDeniesUnreadableInput() {
	s.Require().NoError(hookStdin(s.at(), iotest.ErrReader(errors.New("cut off")), &s.out, []string{"--after-call"}))

	s.Empty(s.out.String())
	s.Contains(s.logged.String(), "cut off")
}

func (s *afterCallSuite) TestAfterCallFilesUnderTheCallerItsEnvelopeNames() {
	s.Require().NoError(s.store().Bind(jobs.Caller{Host: "claude-code", Session: "s1", Agent: "a1"}, "fleet/a"))
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "a1", askLine, nonce))

	got := s.filed()
	s.Equal(types.AttentionOrigin{
		User: got.Origin.User, Harness: "claude-code", Session: "s1", Agent: "a1",
		Lease: &types.AttentionLease{Job: "fleet/a", Source: "binding"},
	}, got.Origin)
}

func (s *afterCallSuite) TestAfterCallFilesARootSessionWithNoJob() {
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "", askLine, nonce))

	got := s.filed()
	s.Equal(types.AttentionOrigin{User: got.Origin.User, Harness: "claude-code", Session: "s1"}, got.Origin)
}

func (s *afterCallSuite) TestAfterCallIgnoresTheClaimedJob() {
	s.T().Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=fleet/claimed")
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "a1", askLine, nonce))

	got := s.filed()
	s.Nil(got.Origin.Lease)
	s.Empty(got.Lease)
	s.False(got.Origin.Unverified)
}

func (s *afterCallSuite) TestAfterCallKeepsTheBindingOverADifferentClaim() {
	s.T().Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=fleet/claimed")
	s.Require().NoError(s.store().Bind(jobs.Caller{Host: "claude-code", Session: "s1", Agent: "a1"}, "fleet/a"))
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "a1", askLine, nonce))

	s.Equal(&types.AttentionLease{Job: "fleet/a", Contested: true}, s.filed().Origin.Lease)
}

// A host hands a subagent its parent's session id, so the parent's job is close at hand.
func (s *afterCallSuite) TestAfterCallNeverLendsASubagentItsParentsJob() {
	s.Require().NoError(s.store().Bind(jobs.Caller{Host: "claude-code", Session: "s1"}, "fleet/parent"))
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "a1", askLine, nonce))

	s.Nil(s.filed().Origin.Lease)
}

func (s *afterCallSuite) TestAfterCallNamesNoJobThatIsGone() {
	store := s.store()
	_, err := store.Update(s.T().Context(), "fleet/a", func(row *jobtypes.Job) {
		*row = jobtypes.Job{ID: "fleet/a", State: jobtypes.StateRunning, Registered: 1}
	})
	s.Require().NoError(err)
	who := jobs.Caller{Host: "claude-code", Session: "s1", Agent: "a1"}
	s.Require().NoError(store.Bind(who, "fleet/a"))
	_, err = store.Delete(s.T().Context(), "fleet/a", true)
	s.Require().NoError(err)
	_, err = store.List(s.T().Context(), jobtypes.IncludingEnded(), jobtypes.Swept())
	s.Require().NoError(err)
	s.Require().True(store.Binding(who).Gone)
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "a1", askLine, nonce))

	s.Nil(s.filed().Origin.Lease)
}

func (s *afterCallSuite) TestAfterCallIgnoresAnUnknownNonce() {
	s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "", askLine, strings.Repeat("0", 32)))

	s.unfiled()
}

func (s *afterCallSuite) TestAfterCallLeavesAnEmissionWhoseMarkerIsMissing() {
	s.emit(s.emission(askLine), time.Now())
	envelope := s.finished("s1", "", askLine, "")
	envelope["tool_response"] = "cut short"

	s.hook(envelope)

	s.Empty(s.requests())
	s.Len(s.pending(), 1)
}

func (s *afterCallSuite) TestAfterCallFilesAnEmissionOnce() {
	nonce := s.emit(s.emission(askLine), time.Now())
	s.hook(s.finished("s1", "", askLine, nonce))

	s.hook(s.finished("s2", "", askLine, nonce))

	s.Equal("s1", s.filed().Origin.Session)
}

// Another agent can be made to print a marker, but not to have run its command.
func (s *afterCallSuite) TestAfterCallRefusesAnotherCommandsEmission() {
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "", "cat log.txt", nonce))
	s.unfiled()
	s.hook(s.finished("s1", "", "./magus buzz other.buzz", nonce))
	s.unfiled()
	s.hook(s.finished("s1", "", "echo './magus buzz ask.buzz'", nonce))
	s.unfiled()
}

func (s *afterCallSuite) TestAfterCallRefusesAnEmissionOfAnotherDirectory() {
	e := s.emission(askLine)
	e.Dir = s.T().TempDir()
	nonce := s.emit(e, time.Now())

	s.hook(s.finished("s1", "", askLine, nonce))

	s.unfiled()
}

func (s *afterCallSuite) TestAfterCallRefusesACallInAnotherCheckout() {
	other := s.checkout()
	e := s.emission(askLine)
	e.Dir = other
	nonce := s.emit(e, time.Now())

	s.hook(s.finished("s1", "", fmt.Sprintf("cd %s && %s", other, askLine), nonce))

	s.unfiled()
}

func (s *afterCallSuite) TestAfterCallFollowsTheLineToItsDirectory() {
	web := filepath.Join(s.root, "web")
	s.Require().NoError(os.Mkdir(web, 0o755))
	e := s.emission("../magus buzz ask.buzz")
	e.Dir = web
	nonce := s.emit(e, time.Now())

	s.hook(s.finished("s1", "", "cd web && ../magus buzz ask.buzz", nonce))

	s.Equal("s1", s.filed().Origin.Session)
}

// buzz -C moves the process before it emits, and --root moves nothing.
func (s *afterCallSuite) TestAfterCallTellsAMovedProcessFromAPickedRoot() {
	web := filepath.Join(s.root, "web")
	s.Require().NoError(os.Mkdir(web, 0o755))
	moved := s.emission("./magus buzz -C web ask.buzz")
	moved.Dir = web
	s.hook(s.finished("s1", "", "./magus buzz -C web ask.buzz", s.emit(moved, time.Now())))
	s.Len(s.requests(), 1, s.logged.String())

	picked := s.emission("./magus --root web run ask")
	picked.Raise = &types.AttentionRaise{Summary: "which flag?"}
	s.hook(s.finished("s1", "", "./magus --root web run ask", s.emit(picked, time.Now())))
	s.Len(s.requests(), 2, s.logged.String())
}

func (s *afterCallSuite) TestAfterCallRefusesAnEmissionMadeAfterTheHookStarted() {
	nonce := s.emit(s.emission(askLine), time.Now().Add(time.Hour))

	s.hook(s.finished("s1", "", askLine, nonce))

	s.unfiled()
}

func (s *afterCallSuite) TestAfterCallRefusesAnEmissionMadeBeforeTheCallBegan() {
	nonce := s.emit(s.emission(askLine), time.Now().Add(-time.Minute))

	s.hook(s.finished("s1", "", askLine, nonce), "--duration", "200ms")

	s.unfiled()
}

// A hook starts a while after its call ended, so the bound allows for that.
func (s *afterCallSuite) TestAfterCallFilesACallShorterThanTheHooksDelay() {
	nonce := s.emit(s.emission(askLine), time.Now().Add(-time.Second))

	s.hook(s.finished("s1", "", askLine, nonce), "--duration", "200ms")

	s.Equal("s1", s.filed().Origin.Session)
}

func (s *afterCallSuite) TestAfterCallFilesNothingForACallerTheHostDidNotName() {
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("", "", askLine, nonce))

	s.unfiled()
}

func (s *afterCallSuite) TestAfterCallFilesNothingWhenTheFlagsNameAnotherCaller() {
	nonce := s.emit(s.emission(askLine), time.Now())

	s.hook(s.finished("s1", "", askLine, nonce), "--session", "s2")

	s.unfiled()
}

func (s *afterCallSuite) TestAfterCallAppliesAWithdrawalForItsRaiserAlone() {
	s.hook(s.finished("s1", "a1", askLine, s.emit(s.emission(askLine), time.Now())))
	id := s.filed().ID
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "answer.md"), []byte("yes"), 0o600))
	const line = "./magus buzz drop.buzz"
	e := s.emission(line)
	e.Raise, e.Withdraw, e.Why = nil, id, &types.AttentionReason{Evidence: []string{"answer.md"}}
	nonce := s.emit(e, time.Now())

	s.hook(s.finished("s1", "a2", line, nonce))
	s.False(s.requests()[0].Closed())
	s.Len(s.pending(), 1)

	s.hook(s.finished("s1", "a1", line, nonce))
	s.True(s.filed().Closed(), s.logged.String())
}
