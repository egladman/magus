package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/libs/testkit"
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

// emit leaves e waiting for a hook that never comes, and returns its request's id.
func (s *attentionSuite) emit(e jobs.Emission) string {
	emitted, err := jobs.EmitAttention(s.T().Context(), jobs.Location{Root: s.root}, e)
	s.Require().NoError(err)
	return emitted.ID
}

func (s *attentionSuite) emitRaise(summary string) string {
	return s.emit(jobs.Emission{Raise: &types.AttentionRaise{Summary: summary, Options: []types.AttentionOption{{Label: "yes"}}}})
}

func (s *attentionSuite) pending() []jobs.Emission {
	pending, err := jobs.PendingAttention(s.T().Context(), s.root)
	s.Require().NoError(err)
	return pending
}

func (s *attentionSuite) TestLsListsAnUnfiledRaiseAsUnverified() {
	filed := s.raise("Which flag name?")
	id := s.emitRaise(" Restore the dropped call? ")
	s.Equal(id, s.emitRaise("Restore the dropped call?"), "a repeat is one request")

	got := s.records("ls")

	s.Require().Len(got, 2)
	s.Contains(got, filed)
	s.Equal(types.AttentionRequest{
		ID:       id,
		OpenedMs: s.pending()[0].Time,
		Outcome:  "waiting",
		Severity: "warning",
		Source:   "magus/raise",
		Where:    s.root,
		Summary:  "Restore the dropped call?",
		Options:  []types.AttentionOption{{Label: "yes"}},
		Origin:   types.AttentionOrigin{Unverified: true},
	}, got[id])
	s.Contains(s.run("ls", "-o", "text"), "- (unverified)")
	s.Contains(s.records("ls", "--all"), id)
	s.Len(s.pending(), 2, "listing files nothing")
}

func (s *attentionSuite) TestQuietCountsAnUnfiledRaise() {
	s.emitRaise("Restore the dropped call?")

	s.Require().NoError(attentionCommand(s.T().Context(), s.root, []string{"ls", "-q"}))
}

func (s *attentionSuite) TestLsReportsAWithdrawalNoHookFiled() {
	id := s.raise("Which flag name?")
	s.emit(jobs.Emission{Withdraw: id, Why: &types.AttentionReason{Job: "fleet/b"}})

	s.Contains(s.run("ls"), id)
	logged := captureStderr(s.T(), func() {
		s.Empty(unfiledRequests(s.T().Context(), s.root, attentionRequests(s.T(), s.root)))
	})
	s.Contains(logged, fmt.Sprintf("a withdrawal of %s is not applied", id))
}

func (s *attentionSuite) TestLsSaysWhatItCouldNotRead() {
	s.emitRaise("Restore the dropped call?")
	broken := filepath.Join(s.dir(), "emitted", "broken.json")
	s.Require().NoError(os.WriteFile(broken, []byte("{"), 0o600))

	s.Contains(s.run("ls"), "Restore the dropped call?")
	logged := captureStderr(s.T(), func() { s.Len(unfiledRequests(s.T().Context(), s.root, nil), 1) })
	s.Contains(logged, broken)
}

// The answer needs a terminal, so this covers the step that files what it answers.
func (s *attentionSuite) TestAnsweringAnUnfiledRaiseFilesItFirst() {
	id := s.emitRaise("Restore the dropped call?")
	s.emitRaise("Restore the dropped call?")

	got, err := fileUnfiled(s.T().Context(), s.root, s.dir(), id[:9])

	s.Require().NoError(err)
	s.Equal(id, got)
	s.Empty(s.pending(), "a repeat left waiting would list again after the answer")
	s.answer(id, "yes")
	requests := attentionRequests(s.T(), s.root)
	s.Require().Len(requests, 1)
	s.True(requests[0].Origin.Unverified, "a person filing it does not vouch for who raised it")
	s.Equal("yes", requests[0].Answer.Option)
}

func (s *attentionSuite) TestAnsweringAFiledRequestLeavesTheUnfiledAlone() {
	filed := s.raise("Which flag name?")
	s.emitRaise("Restore the dropped call?")

	got, err := fileUnfiled(s.T().Context(), s.root, s.dir(), filed)

	s.Require().NoError(err)
	s.Equal(filed, got)
	s.Len(s.pending(), 1)
}

