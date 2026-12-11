package apitest

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egladman/magus/libs/codec/json"
	containertypes "github.com/egladman/magus/types/container"
)

// APIVersion is the version /version reports. Every other request must carry it
// as a /v<version> prefix, so a client that hardcodes another one fails here.
const APIVersion = "1.43"

// NodeKind is the kind of one path in a [Tree].
type NodeKind string

const (
	NodeFile      NodeKind = "file"
	NodeDirectory NodeKind = "directory"
	NodeSymlink   NodeKind = "symlink"
	// NodeHardLink names another path in Target.
	NodeHardLink NodeKind = "hardlink"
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
// process function edits it in place. What it appends to Output is the
// container's log.
type Tree struct {
	Nodes  map[string]Node
	Output []byte
}

// Created is what one create request carried.
type Created struct {
	Name    string
	Image   string
	Process containertypes.Process
	Network string
	Mounts  []Mount
}

// Mount is one HostConfig.Mounts member a create request carried.
type Mount struct {
	Type     string
	Source   string
	Target   string
	ReadOnly bool
}

// Server is an in-process container API on a unix socket. It serves /version,
// images/load, image delete and the container create, start, wait, inspect, logs,
// changes, export and delete requests. An endpoint it has not built answers 501.
// Like Docker's classic store, it names a loaded image by its config digest and
// its ref.name, never by its manifest digest.
type Server struct {
	socket string

	mu         sync.Mutex
	process    func(*Tree, containertypes.Process) int
	images     map[string]*Tree
	imageIDs   map[string]string
	boxes      map[string]*box
	names      map[string]string
	created    []Created
	loadedSize int64
}

type box struct {
	image   string
	process containertypes.Process
	orig    *Tree
	cur     *Tree
	started bool
	status  int
}

// socketLimit is the longest unix socket path macOS binds: sun_path holds 104
// bytes with the closing NUL. Linux holds 108, so a path that fits here fits there.
const socketLimit = 103

// New serves on a fresh socket until t ends. The socket sits in a short
// directory under os.TempDir, or under /tmp when os.TempDir is too deep for
// socketLimit. t.TempDir names the test, so it is always too deep.
func New(t testing.TB) *Server {
	t.Helper()
	socket, err := shortSocket(os.TempDir(), "/tmp")
	if err != nil {
		t.Fatalf("%v", err)
	}
	if !strings.HasPrefix(socket, os.TempDir()) {
		t.Logf("apitest: %s is too deep for a unix socket; serving at %s", os.TempDir(), socket)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(socket)) }) // a leftover temp dir fails no test
	s := &Server{
		socket:   socket,
		images:   map[string]*Tree{},
		imageIDs: map[string]string{},
		boxes:    map[string]*box{},
		names:    map[string]string{},
	}
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatalf("apitest: listen on %s: %v", s.socket, err)
	}
	srv := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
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

// shortSocket makes a directory under the first of roots where api.sock fits
// socketLimit and answers that socket path. It fails naming every path it
// tried when none fits, so a deep root fails here and not as a bind error.
func shortSocket(roots ...string) (string, error) {
	var tried []string
	for _, root := range roots {
		dir, err := os.MkdirTemp(root, "apit")
		if err != nil {
			tried = append(tried, err.Error())
			continue
		}
		socket := filepath.Join(dir, "api.sock")
		if len(socket) <= socketLimit {
			return socket, nil
		}
		_ = os.Remove(dir) // a leftover empty dir fails no test
		tried = append(tried, fmt.Sprintf("%s is %d bytes", socket, len(socket)))
	}
	return "", fmt.Errorf("apitest: no unix socket path fits %d bytes: %s", socketLimit, strings.Join(tried, "; "))
}

// OnProcess makes fn the process every container this server starts runs: a Go
// function over the container's root filesystem that returns the exit status.
func (s *Server) OnProcess(fn func(*Tree, containertypes.Process) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.process = fn
}

// Created lists the create requests the server has answered, oldest first.
func (s *Server) Created() []Created {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Created(nil), s.created...)
}

