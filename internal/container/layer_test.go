package container

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/container/apitest"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/image"
	containertypes "github.com/egladman/magus/types/container"
)

type LayerSuite struct {
	suite.Suite
	srv       *apitest.Server
	client    *Client
	store     *Store
	workspace string
	base      string
	runs      int
}

func TestLayerSuite(t *testing.T) { suite.Run(t, new(LayerSuite)) }

func (s *LayerSuite) SetupTest() {
	s.srv = apitest.New(s.T())
	c, err := NewClient(s.srv.Socket())
	s.Require().NoError(err)
	s.client = c
	s.store = NewStore(s.T().TempDir())
	s.workspace = s.T().TempDir()
	s.runs = 0
	s.Require().NoError(os.MkdirAll(filepath.Join(s.workspace, "src"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(s.workspace, "src", "main.c"), []byte("int main;"), 0o644))

	conf := filepath.Join(s.T().TempDir(), "conf")
	s.Require().NoError(os.WriteFile(conf, []byte("a=1\n"), 0o644))
	s.base = filepath.Join(s.T().TempDir(), "base")
	_, err = image.Assemble(s.T().Context(), image.Spec{
		CreatedBy: "test",
		Scratch:   true,
		Platform:  image.Platform{OS: "linux", Architecture: "amd64"},
		Files:     []image.File{{Source: conf, Path: "/etc/conf", Mode: 0o644}},
		Config:    image.Config{Env: map[string]string{"PATH": "/bin", "A": "base"}},
	}, s.base)
	s.Require().NoError(err)
}

// build is a process that writes /out/app and exits status.
func (s *LayerSuite) build(status int) func(*apitest.Tree, containertypes.Process) int {
	return func(t *apitest.Tree, _ containertypes.Process) int {
		s.runs++
		t.Nodes["/out"] = apitest.Node{Kind: apitest.NodeDirectory, Mode: 0o755}
		t.Nodes["/out/app"] = apitest.Node{Kind: apitest.NodeFile, Mode: 0o755, Data: []byte("binary")}
		t.Output = []byte("built\n")
		return status
	}
}

func (s *LayerSuite) call(network containertypes.Network) containertypes.Call {
	return containertypes.Call{
		Process: containertypes.Process{
			Args: []string{"/bin/bash", "-euo", "pipefail", "-c", "make"},
			Env:  map[string]string{"A": "call"},
			Cwd:  "/src",
		},
		Network:        network,
		Mounts:         []containertypes.Mount{{Source: "src", Destination: "/src"}},
		PersistentDirs: []containertypes.PersistentDir{{Name: "ccache", Destination: "/root/.cache/ccache"}},
	}
}

func (s *LayerSuite) layer(to string, call containertypes.Call, opts LayerOptions) (image.Manifest, string, error) {
	var out bytes.Buffer
	opts.Workspace, opts.Out = s.workspace, &out
	m, err := Layer(s.T().Context(), s.client, s.store, s.base, filepath.Join(s.T().TempDir(), to), call, opts)
	return m, out.String(), err
}

func (s *LayerSuite) TestAMissRunsTheProcessAndAHitStartsNone() {
	s.srv.OnProcess(s.build(0))
	first, out, err := s.layer("built", s.call(containertypes.NetworkNone), LayerOptions{})
	s.Require().NoError(err)
	s.Equal(1, s.runs)
	s.Contains(out, "container\\layer: miss ")
	s.Contains(out, "built\n")
	s.Len(first.Layers, 2)

	body, err := os.ReadFile(filepath.Join(first.Path, "blobs", first.Config.Digest.Algorithm().String(), first.Config.Digest.Encoded()))
	s.Require().NoError(err)
	var config ocispec.Image
	s.Require().NoError(json.Unmarshal(body, &config))
	s.Require().NotEmpty(config.History)
	s.Equal("magus container.layer env=A -- /bin/bash -euo pipefail -c make", config.History[len(config.History)-1].CreatedBy)

	created := s.srv.Created()
	s.Require().Len(created, 1)
	got := created[0]
	s.True(strings.HasPrefix(got.Name, "magus-layer-"), got.Name)
	got.Name = ""
	parent, err := openParent(s.T().Context(), s.base)
	s.Require().NoError(err)
	s.Equal(apitest.Created{
		Image: parent.manifest.Config.Digest.String(),
		Process: containertypes.Process{
			Args: s.call(containertypes.NetworkNone).Process.Args,
			Env:  map[string]string{"PATH": "/bin", "A": "call"},
			Cwd:  "/src",
		},
		Network: "none",
		Mounts: []apitest.Mount{
			{Type: "bind", Source: filepath.Join(s.workspace, "src"), Target: "/src", ReadOnly: true},
			{Type: "volume", Source: "magus-ccache", Target: "/root/.cache/ccache"},
		},
	}, got, "the image is the ID the load reports, and the call's env merges over the layout's")
	s.True(notFound(s.client.RemoveImage(s.T().Context(), got.Image)), "a run removes the image it loaded")

	index, err := image.RootFSIndex(s.T().Context(), first.Layout)
	s.Require().NoError(err)
	app, ok := index.Lookup("/out/app")
	s.Require().True(ok)
	s.Equal(int64(6), app.Size)
	_, ok = index.Lookup("/etc/conf")
	s.True(ok, "the parent's layers stay below the new one")

	second, out, err := s.layer("again", s.call(containertypes.NetworkNone), LayerOptions{})
	s.Require().NoError(err)
	s.Equal(1, s.runs, "a hit starts no process")
	s.Contains(out, "container\\layer: hit ")
	s.Len(s.srv.Created(), 1)
	s.Equal(first.Descriptor.Digest, second.Descriptor.Digest, "a hit writes the same layout")
}

func (s *LayerSuite) TestALoadMovesNoNameAnImageAlreadyHolds() {
	ctx := s.T().Context()
	mine, err := apitest.LayoutTar("base:1", &apitest.Tree{Nodes: map[string]apitest.Node{
		"/mine": {Kind: apitest.NodeFile, Mode: 0o644, Data: []byte("mine")},
	}})
	s.Require().NoError(err)
	mineID, err := s.client.Load(ctx, bytes.NewReader(mine))
	s.Require().NoError(err)

	path := filepath.Join(s.base, "index.json")
	raw, err := os.ReadFile(path)
	s.Require().NoError(err)
	var idx ocispec.Index
	s.Require().NoError(json.Unmarshal(raw, &idx))
	for i := range idx.Manifests {
		idx.Manifests[i].Annotations = map[string]string{ocispec.AnnotationRefName: "base:1"}
	}
	raw, err = json.Marshal(idx)
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(path, raw, 0o644))

	s.srv.OnProcess(s.build(0))
	_, _, err = s.layer("built", s.call(containertypes.NetworkNone), LayerOptions{})
	s.Require().NoError(err)
	s.Require().NoError(s.client.RemoveImage(ctx, "base:1"), "the run left the name base:1 in place")
	s.True(notFound(s.client.RemoveImage(ctx, mineID)), "and base:1 still named the image loaded before the run")
}

