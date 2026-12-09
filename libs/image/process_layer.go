package image

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"

	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// containerWrites are the paths a container API writes into every container itself.
var containerWrites = map[string]bool{
	"/.dockerenv":        true,
	"/etc/hosts":         true,
	"/etc/hostname":      true,
	"/etc/resolv.conf":   true,
	"/run/.containerenv": true,
}

// ProcessLayer writes to w one layer of what a process did: export is its stopped
// container's tar, changed the paths it touched. Deletions come from parent, never
// changed. A path is kept when more than its time differs, at any mode. The container
// API's own paths are skipped. A device node or fifo is refused.
func ProcessLayer(ctx context.Context, w io.Writer, parent Index, changed []string, export io.Reader, createdBy string) (Layer, error) {
	if err := ctx.Err(); err != nil {
		return Layer{}, err
	}
	if w == nil {
		return Layer{}, fmt.Errorf("image.process-layer: w is nil")
	}
	if export == nil {
		return Layer{}, fmt.Errorf("image.process-layer: export is nil")
	}
	if createdBy == "" {
		return Layer{}, fmt.Errorf("image.process-layer: createdBy is empty")
	}
	touched := map[string]bool{}
	var skipped []string
	for i, p := range changed {
		if p == "" || p[0] != '/' || path.Clean(p) != p {
			return Layer{}, fmt.Errorf("image.process-layer: changed[%d] %q: want an absolute clean path", i, p)
		}
		if containerWrites[p] {
			skipped = append(skipped, p)
			continue
		}
		touched[p] = true
	}
	slices.Sort(skipped)
	dir, err := os.MkdirTemp("", "magus-process-layer-*")
	if err != nil {
		return Layer{}, fmt.Errorf("image.process-layer: %w", err)
	}
	defer os.RemoveAll(dir)
	sp := &spool{dir: dir, want: func(e IndexEntry) bool {
		old, ok := parent.Lookup(e.Path)
		return touched[e.Path] || !ok || old.Kind != e.Kind
	}}
	got, err := readExport(ctx, export, touched, sp)
	if err != nil {
		return Layer{}, fmt.Errorf("image.process-layer: export: %w", err)
	}
	entries, err := processEntries(parent, got, touched, sp)
	if err != nil {
		return Layer{}, fmt.Errorf("image.process-layer: %w", err)
	}
	sortEntries(entries)
	if err := normalizeHardLinks(entries); err != nil {
		return Layer{}, fmt.Errorf("image.process-layer: %w", err)
	}
	blob, err := writeLayer(ctx, w, entries, maxLayerBytes)
	if err != nil {
		return Layer{}, err
	}
	layer := Layer{
		Descriptor: blob.descriptor,
		DiffID:     blob.diffID,
		Entries:    listEntries(entries),
		History:    ocispec.History{CreatedBy: createdBy},
		Skipped:    slices.Compact(skipped),
	}
	countEntries(&layer, entries)
	return layer, nil
}

// exported is an export's root filesystem: every entry, and the paths holding a device
// node or a fifo, which no entry kind holds yet.
type exported struct {
	entries map[string]IndexEntry
	special map[string]bool
}

func (x exported) present(p string) bool {
	_, ok := x.entries[p]
	return ok || x.special[p]
}

func readExport(ctx context.Context, r io.Reader, touched map[string]bool, sp *spool) (exported, error) {
	got := exported{entries: map[string]IndexEntry{}, special: map[string]bool{}}
	seen := func(p string) (IndexEntry, bool) {
		e, ok := got.entries[p]
		return e, ok
	}
	tr := tar.NewReader(&ctxReader{ctx: ctx, r: r})
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return got, nil
		}
		if err != nil {
			return exported{}, err
		}
		m, err := readMember(hdr, tr, seen, sp)
		if err != nil {
			return exported{}, err
		}
		p := m.entry.Path
		switch {
		case m.whiteout || m.opaque:
			return exported{}, fmt.Errorf("%s: an export is a root filesystem and holds no whiteout", hdr.Name)
		case p == "/" || containerWrites[p]:
		case m.special && touched[p]:
			return exported{}, fmt.Errorf("%s: a device node or a fifo is refused until ADR 0075 row 21", p)
		case m.special:
			got.special[p] = true
		default:
			got.entries[p] = m.entry
		}
	}
}

