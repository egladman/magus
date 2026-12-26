//go:build !wasm

package std

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/egladman/magus/internal/container/apitest"
	libimage "github.com/egladman/magus/libs/image"
	"github.com/egladman/magus/types"
	containertypes "github.com/egladman/magus/types/container"
)

// containerWorkspace is a workspace with a root and a cache directory, all
// container\layer reads from one.
type containerWorkspace struct {
	types.WorkspaceRepository
	root, cache string
}

func (w containerWorkspace) Root() string     { return w.root }
func (w containerWorkspace) CacheDir() string { return w.cache }

func (s *stdSuite) TestContainerWrapGivesEachDialectItsStrictFlags() {
	ctx := s.T().Context()
	posix, err := ContainerWrap(ctx, "make | tee log", containertypes.Shell{Path: "/bin/sh", Dialect: containertypes.DialectPosix})
	s.Require().NoError(err)
	s.Equal([]string{"/bin/sh", "-eu", "-c", "make | tee log"}, posix)
	bash, err := ContainerWrap(ctx, "make | tee log", containertypes.Shell{Path: "/bin/bash", Dialect: containertypes.DialectBash})
	s.Require().NoError(err)
	s.Equal([]string{"/bin/bash", "-euo", "pipefail", "-c", "make | tee log"}, bash)
	mksh, err := ContainerWrap(ctx, "make | tee log", containertypes.Shell{Path: "/bin/mksh", Dialect: containertypes.DialectMksh})
	s.Require().NoError(err)
	s.Equal([]string{"/bin/mksh", "-euo", "pipefail", "-c", "make | tee log"}, mksh)
	zsh, err := ContainerWrap(ctx, "make | tee log", containertypes.Shell{Path: "/usr/bin/zsh", Dialect: containertypes.DialectZsh})
	s.Require().NoError(err)
	s.Equal([]string{"/usr/bin/zsh", "-euo", "pipefail", "-c", "make | tee log"}, zsh)
}

func (s *stdSuite) TestContainerWrapRefusesAnEmptyPathOrAnUnsetDialect() {
	ctx := s.T().Context()
	_, err := ContainerWrap(ctx, "make", containertypes.Shell{Dialect: containertypes.DialectBash})
	s.Require().ErrorContains(err, "container\\wrap: shell.path is required")
	_, err = ContainerWrap(ctx, "make", containertypes.Shell{Path: "/bin/sh"})
	s.Require().ErrorIs(err, containertypes.ErrDialectUnset)
	_, err = ContainerWrap(ctx, "make", containertypes.Shell{Path: "/bin/sh", Dialect: "fish"})
	s.Require().ErrorContains(err, `dialect "fish" is not one of`)
}

func (s *stdSuite) TestContainerAPIIsAUnixSocketTheUserNamed() {
	_, err := parseContainerAPI("", "/home/me/.config/magus/magus.yaml")
	s.Require().ErrorContains(err, "user.container.socket is unset: name the container API's socket in /home/me/.config/magus/magus.yaml")
	_, err = parseContainerAPI("tcp://127.0.0.1:2375", "f")
	s.Require().ErrorContains(err, "is not a unix:// URL")
	_, err = parseContainerAPI("unix://docker.sock", "f")
	s.Require().ErrorContains(err, "does not name an absolute socket path")
	socket, err := parseContainerAPI("unix:///var/run/docker.sock", "f")
	s.Require().NoError(err)
	s.Equal("/var/run/docker.sock", socket)
}

func (s *stdSuite) TestContainerLayerNeedsAWorkspace() {
	_, err := ContainerLayer(s.T().Context(), "from", "to", containertypes.Process{Args: []string{"/bin/true"}, Cwd: "/"}, "none", nil, nil)
	s.Require().ErrorContains(err, "no workspace on the context")
}

func (s *stdSuite) TestContainerLayerRunsThroughTheNamedAPI() {
	srv := apitest.New(s.T())
	runs := 0
	srv.OnProcess(func(t *apitest.Tree, _ containertypes.Process) int {
		runs++
		t.Nodes["/out"] = apitest.Node{Kind: apitest.NodeDirectory, Mode: 0o755}
		t.Nodes["/out/app"] = apitest.Node{Kind: apitest.NodeFile, Mode: 0o755, Data: []byte("binary")}
		return 0
	})
	xdgHome := s.T().TempDir()
	s.T().Setenv("XDG_CONFIG_HOME", xdgHome)
	s.Require().NoError(os.MkdirAll(filepath.Join(xdgHome, "magus"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(xdgHome, "magus", "magus.yaml"),
		fmt.Appendf(nil, `user:
  container:
    socket: unix://%s
`, srv.Socket()), 0o644))

	root := s.T().TempDir()
	s.Require().NoError(os.MkdirAll(filepath.Join(root, "src"), 0o755))
	s.Require().NoError(os.WriteFile(filepath.Join(root, "src", "main.c"), []byte("int main;"), 0o644))
	base := filepath.Join(root, "base")
	_, err := libimage.Assemble(s.T().Context(), libimage.Spec{
		CreatedBy: "test", Scratch: true, Platform: libimage.Platform{OS: "linux", Architecture: "amd64"},
		Directories: []libimage.Directory{{Path: "/src", Mode: 0o755}},
	}, base)
	s.Require().NoError(err)
	ctx := types.WithWorkspace(s.T().Context(), containerWorkspace{root: root, cache: s.T().TempDir()})

	process := containertypes.Process{Args: []string{"/bin/bash", "-euo", "pipefail", "-c", "make"}, Cwd: "/src"}
	mounts := []containertypes.Mount{{Source: "src", Destination: "/src"}}
	first, err := ContainerLayer(ctx, base, filepath.Join(root, "built"), process, "none", mounts, nil)
	s.Require().NoError(err)
	s.Len(first.Layers, 2)
	s.Equal(1, runs)
	s.Equal([]apitest.Mount{{Type: "bind", Source: filepath.Join(root, "src"), Target: "/src", ReadOnly: true}}, srv.Created()[0].Mounts)

	second, err := ContainerLayer(ctx, base, filepath.Join(root, "again"), process, "none", mounts, nil)
	s.Require().NoError(err)
	s.Equal(1, runs, "the kept layer is served from the workspace's cache")
	s.Equal(first.Descriptor.Digest, second.Descriptor.Digest)
}