// Loaded is how many bytes of image tars the server has read.
func (s *Server) Loaded() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadedSize
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.unbuilt)
	mux.HandleFunc("GET /version", s.version)
	mux.HandleFunc("POST /{ver}/images/load", s.versioned(s.load))
	mux.HandleFunc("POST /{ver}/containers/create", s.versioned(s.create))
	mux.HandleFunc("POST /{ver}/containers/{id}/start", s.versioned(s.start))
	mux.HandleFunc("POST /{ver}/containers/{id}/wait", s.versioned(s.wait))
	mux.HandleFunc("GET /{ver}/containers/{id}/logs", s.versioned(s.logs))
	mux.HandleFunc("GET /{ver}/containers/{id}/changes", s.versioned(s.changes))
	mux.HandleFunc("GET /{ver}/containers/{id}/export", s.versioned(s.export))
	mux.HandleFunc("GET /{ver}/containers/{id}/json", s.versioned(s.inspect))
	mux.HandleFunc("DELETE /{ver}/containers/{id}", s.versioned(s.remove))
	mux.HandleFunc("DELETE /{ver}/images/{ref}", s.versioned(s.removeImage))
	return mux
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the status is sent; a client gone mid-body has nothing to hear
}

func fail(w http.ResponseWriter, status int, format string, args ...any) {
	reply(w, status, map[string]string{"message": fmt.Sprintf(format, args...)})
}

func (s *Server) unbuilt(w http.ResponseWriter, r *http.Request) {
	fail(w, http.StatusNotImplemented, "apitest: %s %s is not built yet", r.Method, r.URL.Path)
}

func (s *Server) versioned(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if v := r.PathValue("ver"); v != "v"+APIVersion {
			fail(w, http.StatusBadRequest, "apitest: client version %s is not the server's %s", v, APIVersion)
			return
		}
		h(w, r)
	}
}

func (s *Server) version(w http.ResponseWriter, _ *http.Request) {
	reply(w, http.StatusOK, map[string]any{
		"Version": "apitest", "ApiVersion": APIVersion, "MinAPIVersion": "1.24",
		"Os": "linux", "Arch": "amd64",
		"Platform": map[string]string{"Name": "apitest"},
	})
}

func (s *Server) load(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		fail(w, http.StatusBadRequest, "apitest: read body: %v", err)
		return
	}
	imgs, err := loadLayout(bytes.NewReader(body))
	if err != nil {
		reply(w, http.StatusOK, map[string]any{"errorDetail": map[string]string{"message": err.Error()}, "error": err.Error()})
		return
	}
	s.mu.Lock()
	s.loadedSize += int64(len(body))
	var lines []map[string]string
	for _, img := range imgs {
		for _, name := range img.names {
			s.images[name] = img.tree
			s.imageIDs[name] = img.id
		}
		lines = append(lines, map[string]string{"stream": fmt.Sprintf("Loaded image ID: %s\n", img.id)})
		for _, name := range img.names[1:] {
			lines = append(lines, map[string]string{"stream": fmt.Sprintf("Loaded image: %s\n", name)})
		}
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for _, line := range lines {
		_ = enc.Encode(line) // the status is sent; a client gone mid-body has nothing to hear
	}
}

