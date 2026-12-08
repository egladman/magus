package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/queue/types"
)

type githubAuthSuite struct {
	suite.Suite
	p     *Script
	calls int
}

func TestGitHubCLIAuth(t *testing.T) { suite.Run(t, new(githubAuthSuite)) }

func (s *githubAuthSuite) SetupTest() {
	s.calls = 0
	t := s.T()
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("MERGEQUEUE_TOKEN", "")
	t.Setenv("MERGEQUEUE_GITHUB_AUTH", "gh")
	t.Setenv("GITHUB_API_URL", "")
	p, err := Open(t.Context(), "github")
	s.Require().NoError(err)
	s.p = p
	t.Cleanup(func() { _ = p.Close() })
	p.ghAuth = func(context.Context) (string, error) {
		s.calls++
		return "local-test-credential", nil
	}
}

type githubReadTransport func(*http.Request) (*http.Response, error)

func (f githubReadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (s *githubAuthSuite) checkRead(want string) {
	old := client
	s.T().Cleanup(func() { client = old })
	requests := 0
	client = &http.Client{Transport: githubReadTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		s.Equal("api.github.com", req.URL.Host)
		s.Equal("Bearer "+want, req.Header.Get("Authorization"))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]")), Header: make(http.Header)}, nil
	})}
	_, err := s.p.ListChanges(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: "https://github.com/acme/widgets"})
	s.Require().NoError(err)
	s.Positive(requests)
}

func (s *githubAuthSuite) TestListingUsesOneCredential() {
	s.checkRead("local-test-credential")
	s.Equal(1, s.calls)
}

func (s *githubAuthSuite) TestExplicitTokenWins() {
	s.T().Setenv("GITHUB_TOKEN", "explicit")
	s.checkRead("explicit")
	s.Zero(s.calls)
}

func (s *githubAuthSuite) TestWriteRequiresAppCredential() {
	err := s.p.PostStatus(s.T().Context(), widgets, headA, types.CommitStatus{Context: "merge-queue", State: types.StateSuccess})
	s.ErrorContains(err, "post_status writes, and needs MERGEQUEUE_TOKEN")
	s.Zero(s.calls)
}

func (s *githubAuthSuite) TestAPIOverrideCannotReceiveCredential() {
	s.T().Setenv("GITHUB_API_URL", "https://elsewhere.example")
	_, err := s.p.ListChanges(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: "https://elsewhere.example/acme/widgets"})
	s.ErrorContains(err, "CLI authentication requires")
	s.Zero(s.calls)
}

func (s *githubAuthSuite) TestNoImplicitCLI() {
	s.T().Setenv("MERGEQUEUE_GITHUB_AUTH", "")
	_, err := s.p.ListChanges(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: "https://github.com/acme/widgets"})
	s.ErrorContains(err, "MERGEQUEUE_GITHUB_AUTH=gh")
	s.Zero(s.calls)
}

func (s *githubAuthSuite) TestLookupFailureStopsRequest() {
	s.p.ghAuth = func(context.Context) (string, error) { return "", errors.New("lookup failed") }
	_, err := s.p.ListChanges(s.T().Context(), types.ListQuery{Base: "main", RemoteURL: "https://github.com/acme/widgets"})
	s.ErrorContains(err, "lookup failed")
}
