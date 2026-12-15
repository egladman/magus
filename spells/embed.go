package spells

import (
	"embed"
	"io/fs"
	"path"

	"github.com/egladman/magus/spells/gen/catalog"
)

// shipped holds every spell directory the binary carries, whole: go:embed of a
// directory is recursive, so a file beside spell.buzz (golang/gomod.buzz) ships with it.
// The embed reads the disk while a release packs only what the VCS tracks, so
// TestShippedMatchesTrackedFiles holds the two to the same file set. x/ stays
// out: nothing there ships.
//
//go:embed aws bash buf buzz code cosign docker endoflife-date github gitlab golang harness json latex markdown onepassword podman python rust system-keychain toml typescript yaml
var shipped embed.FS

// Shipped returns embedded spell sources, including nested providers.
func Shipped() fs.FS { return shipped }

// Entry returns the embedded path exporting the spell contract in dir.
// An empty path identifies a directory without a spell.
func Entry(dir string) string { return catalog.Entry(dir) }

// EntryDir identifies an entry during an asset walk, ignoring helpers.
func EntryDir(file string) (string, bool) {
	dir := path.Dir(file)
	if path.Base(dir) == "gen" {
		dir = path.Dir(dir)
	}
	return dir, file != "" && Entry(dir) == file
}
