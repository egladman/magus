package std

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/suite"
)

type RuntimeSuite struct {
	suite.Suite
}

func TestRuntime(t *testing.T) { suite.Run(t, new(RuntimeSuite)) }

func (s *RuntimeSuite) TestMissingRuntimeRefused() {
	_, err := ContextRuntime(s.T().Context())
	s.Require().ErrorIs(err, ErrNoRuntime)
	s.Contains(err.Error(), "std.WithRuntime")
	s.Contains(err.Error(), "session start")
}

func (s *RuntimeSuite) TestWithRuntimeRoundTrips() {
	want := Direct()
	got, err := ContextRuntime(WithRuntime(s.T().Context(), want))
	s.Require().NoError(err)
	s.Equal(want, got)
}

func (s *RuntimeSuite) TestNilPolicyRefused() {
	rt := Direct()
	rt.Policy = nil
	s.assertRefused("Policy", rt.CheckRead("a"))
	s.assertRefused("Policy", rt.CheckWrite("a"))
	allowed, err := rt.AllowsEnv("HOME")
	s.False(allowed)
	s.assertRefused("Policy", err)
	base, err := rt.TempBase()
	s.Empty(base)
	s.assertRefused("Policy", err)
	s.assertRefused("Policy", rt.Denied(s.T().Context(), "fs.read", "a"))
	s.assertRefused("Policy", rt.EnvWithheld(s.T().Context(), "HOME"))
}

func (s *RuntimeSuite) TestNilRunnerRefused() {
	rt := Direct()
	rt.Runner = nil
	_, err := rt.Exec(s.T().Context(), ExecRequest{Argv: []string{"true"}})
	s.assertRefused("Runner", err)
	path, err := rt.LookPath(s.T().Context(), "true")
	s.Empty(path)
	s.assertRefused("Runner", err)
}

func (s *RuntimeSuite) TestNilLimiterRefused() {
	rt := Direct()
	rt.Limiter = nil
	release, err := rt.Acquire(s.T().Context(), 1)
	s.Nil(release)
	s.assertRefused("Limiter", err)
}

func (s *RuntimeSuite) TestNilNetworkRefused() {
	rt := Direct()
	rt.Network = nil
	client, err := rt.Client(http.DefaultClient)
	s.Nil(client)
	s.assertRefused("Network", err)
	offline, err := rt.Offline()
	s.False(offline)
	s.assertRefused("Network", err)
}

func (s *RuntimeSuite) TestNilTerminalRefused() {
	interactive, err := Direct().Interactive(s.T().Context())
	s.False(interactive)
	s.assertRefused("Terminal", err)
}

func (s *RuntimeSuite) TestNilProgressRefused() {
	s.assertRefused("Progress", Direct().Report(s.T().Context(), 1, 2))
}

func (s *RuntimeSuite) TestNilOverwriteRefused() {
	rt := Direct()
	rt.Overwrite = nil
	s.assertRefused("Overwrite", rt.CheckOverwrite(s.T().Context(), "a"))
}

func (s *RuntimeSuite) TestDirectRunsTrue() {
	reply, err := Direct().Exec(s.T().Context(), ExecRequest{Argv: []string{"true"}})
	s.Require().NoError(err)
	s.Equal(0, reply.ExitCode)
	s.Positive(reply.Duration)
}

func (s *RuntimeSuite) assertRefused(field string, err error) {
	s.Require().Error(err)
	s.Contains(err.Error(), fmt.Sprintf("the host supplied no %s,", field))
}
