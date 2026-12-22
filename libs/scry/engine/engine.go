package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/egladman/magus/libs/scry/record"
)

const DefaultSocket = "/var/run/docker.sock"

// Source is the socket Scry reads containers from. From is "DOCKER_HOST"
// when the caller's DOCKER_HOST chose it and "default" when it was unset.
type Source struct {
	Socket string
	From   string
}

// Select picks the socket for host, the caller's DOCKER_HOST value. Empty
// selects DefaultSocket and unix://<path> selects path. Any other value is
// an error: Scry reads only a unix socket on this machine, and a set value
// never falls back to the default. Select touches no file.
func Select(host string) (Source, error) {
	if host == "" {
		return Source{Socket: DefaultSocket, From: "default"}, nil
	}
	scheme, path, ok := strings.Cut(host, "://")
	if !ok {
		return Source{}, fmt.Errorf("DOCKER_HOST %q names no scheme: Scry reads the engine on this machine's unix socket only, so set unix://<path> or unset it", host)
	}
	if scheme != "unix" {
		return Source{}, fmt.Errorf("DOCKER_HOST scheme %s:// is not read: Scry reads the engine on this machine's unix socket only", scheme)
	}
	if path == "" {
		return Source{}, fmt.Errorf("DOCKER_HOST %q names no socket path", host)
	}
	return Source{Socket: path, From: "DOCKER_HOST"}, nil
}

type Reader interface {
	Containers(ctx context.Context) ([]record.Container, error)
}

// Open always fails in this build: containers are not read yet.
func Open(src Source) (Reader, error) {
	return nil, fmt.Errorf("containers are not read in this build; the selected socket is %s, from %s", src.Socket, src.From)
}
