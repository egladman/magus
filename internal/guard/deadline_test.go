package guard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// lapsedWork holds a wait for each piece of work a deadline stopped waiting for that no
// test has waited for since. TestMain hands leftRunning its hold.
var lapsedWork unwaitedWork

// lapsedWorkBound is how long a test waits for the work it left running before it fails.
const lapsedWorkBound = time.Minute

type unwaitedWork struct {
	mu      sync.Mutex
	waits   []func()
	waiters map[testing.TB]bool
}

func (u *unwaitedWork) hold(wait func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.waits = append(u.waits, wait)
}

func (u *unwaitedWork) take() []func() {
	u.mu.Lock()
	defer u.mu.Unlock()
	waits := u.waits
	u.waits = nil
	return waits
}

// enlist reports whether t had not enlisted yet.
func (u *unwaitedWork) enlist(t testing.TB) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.waiters[t] {
		return false
	}
	if u.waiters == nil {
		u.waiters = map[testing.TB]bool{}
	}
	u.waiters[t] = true
	return true
}

func (u *unwaitedWork) dismiss(t testing.TB) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.waiters, t)
}

// waitForLapsedWork makes t wait, once it returns, for every phase a deadline left
// running. Call it after t sets the dirs that work reads and before it registers the
// cleanup that releases a stalled phase: cleanups run last first, so the wait comes after
// the release and before the dirs are put back. Later calls for the same t add nothing.
func waitForLapsedWork(t testing.TB) {
	t.Helper()
	if !lapsedWork.enlist(t) {
		return
	}
	t.Cleanup(func() {
		defer lapsedWork.dismiss(t)
		drainLapsedWork(t)
	})
}

// drainLapsedWork waits for the work held so far and for what that work leaves running in
// turn, as a lapsed judgment's own phases lapse after it. It fails t past lapsedWorkBound.
func drainLapsedWork(t testing.TB) {
	t.Helper()
	bound := time.After(lapsedWorkBound)
	for waits := lapsedWork.take(); len(waits) > 0; waits = lapsedWork.take() {
		for _, wait := range waits {
			done := make(chan struct{})
			go func() {
				defer close(done)
				wait()
			}()
			select {
			case <-done:
			case <-bound:
				t.Errorf("work a deadline left running did not finish within %s", lapsedWorkBound)
				return
			}
		}
	}
}

func TestWithHookDeadlineKeepsAnEarlierOne(t *testing.T) {
	early, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	want, _ := early.Deadline()
	ctx, cancelHook := WithHookDeadline(early)
	defer cancelHook()
	got, ok := ctx.Deadline()
	require.True(t, ok)
	assert.Equal(t, want, got)

	ctx, cancelHook = WithHookDeadline(t.Context())
	defer cancelHook()
	got, ok = ctx.Deadline()
	require.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(dryRunBudget), got, time.Second, "no budget set leaves the dry run's")

	ctx, cancelHook = WithHookDeadline(withHookBudget(t.Context(), 3*time.Second))
	defer cancelHook()
	got, ok = ctx.Deadline()
	require.True(t, ok)
	assert.WithinDuration(t, time.Now().Add(3*time.Second), got, time.Second)
}

// HookBudgetSuite pins the bound a host's declared hook timeout gives a judgment.
type HookBudgetSuite struct{ suite.Suite }

func TestHookBudgetSuite(t *testing.T) { suite.Run(t, new(HookBudgetSuite)) }

func (s *HookBudgetSuite) TestADeclaredTimeoutLeavesTheWatchdogAndTheReserve() {
	s.Equal(60*time.Second-watchdogMargin-judgeReserve, hookBudget(types.Limits{HookTimeoutMs: 60_000}, true))
}

func (s *HookBudgetSuite) TestAnUnknownHostGetsTheDryRunsBudget() {
	s.Equal(dryRunBudget, hookBudget(types.Limits{HookTimeoutMs: 60_000}, false))
}

func (s *HookBudgetSuite) TestNoDeclaredTimeoutGetsTheDryRunsBudget() {
	s.Equal(dryRunBudget, hookBudget(types.Limits{}, true))
}

func (s *HookBudgetSuite) TestATimeoutShorterThanTheMarginsIsNoBudget() {
	s.Equal(time.Duration(0), hookBudget(types.Limits{HookTimeoutMs: 1000}, true))
}

// PhaseBudgetSuite pins what a phase may spend of the one deadline, against a frozen clock.
type PhaseBudgetSuite struct{ suite.Suite }

func TestPhaseBudgetSuite(t *testing.T) { suite.Run(t, new(PhaseBudgetSuite)) }

// budgetWithin is phaseBudget with left on the clock, read in a bubble whose clock moves
// only when every goroutine waits.
func (s *PhaseBudgetSuite) budgetWithin(left time.Duration) time.Duration {
	var got time.Duration
	synctest.Test(s.T(), func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), left)
		defer cancel()
		got = phaseBudget(ctx)
	})
	return got
}

func (s *PhaseBudgetSuite) TestAnUnboundedJudgmentGetsTheHookBudget() {
	s.Equal(dryRunBudget, phaseBudget(s.T().Context()))
	s.Equal(5*time.Second, phaseBudget(withHookBudget(s.T().Context(), 5*time.Second)))
}

func (s *PhaseBudgetSuite) TestAPhaseGetsAllButTheReserve() {
	s.Equal(time.Minute-judgeReserve, s.budgetWithin(time.Minute))
}

func (s *PhaseBudgetSuite) TestNoTimePastTheReserveIsNoBudget() {
	s.Equal(time.Duration(0), s.budgetWithin(judgeReserve/2))
}

// InheritedHookDeadlineSuite pins the deadline a delegate inherits.
type InheritedHookDeadlineSuite struct {
	suite.Suite
}

func TestInheritedHookDeadlineSuite(t *testing.T) {
	suite.Run(t, new(InheritedHookDeadlineSuite))
}

