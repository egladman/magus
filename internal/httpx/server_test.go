package httpx

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"
)

type ServerShutdownSuite struct {
	suite.Suite
	srv      *Server
	stop     context.CancelFunc
	served   chan error
	entered  chan struct{}
	released chan struct{}
}

func TestServerShutdownSuite(t *testing.T) {
	suite.Run(t, new(ServerShutdownSuite))
}

func (s *ServerShutdownSuite) SetupTest() {
	srv, err := NewServer(netip.AddrPort{})
	s.Require().NoError(err)
	served, entered, released := make(chan error, 1), make(chan struct{}), make(chan struct{})
	s.srv, s.served, s.entered, s.released = srv, served, entered, released
	srv.Handle("/ok", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv.Handle("/slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-released
		_, _ = io.WriteString(w, "drained") // the client's body assertion catches a failed write
	}))
	ctx, cancel := context.WithCancel(context.Background())
	s.stop = cancel
	go func() { served <- srv.Serve(ctx) }()
}

func (s *ServerShutdownSuite) TearDownTest() { s.stop() }

func (s *ServerShutdownSuite) get(path string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s%s", s.srv.Addr(), path), nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

func (s *ServerShutdownSuite) TestAnUnusedConnectionDoesNotHoldShutdown() {
	conn, err := net.Dial("tcp", s.srv.Addr().String())
	s.Require().NoError(err)
	defer conn.Close()
	// Connections are accepted in order, so an answer here means conn was accepted.
	_, err = s.get("/ok")
	s.Require().NoError(err)

	s.stop()
	select {
	case err := <-s.served:
		s.Require().NoError(err)
	case <-time.After(2 * time.Second):
		s.Fail("an unused connection held shutdown")
	}
}

func (s *ServerShutdownSuite) TestARequestInAHandlerStillDrains() {
	type answer struct {
		body string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		body, err := s.get("/slow")
		got <- answer{body, err}
	}()
	<-s.entered

	s.stop()
	s.Eventually(func() bool {
		conn, err := net.Dial("tcp", s.srv.Addr().String())
		if err != nil {
			return true
		}
		_ = conn.Close() // a probe: only whether the dial succeeds matters
		return false
	}, 2*time.Second, 5*time.Millisecond, "shutdown closes the listener")
	s.Empty(s.served, "Serve waits for the request")

	close(s.released)
	a := <-got
	s.Require().NoError(a.err)
	s.Equal("drained", a.body)
	s.Require().NoError(<-s.served)
}

func (s *ServerShutdownSuite) TestAConnectionAcceptedDuringShutdownIsClosed() {
	var unused unusedConns
	unused.close()
	client, server := net.Pipe()
	defer client.Close()
	unused.track(server, http.StateNew)
	_, err := server.Write([]byte("x"))
	s.Require().ErrorIs(err, io.ErrClosedPipe)
}