func (s *LayerSuite) TestAMountChangedWhileTheProcessRanIsRefused() {
	s.srv.OnProcess(func(t *apitest.Tree, p containertypes.Process) int {
		s.Require().NoError(os.WriteFile(filepath.Join(s.workspace, "src", "main.c"), []byte("int main(void);"), 0o644))
		return s.build(0)(t, p)
	})
	_, _, err := s.layer("built", s.call(containertypes.NetworkNone), LayerOptions{})
	s.Require().ErrorContains(err, "the mount at /src changed while the process ran")
	_, ok, err := s.store.Get(s.keyNow())
	s.Require().NoError(err)
	s.False(ok)
	s.NoFileExists(s.store.Path())
}

func (s *LayerSuite) TestAFailedProcessKeepsNothing() {
	s.srv.OnProcess(s.build(2))
	to := filepath.Join(s.T().TempDir(), "built")
	var out bytes.Buffer
	_, err := Layer(s.T().Context(), s.client, s.store, s.base, to, s.call(containertypes.NetworkNone), LayerOptions{Workspace: s.workspace, Out: &out})
	s.Require().ErrorContains(err, "/bin/bash exited 2, so no layer is kept")
	s.Contains(out.String(), "built\n", "a failed process's output is still shown")
	s.NoDirExists(to)
	s.NoFileExists(s.store.Path())
	blobs, err := os.ReadDir(filepath.Join(filepath.Dir(s.store.Path()), "blobs"))
	if err == nil {
		s.Empty(blobs)
	}
}