func (s *InheritedHookDeadlineSuite) TestAnEmptyValueChangesNothing() {
	ctx, cancel, err := WithInheritedHookDeadline(s.T().Context(), "")
	defer cancel()
	s.Require().NoError(err)
	_, bounded := ctx.Deadline()
	s.False(bounded)
}

func (s *InheritedHookDeadlineSuite) TestAMalformedValueIsAnError() {
	_, cancel, err := WithInheritedHookDeadline(s.T().Context(), "soon")
	defer cancel()
	s.ErrorContains(err, HookDeadlineEnv)
}

func (s *InheritedHookDeadlineSuite) TestANonPositiveValueIsAnError() {
	_, cancel, err := WithInheritedHookDeadline(s.T().Context(), "0")
	defer cancel()
	s.ErrorContains(err, "unix milliseconds")
}

func (s *InheritedHookDeadlineSuite) TestAPastDeadlineIsAnError() {
	past := strconv.FormatInt(time.Now().Add(-time.Second).UnixMilli(), 10)
	_, cancel, err := WithInheritedHookDeadline(s.T().Context(), past)
	defer cancel()
	s.ErrorContains(err, "had no budget left")
}

func (s *InheritedHookDeadlineSuite) TestAFutureDeadlineBoundsTheContext() {
	want := time.Now().Add(time.Hour)
	ctx, cancel, err := WithInheritedHookDeadline(s.T().Context(), strconv.FormatInt(want.UnixMilli(), 10))
	defer cancel()
	s.Require().NoError(err)
	got, _ := ctx.Deadline()
	s.Equal(want.UnixMilli(), got.UnixMilli())
}

func (s *InheritedHookDeadlineSuite) TestAnInheritedDeadlineEarlierThanTheBudgetStands() {
	parent := strconv.FormatInt(time.Now().Add(time.Second).UnixMilli(), 10)
	inherited, cancelInherited, err := WithInheritedHookDeadline(s.T().Context(), parent)
	defer cancelInherited()
	s.Require().NoError(err)
	ctx, cancel := WithHookDeadline(inherited)
	defer cancel()
	got, _ := ctx.Deadline()
	s.Less(time.Until(got), 1100*time.Millisecond)
}

func (s *InheritedHookDeadlineSuite) TestTheJudgmentLapsesWithTheInheritedDeadline() {
	waitForLapsedWork(s.T())
	parent := strconv.FormatInt(time.Now().Add(100*time.Millisecond).UnixMilli(), 10)
	ctx, cancel, err := WithInheritedHookDeadline(s.T().Context(), parent)
	defer cancel()
	s.Require().NoError(err)
	release := make(chan struct{})
	defer close(release)
	req := Request{Input: "cat >> $TARGET <<'EOF'\nline\nEOF", Host: "claude-code", Session: "inherited"}
	start := time.Now()
	v := JudgeWithin(ctx, Dependencies{}, req, func(context.Context) verdict.Judgment {
		<-release
		return verdict.Judgment{Decision: verdict.Defer}
	})
	s.Equal(string(advisoryUnfinished), v.Rule)
	s.Less(time.Since(start), 2*time.Second)
}

// DelegateHookDeadlineSuite runs a shell script as a hook call's delegate.
type DelegateHookDeadlineSuite struct {
	suite.Suite
	out strings.Builder
}

func TestDelegateHookDeadlineSuite(t *testing.T) {
	suite.Run(t, new(DelegateHookDeadlineSuite))
}

func (s *DelegateHookDeadlineSuite) SetupTest() {
	s.out.Reset()
}

// run runs body as a /bin/sh delegate under ctx.
func (s *DelegateHookDeadlineSuite) run(ctx context.Context, body string) (DelegateEnd, error) {
	path := filepath.Join(s.T().TempDir(), "delegate")
	s.Require().NoError(os.WriteFile(path, fmt.Appendf(nil, "#!/bin/sh\n%s\n", body), 0o755))
	return RunDelegate(ctx, path, nil, os.Environ(), strings.NewReader(""), &s.out, io.Discard)
}

// done is a context already cancelled, so the grace runs from the start.
func (s *DelegateHookDeadlineSuite) done() context.Context {
	ctx, cancel := context.WithCancel(s.T().Context())
	cancel()
	return ctx
}

