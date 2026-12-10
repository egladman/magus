package apitest

import (
	"bytes"
	"context"
	"net"
	"net/http"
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
	s.Less(len(New(s.T()).Socket()), 104)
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
