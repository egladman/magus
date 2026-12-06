package magus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/vcs"
)

// recordCoverage writes the coverage line of every step this invocation recorded. A run
// over uncommitted edits names the content of each edited path, read once here, so a
// later read compares ids and opens no file.
func (m *Magus) recordCoverage(ctx context.Context, revision string, dirty bool) {
	if m.cache == nil {
		return
	}
	edited, identified := map[string]cache.EditedFile(nil), true
	if dirty && revision != "" {
		edited, identified = m.editedFiles(ctx, revision)
	}
	if err := m.cache.RecordCoverage(ctx, edited, identified); err != nil {
		slog.WarnContext(ctx, "the runs' coverage was not recorded, so a push check cannot count them",
			attr.Error(err), attr.Component("magus"))
	}
}

// editedFiles is every workspace path the tree holds unlike revision, keyed by its path
// in the workspace. False when the version control names no content ids, which it says.
func (m *Magus) editedFiles(ctx context.Context, revision string) (map[string]cache.EditedFile, bool) {
	res, err := vcs.Resolve(ctx, m.ws.Root, "", m.ws.VCSOptions)
	if err != nil || res.VCS == nil {
		return nil, false
	}
	ids, ok := res.VCS.(vcs.ContentIdentifier)
	if !ok {
		slog.DebugContext(ctx, "this version control names no content ids, so runs over uncommitted edits verify no push",
			slog.String("vcs", res.Name), attr.Component("magus"))
		return nil, false
	}
	root, err := res.VCS.Root(ctx, m.ws.Root)
	if err != nil {
		return nil, false
	}
	paths, err := ids.EditedContentIDs(ctx, root, revision)
	if err != nil {
		slog.WarnContext(ctx, "the tree's edits were not read, so runs over them verify no push",
			attr.Error(err), attr.Component("magus"))
		return nil, false
	}
	under, err := filepath.Rel(resolvedPath(root), resolvedPath(m.ws.Root))
	if err != nil || !filepath.IsLocal(under) {
		return nil, false
	}
	under = filepath.ToSlash(under)
	out := make(map[string]cache.EditedFile, len(paths))
	for _, p := range paths {
		rel, inside := p.Path, under == "."
		if !inside {
			rel, inside = strings.CutPrefix(p.Path, under+"/")
		}
		if !inside {
			continue
		}
		f := cache.EditedFile{ID: p.ID, Present: p.Present, Known: p.Known}
		if p.Present && p.Known {
			f.Sum, f.ModMs, f.Known = contentSum(filepath.Join(root, filepath.FromSlash(p.Path)))
		}
		out[rel] = f
	}
	return out, true
}

// contentSum is path's sha256, as a cache key spells it, and its modification time.
// False when it cannot be read.
func contentSum(path string) (string, int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", 0, false
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", 0, false
	}
	return hex.EncodeToString(h.Sum(nil)), info.ModTime().UnixMilli(), true
}
