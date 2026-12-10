//go:build !wasm

package std

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/container"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

// Container is the Buzz container module. It runs one process over an image layout
// through the container API user.container.socket names, and writes one more layer.
var Container = Module{
	Name: "container",
	Doc:  "Run one process in a container made from an image layout, and write a new layout holding one more layer: the paths that process changed. The container API is the one user.container.socket names; nothing is detected.",
	Methods: []Method{
		{
			Name: "layer",
			Doc: "Run process in a container made from the layout at layout, and write a layout at to holding one more layer. " +
				"The layer is kept only when the process exits 0 and no mount changed while it ran. " +
				"A kept layer is a cache entry under a key of layout's manifest digest, the process, network, mounts and persistent directories: " +
				"a hit starts no process, and an egress process runs again only under the update charm. " +
				"Mounts are read-only workspace directories named relative to the workspace root. " +
				"A persistent directory is kept between processes and stays out of the layer; its path enters the key and its contents do not.",
			Args: []Arg{
				{Name: "layout"},
				{Name: "to"},
				{Name: "process", Object: "Process"},
				{Name: "network", Enum: "Network"},
				{Name: "mounts", Object: "[Mount]", Optional: true},
				{Name: "persistentDirs", Object: "[PersistentDir]", Optional: true},
			},
			Returns: []Ret{{Object: "Layout"}},
			Raises:  true,
			Impl:    ContainerLayer,
		},
		{
			Name: "wrap",
			Doc: "The argv that runs line in shell with strict flags. " +
				"posix gives [path, \"-eu\", \"-c\", line]; bash, mksh and zsh give [path, \"-euo\", \"pipefail\", \"-c\", line]. " +
				"posix gets -eu alone because dash and busybox ash support for pipefail is not assumed. " +
				"Both shell fields are required; any other interpreter is a plain argv in process.args. " +
				"The flags are in the argv, so they are in the layer's history entry too.",
			Args:    []Arg{{Name: "line"}, {Name: "shell", Object: "Shell"}},
			Returns: []Ret{{}},
			Raises:  true,
			Impl:    ContainerWrap,
		},
	},
}

// ContainerWrap is container\wrap. It refuses an empty path and an unset or
// unknown dialect.
func ContainerWrap(_ context.Context, line string, shell containertypes.Shell) ([]string, error) {
	if shell.Path == "" {
		return nil, errors.New("container\\wrap: shell.path is required: name the interpreter's path in the image, such as /bin/sh")
	}
	if err := shell.Dialect.Check(); err != nil {
		return nil, fmt.Errorf("container\\wrap: %w", err)
	}
	if shell.Dialect == containertypes.DialectPosix {
		return []string{shell.Path, "-eu", "-c", line}, nil
	}
	return []string{shell.Path, "-euo", "pipefail", "-c", line}, nil
}

// ContainerLayer runs process over the layout at from and writes the layout at to. It
// needs a loaded workspace: mounts resolve against its root, and kept layers live in its
// cache directory. A dry run starts nothing and returns an empty layout.
func ContainerLayer(ctx context.Context, from, to string, process containertypes.Process, network string, mounts []containertypes.Mount, persistentDirs []containertypes.PersistentDir) (imagetypes.Layout, error) {
	if types.Stubbed(ctx, "container.layer") {
		return imagetypes.Layout{}, nil
	}
	ws := types.WorkspaceFromContext(ctx)
	if ws == nil {
		return imagetypes.Layout{}, types.DiagnosticErrorf(types.MagusfileOnlyMember,
			"container\\layer: no workspace on the context: call it from a magusfile target, whose workspace root and cache it reads")
	}
	cd, ok := ws.(workspaceCacheDir)
	if !ok || cd.CacheDir() == "" {
		return imagetypes.Layout{}, errors.New("container\\layer: this workspace has no cache directory")
	}
	socket, err := containerSocket(ws.Root())
	if err != nil {
		return imagetypes.Layout{}, err
	}
	return containerLayer(ctx, containerSite{socket: socket, workspace: ws.Root(), cacheDir: cd.CacheDir()}, from, to,
		containertypes.Call{Process: process, Network: containertypes.Network(network), Mounts: mounts, PersistentDirs: persistentDirs})
}

// containerSite is where a layer call runs: the container API's socket, the workspace
// root mounts resolve against, and the cache directory kept layers live in.
type containerSite struct {
	socket    string
	workspace string
	cacheDir  string
}

func containerLayer(ctx context.Context, site containerSite, from, to string, call containertypes.Call) (imagetypes.Layout, error) {
	from, to = resolvePath(ctx, from), resolvePath(ctx, to)
	reads := make([]string, 0, 1+len(call.Mounts))
	reads = append(reads, from)
	for _, m := range call.Mounts {
		reads = append(reads, filepath.Join(site.workspace, m.Source))
	}
	if err := imageCheck(ctx, reads, []string{to}); err != nil {
		return imagetypes.Layout{}, fmt.Errorf("container\\layer: %w", err)
	}
	client, err := container.NewClient(site.socket)
	if err != nil {
		return imagetypes.Layout{}, err
	}
	m, err := container.Layer(ctx, client, container.NewStore(site.cacheDir), from, to, call, container.LayerOptions{
		Workspace: site.workspace,
		Update:    types.HasCharm(ctx, types.CharmUpdate),
		Offline:   config.Offline(),
		Out:       os.Stderr,
	})
	if err != nil {
		return imagetypes.Layout{}, err
	}
	return manifestToTypes(m), nil
}

// containerSocket reads user.container.socket and answers its socket path. Unset, it
// refuses naming the key and the user config file: magus tests no socket path.
func containerSocket(root string) (string, error) {
	cfg, err := config.LoadWithRoot("", root)
	var unknown *config.UnknownKeysError
	if err != nil && !errors.As(err, &unknown) {
		return "", fmt.Errorf("container\\layer: %w", err)
	}
	return parseContainerAPI(cfg.User.Container.Socket, userConfigFile())
}

// parseContainerAPI answers the socket path of a unix:// URL. file names the config
// file in a refusal.
func parseContainerAPI(api, file string) (string, error) {
	if api == "" {
		return "", fmt.Errorf("container\\layer: user.container.socket is unset: name the container API's socket in %s, such as user.container.socket: unix:///var/run/docker.sock, and `magus doctor` lists where each tool documents it", file)
	}
	socket, ok := strings.CutPrefix(api, "unix://")
	if !ok {
		return "", fmt.Errorf("container\\layer: user.container.socket %q is not a unix:// URL: magus speaks to a container API over a local socket only", api)
	}
	if !filepath.IsAbs(socket) {
		return "", fmt.Errorf("container\\layer: user.container.socket %q does not name an absolute socket path", api)
	}
	return socket, nil
}

// userConfigFile is the user config file a refusal names.
func userConfigFile() string {
	dir, err := xdg.ConfigDir()
	if err != nil {
		return "your user config file"
	}
	return filepath.Join(dir, "magus", config.Filename)
}
