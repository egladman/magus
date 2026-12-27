package config

import (
	"fmt"
	"path/filepath"

	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/state"
	"github.com/egladman/magus/vcs"
)

// CacheDir resolves the workspace cache directory: cfg's Cache.Dir, which MAGUS_CACHE_DIR
// sets when the environment is overlaid on cfg, then <root>/.magus. A relative dir joins
// to root. It holds what one checkout keeps: run journals, locks, output records; the
// cache entries live in StoreDir.
func CacheDir(root string, cfg Config) string {
	if cfg.Cache.Dir != "" {
		if filepath.IsAbs(cfg.Cache.Dir) {
			return filepath.Clean(cfg.Cache.Dir)
		}
		return filepath.Join(root, cfg.Cache.Dir)
	}
	return filepath.Join(root, ".magus")
}

// StoreDir shares <user cache>/magus/workspaces/<repo>/<hash12> across worktrees
// and clones. An explicit cache.dir keeps entries beside the checkout journals.
// A missing user cache is an error because silently falling back would rebuild
// every key in every worktree.
func StoreDir(root string, cfg Config) (string, error) {
	if cfg.Cache.Dir != "" {
		return CacheDir(root, cfg), nil
	}
	base, err := xdg.CacheDir()
	if err != nil {
		return "", fmt.Errorf("resolve the shared cache dir, set XDG_CACHE_HOME to a writable absolute path or cache.dir: %w", err)
	}
	id, legacy := vcs.StateKeys(root)
	return state.Dir(base, "workspaces", id, legacy)
}
