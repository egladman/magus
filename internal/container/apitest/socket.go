package apitest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// socketLimit is the longest unix socket path macOS binds: sun_path holds 104
// bytes with the closing NUL. Linux holds 108, so a path that fits here fits there.
const socketLimit = 103

// socketDir is a private directory holding a server's socket, and the path
// that names the socket within socketLimit.
type socketDir struct {
	dir    string
	socket string
	held   *os.File // the directory an fd alias names, open while the socket serves
}

// newSocketDir makes a directory under root for a socket within socketLimit.
// A sandboxed run writes only its private TMPDIR, which CI nests too deep,
// so on Linux a deep directory is named through /proc/self/fd.
func newSocketDir(root string) (*socketDir, error) {
	dir, err := os.MkdirTemp(root, "apit")
	if err != nil {
		return nil, fmt.Errorf("apitest: %w", err)
	}
	socket := filepath.Join(dir, "api.sock")
	if len(socket) <= socketLimit {
		return &socketDir{dir: dir, socket: socket}, nil
	}
	tried := []string{fmt.Sprintf("%s is %d bytes", socket, len(socket))}
	if runtime.GOOS == "linux" {
		held, err := os.Open(dir)
		if err == nil {
			return &socketDir{dir: dir, socket: fmt.Sprintf("/proc/self/fd/%d/api.sock", held.Fd()), held: held}, nil
		}
		tried = append(tried, err.Error())
	}
	_ = os.Remove(dir) // a leftover empty dir fails no test
	return nil, fmt.Errorf("apitest: no unix socket path fits %d bytes: %s", socketLimit, strings.Join(tried, "; "))
}

// Close releases the alias and removes the directory.
func (d *socketDir) Close() {
	if d.held != nil {
		_ = d.held.Close() // a read-only directory fd has nothing to flush
	}
	_ = os.RemoveAll(d.dir) // a leftover temp dir fails no test
}