// runCancelledOnStart runs body, cancelling ctx once the script has started.
// A fresh script's first exec can stall past the grace on macOS.
func (s *DelegateHookDeadlineSuite) runCancelledOnStart(body string) (DelegateEnd, error) {
	started := filepath.Join(s.T().TempDir(), "started")
	ctx, cancel := context.WithCancel(s.T().Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	return s.run(ctx, fmt.Sprintf("touch '%s'\n%s", started, body))
}

func (s *DelegateHookDeadlineSuite) TestTheDeadlineGoesWithTheDelegate() {
	ctx, cancel := context.WithTimeout(s.T().Context(), time.Minute)
	defer cancel()
	want, _ := ctx.Deadline()
	end, err := s.run(ctx, fmt.Sprintf(`printf '%%s' "$%s"`, HookDeadlineEnv))
	s.Require().NoError(err)
	s.Equal(DelegateExited, end)
	s.Equal(strconv.FormatInt(want.UnixMilli(), 10), s.out.String())
}

func (s *DelegateHookDeadlineSuite) TestAContextWithoutADeadlineHandsNoneOn() {
	end, err := s.run(s.T().Context(), fmt.Sprintf(`printf '%%s' "${%s-unset}"`, HookDeadlineEnv))
	s.Require().NoError(err)
	s.Equal(DelegateExited, end)
	s.Equal("unset", s.out.String())
}

func (s *DelegateHookDeadlineSuite) TestAFailedExitIsAnExitAndItsStatus() {
	end, err := s.run(s.T().Context(), "exit 3")
	s.Equal(DelegateExited, end)
	var exited *exec.ExitError
	s.Require().ErrorAs(err, &exited)
	s.Equal(3, exited.ExitCode())
}

func (s *DelegateHookDeadlineSuite) TestAnAnswerWithinTheGraceIsAnExit() {
	end, err := s.runCancelledOnStart("sleep 0.1; printf ok")
	s.Require().NoError(err)
	s.Equal(DelegateExited, end)
	s.Equal("ok", s.out.String())
}

func (s *DelegateHookDeadlineSuite) TestADelegateKilledBeforeWritingIsUnanswered() {
	start := time.Now()
	end, _ := s.run(s.done(), "exec sleep 60")
	s.Equal(DelegateKilledUnanswered, end)
	s.Less(time.Since(start), 30*time.Second, "well short of the 60s sleep")
}

func (s *DelegateHookDeadlineSuite) TestADelegateKilledAfterWritingIsAnswering() {
	end, _ := s.runCancelledOnStart("printf partial; exec sleep 60")
	s.Equal(DelegateKilledAnswering, end)
	s.Equal("partial", s.out.String())
}

func (s *DelegateHookDeadlineSuite) TestAGrandchildHoldingTheOutputDoesNotHoldTheKill() {
	start := time.Now()
	end, _ := s.run(s.done(), "sleep 60 & exec sleep 60")
	s.Equal(DelegateKilledUnanswered, end)
	s.Less(time.Since(start), 30*time.Second, "well short of the grandchild's 60s")
}

func (s *DelegateHookDeadlineSuite) TestAGrandchildHoldingTheOutputDoesNotHoldAnExit() {
	start := time.Now()
	end, err := s.run(s.T().Context(), "sleep 60 & printf ok")
	s.ErrorIs(err, exec.ErrWaitDelay)
	s.Equal(DelegateExited, end)
	s.Equal("ok", s.out.String())
	s.Less(time.Since(start), 30*time.Second, "well short of the grandchild's 60s")
}

// A load that failed after the deadline passed lapsed; one that answered did not, however
// late, and one with no deadline has no budget to lapse against. The load's own answer
// comes back beside the phase.
func TestTimeRuleLoadLapsesOnlyAFailurePastTheDeadline(t *testing.T) {
	expired, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	<-expired.Done()
	failed := errors.New("magusfile: context deadline exceeded")
	load := func(err error) func() (string, error) { return func() (string, error) { return "rules", err } }

	_, phase, err := TimeRuleLoad(expired, load(failed))
	assert.True(t, phase.Lapsed)
	require.ErrorIs(t, err, failed)
	got, phase, err := TimeRuleLoad(expired, load(nil))
	require.NoError(t, err)
	assert.Equal(t, "rules", got)
	assert.False(t, phase.Lapsed)

	_, unbounded, _ := TimeRuleLoad(t.Context(), load(failed))
	assert.Equal(t, journal.Phase{Name: phaseLoadRules, ElapsedMs: unbounded.ElapsedMs}, unbounded)
}

// A phase that runs out answers the deadline's error and is recorded lapsed, and every
// later call of it in the judgment answers at once without running. The call itself never
// sees ctx's cancel, so a computed-once answer cannot be cached as cancelled.
func TestBoundedPhaseLapsesOncePerJudgment(t *testing.T) {
	waitForLapsedWork(t)
	ctx, cancel := context.WithTimeout(withPhaseLog(t.Context(), journal.Phase{}), judgeReserve+50*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	detached := make(chan bool, 1)

	_, err := boundedPhase(ctx, phaseInspect, func(run context.Context) (string, error) {
		detached <- run.Done() == nil
		<-release
		return "ws", nil
	})

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, <-detached, "the call runs without ctx's cancel")
	ran := false
	_, err = boundedPhase(ctx, phaseInspect, func(context.Context) (string, error) {
		ran = true
		return "ws", nil
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.False(t, ran, "a lapsed phase is not waited on twice")
	phases := judgmentPhases(ctx).finished()
	require.Len(t, phases, 1)
	assert.Equal(t, phaseInspect, phases[0].Name)
	assert.True(t, phases[0].Lapsed)
}

// A phase that answers in time is not lapsed, an error included: only a wait that ran out
// lapses it.
func TestBoundedPhaseAnswersInTime(t *testing.T) {
	ctx := withPhaseLog(t.Context(), journal.Phase{})
	failed := errors.New("magusfile.buzz does not load")

	got, err := boundedPhase(ctx, phaseInspect, func(context.Context) (string, error) { return "ws", nil })
	require.NoError(t, err)
	assert.Equal(t, "ws", got)
	_, err = boundedPhase(ctx, phaseTargetPolicies, func(context.Context) (string, error) { return "", failed })
	require.ErrorIs(t, err, failed)

	phases := judgmentPhases(ctx).finished()
	require.Len(t, phases, 2)
	assert.False(t, phases[0].Lapsed)
	assert.False(t, phases[1].Lapsed, "an error answered in time is the call's own, not a lapse")
	assert.Equal(t, dryRunBudget.Milliseconds(), phases[0].BudgetMs, "no deadline and no hook budget leaves the dry run's")
}

// A judgment stuck where no deadline reaches still answers in time. Past the hook's bound
// every call is refused as not judged, naming the dry run that finishes it. The trail
// records the judgment as lapsed. The host got its answer, so the mark is ended.
func TestJudgeWithinAnswersAStuckJudgmentByTheDeadline(t *testing.T) {
	// A host's read tool, as the hook glue restates it.
	read := `{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"Read","tool_input":{"command":"sed -n 1,40p notes.txt"}}`
	cases := map[string]struct {
		req    Request
		dryRun string
		tool   string
	}{
		"a command that changes state": {req: Request{Input: "touch notes.txt"}, dryRun: "magus --dry-run shell 'touch notes.txt'", tool: hookToolCommand},
		"a file write":                 {req: Request{Input: "notes.txt", IsPath: true}, dryRun: "magus --dry-run shell --path notes.txt", tool: hookToolWrite},
		"a command that reads":         {req: Request{Input: "ls -la"}, dryRun: "magus --dry-run shell 'ls -la'", tool: hookToolCommand},
		"a host's read":                {req: Request{Input: read}, dryRun: "magus --dry-run shell", tool: hookToolCommand},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, cacheDir := spawnFixture(t)
			waitForLapsedWork(t)
			ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			release := make(chan struct{})
			defer close(release)
			req := c.req
			req.Host, req.Session = "claude-code", "s1"

			start := time.Now()
			v := JudgeWithin(ctx, Dependencies{}, req, func(context.Context) verdict.Judgment {
				<-release
				return verdict.Judgment{Decision: verdict.Defer}
			})
			assert.Less(t, time.Since(start), 2*time.Second)
			assert.Equal(t, verdictWithRule(verdict.Deny, string(advisoryUnfinished)), unworded(v))
			assert.True(t, strings.HasPrefix(v.Reason, "Not judged: magus did not finish judging "), v.Reason)
			assert.Contains(t, v.Reason, "Nothing ran, and this is no verdict on the call.")
			assert.Contains(t, v.Reason, c.dryRun)

			rows := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
			require.Len(t, rows, 1)
			assert.Equal(t, c.tool, rows[0].Name)
			require.NotNil(t, rows[0].Guard)
			require.NotEmpty(t, rows[0].Guard.Phases)
			wantPhase := rows[0].Guard.Phases[0]
			wantPhase.Name, wantPhase.BudgetMs = phaseAnswer, dryRunBudget.Milliseconds()
			assert.Equal(t, wantPhase, rows[0].Guard.Phases[0])
			assert.True(t, rows[0].Guard.Phases[0].Lapsed)

			entries, err := os.ReadDir(filepath.Join(cacheDir, unfinishedDir))
			require.NoError(t, err)
			for _, e := range entries {
				marks, err := os.ReadDir(filepath.Join(cacheDir, unfinishedDir, e.Name()))
				require.NoError(t, err)
				assert.Empty(t, marks, "the host was answered, so no later check reports this one")
			}
		})
	}
}

// A host call holding a judgment past its deadline is named in the refusal.
func TestJudgeWithinNamesTheHostCallThatHeldALapse(t *testing.T) {
	ctx, _ := spawnFixture(t)
	waitForLapsedWork(t)
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	req := Request{Input: "touch notes.txt", Host: "claude-code", Session: "s1"}

	v := JudgeWithin(ctx, Dependencies{}, req, func(ctx context.Context) verdict.Judgment {
		end := judgmentPhases(ctx).beginCall("job.forkObservations")
		defer end()
		<-release
		return verdict.Judgment{Decision: verdict.Defer}
	})

	assert.Equal(t, verdict.Deny, v.Decision)
	assert.Contains(t, v.Reason, "its slowest host call, job.forkObservations, took ")
	assert.Contains(t, v.Reason, " and was still running.")
}

type HookStampsSuite struct {
	suite.Suite
	started time.Time
}

func TestHookStampsSuite(t *testing.T) { suite.Run(t, new(HookStampsSuite)) }

func (s *HookStampsSuite) SetupTest() { s.started = time.UnixMilli(10_000) }

func (s *HookStampsSuite) TestTheGlueRunsUntilThisProcessStarted() {
	got := phasesBeforeJudgment("8000", "", s.started)
	s.Equal([]journal.Phase{{Name: phaseHookGlue, ElapsedMs: 2000}}, got)
}

func (s *HookStampsSuite) TestADelegatingMagusSplitsTheGlueFromTheDelegation() {
	got := phasesBeforeJudgment("8000", "9500", s.started)
	s.Equal([]journal.Phase{{Name: phaseHookGlue, ElapsedMs: 1500}, {Name: phaseHookDelegate, ElapsedMs: 500}}, got)
}

func (s *HookStampsSuite) TestAMissingOrLaterStampTimesNothing() {
	s.Empty(phasesBeforeJudgment("", "", s.started))
	s.Empty(phasesBeforeJudgment("soon", "", s.started))
	s.Empty(phasesBeforeJudgment("12000", "", s.started))
}

func (s *HookStampsSuite) TestJudgeWithinPutsThemFirstOnTheTrailRow() {
	ctx := context.WithValue(s.T().Context(), hookStampsKey{}, hookStamps{before: phasesBeforeJudgment("8000", "", s.started)})
	var first journal.Phase
	JudgeWithin(ctx, Dependencies{}, Request{Input: "ls", Host: "claude-code"}, func(ctx context.Context) verdict.Judgment {
		first = judgmentPhases(ctx).finished()[0]
		return verdict.Judgment{Decision: verdict.Defer}
	})
	s.Equal(phaseHookGlue, first.Name)
}

func (s *HookStampsSuite) TestAnEndedHostCallIsATrailPhase() {
	log := &phaseLog{start: time.Now()}
	log.beginCall("unverified.open")()
	s.Equal("unverified.open", log.finished()[0].Name)
}

// LapseReasonSuite pins the not-judged refusal: what stopped, and the dry run that
// finishes the same judgment off the hook.
type LapseReasonSuite struct{ suite.Suite }

func TestLapseReasonSuite(t *testing.T) { suite.Run(t, new(LapseReasonSuite)) }

func (s *LapseReasonSuite) lapse() ruleLapse {
	return ruleLapse{budget: time.Second, said: lapseWording{"the rule", "answer"}, stopped: "its inspect phase",
		slowest: timedCall{name: "job.forkObservations", took: 300 * time.Millisecond, of: time.Second}}
}

func (s *LapseReasonSuite) TestACommandNamesItsDryRun() {
	reason := lapseReason(judgedCall{what: "this command", command: "git push origin it's"}, s.lapse(), false)
	s.Equal("Not judged: magus did not finish judging this command: the rule did not answer within 1s, "+
		"stopping its inspect phase; its slowest host call, job.forkObservations, took 300ms. "+
		"Nothing ran, and this is no verdict on the call. "+
		"Finish the same judgment off the hook, bounded at 2m0s, then retry the call:\n"+
		`  magus --dry-run shell "git push origin it's"`, reason)
}

func (s *LapseReasonSuite) TestAWriteNamesItsPath() {
	reason := lapseReason(judgedCall{what: "this file write", path: "/tmp/a b.go"}, s.lapse(), false)
	s.True(strings.HasSuffix(reason, "\n  magus --dry-run shell --path '/tmp/a b.go'"), reason)
}

func (s *LapseReasonSuite) TestACallWithNoLineSaysToPipeIt() {
	reason := lapseReason(judgedCall{what: "a subagent spawn"}, s.lapse(), false)
	s.True(strings.HasSuffix(reason, "magus --dry-run shell, with the same call on stdin"), reason)
}

func (s *LapseReasonSuite) TestEveryDryRunLineIsACallThisBinaryAccepts() {
	command := strings.Fields(dryRunLine(judgedCall{command: "ls"}))
	write := strings.Fields(dryRunLine(judgedCall{path: "notes.txt"}))
	push := strings.Fields(dryRunShell("push"))

	for _, argv := range [][]string{command, write, push} {
		s.Equal(hint.BinaryName(), argv[0])
		cause, ok := unacceptedArgv(argv[1:])
		s.True(ok, "%v: %s", argv, cause)
	}
}

func (s *LapseReasonSuite) TestADryRunSaysToReportIt() {
	reason := lapseReason(judgedCall{what: "this command", command: "ls"}, s.lapse(), true)
	s.Contains(reason, "A dry run is bounded at 2m0s, and a rule that outlasts it is a rule that hangs: report it.")
	s.NotContains(reason, "magus --dry-run shell")
}

// A workspace rule's lapse names the host call that held the judgment, as the whole
// judgment's lapse does.
func TestDenyLapseNamesTheHostCallThatHeldARuleLapse(t *testing.T) {
	now := time.Now()
	log := &phaseLog{start: now.Add(-time.Second)}
	log.calls = append(log.calls, &openedCall{name: "job.forkObservations", start: now.Add(-900 * time.Millisecond)})
	asked := &rulesAnswer{log: log, lapse: &ruleLapse{side: decidedByApproved, budget: 0,
		said: lapseWording{"resolving the approved magus\\guard.command rule", "finish"}}}

	require.True(t, denyLapse(asked, judgedCall{what: "this command", changes: true}))

	assert.Equal(t, verdict.Deny, asked.answer.Decision)
	assert.Contains(t, asked.answer.Reason, "its slowest host call, job.forkObservations, took ")
	assert.Contains(t, asked.answer.Reason, " and was still running.")
}

// A judgment that answers in time is the verdict, and a dry run is judged to the end.
func TestJudgeWithinKeepsAJudgmentThatAnswersBeforeTheDeadline(t *testing.T) {
	ctx, _ := spawnFixture(t)
	want := verdict.Judgment{Decision: verdict.Advise, Context: "judged"}
	judge := func(context.Context) verdict.Judgment { return want }
	assert.Equal(t, want, JudgeWithin(ctx, Dependencies{}, Request{Input: "ls", Host: "claude-code", Session: "s1"}, judge))

	short, cancel := context.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	slow := func(context.Context) verdict.Judgment {
		time.Sleep(700 * time.Millisecond)
		return want
	}
	assert.Equal(t, want, JudgeWithin(short, Dependencies{}, Request{Input: "ls", DryRun: true}, slow))
}

// A lapse is worded against its budget, rounded for a reader, or as having had none.
func TestLapseWordingNamesTheBudget(t *testing.T) {
	rule := lapseWording{"the rule", "answer"}
	assert.Equal(t, "the rule did not answer within 2.1s", rule.clause(2140*time.Millisecond))
	assert.Equal(t, "the rule did not answer within 50ms", rule.clause(50*time.Millisecond))
	assert.Equal(t, "the rule had no time left before the guard's deadline", rule.clause(0))
}

// A rule load that ran out of time is judged as a phase that lapsed, not as a broken
// magusfile. A write and a read are both refused as not judged, naming the load.
func TestLapsedRuleLoadRefusesAWriteAndARead(t *testing.T) {
	deps := Dependencies{
		LoadFailure: errors.New("magusfile: context deadline exceeded"),
		RuleLoad:    journal.Phase{Name: phaseLoadRules, ElapsedMs: 6600, BudgetMs: 6500, Lapsed: true},
	}

	ctx, _ := spawnFixture(t)
	write := Judge(ctx, deps, Request{Host: "claude-code", Session: "s1", Input: "notes.txt", IsPath: true})
	assert.Equal(t, verdict.Deny, write.Decision)
	assert.Contains(t, write.Reason, "Not judged: magus did not finish judging this file write: loading this workspace's guard rules did not finish within 6.5s")

	read := Judge(ctx, deps, Request{Host: "claude-code", Session: "s1", Input: "ls"})
	assert.Equal(t, verdict.Deny, read.Decision)
	assert.Contains(t, read.Reason, "Not judged: magus did not finish judging this command: ")
	assert.Contains(t, read.Reason, "magus --dry-run shell ls")
}

// A dry run grades for a person at a terminal, a fork or a verb's own edit, so its rules
// run under a bound of their own, well past the hook's budget: a cold first load there must
// not read as a lapse, and a rule that loops must not hang the fork.
func TestDryRunJudgesWithoutTheHookBudget(t *testing.T) {
	ctx, _ := spawnFixture(t)
	var left []time.Duration
	rule := func(ctx context.Context, _ types.CommandRequest, _ hint.Gate) (verdict.Verdict, error) {
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		left = append(left, time.Until(deadline))
		return verdict.Verdict{}, nil
	}
	Judge(ctx, Dependencies{CommandRule: rule}, Request{Input: "ls", DryRun: true})
	Judge(withHookBudget(ctx, 5*time.Second), Dependencies{CommandRule: rule}, Request{Input: "ls"})
	require.Len(t, left, 2)
	assert.Greater(t, left[0], time.Minute, "a dry run")
	assert.Less(t, left[1], 5*time.Second, "a hook")
}

// A dry run whose rule runs past its bound denies a call that changes state, saying it was
// not graded rather than that a host would have cut it off.
func TestDryRunLapseIsNotGraded(t *testing.T) {
	ctx, root, _ := writeFixture(t)
	waitForLapsedWork(t)
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	loops := func(ctx context.Context, _ types.WriteRequest, _ hint.Gate) (verdict.Verdict, error) {
		<-ctx.Done()
		return verdict.Verdict{}, ctx.Err()
	}
	v := Judge(ctx, Dependencies{WriteRule: loops}, Request{Input: filepath.Join(root, "notes.txt"), IsPath: true, DryRun: true})
	assert.Equal(t, verdict.Deny, v.Decision)
	assert.Contains(t, v.Reason, "Not judged: magus did not finish judging this file write: ")
	assert.Contains(t, v.Reason, "A dry run is bounded at 2m0s")
}

// A session whose every judgment runs out of time is refused alike each time. A lapse is
// not counted, and no run of them passes a call unjudged. The judgment is slow, not stuck.
func TestJudgeWithinRefusesEveryLapseAlike(t *testing.T) {
	ctx, cacheDir := spawnFixture(t)
	waitForLapsedWork(t)
	req := Request{Input: "touch notes.txt", Host: "claude-code", Session: "s1"}
	slowLoad := func(ctx context.Context) verdict.Judgment {
		_, _, _ = TimeRuleLoad(ctx, func() (int, error) {
			time.Sleep(time.Second)
			return 0, nil
		})
		return verdict.Judgment{Decision: verdict.Defer}
	}
	lapse := func() verdict.Judgment {
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		return JudgeWithin(short, Dependencies{}, req, slowLoad)
	}

	for i := range 4 {
		v := lapse()
		assert.Equal(t, verdictWithRule(verdict.Deny, string(advisoryUnfinished)), unworded(v), "lapse %d", i+1)
		assert.Contains(t, v.Reason, "stopping in its load_rules phase", "lapse %d", i+1)
	}

	rows := callsOfKind(t, cacheDir, journal.CallKindAgentCommand)
	require.NotEmpty(t, rows)
	names := make([]string, len(rows[0].Guard.Phases))
	for i, p := range rows[0].Guard.Phases {
		names[i] = p.Name
	}
	assert.Equal(t, []string{phaseLoadRules, phaseAnswer, phaseJudge}, names, "the lapse row names the phase underway")
	assert.True(t, rows[0].Guard.Phases[0].Lapsed)
}

// A lapse refuses a line that only reads, and a write outside every checkout, as it refuses
// any other: nothing judged them.
func TestUnjudgedRefusesReadsAndWritesOutsideEveryCheckout(t *testing.T) {
	ctx, _ := spawnFixture(t)
	outside := filepath.Join(t.TempDir(), "plans", "README.md")
	nothing := func(context.Context) {}
	for i, line := range []string{
		`sed -n 340,360p f; sed -n 955,990p g; grep -n x g | awk -F: '{print $1}'`,
		fmt.Sprintf("cat >> %s <<'EOF'\n\n## Decision\n\n- ship it\nEOF", outside),
		fmt.Sprintf("echo done > %s", outside),
	} {
		v := lapseNow(ctx, t, Dependencies{}, Request{Input: line, Host: "claude-code", Session: "s" + strconv.Itoa(i)}, nothing)
		assert.Equal(t, verdictWithRule(verdict.Deny, string(advisoryUnfinished)), unworded(v), "line %d: %s", i, line)
	}
}

// A workspace open that never answers does not hold a write's judgment past its deadline.
// The open lapses by its phase bound, every later rule that opens it goes silent at once,
// and the verdict is on time.
func TestJudgeWithinAnswersAWriteWhoseWorkspaceOpenStalls(t *testing.T) {
	ctx, root, _ := writeFixture(t)
	ctx = withHookBudget(ctx, judgeReserve+300*time.Millisecond)
	waitForLapsedWork(t)
	release := make(chan struct{})
	defer close(release)
	var opens atomic.Int32
	deps := Dependencies{Inspect: func(context.Context, string) (types.WorkspaceRepository, error) {
		opens.Add(1)
		<-release
		return nil, errors.New("released")
	}}
	req := Request{Input: filepath.Join(root, "notes.txt"), IsPath: true, Host: "claude-code", Session: "s1"}
	start := time.Now()
	v := JudgeWithin(ctx, deps, req, func(ctx context.Context) verdict.Judgment { return Judge(ctx, deps, req) })
	assert.Less(t, time.Since(start), 3*time.Second)
	assert.NotEqual(t, string(advisoryUnfinished), v.Rule, "judged, not lapsed")
	assert.Equal(t, int32(1), opens.Load(), "one stalled open per judgment")
}

// A pick grades each file it writes, and each file another checkout's
// job holds asks for this checkout's projects. Opens must not follow the
// file count.
func TestJudgeOpensAWorkspaceOnceForALargePick(t *testing.T) {
	r := newWorktreeRepository(t)
	for i := range 23 {
		name := fmt.Sprintf("pkg/f%d.go", i)
		require.NoError(t, os.MkdirAll(filepath.Join(r.main, "pkg"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(r.main, name), []byte("x\n"), 0o644))
		r.git(r.main, "add", "--", name)
	}
	r.git(r.main, "commit", "-q", "-m", "write 23 files")
	r.git(r.main, "branch", "picked")

	wt, sibling := r.add("lease-job"), r.add("sibling")
	worker := narrowLease()
	worker.Parent, worker.CheckoutRoot, worker.Paths.Write = "orchestrator", wt, []string{"pkg/**"}
	holder := job.Job{ID: "sibling", Agent: job.Instructed("hold the package"), Paths: job.Paths{Write: []string{"pkg/**"}}, State: job.StateRunning, Registered: 1, CheckoutRoot: sibling}
	ctx, _ := fleetFixture(t, worker, holder)

	opens := map[string]int{}
	deps := Dependencies{Inspect: func(_ context.Context, root string) (types.WorkspaceRepository, error) {
		opens[root]++
		return nil, errors.New("no workspace")
	}}
	Judge(ctx, deps, Request{Input: "git cherry-pick picked", Dir: wt, Lease: worker.ID, Host: "claude-code", Session: "s1"})
	assert.Equal(t, 1, opens[wt], "opens by root: %v", opens)
}

// inertBenchRules is a root magusfile with one rule of each kind a hook loads, so the judged
// arm pays for parsing and registering them as a hook does.
const inertBenchRules = `import "magus";

magus\guard.shell({"name": "no-frobnicate", "decision": "deny", "program": "frobnicate", "reason": "Not here."});

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    return magus\guard.defer();
});
`

// BenchmarkInertCallLoadsNoRules is one hook call for a todo list, as Claude Code's catch-all
// entry forwards it. Each call reads the tool rows directory, as each hook process does.
// fast is the read-only fast path; judged is the same call when no fast path answers it:
// the workspace's rules loaded, as the CLI loads them inside the hook's bound, then judged.
func BenchmarkInertCallLoadsNoRules(b *testing.B) {
	testkit.Isolate(b)
	repo := testkit.NewRepository(b, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": inertBenchRules})
	root := repo.Root()
	for _, f := range append(agent.ToolFiles(types.HarnessTools{Dir: testToolsDir, Tools: testToolRows}, nil),
		types.AgentFile{Path: testToolsDir + "/" + types.ToolHostFile, Content: testToolHost + "\n"}) {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(f.Path)), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, f.Path), []byte(f.Content), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	cacheDir := b.TempDir()
	ctx := WithLocation(b.Context(), cacheDir, root, root)
	req := Request{
		Input: fmt.Sprintf("{\"hook_event_name\":\"PreToolUse\",\"session_id\":\"bench\",\"cwd\":\"%s\",\"tool_name\":\"TodoWrite\",\"tool_input\":{\"todos\":[{\"content\":\"read the guard\",\"status\":\"pending\"}]}}", root),
		Host:  "claude-code", Form: "buzz", Session: "bench",
	}
	load := func(ctx context.Context) Dependencies {
		deps, rules := NewDependencies(ctx, Wiring{Root: root, CacheDir: func(string) (string, error) { return cacheDir, nil }})
		if rules == nil || deps.LoadFailure != nil {
			b.Fatalf("the rules did not load: %v", deps.LoadFailure)
		}
		return deps
	}
	b.Run("fast", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			req.Tools = agent.FindToolRows(root, testToolHost)
			judge := func(ctx context.Context) verdict.Judgment { return Judge(ctx, load(ctx), req) }
			if v := JudgeWithin(ctx, Dependencies{}, req, judge); v.Decision != verdict.Defer {
				b.Fatalf("a todo list was not passed: %+v", v)
			}
		}
	})
	b.Run("judged", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			req.Tools = agent.FindToolRows(root, testToolHost)
			if v := Judge(ctx, load(ctx), req); v.Decision != verdict.Defer {
				b.Fatalf("a todo list was not passed: %+v", v)
			}
		}
	})
}