type createBody struct {
	Image      string
	Entrypoint []string
	Cmd        []string
	Env        []string
	WorkingDir string
	User       string
	HostConfig struct {
		NetworkMode string
		Mounts      []Mount
	}
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var b createBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		fail(w, http.StatusBadRequest, "apitest: create body: %v", err)
		return
	}
	if b.Entrypoint == nil || len(b.Entrypoint) > 0 {
		fail(w, http.StatusBadRequest, "apitest: create must send an empty Entrypoint list, got %q", b.Entrypoint)
		return
	}
	p := containertypes.Process{Args: b.Cmd, Cwd: b.WorkingDir}
	if len(b.Env) > 0 {
		p.Env = map[string]string{}
		for _, kv := range b.Env {
			k, v, _ := strings.Cut(kv, "=")
			p.Env[k] = v
		}
	}
	if b.User != "" {
		u, g, _ := strings.Cut(b.User, ":")
		uid, uerr := strconv.Atoi(u)
		gid, gerr := strconv.Atoi(g)
		if uerr != nil || gerr != nil {
			fail(w, http.StatusBadRequest, "apitest: user %q is not uid:gid", b.User)
			return
		}
		p.User = containertypes.User{UID: uid, GID: gid}
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		fail(w, http.StatusInternalServerError, "apitest: id: %v", err)
		return
	}
	id := hex.EncodeToString(raw[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	img, ok := s.images[b.Image]
	if !ok {
		fail(w, http.StatusNotFound, "No such image: %s", b.Image)
		return
	}
	name := r.URL.Query().Get("name")
	if _, taken := s.names[name]; name != "" && taken {
		fail(w, http.StatusConflict, "Conflict. The container name %q is already in use", "/"+name)
		return
	}
	if name != "" {
		s.names[name] = id
	}
	s.boxes[id] = &box{image: s.imageIDs[b.Image], process: p, orig: img.Clone(), cur: img.Clone()}
	s.created = append(s.created, Created{Name: name, Image: b.Image, Process: p, Network: b.HostConfig.NetworkMode, Mounts: b.HostConfig.Mounts})
	reply(w, http.StatusCreated, map[string]any{"Id": id, "Warnings": []string{}})
}

// boxID is the id the request's {id} names, an id or a container name. The
// caller holds s.mu.
func (s *Server) boxID(r *http.Request) string {
	id := r.PathValue("id")
	if named, ok := s.names[id]; ok {
		return named
	}
	return id
}

func (s *Server) box(w http.ResponseWriter, r *http.Request) (*box, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.boxID(r)
	b, ok := s.boxes[id]
	if !ok {
		fail(w, http.StatusNotFound, "No such container: %s", id)
	}
	return b, ok
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	b, ok := s.box(w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case b.started:
		w.WriteHeader(http.StatusNotModified)
	case s.process == nil:
		fail(w, http.StatusInternalServerError, "apitest: no OnProcess function is set")
	default:
		b.started = true
		b.status = s.process(b.cur, b.process)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) wait(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.box(w, r); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		reply(w, http.StatusOK, map[string]int{"StatusCode": b.status})
	}
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	b, ok := s.box(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
	w.WriteHeader(http.StatusOK)
	if len(b.cur.Output) == 0 {
		return
	}
	var head [8]byte
	head[0] = 1
	binary.BigEndian.PutUint32(head[4:], uint32(len(b.cur.Output)))
	_, _ = w.Write(head[:])      // the status is sent; a client gone mid-body has nothing to hear
	_, _ = w.Write(b.cur.Output) // the status is sent; a client gone mid-body has nothing to hear
}

func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	b, ok := s.box(w, r)
	if !ok {
		return
	}
	out := []map[string]any{}
	for _, c := range b.cur.changesFrom(b.orig) {
		out = append(out, map[string]any{"Path": c.Path, "Kind": c.Kind})
	}
	reply(w, http.StatusOK, out)
}

func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	b, ok := s.box(w, r)
	if !ok {
		return
	}
	var buf bytes.Buffer
	if err := b.cur.writeTar(&buf); err != nil {
		fail(w, http.StatusInternalServerError, "apitest: export: %v", err)
		return
	}
	w.Header().Set("Content-Type", "application/x-tar")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes()) // the status is sent; a client gone mid-body has nothing to hear
}

func (s *Server) inspect(w http.ResponseWriter, r *http.Request) {
	if b, ok := s.box(w, r); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		reply(w, http.StatusOK, map[string]string{"Id": s.boxID(r), "Image": b.image})
	}
}

func (s *Server) removeImage(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := r.PathValue("ref")
	id, ok := s.imageIDs[ref]
	if !ok {
		fail(w, http.StatusNotFound, "No such image: %s", ref)
		return
	}
	for boxID, b := range s.boxes {
		if b.image == id {
			fail(w, http.StatusConflict, "conflict: unable to delete %s - image is being used by container %s", ref, boxID)
			return
		}
	}
	for name, named := range s.imageIDs {
		if named == id {
			delete(s.imageIDs, name)
			delete(s.images, name)
		}
	}
	w.WriteHeader(http.StatusOK)
}

// remove refuses a request without force=1 and v=1: without them Docker leaves a
// running container and an image's anonymous volumes behind.
func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query(); q.Get("force") != "1" || q.Get("v") != "1" {
		fail(w, http.StatusBadRequest, "apitest: remove must send force=1 and v=1, got %q", r.URL.RawQuery)
		return
	}
	if _, ok := s.box(w, r); !ok {
		return
	}
	s.mu.Lock()
	id := s.boxID(r)
	delete(s.boxes, id)
	for name, named := range s.names {
		if named == id {
			delete(s.names, name)
		}
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}
