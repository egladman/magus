package image

import (
	"context"
	"fmt"
	"iter"
	"maps"
	"path"
	"slices"
	"strings"
)

// UnbuiltError refuses a call this package declares but does not build yet. Op names the
// call and Missing what it would need to answer.
type UnbuiltError struct {
	Op      string
	Missing string
}

func (e *UnbuiltError) Error() string {
	return fmt.Sprintf("%s is not built yet: %s", e.Op, e.Missing)
}

// IndexEntry is one path of a root filesystem, as the topmost layer holding it left it.
type IndexEntry struct {
	Path     string // absolute
	Kind     EntryKind
	Mode     Mode
	UID, GID int
	Size     int64  // 0 except for a file
	Target   string // a symlink's
	HardLink string // the absolute path a hard-linked file shares its inode with
	Xattrs   map[string]string
}

// Index is the root filesystem of one image: every path its layers leave once each
// whiteout and opaque directory has removed what it covers. The zero Index is an empty
// root filesystem. An Index is read-only and safe for concurrent use.
type Index struct {
	entries map[string]IndexEntry
}

// RootFSIndex reads every layer of l's image in order and indexes the root filesystem
// they leave. It extracts nothing to the host.
func RootFSIndex(ctx context.Context, l Layout) (Index, error) {
	if err := ctx.Err(); err != nil {
		return Index{}, err
	}
	if l.Path == "" {
		return Index{}, fmt.Errorf("image.rootfs: the layout has no path")
	}
	return Index{}, &UnbuiltError{Op: "image.rootfs", Missing: "reading layer blobs and applying whiteouts"}
}

// Lookup returns the entry at the absolute path p; ok is false when the root filesystem
// holds no such path.
func (x Index) Lookup(p string) (e IndexEntry, ok bool) {
	e, ok = x.entries[p]
	return e, ok
}

// Children returns the entries directly below the directory p, sorted by path. It is
// empty when p has no children or is not in the index.
func (x Index) Children(p string) []IndexEntry {
	var out []IndexEntry
	for _, e := range x.entries {
		if e.Path != p && path.Dir(e.Path) == p {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b IndexEntry) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// Walk yields the entry at prefix, when there is one, and every entry below it, sorted by
// path. A prefix of "/" walks the whole root filesystem.
func (x Index) Walk(prefix string) iter.Seq[IndexEntry] {
	below := strings.TrimSuffix(prefix, "/") + "/"
	return func(yield func(IndexEntry) bool) {
		for _, p := range slices.Sorted(maps.Keys(x.entries)) {
			if p != prefix && !strings.HasPrefix(p, below) {
				continue
			}
			if !yield(x.entries[p]) {
				return
			}
		}
	}
}