// processEntries is the layer's entries, unsorted. A path the export lacks gets one
// whiteout for its subtree. A path whose kind changed gets a whiteout and its new
// entry. A directory none of whose children survives gets one opaque marker.
func processEntries(parent Index, got exported, touched map[string]bool, sp *spool) ([]entry, error) {
	total, surviving := map[string]int{}, map[string]int{}
	for e := range parent.Walk("/") {
		dir := path.Dir(e.Path)
		total[dir]++
		if got.present(e.Path) {
			surviving[dir]++
		}
	}
	var out []entry
	covered, forced := map[string]bool{}, map[string]bool{}
	isCovered := func(p string) bool { return coveredBelow(p, func(d string) bool { return covered[d] }) }
	for old := range parent.Walk("/") {
		p := old.Path
		if p == "/" || containerWrites[p] || isCovered(p) {
			continue
		}
		now, ok := got.entries[p]
		switch {
		case !got.present(p):
			out = append(out, entry{path: p, kind: EntryWhiteout, origin: "deleted"})
			covered[p] = true
		case !ok:
			return nil, fmt.Errorf("%s: a device node or a fifo replaces a %s, which is refused until ADR 0075 row 21", p, old.Kind)
		case now.Kind != old.Kind:
			out = append(out, entry{path: p, kind: EntryWhiteout, origin: "deleted"})
			covered[p], forced[p] = true, true
		case old.Kind == EntryDirectory && total[p] > 0 && surviving[p] == 0:
			out = append(out, entry{path: p, kind: EntryOpaque, origin: "opaque"})
			covered[p], forced[p] = true, true
		}
	}

	kept := map[string]IndexEntry{}
	for p, now := range got.entries {
		old, inParent := parent.Lookup(p)
		if forced[p] || isCovered(p) || touched[p] && (!inParent || !sameEntry(old, now)) {
			kept[p] = now
		}
	}
	if err := keepInodes(kept, got); err != nil {
		return nil, err
	}
	for _, p := range slices.Sorted(maps.Keys(kept)) {
		e := kept[p]
		en := entry{path: p, kind: e.Kind, target: e.Target, mode: e.Mode, uid: e.UID, gid: e.GID, xattrs: e.Xattrs, origin: "changed"}
		if e.Kind == EntryFile {
			en.size, en.hardlink = e.Size, e.HardLink
			if e.HardLink == "" {
				en.source = sp.path(e.Digest)
				if _, err := os.Lstat(en.source); err != nil {
					return nil, fmt.Errorf("%s: no bytes were kept for it: a hard link the change list names shares its inode, and the change list does not name it", p)
				}
			}
		}
		out = append(out, en)
	}
	return out, nil
}

// keepInodes widens kept so a hard-linked inode is whole in the layer. A kept link
// brings the inode's first path, and a kept first path brings every link to it.
func keepInodes(kept map[string]IndexEntry, got exported) error {
	for _, p := range slices.Sorted(maps.Keys(kept)) {
		first := kept[p].HardLink
		if first == "" {
			continue
		}
		if _, ok := kept[first]; ok {
			continue
		}
		e, ok := got.entries[first]
		if !ok {
			return fmt.Errorf("hard link %s targets %s, which the export does not hold", p, first)
		}
		kept[first] = e
	}
	for p, e := range got.entries {
		if _, ok := kept[e.HardLink]; ok && e.HardLink != "" {
			kept[p] = e
		}
	}
	return nil
}

// sameEntry reports whether a and b differ in nothing a layer records. Times never
// count: every time in a magus layer is the Unix epoch.
func sameEntry(a, b IndexEntry) bool {
	return a.Kind == b.Kind && a.Mode == b.Mode && a.UID == b.UID && a.GID == b.GID &&
		a.Size == b.Size && a.Digest == b.Digest && a.Target == b.Target &&
		a.HardLink == b.HardLink && maps.Equal(a.Xattrs, b.Xattrs)
}
