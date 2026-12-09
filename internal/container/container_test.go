package container

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"testing"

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
		t.Output = fmt.Appendf(nil, "hello %s\n", p.Args[0])
		return 3
	})
	c, err := NewClient(srv.Socket())
	s.Require().NoError(err)
	s.Equal(srv.Socket(), c.Socket())
	ctx := s.T().Context()

	v, err := c.Version(ctx)
	s.Require().NoError(err)
	s.Equal(Version{Name: "apitest", Version: "apitest", APIVersion: apitest.APIVersion, OS: "linux", Architecture: "amd64"}, v)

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
	s.Equal([]apitest.Created{{
		Image: "base:1", Process: call.Process, Network: "bridge",
		Mounts: []apitest.Mount{
			{Type: "bind", Source: "/ws/src", Target: "/src", ReadOnly: true},
			{Type: "volume", Source: "magus-cache", Target: "/cache"},
		},
	}}, srv.Created())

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
	entries := s.readTar(export)
	s.Require().NoError(export.Close())
	s.Equal("a=2\n", entries["etc/conf"].body)
	s.NotContains(entries, "old/file")
	s.Equal(tarEntry{typeflag: tar.TypeReg, mode: 0o4755, uid: 1000, gid: 100, xattr: "cap", body: "hi"}, entries["out/new.txt"])
	s.Equal(tarEntry{typeflag: tar.TypeLink, mode: 0o4755, uid: 1000, gid: 100, linkname: "out/new.txt"}, entries["out/link"])
	s.Equal(byte(tar.TypeDir), entries["out/"].typeflag)

	s.Require().NoError(c.Remove(ctx, id))
	_, err = c.Changes(ctx, id)
	s.Require().ErrorAs(err, &apiErr)
	s.Equal(404, apiErr.Status)
}

// tarEntry is what an export test asserts of one tar member; times and the
// header format are left out.
type tarEntry struct {
	typeflag byte
	mode     int64
	uid, gid int
	linkname string
	xattr    string
	body     string
}

func (s *ContainerSuite) readTar(r io.Reader) map[string]tarEntry {
	entries := map[string]tarEntry{}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return entries
		}
		s.Require().NoError(err)
		data, err := io.ReadAll(tr)
		s.Require().NoError(err)
		entries[hdr.Name] = tarEntry{
			typeflag: hdr.Typeflag, mode: hdr.Mode, uid: hdr.Uid, gid: hdr.Gid, linkname: hdr.Linkname,
			xattr: hdr.PAXRecords["SCHILY.xattr.security.capability"], body: string(data),
		}
	}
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
