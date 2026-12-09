package image

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
	digest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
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
	Size     int64         // 0 except for a file
	Digest   digest.Digest // a file's bytes; empty for any other kind
	Target   string        // a symlink's
	HardLink string        // the absolute path a hard-linked file shares its inode with
	Xattrs   map[string]string
}

// Index is the root filesystem of one image: every path its layers leave once each
// whiteout and opaque directory has removed what it covers. The zero Index is an empty
// root filesystem. An Index is read-only and safe for concurrent use.
type Index struct {
	entries map[string]IndexEntry
}

// RootFSIndex reads every layer of l's image in order and indexes the root filesystem
// they leave. It extracts nothing to the host. A layout with no descriptor is opened at
// its only image, and that image must hold exactly one platform manifest. A device node
// or a fifo in any layer is refused, naming its path.
func RootFSIndex(ctx context.Context, l Layout) (Index, error) {
	if err := ctx.Err(); err != nil {
		return Index{}, err
	}
	if l.Path == "" {
		return Index{}, fmt.Errorf("image.rootfs: the layout has no path")
	}
	l, err := openedLayout(ctx, l)
	if err != nil {
		return Index{}, fmt.Errorf("image.rootfs: %w", err)
	}
	manifests, err := l.Manifests(ctx)
	if err != nil {
		return Index{}, fmt.Errorf("image.rootfs: %w", err)
	}
	if len(manifests) != 1 {
		return Index{}, fmt.Errorf("image.rootfs: %s holds %d platform manifests: open one platform's manifest as the layout", l.Path, len(manifests))
	}
	m, err := l.manifest(ctx, manifests[0])
	if err != nil {
		return Index{}, fmt.Errorf("image.rootfs: %w", err)
	}
	idx, err := indexLayers(ctx, l.Path, m.Layers, nil)
	if err != nil {
		return Index{}, fmt.Errorf("image.rootfs: %w", err)
	}
	return idx, nil
}

func openedLayout(ctx context.Context, l Layout) (Layout, error) {
	if l.Descriptor.Digest != "" {
		return l, nil
	}
	return OpenLayout(ctx, l.Path, "")
}

