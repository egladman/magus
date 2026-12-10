package container

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/libs/codec/json"
	containertypes "github.com/egladman/magus/types/container"
)

// APIError is a non-2xx answer from the container API.
type APIError struct {
	Op      string
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("container: %s: the container API answered %d: %s", e.Op, e.Status, e.Message)
}

// Client speaks the container API over a unix socket with net/http. It is safe
// for concurrent use. Every request but the first names the API version the
// server reported, never one built in.
type Client struct {
	socket string
	http   *http.Client

	mu      sync.Mutex
	version string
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

const hostName = "http://container-api"

// request sends one request and refuses a status outside 2xx. The caller closes
// the body of a nil-error response.
func (c *Client) request(ctx context.Context, op, method, path string, query url.Values, body io.Reader, contentType string) (*http.Response, error) {
	target := hostName + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("container: %s: %w", op, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("container: %s: %w", op, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	var msg struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Message == "" {
		msg.Message = strings.TrimSpace(string(raw))
	}
	return nil, &APIError{Op: op, Status: resp.StatusCode, Message: msg.Message}
}

// versioned sends a request under the /v<version> prefix the server reported,
// asking /version first when none is known yet.
func (c *Client) versioned(ctx context.Context, op, method, path string, query url.Values, body io.Reader, contentType string) (*http.Response, error) {
	c.mu.Lock()
	v := c.version
	c.mu.Unlock()
	if v == "" {
		got, err := c.Version(ctx)
		if err != nil {
			return nil, err
		}
		v = got.APIVersion
	}
	return c.request(ctx, op, method, fmt.Sprintf("/v%s%s", v, path), query, body, contentType)
}

// Version asks the container API what it is, and keeps the API version it
// reports for every later request.
func (c *Client) Version(ctx context.Context) (Version, error) {
	resp, err := c.request(ctx, "version", http.MethodGet, "/version", nil, nil, "")
	if err != nil {
		return Version{}, err
	}
	defer resp.Body.Close()
	var raw struct {
		Version    string
		APIVersion string `json:"ApiVersion"`
		OS         string `json:"Os"`
		Arch       string
		Platform   struct{ Name string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return Version{}, fmt.Errorf("container: version: %w", err)
	}
	if raw.APIVersion == "" {
		return Version{}, errors.New("container: version: the container API reported no ApiVersion")
	}
	c.mu.Lock()
	c.version = raw.APIVersion
	c.mu.Unlock()
	return Version{Name: raw.Platform.Name, Version: raw.Version, APIVersion: raw.APIVersion, OS: raw.OS, Architecture: raw.Arch}, nil
}

// Load sends an image tar, as a layout writes it, to the container API, and returns
// the image ID the API reports. An answer naming no ID is refused: removing by a
// name would delete whatever image holds that name.
func (c *Client) Load(ctx context.Context, image io.Reader) (string, error) {
	resp, err := c.versioned(ctx, "load", http.MethodPost, "/images/load", url.Values{"quiet": {"1"}}, image, "application/x-tar")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var id string
	var names []string
	dec := json.NewDecoder(resp.Body)
	for {
		var line struct {
			Stream string `json:"stream"`
			Error  string `json:"error"`
		}
		if err := dec.Decode(&line); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return "", fmt.Errorf("container: load: %w", err)
		}
		if line.Error != "" {
			return "", fmt.Errorf("container: load: %s", line.Error)
		}
		msg := strings.TrimSpace(line.Stream)
		if v, ok := strings.CutPrefix(msg, "Loaded image ID: "); ok && id == "" {
			id = v
		} else if v, ok := strings.CutPrefix(msg, "Loaded image: "); ok {
			names = append(names, v)
		}
	}
	switch {
	case id != "":
		return id, nil
	case len(names) > 0:
		return "", fmt.Errorf("container: load: the container API named the loaded image %s but reported no image ID", strings.Join(names, ", "))
	default:
		return "", errors.New("container: load: the container API reported no loaded image")
	}
}

// RemoveImage removes the image ref, an ID or a reference. The API refuses an
// image a container still uses.
func (c *Client) RemoveImage(ctx context.Context, ref string) error {
	resp, err := c.versioned(ctx, "remove image", http.MethodDelete, "/images/"+ref, nil, nil, "")
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// containerImage is the ID of the image the container id was made from.
func (c *Client) containerImage(ctx context.Context, id string) (string, error) {
	resp, err := c.versioned(ctx, "inspect", http.MethodGet, fmt.Sprintf("/containers/%s/json", id), nil, nil, "")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct{ Image string }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("container: inspect: %w", err)
	}
	return out.Image, nil
}

// mount is one HostConfig.Mounts member. Type is the API's own word: a bind for a
// workspace mount, a volume for a persistent directory.
type mount struct {
	Type     string `json:"Type"`
	Source   string `json:"Source"`
	Target   string `json:"Target"`
	ReadOnly bool   `json:"ReadOnly,omitempty"`
}

type hostConfig struct {
	NetworkMode string  `json:"NetworkMode"`
	Mounts      []mount `json:"Mounts,omitempty"`
}

type createBody struct {
	Image string `json:"Image"`
	// Entrypoint is sent as an empty list, never left out, so the image's own
	// entrypoint does not run in front of Cmd.
	Entrypoint   []string   `json:"Entrypoint"`
	Cmd          []string   `json:"Cmd"`
	Env          []string   `json:"Env,omitempty"`
	WorkingDir   string     `json:"WorkingDir,omitempty"`
	User         string     `json:"User"`
	AttachStdout bool       `json:"AttachStdout"`
	AttachStderr bool       `json:"AttachStderr"`
	HostConfig   hostConfig `json:"HostConfig"`
}

// Create makes a stopped container from image for call, and returns its id. A
// name other than "" names the container, and the API refuses a name a container
// already holds. The call's network must be named, and its args must not be empty.
// Each mount's Source must already be an absolute host path, which the container
// API needs.
func (c *Client) Create(ctx context.Context, name, image string, call containertypes.Call) (string, error) {
	if err := call.Network.Check(); err != nil {
		return "", err
	}
	p := call.Process
	if len(p.Args) == 0 {
		return "", errors.New("container: create: the process has no args")
	}
	body := createBody{
		Image: image, Entrypoint: []string{}, Cmd: p.Args, WorkingDir: p.Cwd,
		User:         fmt.Sprintf("%d:%d", p.User.UID, p.User.GID),
		AttachStdout: true, AttachStderr: true,
		HostConfig: hostConfig{NetworkMode: "none"},
	}
	if call.Network == containertypes.NetworkEgress {
		body.HostConfig.NetworkMode = "bridge"
	}
	for _, k := range slices.Sorted(maps.Keys(p.Env)) {
		body.Env = append(body.Env, fmt.Sprintf("%s=%s", k, p.Env[k]))
	}
	for _, m := range call.Mounts {
		body.HostConfig.Mounts = append(body.HostConfig.Mounts, mount{Type: "bind", Source: m.Source, Target: m.Destination, ReadOnly: true})
	}
	for _, d := range call.PersistentDirs {
		body.HostConfig.Mounts = append(body.HostConfig.Mounts, mount{Type: "volume", Source: "magus-" + d.Name, Target: d.Destination})
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("container: create: %w", err)
	}
	var query url.Values
	if name != "" {
		query = url.Values{"name": {name}}
	}
	resp, err := c.versioned(ctx, "create", http.MethodPost, "/containers/create", query, bytes.NewReader(raw), "application/json")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("container: create: %w", err)
	}
	if out.ID == "" {
		return "", errors.New("container: create: the container API returned no id")
	}
	return out.ID, nil
}

// Start starts the container id.
func (c *Client) Start(ctx context.Context, id string) error {
	resp, err := c.versioned(ctx, "start", http.MethodPost, fmt.Sprintf("/containers/%s/start", id), nil, nil, "")
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// Wait blocks until the container id stops and returns its exit status.
func (c *Client) Wait(ctx context.Context, id string) (int, error) {
	resp, err := c.versioned(ctx, "wait", http.MethodPost, fmt.Sprintf("/containers/%s/wait", id), nil, nil, "")
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var out struct{ StatusCode int }
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, fmt.Errorf("container: wait: %w", err)
	}
	return out.StatusCode, nil
}

type logReader struct {
	body   io.ReadCloser
	r      *bufio.Reader
	remain int
}

func (l *logReader) Read(p []byte) (int, error) {
	for l.remain == 0 {
		var head [8]byte
		if _, err := io.ReadFull(l.r, head[:]); err != nil {
			return 0, err
		}
		l.remain = int(binary.BigEndian.Uint32(head[4:]))
	}
	n, err := l.r.Read(p[:min(len(p), l.remain)])
	l.remain -= n
	return n, err
}

func (l *logReader) Close() error { return l.body.Close() }

// stream sends a GET whose answer is read as a stream, and returns its body for
// the caller to close.
func (c *Client) stream(ctx context.Context, op, path string, query url.Values) (io.ReadCloser, error) {
	resp, err := c.versioned(ctx, op, http.MethodGet, path, query, nil, "")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Logs streams the container id's output with the container API's framing
// removed: stdout and stderr, interleaved. The caller closes it.
func (c *Client) Logs(ctx context.Context, id string) (io.ReadCloser, error) {
	body, err := c.stream(ctx, "logs", fmt.Sprintf("/containers/%s/logs", id), url.Values{"stdout": {"1"}, "stderr": {"1"}})
	if err != nil {
		return nil, err
	}
	return &logReader{body: body, r: bufio.NewReader(body)}, nil
}

// Changes lists the paths the process in the stopped container id touched.
func (c *Client) Changes(ctx context.Context, id string) ([]Change, error) {
	resp, err := c.versioned(ctx, "changes", http.MethodGet, fmt.Sprintf("/containers/%s/changes", id), nil, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var raw []struct {
		Path string
		Kind int
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("container: changes: %w", err)
	}
	out := make([]Change, 0, len(raw))
	for _, r := range raw {
		var kind ChangeKind
		switch r.Kind {
		case 0:
			kind = ChangeModified
		case 1:
			kind = ChangeAdded
		case 2:
			kind = ChangeDeleted
		default:
			return nil, fmt.Errorf("container: changes: %s has the unknown kind %d", r.Path, r.Kind)
		}
		out = append(out, Change{Path: r.Path, Kind: kind})
	}
	return out, nil
}

// Export streams the stopped container id's root filesystem as one tar. The
// caller closes it.
func (c *Client) Export(ctx context.Context, id string) (io.ReadCloser, error) {
	return c.stream(ctx, "export", fmt.Sprintf("/containers/%s/export", id), nil)
}

// Remove removes the container id, an id or a name, and its anonymous volumes. It
// stops the container first if it runs.
func (c *Client) Remove(ctx context.Context, id string) error {
	resp, err := c.versioned(ctx, "remove", http.MethodDelete, "/containers/"+id, url.Values{"force": {"1"}, "v": {"1"}}, nil, "")
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
