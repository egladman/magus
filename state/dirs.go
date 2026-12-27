package state

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/vcs"
)

// Base returns the user's state directory, which every state store is filed under.
func Base() (string, error) {
	return xdg.StateDir()
}

// Dir returns the store directory for kind, keyed by the identity of the repository behind root.
// When that directory is new, it adopts the store filed under the checkout path.
func Dir(base, kind, root string) (string, error) {
	id, legacyID := vcs.StateKeys(root)
	dir := storePath(base, kind, id)
	if err := Adopt(storePath(base, kind, legacyID), dir); err != nil {
		return "", err
	}
	return dir, nil
}

// LegacyDir is where Dir looks for a store filed under the checkout path.
// Exported so a test can plant one. Nothing writes there.
func LegacyDir(base, kind, root string) string {
	_, legacyID := vcs.StateKeys(root)
	return storePath(base, kind, legacyID)
}

func storePath(base, kind, id string) string {
	if kind == "workspaces" {
		name, hash := identityParts(id)
		return filepath.Join(base, "magus", kind, name, hash)
	}
	return filepath.Join(base, "magus", kind, dirName(id))
}

func dirName(id string) string {
	name, hash := identityParts(id)
	return fmt.Sprintf("%s-%s", name, hash)
}

func identityParts(id string) (string, string) {
	sum := sha256.Sum256([]byte(id))
	base := filepath.Base(id)
	if !fs.ValidPath(base) || !filepath.IsLocal(base) || base == "." {
		base = "repo"
	}
	return base, hex.EncodeToString(sum[:6])
}

// Adopt moves the store at legacy onto dir, so records written under an older key stay reachable.
// It does nothing when the paths match, legacy is absent, or dir already exists.
// An existing dir wins, and the other store is left for a person to reconcile.
func Adopt(legacy, dir string) error {
	if legacy == dir || !present(legacy) || present(dir) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return fmt.Errorf("repo: prepare %s: %w", dir, err)
	}
	// A concurrent adopter may win the rename. Ask whether dir exists now,
	// not what the rename's error says, since that differs per platform.
	if err := os.Rename(legacy, dir); err != nil && !present(dir) {
		return fmt.Errorf("repo: adopt %s into %s: %w", legacy, dir, err)
	}
	return nil
}

// present reports whether path exists. Any stat failure other than absence counts as present:
// an unreadable path must not be moved or renamed over.
func present(path string) bool {
	_, err := os.Stat(path)
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}