// platformIndex indexes the root filesystem of l's manifest for p, spooling the bytes sp
// wants.
func platformIndex(ctx context.Context, l Layout, p Platform, sp *spool) (Index, error) {
	l, err := openedLayout(ctx, l)
	if err != nil {
		return Index{}, err
	}
	m, err := l.Manifest(ctx, p)
	if err != nil {
		return Index{}, err
	}
	return indexLayers(ctx, l.Path, m.Layers, sp)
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

// ProcessCreatedBy is the history entry [ProcessLayer] takes for a process with args
// and env names: the names sorted, then the argv. A value never appears in it, so a
// name carrying "=value" is cut at the "=".
func ProcessCreatedBy(args, envNames []string) string { return createdBy(args, envNames) }

// member is one tar entry read from a layer or an export.
type member struct {
	entry    IndexEntry
	whiteout bool // entry.Path is deleted from the layers below
	opaque   bool // entry.Path's children in the layers below are deleted
	special  bool // a device node or a fifo, which no entry kind holds yet
}

// spool keeps the bytes of the files want takes, one file per digest under dir. A layer
// is written sorted from a stream read once, so its bytes wait here. A nil spool keeps
// nothing.
type spool struct {
	dir  string
	want func(IndexEntry) bool
}

func (s *spool) path(d digest.Digest) string {
	if s == nil || d == "" {
		return ""
	}
	return filepath.Join(s.dir, d.Encoded())
}

// read hashes r and, when s wants e, keeps its bytes.
func (s *spool) read(e IndexEntry, r io.Reader) (digest.Digest, error) {
	dg := digest.Canonical.Digester()
	if s == nil || !s.want(e) {
		if _, err := io.Copy(dg.Hash(), r); err != nil {
			return "", err
		}
		return dg.Digest(), nil
	}
	f, err := os.CreateTemp(s.dir, ".part-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(io.MultiWriter(f, dg.Hash()), r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), s.path(dg.Digest()))
	}
	if err != nil {
		_ = os.Remove(f.Name()) // the caller removes the spool directory either way
		return "", err
	}
	return dg.Digest(), nil
}

// readMember reads the entry hdr opens. seen resolves a hard link's target.
func readMember(hdr *tar.Header, r io.Reader, seen func(string) (IndexEntry, bool), sp *spool) (member, error) {
	p := tarPath(hdr.Name)
	base, dir := path.Base(p), path.Dir(p)
	switch {
	case base == ".wh..wh..opq":
		return member{entry: IndexEntry{Path: dir}, opaque: true}, nil
	case strings.HasPrefix(base, ".wh."):
		return member{entry: IndexEntry{Path: path.Join(dir, strings.TrimPrefix(base, ".wh."))}, whiteout: true}, nil
	}
	mode, err := modeFromHeader(hdr.Mode)
	if err != nil {
		return member{}, fmt.Errorf("%s: %w", p, err)
	}
	e := IndexEntry{Path: p, Mode: mode, UID: hdr.Uid, GID: hdr.Gid, Xattrs: headerXattrs(hdr)}
	switch hdr.Typeflag {
	case tar.TypeReg:
		e.Kind, e.Size = EntryFile, hdr.Size
		if e.Digest, err = sp.read(e, r); err != nil {
			return member{}, fmt.Errorf("%s: %w", p, err)
		}
	case tar.TypeLink:
		return hardLink(p, tarPath(hdr.Linkname), seen)
	case tar.TypeSymlink:
		e.Kind, e.Target = EntrySymlink, hdr.Linkname
	case tar.TypeDir:
		e.Kind = EntryDirectory
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return member{entry: e, special: true}, nil
	default:
		return member{}, fmt.Errorf("%s: tar type %q is not a file, hard link, symlink or directory", p, hdr.Typeflag)
	}
	return member{entry: e}, nil
}

// hardLink is the entry at p sharing target's inode. HardLink always names the first
// path of the inode, so a link to a link resolves in one step.
func hardLink(p, target string, seen func(string) (IndexEntry, bool)) (member, error) {
	t, ok := seen(target)
	if !ok {
		return member{}, fmt.Errorf("hard link %s targets %s, which nothing before it holds", p, target)
	}
	if t.Kind != EntryFile {
		return member{}, fmt.Errorf("hard link %s targets %s, a %s", p, target, t.Kind)
	}
	if t.HardLink == "" {
		t.HardLink = target
	}
	t.Path = p
	return member{entry: t}, nil
}

// tarPath is a tar name as an absolute clean path: "./etc/", "etc" and "/etc" are all
// "/etc".
func tarPath(name string) string { return path.Clean("/" + name) }

const paxXattr = "SCHILY.xattr."

func headerXattrs(hdr *tar.Header) map[string]string {
	var out map[string]string
	for k, v := range hdr.PAXRecords {
		name, ok := strings.CutPrefix(k, paxXattr)
		if !ok {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = v
	}
	return out
}

// indexLayers applies layers, bottom first, from the layout at dir.
func indexLayers(ctx context.Context, dir string, layers []ocispec.Descriptor, sp *spool) (Index, error) {
	entries := map[string]IndexEntry{}
	for _, l := range layers {
		if err := applyLayer(ctx, entries, dir, l, sp); err != nil {
			return Index{}, fmt.Errorf("layer %s: %w", l.Digest, err)
		}
	}
	return Index{entries: entries}, nil
}

// applyLayer reads one layer blob, verifying it, and applies it to entries. Whiteouts
// and opaque markers delete only what lower layers left, wherever they sit in the
// stream. So they apply before the layer's own entries.
func applyLayer(ctx context.Context, entries map[string]IndexEntry, dir string, desc ocispec.Descriptor, sp *spool) error {
	if err := checkDigest(desc.Digest); err != nil {
		return err
	}
	f, err := os.Open(blobPath(dir, desc.Digest))
	if err != nil {
		return err
	}
	defer f.Close()
	verifier := desc.Digest.Verifier()
	counted := &countWriter{}
	raw := io.TeeReader(f, io.MultiWriter(verifier, counted))
	r, closeR, err := decompressLayer(desc.MediaType, raw)
	if err != nil {
		return err
	}
	defer closeR()

	var adds []IndexEntry
	whiteouts, opaques := map[string]bool{}, map[string]bool{}
	pending := map[string]IndexEntry{}
	seen := func(p string) (IndexEntry, bool) {
		if e, ok := pending[p]; ok {
			return e, true
		}
		e, ok := entries[p]
		return e, ok
	}
	tr := tar.NewReader(&ctxReader{ctx: ctx, r: r})
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		m, err := readMember(hdr, tr, seen, sp)
		if err != nil {
			return err
		}
		switch {
		case m.special:
			return fmt.Errorf("%s: a device node or a fifo is not indexed until ADR 0075 row 21", m.entry.Path)
		case m.opaque:
			opaques[m.entry.Path] = true
		case m.whiteout:
			whiteouts[m.entry.Path] = true
		case m.entry.Path != "/":
			adds = append(adds, m.entry)
			pending[m.entry.Path] = m.entry
		}
	}
	if _, err := io.Copy(io.Discard, raw); err != nil {
		return err
	}
	if counted.n != desc.Size || !verifier.Verified() {
		return fmt.Errorf("blob does not match its descriptor (%d bytes read, %d described)", counted.n, desc.Size)
	}
	deleteCovered(entries, whiteouts, opaques)
	for _, e := range adds {
		put(entries, e)
	}
	return nil
}

// deleteCovered removes each whited-out path with everything below it, and everything
// below each opaque directory.
func deleteCovered(entries map[string]IndexEntry, whiteouts, opaques map[string]bool) {
	if len(whiteouts) == 0 && len(opaques) == 0 {
		return
	}
	for p := range entries {
		if whiteouts[p] || coveredBelow(p, func(dir string) bool { return whiteouts[dir] || opaques[dir] }) {
			delete(entries, p)
		}
	}
}

// coveredBelow reports whether covered holds a directory strictly above p.
func coveredBelow(p string, covered func(string) bool) bool {
	for dir := p; dir != "/"; {
		dir = path.Dir(dir)
		if covered(dir) {
			return true
		}
	}
	return false
}

// put sets e over what entries holds at its path. A directory over a directory keeps the
// lower one's children; any other replacement removes them.
func put(entries map[string]IndexEntry, e IndexEntry) {
	if old, ok := entries[e.Path]; ok && old.Kind == EntryDirectory && e.Kind != EntryDirectory {
		deleteCovered(entries, nil, map[string]bool{e.Path: true})
	}
	entries[e.Path] = e
}

func decompressLayer(mediaType string, r io.Reader) (io.Reader, func(), error) {
	switch mediaType {
	case ocispec.MediaTypeImageLayer:
		return r, func() {}, nil
	case ocispec.MediaTypeImageLayerGzip, mediaTypeDockerLayerGzip:
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, nil, err
		}
		return gz, func() { _ = gz.Close() }, nil // a reader's Close frees state; the verifier judges the stream
	case ocispec.MediaTypeImageLayerZstd:
		zr, err := zstd.NewReader(r)
		if err != nil {
			return nil, nil, err
		}
		return zr, zr.Close, nil
	}
	return nil, nil, fmt.Errorf("media type %q is not a layer magus reads (tar, tar+gzip, tar+zstd)", mediaType)
}