func (s *LayerSuite) TestAFailedRunKeepsItsContainerUntilTheNextRun() {
	ctx := s.T().Context()
	to := filepath.Join(s.T().TempDir(), "built")
	var out bytes.Buffer
	opts := LayerOptions{Workspace: s.workspace, Out: &out}
	s.srv.OnProcess(s.build(2))
	_, err := Layer(ctx, s.client, s.store, s.base, to, s.call(containertypes.NetworkNone), opts)
	s.Require().ErrorContains(err, "exited 2")
	name := containerName(to)
	s.Equal(name, s.srv.Created()[0].Name)
	s.Contains(out.String(), "kept the failed container ")
	s.Contains(out.String(), " as "+name)
	_, err = s.client.Changes(ctx, name)
	s.Require().NoError(err, "the failed container is left to inspect")
	var apiErr *APIError
	imageID := s.srv.Created()[0].Image
	s.Require().ErrorAs(s.client.RemoveImage(ctx, imageID), &apiErr)
	s.Equal(409, apiErr.Status, "the kept container keeps its image")

	out.Reset()
	s.srv.OnProcess(s.build(0))
	_, err = Layer(ctx, s.client, s.store, s.base, to, s.call(containertypes.NetworkNone), opts)
	s.Require().NoError(err)
	s.Contains(out.String(), "container\\layer: removed "+name)
	s.Len(s.srv.Created(), 2)
	s.True(notFound(s.client.Remove(ctx, name)), "a run that succeeds removes its own container")
	s.True(notFound(s.client.RemoveImage(ctx, imageID)), "and the image it loaded")
}

func (s *LayerSuite) TestAPersistentDirectoryKeysByPathNotContents() {
	s.srv.OnProcess(s.build(0))
	_, _, err := s.layer("one", s.call(containertypes.NetworkNone), LayerOptions{})
	s.Require().NoError(err)
	_, out, err := s.layer("two", s.call(containertypes.NetworkNone), LayerOptions{})
	s.Require().NoError(err)
	s.Contains(out, "container\\layer: hit ", "magus reads nothing of a persistent directory, so what a run left in it keys nothing")

	moved := s.call(containertypes.NetworkNone)
	moved.PersistentDirs = []containertypes.PersistentDir{{Name: "ccache", Destination: "/var/cache/ccache"}}
	_, out, err = s.layer("three", moved, LayerOptions{})
	s.Require().NoError(err)
	s.Contains(out, "container\\layer: miss ", "a persistent directory's path is in the key")
	s.Equal(2, s.runs)
}

func (s *LayerSuite) TestAnEgressLayerRunsAgainOnlyUnderUpdate() {
	s.srv.OnProcess(s.build(0))
	_, _, err := s.layer("offline", s.call(containertypes.NetworkEgress), LayerOptions{Offline: true})
	s.Require().ErrorContains(err, "cannot run offline")
	s.Equal(0, s.runs)

	_, _, err = s.layer("one", s.call(containertypes.NetworkEgress), LayerOptions{})
	s.Require().NoError(err)
	s.Equal("bridge", s.srv.Created()[0].Network)
	_, _, err = s.layer("two", s.call(containertypes.NetworkEgress), LayerOptions{Offline: true})
	s.Require().NoError(err, "offline serves a hit")
	s.Equal(1, s.runs)
	_, out, err := s.layer("three", s.call(containertypes.NetworkEgress), LayerOptions{Update: true})
	s.Require().NoError(err)
	s.Equal(2, s.runs)
	s.Contains(out, "the update charm runs an egress process again")
}

func (s *LayerSuite) TestABadCallIsRefusedBeforeAnyRequest() {
	unset := s.call(containertypes.NetworkUnset)
	_, _, err := s.layer("x", unset, LayerOptions{})
	s.Require().ErrorIs(err, containertypes.ErrNetworkUnset)

	outside := s.call(containertypes.NetworkNone)
	outside.Mounts = []containertypes.Mount{{Source: "../elsewhere", Destination: "/src"}}
	_, _, err = s.layer("x", outside, LayerOptions{})
	s.Require().ErrorContains(err, "not a path inside the workspace")

	noCwd := s.call(containertypes.NetworkNone)
	noCwd.Process.Cwd = ""
	_, _, err = s.layer("x", noCwd, LayerOptions{})
	s.Require().ErrorContains(err, "cwd is required")
	s.Empty(s.srv.Created())
}

// keyNow is the key the suite's call has over the base as the workspace stands.
func (s *LayerSuite) keyNow() string {
	parent, err := openParent(s.T().Context(), s.base)
	s.Require().NoError(err)
	call := s.call(containertypes.NetworkNone)
	_, mounts, err := resolveMounts(s.workspace, call.Mounts)
	s.Require().NoError(err)
	return Key(digestToTypes(parent.digest), call.Process, call.Network, mounts, call.PersistentDirs)
}
