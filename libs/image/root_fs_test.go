package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	digest "github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
)

// capability is a security.capability value granting cap_net_raw, NUL bytes and all.
const capability = "\x01\x00\x00\x02\x00\x20\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"

// fixture is one tar entry built in a test, with its body when it is a file.
type fixture struct {
	hdr  tar.Header
	body string
}

func fileAt(name, body string, mode int64) fixture {
	return fixture{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(body)), ModTime: time.Unix(1700000000, 0)}, body: body}
}

func dirAt(name string) fixture {
	return fixture{hdr: tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: time.Unix(1700000000, 0)}}
}

func linkAt(name, target string) fixture {
	return fixture{hdr: tar.Header{Name: name, Typeflag: tar.TypeLink, Linkname: target, ModTime: time.Unix(1700000000, 0)}}
}

func withXattr(f fixture, name, value string) fixture {
	f.hdr.PAXRecords = map[string]string{paxXattr + name: value}
	return f
}

func retimed(f fixture, at int64) fixture {
	f.hdr.ModTime = time.Unix(at, 0)
	return f
}

func tarBytes(t *testing.T, members ...fixture) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range members {
		hdr := m.hdr
		require.NoError(t, tw.WriteHeader(&hdr))
		_, err := tw.Write([]byte(m.body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	return buf.Bytes()
}

// writeLayout writes an OCI layout for linux/amd64 whose layers are the given tars,
// bottom first, each gzipped.
func writeLayout(t *testing.T, layers ...[]byte) Layout {
	t.Helper()
	dir := t.TempDir()
	blobs := filepath.Join(dir, "blobs", "sha256")
	require.NoError(t, os.MkdirAll(blobs, 0o755))
	put := func(mediaType string, data []byte) ocispec.Descriptor {
		d := digest.FromBytes(data)
		require.NoError(t, os.WriteFile(filepath.Join(blobs, d.Encoded()), data, 0o644))
		return ocispec.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(data))}
	}
	cfg := ocispec.Image{Platform: ocispec.Platform{OS: "linux", Architecture: "amd64"}, RootFS: ocispec.RootFS{Type: "layers"}}
	descs := []ocispec.Descriptor{}
	for _, l := range layers {
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		_, err := w.Write(l)
		require.NoError(t, err)
		require.NoError(t, w.Close())
		descs = append(descs, put(ocispec.MediaTypeImageLayerGzip, gz.Bytes()))
		cfg.RootFS.DiffIDs = append(cfg.RootFS.DiffIDs, digest.FromBytes(l))
	}
	cfgData, err := json.Marshal(cfg)
	require.NoError(t, err)
	manData, err := json.Marshal(ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    put(ocispec.MediaTypeImageConfig, cfgData),
		Layers:    descs,
	})
	require.NoError(t, err)
	man := put(ocispec.MediaTypeImageManifest, manData)
	idx, err := json.Marshal(ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{man}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.json"), idx, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(layoutMarker), 0o644))
	return Layout{Path: dir}
}

type rootfsSuite struct{ suite.Suite }

func TestRootFS(t *testing.T) { suite.Run(t, new(rootfsSuite)) }

func (s *rootfsSuite) index(layers ...[]byte) Index {
	idx, err := RootFSIndex(s.T().Context(), writeLayout(s.T(), layers...))
	s.Require().NoError(err)
	return idx
}

func (s *rootfsSuite) base() []byte { return tarBytes(s.T(), baseFixtures()...) }

// baseFixtures is a root filesystem holding one of each thing a layer must keep.
func baseFixtures() []fixture {
	return []fixture{
		dirAt("bin"),
		fileAt("bin/tool", "tool", 0o755),
		linkAt("bin/tool2", "bin/tool"),
		dirAt("etc"),
		fileAt("etc/motd", "hello", 0o644),
		fileAt("etc/shadow", "secret", 0),
		dirAt("opt"),
		fileAt("opt/a", "a", 0o644),
		fileAt("opt/b", "b", 0o644),
		dirAt("usr"),
		dirAt("usr/bin"),
		withXattr(fileAt("usr/bin/ping", "ping", 0o755), "security.capability", capability),
		fileAt("usr/bin/su", "su", 0o4755),
		dirAt("var"),
		dirAt("var/log"),
		fileAt("var/log/x", "x", 0o644),
	}
}

