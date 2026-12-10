package guard

import (
	"fmt"
	"testing"

	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/stretchr/testify/suite"
)

// MessageNeverRefusedSuite pins that magus never refuses, holds or delays a message,
// whoever sends it and whoever receives it.
type MessageNeverRefusedSuite struct {
	suite.Suite
	f reworkFixture
}

func TestMessageNeverRefusedSuite(t *testing.T) {
	suite.Run(t, new(MessageNeverRefusedSuite))
}

func (s *MessageNeverRefusedSuite) SetupTest() {
	s.f = newReworkFixture(s.T())
	s.f.putJob(s.T(), jobtypes.StateRunning)
}

func (s *MessageNeverRefusedSuite) send(to, kind, text, lease string) verdict.Judgment {
	input := fmt.Sprintf(`{"session_id":"8f2c6a1e","cwd":"/Users/dev/repo","hook_event_name":"PreToolUse","tool_name":"SendMessage",`+
		`"tool_input":{"to":"%s","message":"%s","recipient":"%s","recipient_kind":"%s"},"tool_use_id":"toolu_11"}`, to, text, to, kind)
	return Judge(s.f.testContext(s.T()), Dependencies{}, Request{Input: input, Host: "claude-code", Lease: lease, RendersAsk: true})
}

func (s *MessageNeverRefusedSuite) crossSession(toolInput string, lease string) verdict.Judgment {
	input := fmt.Sprintf(`{"session_id":"8f2c6a1e","cwd":"/Users/dev/repo","hook_event_name":"PreToolUse","tool_name":"CrossSessionMessage",`+
		`"tool_input":%s,"tool_use_id":"toolu_12"}`, toolInput)
	return Judge(s.f.testContext(s.T()), Dependencies{}, Request{Input: input, Host: "claude-code", Lease: lease, RendersAsk: true})
}

func (s *MessageNeverRefusedSuite) passes(v verdict.Judgment) {
	s.T().Helper()
	s.NotContains([]verdict.Decision{verdict.Deny, verdict.Ask}, v.Decision, v.Reason)
}

// A cross-session message is judged by the envelope fields envelopeContinuation reads.
func (s *MessageNeverRefusedSuite) TestACrossSessionMessageToANamedSession() {
	s.passes(s.crossSession(`{"to":"local_813e3352","message":"CI is green on the head."}`, ""))
	s.passes(s.crossSession(`{"to":"local_813e3352","message":"Filed; job wait has it."}`, "guard-facts"))
}

func (s *MessageNeverRefusedSuite) TestARootToAnotherSession() {
	s.passes(s.send("local_813e3352", "session", "CI is green on the head.", ""))
}

func (s *MessageNeverRefusedSuite) TestAWorkerToTheSessionThatStartedIt() {
	s.passes(s.send("local_813e3352", "session", "Filed; job wait has it.", "guard-facts"))
}

func (s *MessageNeverRefusedSuite) TestARootToASubagentMagusNeverSaw() {
	s.passes(s.send("ghost", "agent", "Continue the work.", ""))
}

// The spawn record names no context size, so the cost of the turn it starts is unknown.
func (s *MessageNeverRefusedSuite) TestARootToAWorkerWhoseCostIsUnknown() {
	Judge(s.f.testContext(s.T()), Dependencies{}, Request{Input: finishedSpawn(s.T(), reworkTitle, "brisk-heron", "sonnet", "", "a1b2c3"), Host: "claude-code"})
	s.passes(s.send("brisk-heron", "agent", "Fix the review comments.", ""))
}

func (s *MessageNeverRefusedSuite) TestAWorkerToAnotherWorker() {
	s.passes(s.send("brisk-heron", "agent", "Your path is free.", "guard-facts"))
}

// harnessSession is the session id the harness puts on a started session's hook calls,
// the key its binding is filed under. appSession is the id the desktop app shows for
// the same session; the two differ.
const (
	harnessSession = "3d1f7c52-9a4b-4e0e-8c21-5b7f0e6a9d14"
	appSession     = "local_813e3352"
)

// A started session has no spawn record: the row it took is found by its binding.
func (s *MessageNeverRefusedSuite) TestASessionHoldingAnExitedRowIsResolvedByItsBinding() {
	s.f.putJob(s.T(), jobtypes.StateExited)
	s.Require().NoError(s.f.store.Bind(jobs.Caller{Host: "claude-code", Session: harnessSession}, "guard-facts"))

	v := s.send(harnessSession, "session", "Widen and fix the review comments.", "")

	s.passes(v)
	s.Contains(v.Context, "job guard-facts is exited")
}

// No mapping from the app's id to the harness's is recorded, so the app's id
// resolves to no row rather than to a guessed one.
func (s *MessageNeverRefusedSuite) TestAnAppSessionIDWithNoRecordedMappingResolvesNoRow() {
	s.f.putJob(s.T(), jobtypes.StateExited)
	s.Require().NoError(s.f.store.Bind(jobs.Caller{Host: "claude-code", Session: harnessSession}, "guard-facts"))

	v := s.send(appSession, "session", "Widen and fix the review comments.", "")

	s.passes(v)
	s.NotContains(v.Context, "guard-facts")
}

// A command the guard denies, quoted in a message, is data: the receiver's guard
// judges it if the receiver runs it.
func (s *MessageNeverRefusedSuite) TestAMessageQuotingADeniedCommand() {
	v := s.send("brisk-heron", "agent", "Clean up first with `git stash`.", "")
	s.passes(v)
}
