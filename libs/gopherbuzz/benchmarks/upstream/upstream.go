package upstream

import (
	"os"
	"path/filepath"
)

// gopherbuzzBin resolves the standalone gopherbuzz runner: GOPHERBUZZ_BIN if set,
// else the ./buzz that `magus run buzz-build libs/gopherbuzz` writes at the module
// root. Reports ok=false rather than failing so the benchmark can skip on a machine
// that has not built it.
func gopherbuzzBin() (string, bool) {
	path := os.Getenv("GOPHERBUZZ_BIN")
	if path == "" {
		path = filepath.Join("..", "..", "buzz")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	if info, err := os.Stat(abs); err != nil || info.IsDir() {
		return "", false
	}
	return abs, true
}

// upstreamBin resolves the upstream buzz binary and the BUZZ_PATH prefix it needs
// to find its own stdlib, following the same checkout convention as
// gopherbuzz's UpstreamCheckout: GOPHERBUZZ_UPSTREAM_DIR if set, else ~/Repos/buzz.
func upstreamBin() (bin, buzzPath string, ok bool) {
	dir := os.Getenv("GOPHERBUZZ_UPSTREAM_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", false
		}
		dir = filepath.Join(home, "Repos", "buzz")
	}
	// zig-out is both where the binary lands and the prefix upstream appends
	// "lib/buzz" to when resolving `import "buzz:std"`.
	prefix := filepath.Join(dir, "zig-out")
	bin = filepath.Join(prefix, "bin", "buzz")
	if info, err := os.Stat(bin); err != nil || info.IsDir() {
		return "", "", false
	}
	return bin, prefix, true
}
