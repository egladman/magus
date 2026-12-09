package apitest

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"

	containertypes "github.com/egladman/magus/types/container"
)

// NodeKind is the kind of one path in a [Tree].
type NodeKind string

const (
	NodeFile      NodeKind = "file"
	NodeDirectory NodeKind = "directory"
	NodeSymlink   NodeKind = "symlink"
)

// Node is one path in a [Tree], with what a tar header carries for it.
type Node struct {
	Kind   NodeKind
	Mode   uint32
	UID    int
	GID    int
	Data   []byte
	Target string
	Xattrs map[string]string
}

// Tree is a container's root filesystem in memory, keyed by absolute path. A
// process function edits it in place.
type Tree struct {
	Nodes map[string]Node
}

// Server is an in-process container API on a unix socket in the test's temp
// directory. An endpoint it has not built answers 501.
type Server struct {
	socket string

	mu      sync.Mutex
	process func(*Tree, containertypes.Process) int
}

// New serves on a fresh socket until t ends.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{socket: filepath.Join(t.TempDir(), "api.sock")}
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatalf("apitest: listen on %s: %v", s.socket, err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(s.serve)}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Errorf("apitest: close: %v", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("apitest: serve: %v", err)
		}
	})
	return s
}

// Socket is the absolute path the server listens on.
func (s *Server) Socket() string { return s.socket }

// OnProcess makes fn the process every container this server starts runs: a Go
// function over the container's root filesystem that returns the exit status.
func (s *Server) OnProcess(fn func(*Tree, containertypes.Process) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.process = fn
}

// serve answers every request 501 in the container API's error shape: no
// endpoint is built yet.
func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotImplemented)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "apitest: " + r.Method + " " + r.URL.Path + " is not built yet"})
}
