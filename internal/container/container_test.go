package container

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/container/apitest"
	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

type ContainerSuite struct{ suite.Suite }

func TestContainerSuite(t *testing.T) { suite.Run(t, new(ContainerSuite)) }

func (s *ContainerSuite) call() containertypes.Call {
	return containertypes.Call{
		Process: containertypes.Process{Args: []string{"/bin/true"}, Cwd: "/"},
		Network: containertypes.NetworkNone,
	}
}

func (s *ContainerSuite) baseTree() *apitest.Tree {
	return &apitest.Tree{Nodes: map[string]apitest.Node{
		"/bin":      {Kind: apitest.NodeDirectory, Mode: 0o755},
		"/etc":      {Kind: apitest.NodeDirectory, Mode: 0o755},
		"/etc/conf": {Kind: apitest.NodeFile, Mode: 0o644, Data: []byte("a=1\n")},
		"/old":      {Kind: apitest.NodeDirectory, Mode: 0o755},
		"/old/file": {Kind: apitest.NodeFile, Mode: 0o644, Data: []byte("x")},
	}}
}

func (s *ContainerSuite) TestClientSpeaksOverAUnixSocket() {
	_, err := NewClient("")
	s.Require().ErrorContains(err, "empty")
	_, err = NewClient("api.sock")
	s.Require().ErrorContains(err, "absolute")

	srv := apitest.New(s.T())
	srv.OnProcess(func(t *apitest.Tree, p containertypes.Process) int {
		t.Nodes["/etc/conf"] = apitest.Node{Kind: apitest.NodeFile, Mode: 0o644, Data: []byte("a=2\n")}
		delete(t.Nodes, "/old/file")
		t.Nodes["/out"] = apitest.Node{Kind: apitest.NodeDirectory, Mode: 0o755}
		t.Nodes["/out/new.txt"] = apitest.Node{
			Kind: apitest.NodeFile, Mode: 0o4755, UID: 1000, GID: 100, Data: []byte("hi"),
			Xattrs: map[string]string{"security.capability": "cap"},
		}
		t.Nodes["/out/link"] = apitest.Node{Kind: apitest.NodeHardLink, Mode: 0o4755, UID: 1000, GID: 100, Target: "/out/new.txt"}
		t.Output = []byte("hello " + p.Args[0] + "\n")
		return 3
	})
	c, err := NewClient(srv.Socket())
	s.Require().NoError(err)
	s.Equal(srv.Socket(), c.Socket())
	ctx := s.T().Context()

	v, err := c.Version(ctx)
	s.Require().NoError(err)
	s.Equal(apitest.APIVersion, v.APIVersion)
	s.Equal("linux", v.OS)
	s.Equal("amd64", v.Architecture)

	image, err := apitest.LayoutTar("base:1", s.baseTree())
	s.Require().NoError(err)
	s.Require().NoError(c.Load(ctx, bytes.NewReader(image)))
	s.Equal(int64(len(image)), srv.Loaded())

	unset := s.call()
	unset.Network = containertypes.NetworkUnset
	_, err = c.Create(ctx, "base:1", unset)
	s.Require().ErrorIs(err, containertypes.ErrNetworkUnset)
	_, err = c.Create(ctx, "missing:1", s.call())
	var apiErr *APIError
	s.Require().ErrorAs(err, &apiErr)
	s.Equal(404, apiErr.Status)

	call := containertypes.Call{
		Process: containertypes.Process{
			Args: []string{"/bin/build", "-v"}, Env: map[string]string{"B": "2", "A": "1"},
			Cwd: "/src", User: containertypes.User{UID: 1000, GID: 100},
		},
		Network:        containertypes.NetworkEgress,
		Mounts:         []containertypes.Mount{{Source: "/ws/src", Destination: "/src"}},
		PersistentDirs: []containertypes.PersistentDir{{Name: "cache", Destination: "/cache"}},
	}
	id, err := c.Create(ctx, "base:1", call)
	s.Require().NoError(err)
	created := srv.Created()
	s.Require().Len(created, 1)
	s.Equal("bridge", created[0].Network)
	s.Equal([]string{"/ws/src:/src:ro", "magus-cache:/cache"}, created[0].Binds)
	s.Equal(call.Process, created[0].Process)

	s.Require().NoError(c.Start(ctx, id))
	status, err := c.Wait(ctx, id)
	s.Require().NoError(err)
	s.Equal(3, status)

	logs, err := c.Logs(ctx, id)
	s.Require().NoError(err)
	out, err := io.ReadAll(logs)
	s.Require().NoError(err)
	s.Require().NoError(logs.Close())
	s.Equal("hello /bin/build\n", string(out))

	changes, err := c.Changes(ctx, id)
	s.Require().NoError(err)
	s.Equal([]Change{
		{Path: "/etc", Kind: ChangeModified},
		{Path: "/etc/conf", Kind: ChangeModified},
		{Path: "/old", Kind: ChangeModified},
		{Path: "/old/file", Kind: ChangeDeleted},
		{Path: "/out", Kind: ChangeAdded},
		{Path: "/out/link", Kind: ChangeAdded},
		{Path: "/out/new.txt", Kind: ChangeAdded},
	}, changes)

	export, err := c.Export(ctx, id)
	s.Require().NoError(err)
	headers := map[string]*tar.Header{}
	bodies := map[string]string{}
	tr := tar.NewReader(export)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		s.Require().NoError(err)
		data, err := io.ReadAll(tr)
		s.Require().NoError(err)
		headers[hdr.Name] = hdr
		bodies[hdr.Name] = string(data)
	}
	s.Require().NoError(export.Close())
	s.Equal("a=2\n", bodies["etc/conf"])
	s.NotContains(headers, "old/file")
	file := headers["out/new.txt"]
	s.Require().NotNil(file)
	s.Equal(1000, file.Uid)
	s.Equal(100, file.Gid)
	s.Equal(int64(0o4755), file.Mode)
	s.Equal("cap", file.PAXRecords["SCHILY.xattr.security.capability"])
	link := headers["out/link"]
	s.Require().NotNil(link)
	s.Equal(byte(tar.TypeLink), link.Typeflag)
	s.Equal("out/new.txt", link.Linkname)
	s.Equal(byte(tar.TypeDir), headers["out/"].Typeflag)

	s.Require().NoError(c.Remove(ctx, id))
	_, err = c.Changes(ctx, id)
	s.Require().ErrorAs(err, &apiErr)
	s.Equal(404, apiErr.Status)
}

