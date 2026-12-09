package apitest

import (
	"context"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/suite"

	containertypes "github.com/egladman/magus/types/container"
)

type ServerSuite struct{ suite.Suite }

func TestServerSuite(t *testing.T) { suite.Run(t, new(ServerSuite)) }

func (s *ServerSuite) TestServerRunsAProcessAsAFunction() {
	srv := New(s.T())
	ran := false
	srv.OnProcess(func(*Tree, containertypes.Process) int {
		ran = true
		return 0
	})
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", srv.Socket())
		},
	}}
	for _, path := range []string{"/version", "/containers/create", "/containers/x/start"} {
		req, err := http.NewRequestWithContext(s.T().Context(), http.MethodPost, "http://container-api"+path, http.NoBody)
		s.Require().NoError(err)
		resp, err := client.Do(req)
		s.Require().NoError(err)
		s.Require().NoError(resp.Body.Close())
		s.Equal(http.StatusNotImplemented, resp.StatusCode, path)
	}
	s.False(ran, "no endpoint that starts a process is built")
}
