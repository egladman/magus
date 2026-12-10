package apitest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
)

const xattrPrefix = "SCHILY.xattr."

const (
	changeModified = 0
	changeAdded    = 1
	changeDeleted  = 2
)

type change struct {
	Path string
	Kind int
}

// Clone copies t so a container's edits never reach the image it came from.
// Output is not copied: a new container has written nothing.
func (t *Tree) Clone() *Tree {
	out := &Tree{Nodes: make(map[string]Node, len(t.Nodes))}
	for p, n := range t.Nodes {
		n.Data = bytes.Clone(n.Data)
		n.Xattrs = maps.Clone(n.Xattrs)
		out.Nodes[p] = n
	}
	return out
}

func nodeEqual(a, b Node) bool {
	return a.Kind == b.Kind && a.Mode == b.Mode && a.UID == b.UID && a.GID == b.GID &&
		a.Target == b.Target && bytes.Equal(a.Data, b.Data) && maps.Equal(a.Xattrs, b.Xattrs)
}

// changesFrom lists t against orig the way the container API does. Each ancestor
// directory of a changed path is listed as modified. A deleted tree is listed as
// its topmost path alone.
func (t *Tree) changesFrom(orig *Tree) []change {
	kinds := map[string]int{}
	for p, n := range t.Nodes {
		o, ok := orig.Nodes[p]
		switch {
		case !ok:
			kinds[p] = changeAdded
		case !nodeEqual(n, o):
			kinds[p] = changeModified
		}
	}
	for p := range orig.Nodes {
		if _, ok := t.Nodes[p]; ok {
			continue
		}
		parent := path.Dir(p)
		_, parentWas := orig.Nodes[parent]
		_, parentIs := t.Nodes[parent]
		if parent != "/" && parentWas && !parentIs {
			continue
		}
		kinds[p] = changeDeleted
	}
	for p := range maps.Clone(kinds) {
		for dir := path.Dir(p); dir != "/" && dir != "."; dir = path.Dir(dir) {
			_, inOrig := orig.Nodes[dir]
			_, inCur := t.Nodes[dir]
			if _, listed := kinds[dir]; !listed && inOrig && inCur {
				kinds[dir] = changeModified
			}
		}
	}
	out := make([]change, 0, len(kinds))
	for _, p := range slices.Sorted(maps.Keys(kinds)) {
		out = append(out, change{Path: p, Kind: kinds[p]})
	}
	return out
}

// writeTar writes every node as one tar, sorted by path, with every time at Unix 0.
// A hard link follows the entries it points at, as tar writes them.
func (t *Tree) writeTar(w io.Writer) error {
	tw := tar.NewWriter(w)
	paths := slices.Sorted(maps.Keys(t.Nodes))
	for _, links := range []bool{false, true} {
		for _, p := range paths {
			n := t.Nodes[p]
			if p == "/" || (n.Kind == NodeHardLink) != links {
				continue
			}
			hdr := &tar.Header{
				Name: strings.TrimPrefix(p, "/"), Mode: int64(n.Mode), Uid: n.UID, Gid: n.GID,
				ModTime: time.Unix(0, 0),
			}
			switch n.Kind {
			case NodeDirectory:
				hdr.Typeflag = tar.TypeDir
				hdr.Name += "/"
			case NodeSymlink:
				hdr.Typeflag = tar.TypeSymlink
				hdr.Linkname = n.Target
			case NodeHardLink:
				hdr.Typeflag = tar.TypeLink
				hdr.Linkname = strings.TrimPrefix(n.Target, "/")
			case NodeFile:
				hdr.Typeflag = tar.TypeReg
				hdr.Size = int64(len(n.Data))
			default:
				return fmt.Errorf("apitest: %s has the unknown kind %q", p, n.Kind)
			}
			if len(n.Xattrs) > 0 {
				hdr.PAXRecords = map[string]string{}
				for k, v := range n.Xattrs {
					hdr.PAXRecords[xattrPrefix+k] = v
				}
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if n.Kind == NodeFile {
				if _, err := tw.Write(n.Data); err != nil {
					return err
				}
			}
		}
	}
	return tw.Close()
}

// applyLayer lays one layer tar over t, honouring the image-spec's whiteouts.
func (t *Tree) applyLayer(r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		p := path.Clean("/" + hdr.Name)
		dir, base := path.Split(p)
		switch {
		case base == ".wh..wh..opq":
			t.removeBelow(path.Clean(dir))
			continue
		case strings.HasPrefix(base, ".wh."):
			gone := path.Join(dir, strings.TrimPrefix(base, ".wh."))
			delete(t.Nodes, gone)
			t.removeBelow(gone)
			continue
		}
		n := Node{Mode: uint32(hdr.Mode), UID: hdr.Uid, GID: hdr.Gid}
		for k, v := range hdr.PAXRecords {
			if x, ok := strings.CutPrefix(k, xattrPrefix); ok {
				if n.Xattrs == nil {
					n.Xattrs = map[string]string{}
				}
				n.Xattrs[x] = v
			}
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			n.Kind = NodeDirectory
		case tar.TypeSymlink:
			n.Kind = NodeSymlink
			n.Target = hdr.Linkname
		case tar.TypeLink:
			n.Kind = NodeHardLink
			n.Target = path.Clean("/" + hdr.Linkname)
		case tar.TypeReg:
			n.Kind = NodeFile
			if n.Data, err = io.ReadAll(tr); err != nil {
				return err
			}
		default:
			return fmt.Errorf("apitest: %s has the unsupported tar type %q", p, hdr.Typeflag)
		}
		t.Nodes[p] = n
	}
}

func (t *Tree) removeBelow(dir string) {
	prefix := strings.TrimSuffix(dir, "/") + "/"
	for p := range t.Nodes {
		if strings.HasPrefix(p, prefix) {
			delete(t.Nodes, p)
		}
	}
}

// gunzipIfGzip answers b as a reader, decompressed when it starts with the gzip magic.
func gunzipIfGzip(b []byte) (io.Reader, error) {
	if len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b {
		return gzip.NewReader(bytes.NewReader(b))
	}
	return bytes.NewReader(b), nil
}