func (s *ContainerSuite) TestKeyChangesWithEachInput() {
	parent := imagetypes.Digest{Algorithm: "sha256", Encoded: "aa"}
	mount := []MountDigest{{Destination: "/src", Digest: imagetypes.Digest{Algorithm: "sha256", Encoded: "m1"}}}
	dirs := []containertypes.PersistentDir{{Name: "cache", Destination: "/cache"}}
	proc := containertypes.Process{
		Args: []string{"/bin/build"}, Env: map[string]string{"A": "1"}, Cwd: "/src",
		User: containertypes.User{UID: 1, GID: 1},
	}
	with := func(edit func(*containertypes.Process)) containertypes.Process {
		p := proc
		p.Env = map[string]string{"A": "1"}
		edit(&p)
		return p
	}
	net := containertypes.NetworkNone

	base := Key(parent, proc, net, mount, dirs)
	s.Len(base, 64)
	s.Equal(base, Key(parent, proc, net, mount, dirs), "the key is deterministic")

	variants := map[string]string{
		"parent":   Key(imagetypes.Digest{Algorithm: "sha256", Encoded: "bb"}, proc, net, mount, dirs),
		"args":     Key(parent, with(func(p *containertypes.Process) { p.Args = []string{"/bin/build", "-v"} }), net, mount, dirs),
		"env key":  Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{"B": "1"} }), net, mount, dirs),
		"env val":  Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{"A": "2"} }), net, mount, dirs),
		"cwd":      Key(parent, with(func(p *containertypes.Process) { p.Cwd = "/tmp" }), net, mount, dirs),
		"uid":      Key(parent, with(func(p *containertypes.Process) { p.User.UID = 2 }), net, mount, dirs),
		"gid":      Key(parent, with(func(p *containertypes.Process) { p.User.GID = 2 }), net, mount, dirs),
		"network":  Key(parent, proc, containertypes.NetworkEgress, mount, dirs),
		"mount":    Key(parent, proc, net, []MountDigest{{Destination: "/src", Digest: imagetypes.Digest{Algorithm: "sha256", Encoded: "m2"}}}, dirs),
		"mount at": Key(parent, proc, net, []MountDigest{{Destination: "/other", Digest: mount[0].Digest}}, dirs),
		"no mount": Key(parent, proc, net, nil, dirs),
		"dir name": Key(parent, proc, net, mount, []containertypes.PersistentDir{{Name: "other", Destination: "/cache"}}),
		"dir at":   Key(parent, proc, net, mount, []containertypes.PersistentDir{{Name: "cache", Destination: "/elsewhere"}}),
		"no dir":   Key(parent, proc, net, mount, nil),
	}
	seen := map[string]string{base: "base"}
	for name, key := range variants {
		s.NotEqual(base, key, name)
		prior, dup := seen[key]
		s.False(dup, "%s collides with %s", name, prior)
		seen[key] = name
	}

	s.Equal(Key(parent, with(func(p *containertypes.Process) { p.Env = nil }), net, nil, nil),
		Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{} }), net, []MountDigest{}, []containertypes.PersistentDir{}),
		"a nil list and an empty one hash alike")
	s.Equal(Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{"A": "1", "B": "2"} }), net, nil, nil),
		Key(parent, with(func(p *containertypes.Process) { p.Env = map[string]string{"B": "2", "A": "1"} }), net, nil, nil))
}

