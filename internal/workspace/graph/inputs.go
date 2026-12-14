package graph

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/deps"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/notes"
	"github.com/egladman/magus/types"
)

func LoadNotes(root, shared, private string) ([]types.KnowledgeNote, []types.KnowledgeNote) {
	return loadNotesAt(root, shared, notes.ScopeShared), loadNotesAt(root, private, notes.ScopePrivate)
}

func HashNotes(h *knowledge.InputHash, root, shared, private string) {
	for _, s := range []struct {
		scope    notes.Scope
		declared string
	}{{notes.ScopeShared, shared}, {notes.ScopePrivate, private}} {
		if dir, err := notes.Dir(root, s.scope, s.declared); err == nil {
			h.Path(dir)
		}
	}
}

func loadNotesAt(root, declared string, scope notes.Scope) []types.KnowledgeNote {
	dir, err := notes.Dir(root, scope, declared)
	if err != nil {
		return nil // not declared, or declared badly: notes verify says so
	}
	return loadNotes(root, dir, string(scope))
}

func loadNotes(root, dir, scope string) []types.KnowledgeNote {
	found, _, err := notes.Inspect(dir)
	if err != nil || len(found) == 0 {
		return nil
	}
	// Use the actual file path for attribution. A note ID can outlive a rename.
	relPath := func(p string) string {
		r, rerr := filepath.Rel(root, p)
		if rerr != nil || strings.HasPrefix(r, "..") {
			return filepath.ToSlash(p)
		}
		return filepath.ToSlash(r)
	}
	out := make([]types.KnowledgeNote, 0, len(found))
	for _, n := range found {
		anchors := make([]string, 0, len(n.Anchors))
		for _, a := range n.Anchors {
			if id := knowledge.AnchorNodeID(string(a.Kind), a.Target, scope); id != "" {
				anchors = append(anchors, id)
			}
		}
		out = append(out, types.KnowledgeNote{
			Name:    n.Name,
			Title:   n.Title,
			Path:    relPath(n.Path),
			Tags:    n.Tags,
			Anchors: anchors,
		})
	}
	return out
}

// LoadPackages reads the manifests resolved for each project. Lockfiles can
// live above the project, so their paths are relative to the workspace.
func LoadPackages(ctx context.Context, projects types.ProjectsOutput, log *slog.Logger) map[string][]types.KnowledgePackage {
	out := map[string][]types.KnowledgePackage{}
	for _, p := range projects.Projects {
		if p.Dir == "" {
			continue
		}
		var unread []string
		for _, manifest := range p.Manifests {
			r, ok := deps.Readers[manifest]
			if !ok {
				continue
			}
			lock := ""
			for _, l := range p.Lockfiles {
				if r.UnderstandsLock(l) {
					lock = filepath.Join(projects.Workspace, filepath.FromSlash(l))
					break
				}
			}
			pkgs := r.Read(filepath.Join(p.Dir, manifest), lock)
			out[p.Path] = append(out[p.Path], pkgs...)
			if len(r.Locks) == 0 || len(pkgs) > 0 {
				continue
			}
			if lock != "" {
				unread = append(unread, fmt.Sprintf("%s read, %s pinned none of its dependencies (a format this reader does not understand, or none declared); no %s nodes for %s",
					manifest, filepath.Base(lock), r.Manager, p.Path))
			} else {
				unread = append(unread, fmt.Sprintf("%s read, no lockfile it understands (%s); no %s nodes for %s",
					manifest, strings.Join(r.Locks, ", "), r.Manager, p.Path))
			}
		}
		if len(out[p.Path]) == 0 {
			delete(out, p.Path)
		}
		if len(unread) > 0 {
			log.InfoContext(ctx, "a manifest yielded no package versions",
				slog.String("project", p.Path), slog.String("detail", strings.Join(unread, "; ")))
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