func (s *rootfsSuite) TestRootFSIndexKeepsHardLinksXattrsAndAnyMode() {
	idx := s.index(s.base())

	tool, ok := idx.Lookup("/bin/tool")
	s.Require().True(ok)
	tool2, ok := idx.Lookup("/bin/tool2")
	s.Require().True(ok)
	s.Equal(IndexEntry{Path: "/bin/tool2", Kind: EntryFile, Mode: 0o755, Size: 4, Digest: digest.FromString("tool"), HardLink: "/bin/tool"}, tool2)
	s.Empty(tool.HardLink, "the first path of an inode names no other")

	ping, _ := idx.Lookup("/usr/bin/ping")
	s.Equal(map[string]string{"security.capability": capability}, ping.Xattrs)
	shadow, _ := idx.Lookup("/etc/shadow")
	s.Equal(Mode(0), shadow.Mode, "mode 0000 is a mode a process can write")
	su, _ := idx.Lookup("/usr/bin/su")
	s.Equal(Mode(0o4755), su.Mode)
	_, ok = idx.Lookup("/")
	s.False(ok, "the root is not an entry")
}

func (s *rootfsSuite) TestRootFSIndexHonorsWhiteouts() {
	upper := tarBytes(s.T(),
		fileAt("etc/motd", "hi", 0o644),
		fileAt("etc/.wh.motd", "", 0),
		fileAt(".wh.var", "", 0),
		fileAt("opt/.wh..wh..opq", "", 0),
		fileAt("opt/c", "c", 0o644),
		fileAt("usr/bin", "not a directory now", 0o644),
	)
	idx := s.index(s.base(), upper)

	paths := []string{}
	for e := range idx.Walk("/") {
		paths = append(paths, e.Path)
	}
	s.Equal([]string{"/bin", "/bin/tool", "/bin/tool2", "/etc", "/etc/motd", "/etc/shadow", "/opt", "/opt/c", "/usr", "/usr/bin"}, paths)
	motd, _ := idx.Lookup("/etc/motd")
	s.Equal(digest.FromString("hi"), motd.Digest, "a whiteout deletes only what the layers below hold, wherever it sits in the stream")
	bin, _ := idx.Lookup("/usr/bin")
	s.Equal(EntryFile, bin.Kind, "a file over a directory takes its children with it")

	_, err := RootFSIndex(s.T().Context(), Layout{})
	s.Require().EqualError(err, "image.rootfs: the layout has no path")
}

func (s *rootfsSuite) TestRootFSIndexRefusesAFifo() {
	fifo := fixture{hdr: tar.Header{Name: "run/fifo", Typeflag: tar.TypeFifo, Mode: 0o644}}
	_, err := RootFSIndex(s.T().Context(), writeLayout(s.T(), tarBytes(s.T(), fifo)))
	s.Require().ErrorContains(err, "/run/fifo: a device node or a fifo is not indexed")
}

func (s *rootfsSuite) TestRootFSIndexRefusesABlobChangedOnDisk() {
	l := writeLayout(s.T(), s.base())
	opened, err := OpenLayout(s.T().Context(), l.Path, "")
	s.Require().NoError(err)
	m, err := opened.Manifest(s.T().Context(), amd64)
	s.Require().NoError(err)
	blob := blobPath(l.Path, m.Layers[0].Digest)
	data, err := os.ReadFile(blob)
	s.Require().NoError(err)
	data[len(data)-1] ^= 0xff
	s.Require().NoError(os.WriteFile(blob, data, 0o644))
	_, err = RootFSIndex(s.T().Context(), l)
	s.Require().Error(err)
}

func (s *rootfsSuite) TestIndexAnswersLookupChildrenAndWalk() {
	idx := Index{entries: map[string]IndexEntry{
		"/etc":            {Path: "/etc", Kind: EntryDirectory, Mode: ModeDirectory},
		"/etc/ssl":        {Path: "/etc/ssl", Kind: EntryDirectory, Mode: ModeDirectory},
		"/etc/ssl/ca.pem": {Path: "/etc/ssl/ca.pem", Kind: EntryFile, Mode: ModeFile, Size: 3},
		"/etc/hosts":      {Path: "/etc/hosts", Kind: EntryFile, Mode: ModeFile},
		"/etcetera":       {Path: "/etcetera", Kind: EntryFile, Mode: ModeFile},
	}}
	got, ok := idx.Lookup("/etc/ssl/ca.pem")
	s.Require().True(ok)
	s.Equal(int64(3), got.Size)
	_, ok = idx.Lookup("/missing")
	s.False(ok)

	paths := func(es []IndexEntry) []string {
		out := make([]string, len(es))
		for i, e := range es {
			out[i] = e.Path
		}
		return out
	}
	s.Equal([]string{"/etc/hosts", "/etc/ssl"}, paths(idx.Children("/etc")))
	s.Equal([]string{"/etc", "/etcetera"}, paths(idx.Children("/")))
	s.Equal([]string{"/etc", "/etc/hosts", "/etc/ssl", "/etc/ssl/ca.pem"}, paths(slices.Collect(idx.Walk("/etc"))))
	s.Len(slices.Collect(idx.Walk("/")), 5)
	s.Empty(slices.Collect(Index{}.Walk("/")))
}
