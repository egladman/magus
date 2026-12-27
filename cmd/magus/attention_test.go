package main

import (
	"strings"
	"testing"

	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/stretchr/testify/suite"
)

type attentionListSuite struct {
	suite.Suite
	root string
}

func TestAttentionList(t *testing.T) { suite.Run(t, new(attentionListSuite)) }

func (s *attentionListSuite) SetupTest() {
	s.root, _ = execFixture(s.T())
}

func (s *attentionListSuite) start() session.InvocationStart {
	return session.InvocationStart{Workspace: s.root, Version: "test"}
}

// raise opens a request for message and returns its id.
func (s *attentionListSuite) raise(message string) string {
	dir, err := sessions.Dir(s.root)
	s.Require().NoError(err)
	open := sessions.AttentionOpen{Outcome: "waiting", Source: "magus/notify", Message: message}
	id, opened, err := sessions.OpenRequest(s.T().Context(), dir, "fleet/f3", open, s.start())
	s.Require().NoError(err)
	s.Require().True(opened)
	return id
}

func (s *attentionListSuite) answer(id, reason string) {
	dir, err := sessions.Dir(s.root)
	s.Require().NoError(err)
	_, err = sessions.DisposeRequest(s.T().Context(), dir, id, reason, s.start())
	s.Require().NoError(err)
}

func (s *attentionListSuite) list(args ...string) string {
	return captureStdout(s.T(), func() {
		s.Require().NoError(attentionList(s.T().Context(), s.root, args))
	})
}

func (s *attentionListSuite) TestWithoutAllAnAnsweredRequestIsNotListed() {
	waiting := s.raise("Restore the dropped call?")
	answered := s.raise("Which flag name?")
	s.answer(answered, "use --all")

	out := s.list()

	s.Contains(out, waiting)
	s.Contains(out, "1 open request(s)")
	s.NotContains(out, answered)
	s.NotContains(out, "use --all")
	s.NotContains(out, "answered")
}

func (s *attentionListSuite) TestAllListsEachAnswerBesideItsQuestion() {
	waiting := s.raise("Restore the dropped call?")
	answered := s.raise("Which flag name?")
	s.answer(answered, "use --all,\nthe person's pick")

	out := s.list("--all")

	s.Contains(out, waiting)
	s.Contains(out, "1 open request(s)")
	s.Contains(out, "1 answered request(s), oldest first:")
	s.Contains(out, answered+"  answered ")
	s.Contains(out, "raised by magus/notify, lease -")
	s.Contains(out, "  asked:  Which flag name?\n")
	s.Contains(out, "  reason: use --all, the person's pick\n", "a reason reads on one line")
}

func (s *attentionListSuite) TestAllMarksARequestDisposedWithNoReason() {
	s.answer(s.raise("Which flag name?"), "")

	s.Contains(s.list("--all"), "  reason: -\n")
}

func (s *attentionListSuite) TestAllSaysWhenNothingIsAnswered() {
	waiting := s.raise("Restore the dropped call?")

	out := s.list("--all")

	s.Contains(out, waiting)
	s.Contains(out, "no answered requests")
}

func (s *attentionListSuite) TestAllAsJSONCarriesTheReasonVerbatim() {
	waiting := s.raise("Restore the dropped call?")
	answered := s.raise("Which flag name?")
	s.answer(answered, "use --all,\nthe person's pick")

	var got attentionListOutput
	s.Require().NoError(json.Unmarshal([]byte(s.list("--all", "-o", "json")), &got))

	s.Require().Len(got.Requests, 2)
	byID := map[string]sessions.AttentionRequest{}
	for _, req := range got.Requests {
		byID[req.ID] = req
	}
	s.False(byID[waiting].Disposed)
	s.True(byID[answered].Disposed)
	s.Equal("use --all,\nthe person's pick", byID[answered].Note)

	var open attentionListOutput
	s.Require().NoError(json.Unmarshal([]byte(s.list("-o", "json")), &open))
	s.Require().Len(open.Requests, 1, "without --all the record holds the open queue alone")
	s.Equal(waiting, open.Requests[0].ID)
}

func (s *attentionListSuite) TestAllAsNamesListsEveryID() {
	waiting := s.raise("Restore the dropped call?")
	answered := s.raise("Which flag name?")
	s.answer(answered, "use --all")

	s.Equal(waiting+"\n", s.list("-o", "name"))
	s.ElementsMatch([]string{waiting, answered}, strings.Fields(s.list("--all", "-o", "name")))
}

// -q asks whether anyone is waiting, and an answered request waits on nobody.
func (s *attentionListSuite) TestQuietCountsOnlyOpenRequestsUnderAll() {
	s.answer(s.raise("Which flag name?"), "use --all")

	err := attentionList(s.T().Context(), s.root, []string{"-q", "--all"})

	s.Require().Error(err)
	s.Equal(exit.Failure, exit.Code(err))
	s.True(exit.AlreadyReported(err))
}