func (s *ContainerSuite) TestStoreLastLinePerKeyWins() {
	dir := s.T().TempDir()
	store := NewStore(dir)
	s.Equal(filepath.Join(dir, "container", "layers.jsonl"), store.Path())

	_, ok, err := store.Get("k")
	s.Require().NoError(err, "a file not written yet holds nothing")
	s.False(ok)

	parent := imagetypes.Digest{Algorithm: "sha256", Encoded: "aa"}
	digest := func(enc string) imagetypes.Digest { return imagetypes.Digest{Algorithm: "sha256", Encoded: enc} }
	first := Entry{
		Key: "k", Parent: parent, Call: s.call(), Blob: digest("01"), DiffID: digest("d1"), Size: 5,
		ExitStatus: 2, Duration: 1500 * time.Millisecond, Tool: "docker", ToolVersion: "27",
	}
	first.Call.Process.Env = map[string]string{"A": "1"}
	second := first
	second.Blob = digest("02")
	other := Entry{Key: "j", Parent: digest("bb"), Call: s.call(), Blob: digest("03")}
	for _, e := range []Entry{first, second, other} {
		s.Require().NoError(store.Put(e))
	}

	got, ok, err := store.Get("k")
	s.Require().NoError(err)
	s.True(ok)
	s.Equal(second, got)

	reopened := NewStore(dir)
	got, ok, err = reopened.Get("k")
	s.Require().NoError(err)
	s.True(ok)
	s.Equal(second, got, "a reopened store sees the last line")
	_, ok, err = reopened.Get("absent")
	s.Require().NoError(err)
	s.False(ok)

	raw, err := os.ReadFile(store.Path())
	s.Require().NoError(err)
	s.Len(strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"), 3, "one line per Put")

	got, ok, err = reopened.Nearest([]string{"/bin/true"}, parent)
	s.Require().NoError(err)
	s.True(ok)
	s.Equal("k", got.Key, "the entry over the parent wins over a later one over another")
	got, ok, err = reopened.Nearest([]string{"/bin/true"}, digest("cc"))
	s.Require().NoError(err)
	s.True(ok)
	s.Equal("j", got.Key, "failing the parent, the latest entry with the args")
	_, ok, err = reopened.Nearest([]string{"/bin/false"}, parent)
	s.Require().NoError(err)
	s.False(ok)

	s.Require().NoError(os.WriteFile(store.Path(), []byte("not json\n"), 0o644))
	_, _, err = store.Get("k")
	s.Require().ErrorContains(err, "line 1")
}

func (s *ContainerSuite) TestLayerHitStartsNoProcess() {
	srv := apitest.New(s.T())
	started := false
	srv.OnProcess(func(*apitest.Tree, containertypes.Process) int {
		started = true
		return 0
	})
	c, err := NewClient(srv.Socket())
	s.Require().NoError(err)
	store := NewStore(s.T().TempDir())

	unset := s.call()
	unset.Network = containertypes.NetworkUnset
	_, err = Layer(s.T().Context(), c, store, "from", "to", unset)
	s.Require().ErrorIs(err, containertypes.ErrNetworkUnset)

	_, err = Layer(s.T().Context(), c, store, "from", "to", s.call())
	s.Require().ErrorIs(err, errNotBuilt)
	s.False(started)
}