// BenchmarkPlainWriteWithAPendingPolicy is one hook judging a file write while the working
// tree edits the root magusfile, so the approved sources load beside it: the compiled rules'
// settings and the write rule both read them.
func BenchmarkPlainWriteWithAPendingPolicy(b *testing.B) {
	testkit.Isolate(b)
	b.Setenv("XDG_CACHE_HOME", b.TempDir())
	b.Setenv("XDG_STATE_HOME", b.TempDir())
	const policy = "import \"magus\";\n\nmagus\\guard.write(fun (req: WriteRequest) > GuardVerdict {\n    return magus\\guard.defer();\n});\n"
	repo := testkit.NewRepository(b, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": policy})
	root := repo.Root()
	repo.Magusfile(policy + "\nfun unused() > void {}\n")
	cacheDir := b.TempDir()
	ctx := WithLocation(b.Context(), cacheDir, root, root)
	req := Request{
		Input: fmt.Sprintf(`{"hook_event_name":"PreToolUse","session_id":"bench","cwd":%q,"tool_name":"Write","tool_input":{"file_path":%q,"content":"x\n"}}`,
			root, filepath.Join(root, "notes.txt")),
		Host: "claude-code", Session: "bench",
	}
	b.ReportAllocs()
	for b.Loop() {
		deps, rules := NewDependencies(ctx, Wiring{Root: root, CacheDir: func(string) (string, error) { return cacheDir, nil }})
		if rules == nil || deps.LoadFailure != nil {
			b.Fatalf("the rules did not load: %v", deps.LoadFailure)
		}
		if v := Judge(ctx, deps, req); v.Decision == verdict.Deny {
			b.Fatalf("a plain write was denied: %+v", v)
		}
	}
}

// hookBudgetForTest is a host's hook budget, short enough to tell from dryRunBudget.
const hookBudgetForTest = 7 * time.Second

// JudgeBudgetSuite pins what bounds a dry run's workspace open and what a lapse's
// trail row says.
type JudgeBudgetSuite struct {
	suite.Suite
}

func TestJudgeBudgetSuite(t *testing.T) {
	suite.Run(t, new(JudgeBudgetSuite))
}

func (s *JudgeBudgetSuite) inspectBudgetUnder(ctx context.Context) int64 {
	ctx = withPhaseLog(ctx, journal.Phase{})
	_, err := boundedPhase(ctx, phaseInspect, func(context.Context) (string, error) { return "ws", nil })
	s.Require().NoError(err)
	phases := judgmentPhases(ctx).finished()
	s.Require().Len(phases, 1)
	return phases[0].BudgetMs
}

func (s *JudgeBudgetSuite) TestDryRunOpenHasTheDryRunsBudget() {
	ctx, cancel := withDryRunDeadline(s.T().Context())
	defer cancel()
	s.Greater(s.inspectBudgetUnder(ctx), (dryRunBudget - judgeReserve - time.Second).Milliseconds())
}

func (s *JudgeBudgetSuite) TestHookOpenHasTheHooksBudget() {
	ctx, cancel := WithHookDeadline(withHookBudget(s.T().Context(), hookBudgetForTest))
	defer cancel()
	got := s.inspectBudgetUnder(ctx)
	s.LessOrEqual(got, (hookBudgetForTest - judgeReserve).Milliseconds())
	s.Greater(got, (hookBudgetForTest - judgeReserve - time.Second).Milliseconds())
}

func (s *JudgeBudgetSuite) TestDryRunNestedInAHookHasTheHooksBudget() {
	hook, cancelHook := WithHookDeadline(withHookBudget(s.T().Context(), hookBudgetForTest))
	defer cancelHook()
	ctx, cancel := withDryRunDeadline(hook)
	defer cancel()
	got := s.inspectBudgetUnder(ctx)
	s.LessOrEqual(got, (hookBudgetForTest - judgeReserve).Milliseconds())
}

func (s *JudgeBudgetSuite) TestJudgeLapsedReportsARuleThatRanOut() {
	ctx, root, _ := writeFixture(s.T())
	waitForLapsedWork(s.T())
	ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	loops := func(ctx context.Context, _ types.WriteRequest, _ hint.Gate) (verdict.Verdict, error) {
		<-ctx.Done()
		return verdict.Verdict{}, ctx.Err()
	}
	v, lapsed := JudgeLapsed(ctx, Dependencies{WriteRule: loops}, Request{Input: filepath.Join(root, "notes.txt"), IsPath: true, DryRun: true})
	s.Equal(verdict.Deny, v.Decision)
	s.True(lapsed)
}

func (s *JudgeBudgetSuite) TestJudgeLapsedLeavesARealDenyAlone() {
	ctx, _, _ := writeFixture(s.T())
	v, lapsed := JudgeLapsed(ctx, Dependencies{}, Request{Input: "git reset --hard origin/main", DryRun: true})
	s.Equal(verdict.Deny, v.Decision)
	s.False(lapsed)
}

func (s *JudgeBudgetSuite) TestJudgeLapsedKeepsARuleDenyPastALapsedPhase() {
	ctx, _, _ := writeFixture(s.T())
	waitForLapsedWork(s.T())
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	stalls := func(context.Context, string) (types.TargetPolicyIndex, bool) {
		<-release
		return types.TargetPolicyIndex{}, false
	}
	// The policy read lapses first; the verdict is still reset's own rule.
	line := "./magus run test . && git reset --hard origin/main"
	v, lapsed := JudgeLapsed(ctx, Dependencies{TargetPolicies: stalls}, Request{Input: line, DryRun: true})
	s.Equal(verdict.Deny, v.Decision)
	s.NotEqual(string(advisoryUnfinished), v.Rule)
	s.NotContains(v.Reason, "Not judged")
	s.False(lapsed)
}

// A rule free to word its deny like a lapse must not read as one.
func (s *JudgeBudgetSuite) TestJudgeLapsedIgnoresARuleQuotingTheLapseWords() {
	ctx, root, _ := writeFixture(s.T())
	quotes := func(context.Context, types.WriteRequest, hint.Gate) (verdict.Verdict, error) {
		return verdict.Verdict{Decision: verdict.Deny, Reason: "Not judged: magus did not finish judging this"}, nil
	}
	v, lapsed := JudgeLapsed(ctx, Dependencies{WriteRule: quotes}, Request{Input: filepath.Join(root, "notes.txt"), IsPath: true, DryRun: true})
	s.Equal(verdict.Deny, v.Decision)
	s.False(lapsed)
}

func (s *JudgeBudgetSuite) TestJudgeLapsedReportsNoLapseOnAPass() {
	ctx, _, _ := writeFixture(s.T())
	v, lapsed := JudgeLapsed(ctx, Dependencies{}, Request{Input: "ls", DryRun: true})
	s.NotEqual(verdict.Deny, v.Decision)
	s.False(lapsed)
}

func (s *JudgeBudgetSuite) TestTrailNamesBuiltinRulesAndNotices() {
	ctx, cacheDir := spawnFixture(s.T())
	Judge(ctx, Dependencies{}, Request{Input: "ls", Host: "claude-code", Session: "s1"})
	rows := callsOfKind(s.T(), cacheDir, journal.CallKindAgentCommand)
	s.Require().NotEmpty(rows)
	names := make([]string, len(rows[0].Guard.Phases))
	for i, p := range rows[0].Guard.Phases {
		names[i] = p.Name
	}
	s.Contains(names, phaseBuiltinRules)
	s.Contains(names, phaseNotices)
}

func (s *JudgeBudgetSuite) TestStallBetweenPhasesNamesTheSpan() {
	log := &phaseLog{start: time.Now()}
	log.enclose(phaseBuiltinRules)
	log.begin(phaseInspect)
	log.record(timedPhase(phaseInspect, time.Millisecond, time.Second, false))
	stalled, ok := log.stalled()
	s.True(ok)
	s.Equal(phaseBuiltinRules, stalled.Name)
}

func (s *JudgeBudgetSuite) TestLapsedRowKeepsABoundLease() {
	row := job.Job{ID: "bound-job", Agent: job.Instructed("hold a lease"), State: job.StateRunning, Paths: job.Paths{Write: []string{"internal/held/**"}}}
	ctx, _ := fleetFixture(s.T(), row)
	who := hookAttribution{Host: "claude-code", Session: "8f2c6a1e", Agent: "a1b2c3"}
	bindCaller(s.T(), ctx, who, row.ID)
	req := Request{Input: bashCall(s.T(), who.Session, who.Agent, "ls"), Host: who.Host}

	v := lapseNow(ctx, s.T(), Dependencies{}, req, func(context.Context) {})

	s.Equal(row.ID, v.Lease)
	rows := callsOfKind(s.T(), hookLocation(ctx, Dependencies{}).cacheDir, journal.CallKindAgentCommand)
	s.Require().NotEmpty(rows)
	s.Equal(row.ID, rows[len(rows)-1].Lease)
}
