package apitest

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type ServerSuite struct{ suite.Suite }

func TestServerSuite(t *testing.T) { suite.Run(t, new(ServerSuite)) }

func (s *ServerSuite) status(srv *Server, method, path string) int {
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", srv.Socket())
		},
	}}
	req, err := http.NewRequestWithContext(s.T().Context(), method, "http://container-api"+path, http.NoBody)
	s.Require().NoError(err)
	resp, err := client.Do(req)
	s.Require().NoError(err)
	s.Require().NoError(resp.Body.Close())
	return resp.StatusCode
}

func (s *ServerSuite) TestSocketPathFitsMacOSLimit() {
	s.LessOrEqual(len(New(s.T()).Socket()), socketLimit)
}

// deepRoot is a directory whose socket path passes socketLimit, like a CI
// runner's temporary root under its checkout.
func (s *ServerSuite) deepRoot() string {
	root := filepath.Join(s.T().TempDir(), strings.Repeat("d", socketLimit))
	s.Require().NoError(os.Mkdir(root, 0o700))
	return root
}

func (s *ServerSuite) TestADeepRootServesThroughAnFdAliasOnLinux() {
	if runtime.GOOS != "linux" {
		s.T().Skip("only Linux names a directory through /proc/self/fd")
	}
	root := s.deepRoot()
	dir, err := newSocketDir(root)
	s.Require().NoError(err)
	s.T().Cleanup(dir.Close)
	s.LessOrEqual(len(dir.socket), socketLimit)
	ln, err := net.Listen("unix", dir.socket)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = ln.Close() })
	s.FileExists(filepath.Join(dir.dir, "api.sock"))
	s.True(strings.HasPrefix(dir.dir, root), dir.dir)
}

func (s *ServerSuite) TestADeepRootFailsNamingTheLimitOffLinux() {
	if runtime.GOOS == "linux" {
		s.T().Skip("Linux serves a deep root through an fd alias")
	}
	_, err := newSocketDir(s.deepRoot())
	s.ErrorContains(err, "no unix socket path fits 103 bytes")
}

func (s *ServerSuite) TestRequestsNeedTheReportedVersion() {
	srv := New(s.T())
	s.Equal(http.StatusOK, s.status(srv, http.MethodGet, "/version"))
	s.Equal(http.StatusBadRequest, s.status(srv, http.MethodPost, "/v1.1/containers/create"))
	s.Equal(http.StatusNotImplemented, s.status(srv, http.MethodPost, "/containers/create"), "an unversioned path is not built")
	s.Equal(http.StatusNotImplemented, s.status(srv, http.MethodGet, "/v"+APIVersion+"/networks"))
	s.Equal(http.StatusNotFound, s.status(srv, http.MethodGet, "/v"+APIVersion+"/containers/none/changes"))
}

func (s *ServerSuite) TestLayersApplyWhiteouts() {
	base := &Tree{Nodes: map[string]Node{
		"/a":   {Kind: NodeDirectory, Mode: 0o755},
		"/a/x": {Kind: NodeFile, Mode: 0o644, Data: []byte("x")},
		"/b":   {Kind: NodeDirectory, Mode: 0o755},
		"/b/y": {Kind: NodeFile, Mode: 0o644, Data: []byte("y")},
		"/c":   {Kind: NodeFile, Mode: 0o644},
	}}
	var layer bytes.Buffer
	upper := &Tree{Nodes: map[string]Node{
		"/a/.wh.x":        {Kind: NodeFile, Mode: 0o644},
		"/b/.wh..wh..opq": {Kind: NodeFile, Mode: 0o644},
		"/b/z":            {Kind: NodeFile, Mode: 0o644, Data: []byte("z")},
	}}
	s.Require().NoError(upper.writeTar(&layer))
	got := base.Clone()
	s.Require().NoError(got.applyLayer(&layer))
	s.NotContains(got.Nodes, "/a/x")
	s.NotContains(got.Nodes, "/b/y")
	s.Contains(got.Nodes, "/b/z")
	s.Contains(base.Nodes, "/a/x", "Clone keeps the image apart from the container")
	s.Equal([]change{{"/a", changeModified}, {"/a/x", changeDeleted}, {"/b", changeModified}, {"/b/y", changeDeleted}, {"/b/z", changeAdded}},
		got.changesFrom(base))
}