func (s *attentionSuite) TestAnsweringAPrefixOfTwoRequestsNamesBoth() {
	filed := s.raise("Which flag name?")
	id := s.emitRaise("Restore the dropped call?")

	_, err := fileUnfiled(s.T().Context(), s.root, s.dir(), "att-")

	var ambiguous *sessions.AmbiguousRequestError
	s.Require().ErrorAs(err, &ambiguous)
	s.ElementsMatch([]string{filed, id}, ambiguous.Candidates)
	s.Len(s.pending(), 1)
}

const askBody = " {\n    _ = magus\\session().raise(magus\\AttentionRaise{ summary = \"Which flag name?\" });\n}\n"

// ask runs a script that raises a request, in a magus process of its own given flags. found
// is the nonces the after-call hook reads from what it printed.
func (s *attentionSuite) ask(flags ...string) (found []string, emitted jobs.Emission) {
	script := "import \"magus\";\n\nfun main(args: [str]) > void !> any" + askBody
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "ask.buzz"), []byte(script), 0o600))
	return s.spawn(append(flags, "buzz", "ask.buzz")...)
}

// askTarget is ask from a target, since `magus buzz` takes no -o.
func (s *attentionSuite) askTarget(flags ...string) (found []string, emitted jobs.Emission) {
	magusfile := "import \"magus\";\n\nexport fun ask(ctx: magus\\Context, args: [str]) > void !> any" + askBody
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magusfile.buzz"), []byte(magusfile), 0o600))
	return s.spawn(append(flags, "run", "ask", ".")...)
}

func (s *attentionSuite) spawn(args ...string) (found []string, emitted jobs.Emission) {
	s.T().Setenv("MAGUS_SERVER_ENABLED", "false")
	s.T().Setenv("MAGUS_BROKER", "off")
	cmd := exec.Command(magusBin(s.T()), args...)
	cmd.Dir = s.root
	out, err := cmd.CombinedOutput()
	s.Require().NoError(err, string(out))
	pending := s.pending()
	s.Require().Len(pending, 1, string(out))
	return jobs.EmittedIn(string(out)), pending[0]
}

func (s *attentionSuite) TestTheMarkerShowsByDefault() {
	found, emitted := s.ask()
	s.Equal([]string{emitted.Nonce}, found)
	s.Equal([]string{"buzz", "ask.buzz"}, emitted.Argv[1:], "the hook matches the line's own words")
}

func (s *attentionSuite) TestTheMarkerSurvivesQuiet() {
	found, emitted := s.ask("-q")
	s.Equal([]string{emitted.Nonce}, found)
}

func (s *attentionSuite) TestTheMarkerSurvivesSilent() {
	found, emitted := s.ask("-s")
	s.Equal([]string{emitted.Nonce}, found)
}

func (s *attentionSuite) TestTheMarkerSurvivesJSONL() {
	found, emitted := s.askTarget("-o", "jsonl")
	s.Equal([]string{emitted.Nonce}, found)
}

// The member's doc names these two displays as ones that leave a request unverified.
func (s *attentionSuite) TestQuietJSONLHidesTheMarker() {
	found, _ := s.askTarget("-q", "-o", "jsonl")
	s.Empty(found)
}

func (s *attentionSuite) TestALogLevelAboveInfoHidesTheMarker() {
	s.T().Setenv("MAGUS_LOG_LEVEL", "warn")
	found, _ := s.ask()
	s.Empty(found)
}

func (s *attentionSuite) TestTheMarkerSurvivesRedaction() {
	const token = "ghp_never_print_me"
	s.T().Setenv("ATTENTION_TEST_TOKEN", token)
	resolver := testkit.EnvResolver(s.T())
	ctx := secrets.WithResolver(s.T().Context(), resolver)
	_, err := resolver.Read(ctx, "ATTENTION_TEST_TOKEN")
	s.Require().NoError(err)
	var printed bytes.Buffer
	prev := slog.Default()
	s.T().Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(secrets.NewRedactingHandler(slog.NewTextHandler(&printed, nil))))

	slog.InfoContext(ctx, token)
	_, err = jobs.EmitAttention(ctx, jobs.Location{Root: s.root}, jobs.Emission{Raise: &types.AttentionRaise{Summary: "Which flag name?"}})

	s.Require().NoError(err)
	s.NotContains(printed.String(), token)
	s.Equal([]string{s.pending()[0].Nonce}, jobs.EmittedIn(printed.String()))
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
