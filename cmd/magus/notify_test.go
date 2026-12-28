package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// attentionRequests is every request in root's session store, closed ones included.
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

const waitingEnvelope = `{"outcome":"waiting","source":{"kind":"agent","sub":"claude","id":"sess-1"},"message":"needs a decision"}`

func (s *notifySuite) TestAnEnvelopeWithASourceIDOpensOneRequest() {
	s.notify(waitingEnvelope, "--desktop")
	s.notify(waitingEnvelope, "--desktop")

	requests := attentionRequests(s.T(), s.root)
	s.Require().Len(requests, 1)
	want := sessions.RequestID("sess-1", sessions.AttentionOpen{Source: "agent/claude", Where: requests[0].Where, Message: "needs a decision"})
	s.Equal(want, requests[0].ID)
	s.Equal(1, s.toasts, "a repeat of a held request raises no second notification")
}

// Anyone can type the command, so an envelope naming a session proves nothing.
func (s *notifySuite) TestNotifyIsNeverVerified() {
	s.notify(waitingEnvelope)

	requests := attentionRequests(s.T(), s.root)
	s.Require().Len(requests, 1)
	s.True(requests[0].Origin.Unverified)
}

// A hook's event keys its request on source.id. Plain text has none, so it raises the
// notification and opens nothing.
func (s *notifySuite) TestPlainTextOpensNoRequestAndSaysWhy() {
	var out string
	logged := captureStderr(s.T(), func() { out = s.notify("needs a decision", "--outcome", "waiting", "--desktop") })

	s.Empty(attentionRequests(s.T(), s.root))
	s.Contains(out, "magus: waiting for you: needs a decision")
	s.Contains(logged, "no source.id")
	s.Contains(logged, "wrapper", "the note names who has to send it")
	s.Equal(1, s.toasts, "no row holds it, so the notification still fires")
}

func (s *notifySuite) TestAnEnvelopeWithoutASourceIDOpensNoRequest() {
	logged := captureStderr(s.T(), func() {
		s.notify(`{"outcome":"permission","source":{"kind":"agent"},"message":"needs approval"}`)
	})

	s.Empty(attentionRequests(s.T(), s.root))
	s.Contains(logged, "no source.id")
}

func (s *notifySuite) TestNewsOpensNoRequestAndWarnsOfNothing() {
	var out string
	logged := captureStderr(s.T(), func() { out = s.notify("the build finished", "--outcome", "finished") })

	s.Empty(attentionRequests(s.T(), s.root))
	s.Contains(out, "magus: finished: the build finished")
	s.NotContains(logged, "source.id")
}
