package knowledge

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

const trackedShardName = "@tracked"

var trackedNodeID = types.KindTracked + ":."

// trackedUnknownAttr holds why the VCS gave no set. Its leading "/" keeps it apart from
// every directory key.
const trackedUnknownAttr = "/unknown"

// assembleTracked keys one attr per directory holding a tracked file, "." for the root.
// The value lists its own tracked files as "/a.go/b.go/", or "/" for none. No file name
// holds "/", and scrub turns a newline into a space.
func assembleTracked(w *TreeWalk) Shard {
	node := types.KnowledgeNode{
		ID:    trackedNodeID,
		Kind:  types.KindTracked,
		Label: "tracked files",
		Doc:   "The files the VCS tracks in the checkout's index and the directories that hold them, one attr per directory.",
	}
	files, err := w.trackedFiles()
	if err != nil {
		node.Attrs = map[string]string{trackedUnknownAttr: err.Error()}
		return Shard{Name: trackedShardName, Nodes: []types.KnowledgeNode{node}}
	}
	listing := map[string][]string{}
	for _, f := range files {
		dir := path.Dir(f)
		addTrackedDir(listing, dir)
		listing[dir] = append(listing[dir], path.Base(f))
	}
	if len(listing) > 0 {
		node.Attrs = make(map[string]string, len(listing))
	}
	for dir, names := range listing {
		slices.Sort(names)
		node.Attrs[dir] = "/" + strings.Join(names, "/")
		if len(names) > 0 {
			node.Attrs[dir] += "/"
		}
	}
	return Shard{Name: trackedShardName, Nodes: []types.KnowledgeNode{node}}
}

// addTrackedDir adds dir and its parents. A directory already present has its parents
// too, so the climb stops there.
func addTrackedDir(listing map[string][]string, dir string) {
	for {
		if _, ok := listing[dir]; ok {
			return
		}
		listing[dir] = nil
		if dir == "." {
			return
		}
		dir = path.Dir(dir)
	}
}

// TrackedDigest identifies what the VCS tracks under the walk's root, or why it answered
// nothing. Staging a file changes no walked file, so the domain stamp folds this to see it.
func (w *TreeWalk) TrackedDigest() string {
	files, err := w.trackedFiles()
	s := NewInputHash("tracked")
	if err != nil {
		s.String("unknown")
		s.String(err.Error())
		return s.Sum()
	}
	for _, f := range files {
		s.String(f)
	}
	return s.Sum()
}

// trackedFiles asks once per walk: the domain stamp and the assembler both read it.
func (w *TreeWalk) trackedFiles() ([]string, error) {
	w.trackedOnce.Do(func() { w.tracked, w.trackedErr = w.listTracked() })
	return w.tracked, w.trackedErr
}

// listTracked asks the VCS with the walk's top-level entries as pathspecs. Every
// backend's listing expands a directory. So a file under a directory the walk skips,
// such as a committed vendor/, is still listed.
func (w *TreeWalk) listTracked() ([]string, error) {
	ctx := context.Background()
	res, err := vcs.Resolve(ctx, w.root, "", types.VCSOptions{})
	if err != nil {
		return nil, fmt.Errorf("no VCS answered for %s: %w", w.root, err)
	}
	if res.VCS == nil || res.Source == types.VCSSourceDisabled {
		return nil, fmt.Errorf("no VCS answered for %s", w.root)
	}
	markers := vcs.Markers()
	var ask []string
	for _, d := range w.topDirs {
		if !slices.Contains(markers, d) {
			ask = append(ask, d)
		}
	}
	for _, f := range w.files {
		if !strings.Contains(f.rel, "/") {
			ask = append(ask, f.rel)
		}
	}
	if len(ask) == 0 {
		return nil, nil
	}
	got, err := res.VCS.TrackedFiles(ctx, w.root, ask)
	if err != nil {
		return nil, fmt.Errorf("the VCS listed no tracked files: %w", err)
	}
	out := make([]string, 0, len(got))
	for _, p := range got {
		out = append(out, path.Clean(filepath.ToSlash(p)))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// Tracked reports whether path is a tracked file or a directory holding one, and whether
// it is a directory. path is cleaned and workspace-relative; an absolute path, or one
// that climbs out, is absent. Unknown means no set was assembled, the VCS gave none, or
// the attribute cap cut the file's directory listing.
func (g *Graph) Tracked(p string) (types.KnowledgeVerdict, bool) {
	n, ok := g.node(trackedNodeID)
	if !ok || n.Kind != types.KindTracked {
		return types.VerdictUnknown, false
	}
	if _, unknown := n.Attrs[trackedUnknownAttr]; unknown {
		return types.VerdictUnknown, false
	}
	rel := path.Clean(filepath.ToSlash(p))
	if path.IsAbs(rel) || filepath.IsAbs(p) || rel == ".." || strings.HasPrefix(rel, "../") {
		return types.VerdictAbsent, false
	}
	if _, isDir := n.Attrs[rel]; isDir {
		return types.VerdictFound, true
	}
	dir := path.Dir(rel)
	listing, ok := n.Attrs[dir]
	switch {
	case !ok:
		return types.VerdictAbsent, false
	case slices.Contains(strings.Split(strings.Trim(listing, "/"), "/"), path.Base(rel)):
		return types.VerdictFound, false
	case slices.Contains(n.Cut, types.CutAttr(dir)):
		return types.VerdictUnknown, false
	default:
		return types.VerdictAbsent, false
	}
}
