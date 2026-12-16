package spell

import (
	"embed"
	"io/fs"
	"path"

	"github.com/egladman/magus/libs/spell/gen/catalog"
)

// Generated spells ship their Buzz sources and tests. Experimental spells stay under x/.
//
//go:embed aws bash buf buzz claude-code code codex cosign cursor docker endoflife-date github gitlab golang json/gen json/*.buzz latex markdown onepassword opencode podman python rust system-keychain toml/gen toml/*.buzz typescript yaml/gen yaml/*.buzz
var shipped embed.FS

// Shipped returns embedded spell sources, including nested providers.
func Shipped() fs.FS { return shipped }

// EntryPath returns the embedded path exporting the spell contract in dir.
// The bool is false for a directory without a spell.
func EntryPath(dir string) (string, bool) { return catalog.Entry(dir) }

// EntryDir identifies an entry during an asset walk, ignoring helpers.
func EntryDir(file string) (string, bool) {
	dir := path.Dir(file)
	if path.Base(dir) == "gen" {
		dir = path.Dir(dir)
	}
	entry, ok := EntryPath(dir)
	return dir, ok && file != "" && entry == file
}
