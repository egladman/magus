package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/suite"
)

type attentionSuite struct {
	suite.Suite
	root string
}

func TestAttentionCommand(t *testing.T) { suite.Run(t, new(attentionSuite)) }

func (s *attentionSuite) SetupTest() {
	s.root, _ = execFixture(s.T())
}

func (s *attentionSuite) start() session.InvocationStart {
	return session.InvocationStart{Workspace: s.root, Version: "test"}
}

func (s *attentionSuite) dir() string {
	dir, err := sessions.Dir(s.root)
	s.Require().NoError(err)
	return dir
}

// raise opens a request for message and returns its id.
func (s *attentionSuite) raise(message string, options ...types.AttentionOption) string {
	open := sessions.AttentionOpen{Outcome: "waiting", Source: "magus/raise", Message: message, Options: options}
	id, opened, err := sessions.OpenRequest(s.T().Context(), s.dir(), "fleet/f3", open, s.start())
	s.Require().NoError(err)
	s.Require().True(opened)
	return id
}

func (s *attentionSuite) answer(id, text string) {
	_, err := sessions.DisposeRequest(s.T().Context(), s.dir(), id, text, s.start())
	s.Require().NoError(err)
}

func (s *attentionSuite) withdraw(id string, why types.AttentionWithdrawal) {
	_, err := sessions.WithdrawRequest(s.T().Context(), s.dir(), id, why, s.start())
	s.Require().NoError(err)
}

func (s *attentionSuite) run(args ...string) string {
	return captureStdout(s.T(), func() {
		s.Require().NoError(attentionCommand(s.T().Context(), s.root, args))
	})
}

func (s *attentionSuite) records(args ...string) map[string]types.AttentionRequest {
	var got attentionListOutput
	s.Require().NoError(json.Unmarshal([]byte(s.run(append(args, "-o", "json")...)), &got))
	byID := map[string]types.AttentionRequest{}
	for _, req := range got.Requests {
		byID[req.ID] = req
	}
	s.Require().Len(byID, len(got.Requests), "each listed request has its own id")
	return byID
}

func (s *attentionSuite) TestBareAndLsListTheOpenQueueAlone() {
	waiting := s.raise("Restore the dropped call?")
	answered := s.raise("Which flag name?")
	s.answer(answered, "use --all")

	for _, args := range [][]string{nil, {"ls"}} {
		out := s.run(args...)
		s.Contains(out, waiting)
		s.Contains(out, "1 open request(s)")
		s.Contains(out, "magus session attention answer <id> <text>")
		s.NotContains(out, answered)
		s.NotContains(out, "closed request")
	}
}

func (s *attentionSuite) TestLsShowsWhatARequestOffers() {
	id := s.raise("Restore the dropped call?",
		types.AttentionOption{Label: "own change", Means: "a separate pull request", Recommended: true},
		types.AttentionOption{Label: "here"})

	out := s.run("ls")

	s.Contains(out, id)
	s.Contains(out, "  option:   own change: a separate pull request (recommended)\n")
	s.Contains(out, "  option:   here\n")
}

func (s *attentionSuite) TestAllListsEachAnswerAndEachWithdrawal() {
	waiting := s.raise("Restore the dropped call?")
	answered := s.raise("Which flag name?")
	s.answer(answered, "use --all,\nthe person's pick")
	withdrawn := s.raise("Is the flag taken?")
	s.withdraw(withdrawn, types.AttentionWithdrawal{Repeats: answered})

	out := s.run("ls", "--all")

	s.Contains(out, waiting)
	s.Contains(out, "2 closed request(s), oldest first:")
	s.Contains(out, answered+"  answered ")
	s.Contains(out, "  answer: use --all, the person's pick\n", "an answer reads on one line")
	s.Contains(out, withdrawn+"  withdrawn ")
	s.Contains(out, fmt.Sprintf("  withdrawn: it repeats %s\n", answered))
	s.Contains(s.run("--all"), "2 closed request(s)", "the bare form takes the flag too")
}

