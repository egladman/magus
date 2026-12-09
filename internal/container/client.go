package container

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"

	containertypes "github.com/egladman/magus/types/container"
)

// errNotBuilt is what every request the first slice has not built refuses with.
var errNotBuilt = errors.New("not built yet")

// notBuilt names op in the refusal so a caller sees which request it reached.
func notBuilt(op string) error { return fmt.Errorf("container: %s: %w", op, errNotBuilt) }

// Client speaks the container API over a unix socket with net/http.
// It holds no state but the socket, so it is safe for concurrent use.
type Client struct {
	socket string
	http   *http.Client
}

// NewClient builds a Client for the unix socket at socket, an absolute path.
// It does not dial: the first request does.
func NewClient(socket string) (*Client, error) {
	if socket == "" {
		return nil, errors.New("container: the container API socket path is empty")
	}
	if !filepath.IsAbs(socket) {
		return nil, fmt.Errorf("container: the container API socket %q is not an absolute path", socket)
	}
	dialer := &net.Dialer{}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{socket: socket, http: &http.Client{Transport: transport}}, nil
}

// Socket is the path the Client dials.
func (c *Client) Socket() string { return c.socket }

// Version is what answered at the socket.
type Version struct {
	Name         string
	Version      string
	APIVersion   string
	OS           string
	Architecture string
}

// ChangeKind is how a process touched a path, as the changes request reports it.
type ChangeKind string

const (
	ChangeModified ChangeKind = "modified"
	ChangeAdded    ChangeKind = "added"
	ChangeDeleted  ChangeKind = "deleted"
)

// Change is one path the changes request lists.
type Change struct {
	Path string
	Kind ChangeKind
}

// Version asks the container API what it is.
func (c *Client) Version(ctx context.Context) (Version, error) {
	return Version{}, notBuilt("version")
}

// Load sends an image tar, as a layout writes it, to the container API.
func (c *Client) Load(ctx context.Context, image io.Reader) error {
	return notBuilt("load")
}

// Create makes a stopped container from image for call, and returns its id.
func (c *Client) Create(ctx context.Context, image string, call containertypes.Call) (string, error) {
	return "", notBuilt("create")
}

// Start starts the container id.
func (c *Client) Start(ctx context.Context, id string) error {
	return notBuilt("start")
}

// Wait blocks until the container id stops and returns its exit status.
func (c *Client) Wait(ctx context.Context, id string) (int, error) {
	return 0, notBuilt("wait")
}

// Logs streams the container id's output. The caller closes it.
func (c *Client) Logs(ctx context.Context, id string) (io.ReadCloser, error) {
	return nil, notBuilt("logs")
}

// Changes lists the paths the process in the stopped container id touched.
func (c *Client) Changes(ctx context.Context, id string) ([]Change, error) {
	return nil, notBuilt("changes")
}

// Export streams the stopped container id's root filesystem as one tar. The
// caller closes it.
func (c *Client) Export(ctx context.Context, id string) (io.ReadCloser, error) {
	return nil, notBuilt("export")
}

// Remove removes the container id.
func (c *Client) Remove(ctx context.Context, id string) error {
	return notBuilt("remove")
}
