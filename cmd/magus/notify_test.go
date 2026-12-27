package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// attentionRequests is every request in root's session store, answered ones included.
func attentionRequests(t *testing.T, root string) []sessions.AttentionRequest {
	t.Helper()
	dir, err := sessions.Dir(root)
	require.NoError(t, err)
	fold, err := session.ReadAll(t.Context(), dir)
	require.NoError(t, err)
	return sessions.Attention(fold)
}

type notifySuite struct {
	suite.Suite
	root   string
	toasts int
}

func TestNotify(t *testing.T) { suite.Run(t, new(notifySuite)) }

func (s *notifySuite) SetupTest() {
	s.root, _ = execFixture(s.T())
	s.T().Setenv(recorder.EnvBaggage, "")
	s.toasts = 0
	prev := raiseDesktop
	s.T().Cleanup(func() { raiseDesktop = prev })
	raiseDesktop = func(context.Context, types.Event) error {
		s.toasts++
		return nil
	}
}

func (s *notifySuite) notify(body string, args ...string) string {
	var out bytes.Buffer
	s.Require().NoError(notifyCommand(s.T().Context(), s.root, strings.NewReader(body), &out, args))
	return out.String()
}

// filed is the one request the store holds, after comparing it whole with what a
// waiting message keyed on key and raised under lease files.
func (s *notifySuite) filed(key, lease string, from jobtypes.LeaseSource, message string) sessions.AttentionRequest {
	requests := attentionRequests(s.T(), s.root)
	s.Require().Len(requests, 1)
	got := requests[0]
	want := sessions.AttentionRequest{
		Invocation: got.Invocation,
		OpenedMs:   got.OpenedMs,
		Outcome:    string(types.OutcomeWaiting),
		Severity:   string(types.SeverityWarning),
		Source:     "magus/notify",
		Where:      got.Where,
		Lease:      lease,
		LeaseFrom:  from,
		Message:    message,
	}
	want.ID = sessions.RequestID(key, sessions.AttentionOpen{Source: want.Source, Where: want.Where, Message: message})
	s.Equal(want, got)
	return got
}

func (s *notifySuite) TestPlainTextOpensARequestAndPrintsItsID() {
	out := s.notify("Which flag name?\n", "--outcome", "waiting")

	req := s.filed(s.root, "", "", "Which flag name?")
	s.Contains(out, "magus: waiting for you: Which flag name?")
	s.Contains(out, fmt.Sprintf("request %s opened", req.ID))
	s.Contains(out, "magus session attention --all", "the line names where the answer is read")
}

func (s *notifySuite) TestARepeatHandsBackTheSameIDAndRaisesNoSecondToast() {
	first := s.notify("Which flag name?", "--outcome", "waiting", "--desktop")
	again := s.notify("Which flag name?", "--outcome", "waiting", "--desktop")

	req := s.filed(s.root, "", "", "Which flag name?")
	s.Contains(first, fmt.Sprintf("request %s opened", req.ID))
	s.Contains(again, fmt.Sprintf("request %s was already open", req.ID))
	s.Equal(1, s.toasts)
}

func (s *notifySuite) TestPlainTextUnderAJobIsKeyedOnThatJob() {
	s.T().Setenv(recorder.EnvBaggage, recorder.BaggageLease+"=fleet/env")
	var out string
	logged := captureStderr(s.T(), func() { out = s.notify("Which flag name?", "--outcome", "waiting") })

	req := s.filed("fleet/env", "fleet/env", jobtypes.LeaseSourceEnv, "Which flag name?")
	s.Contains(out, fmt.Sprintf("request %s opened", req.ID))
	s.NotContains(logged, "keyed on the checkout")
}

func (s *notifySuite) TestAnUnboundCallerIsToldTheCheckoutKeysItsRequest() {
	logged := captureStderr(s.T(), func() { s.notify("Which flag name?", "--outcome", "waiting") })

	s.filed(s.root, "", "", "Which flag name?")
	s.Contains(logged, "keyed on the checkout "+s.root)
}

// A host's raw hook payload is a JSON object that is no event. It keeps raising the
// notification and opens no request, as the warning it draws says.
func (s *notifySuite) TestAnIncompleteEnvelopeOpensNoRequest() {
	var out string
	logged := captureStderr(s.T(), func() {
		out = s.notify(`{"hook_event_name":"Notification","message":"needs input"}`, "--outcome", "waiting", "--desktop")
	})

	s.Empty(attentionRequests(s.T(), s.root))
	s.NotContains(out, "request ")
	s.Contains(logged, "not a complete event envelope")
	s.Contains(logged, "opens no attention request")
	s.NotContains(logged, "keyed on the checkout")
	s.Equal(1, s.toasts, "no row holds it, so the notification still fires")
}

func (s *notifySuite) TestNewsOpensNoRequestAndPrintsNoID() {
	out := s.notify("the build finished", "--outcome", "finished")

	s.Empty(attentionRequests(s.T(), s.root))
	s.Contains(out, "magus: finished: the build finished")
	s.NotContains(out, "request ")
}

func (s *notifySuite) TestEmptyTextOpensNoRequest() {
	var out string
	logged := captureStderr(s.T(), func() { out = s.notify("", "--outcome", "waiting") })

	s.Empty(attentionRequests(s.T(), s.root))
	s.NotContains(out, "request ")
	s.Contains(logged, "no attention request was opened")
}