func (s *attentionSuite) TestAllSaysWhenNothingIsClosed() {
	s.raise("Restore the dropped call?")

	s.Contains(s.run("ls", "--all"), "no closed requests")
}

func (s *attentionSuite) TestAllAsJSONNestsHowEachRequestClosed() {
	waiting := s.raise("Restore the dropped call?")
	answered := s.raise("Which flag name?", types.AttentionOption{Label: "all"}, types.AttentionOption{Label: "answered"})
	s.answer(answered, "all")
	withdrawn := s.raise("Is the flag taken?")
	s.withdraw(withdrawn, types.AttentionWithdrawal{Evidence: []string{"out7d9854884403"}, Note: "the run shows it"})

	got := s.records("ls", "--all")

	s.Require().Len(got, 3)
	open := got[waiting]
	s.Equal(types.AttentionRequest{
		ID:         waiting,
		Invocation: open.Invocation,
		OpenedMs:   open.OpenedMs,
		Outcome:    "waiting",
		Source:     "magus/raise",
		Summary:    "Restore the dropped call?",
		Origin:     types.AttentionOrigin{Unverified: true},
	}, open, "an open request carries neither an answer nor a withdrawal")

	answer := got[answered].Answer
	s.Require().NotNil(answer)
	s.Positive(answer.Time)
	s.Equal(&types.AttentionAnswer{Text: "all", Option: "all", Time: answer.Time}, answer)

	closed := got[withdrawn]
	s.Require().NotNil(closed.Withdrawal)
	s.Nil(closed.Answer, "a withdrawal is never an answer")
	s.Equal(&types.AttentionWithdrawal{
		Evidence: []string{"out7d9854884403"},
		Note:     "the run shows it",
		Origin:   types.AttentionOrigin{Unverified: true},
		Time:     closed.Withdrawal.Time,
	}, closed.Withdrawal)

	listed := s.records("ls")
	s.Require().Len(listed, 1, "without --all the record holds the open queue alone")
	s.Contains(listed, waiting)
}

func (s *attentionSuite) TestARequestRaisedAgainKeepsItsEarlierAnswer() {
	first := s.raise("Which flag name?")
	s.answer(first, "use --all")
	s.Equal(first, s.raise("Which flag name?"))

	out := s.run("ls", "--all")

	s.Contains(out, "1 open request(s)")
	s.Contains(out, "1 closed request(s), oldest first:")
	s.Contains(out, "  answer: use --all\n")
	s.Equal([]string{first, first}, strings.Fields(s.run("ls", "--all", "-o", "name")))
}

// -q asks whether anyone is waiting, and a closed request waits on nobody.
func (s *attentionSuite) TestQuietCountsOnlyOpenRequestsUnderAll() {
	s.answer(s.raise("Which flag name?"), "use --all")

	err := attentionCommand(s.T().Context(), s.root, []string{"ls", "-q", "--all"})

	s.Require().Error(err)
	s.Equal(exit.Failure, exit.Code(err))
	s.True(exit.AlreadyReported(err))
}

func (s *attentionSuite) TestAnswerNeedsAnIDAndTheTextAsOneArgument() {
	id := s.raise("Which flag name?")

	err := attentionCommand(s.T().Context(), s.root, []string{"answer", id})
	s.Require().ErrorContains(err, "needs a request id and the answer as one argument")
	err = attentionCommand(s.T().Context(), s.root, []string{"answer", id, "use", "--all"})
	s.Require().Error(err)
}

func (s *attentionSuite) TestTheRemovedDisposeIsNotASubcommand() {
	err := attentionCommand(s.T().Context(), s.root, []string{"dispose", "att-1"})
	s.Require().ErrorContains(err, `unknown subcommand "dispose" (want ls or answer)`)
	err = sessionCommand(s.T().Context(), s.root, []string{"dispose", "att-1"})
	s.Require().ErrorContains(err, `unknown subcommand "dispose"`)
}
