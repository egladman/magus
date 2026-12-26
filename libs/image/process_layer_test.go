package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"

	digest "github.com/opencontainers/go-digest"
	"github.com/stretchr/testify/suite"
)

type processLayerSuite struct{ suite.Suite }

func TestProcessLayer(t *testing.T) { suite.Run(t, new(processLayerSuite)) }

var processHistory, _ = ProcessCreatedBy("build", []string{"/bin/sh", "-c", "make install"}, nil)

// written is a process layer as it was written: its receipt, its tar and its headers in
// tar order, with each file's body.
type written struct {
	layer   Layer
	tar     []byte
	blob    []byte
	headers []*tar.Header
	bodies  map[string]string
}

func (w written) names() []string {
	out := make([]string, len(w.headers))
	for i, h := range w.headers {
		out[i] = h.Name
	}
	return out
}

func (w written) header(name string) *tar.Header {
	for _, h := range w.headers {
		if h.Name == name {
			return h
		}
	}
	return nil
}

// exportAfter is the base root filesystem as a container exports it after a process. Every
// time moves. Each path in drop goes, with what is below it. Each of add replaces the
// entry at its path, or is added.
func exportAfter(drop []string, add ...fixture) []fixture {
	var out []fixture
	for _, f := range baseFixtures() {
		p := tarPath(f.hdr.Name)
		gone := false
		for _, d := range drop {
			gone = gone || p == d || strings.HasPrefix(p, d+"/")
		}
		if !gone {
			out = append(out, retimed(f, 1800000000))
		}
	}
	for _, a := range add {
		at := -1
		for i, f := range out {
			if tarPath(f.hdr.Name) == tarPath(a.hdr.Name) {
				at = i
			}
		}
		if at >= 0 {
			out[at] = a
		} else {
			out = append(out, a)
		}
	}
	return out
}

func (s *processLayerSuite) parent() Index {
	idx, err := RootFSIndex(s.T().Context(), writeLayout(s.T(), tarBytes(s.T(), baseFixtures()...)))
	s.Require().NoError(err)
	return idx
}

func (s *processLayerSuite) write(changed []string, export []fixture) written {
	var blob bytes.Buffer
	layer, err := ProcessLayer(s.T().Context(), &blob, s.parent(), changed, bytes.NewReader(tarBytes(s.T(), export...)), processHistory)
	s.Require().NoError(err)
	gz, err := gzip.NewReader(bytes.NewReader(blob.Bytes()))
	s.Require().NoError(err)
	raw, err := io.ReadAll(gz)
	s.Require().NoError(err)
	out := written{layer: layer, tar: raw, blob: blob.Bytes(), bodies: map[string]string{}}
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		s.Require().NoError(err)
		body, err := io.ReadAll(tr)
		s.Require().NoError(err)
		out.headers = append(out.headers, h)
		out.bodies[h.Name] = string(body)
	}
}

// over indexes the base with w's layer on top, as an unpacker would apply it.
func (s *processLayerSuite) over(w written) Index {
	idx, err := RootFSIndex(s.T().Context(), writeLayout(s.T(), tarBytes(s.T(), baseFixtures()...), w.tar))
	s.Require().NoError(err)
	return idx
}

func (s *processLayerSuite) TestProcessLayerKeepsAHardLinkWithItsTarget() {
	w := s.write([]string{"/usr/bin", "/usr/bin/b", "/usr/bin/m"}, exportAfter(nil,
		fileAt("usr/bin/a", "x", 0o755),
		linkAt("usr/bin/b", "usr/bin/a"),
		fileAt("usr/bin/z", "zz", 0o755),
		linkAt("usr/bin/m", "usr/bin/z"),
	))
	s.Equal([]string{"usr/bin/a", "usr/bin/b", "usr/bin/m", "usr/bin/z"}, w.names(), "a named link brings its inode's other paths")
	s.Equal("x", w.bodies["usr/bin/a"])
	s.Equal([]any{byte(tar.TypeLink), "usr/bin/a"}, []any{w.header("usr/bin/b").Typeflag, w.header("usr/bin/b").Linkname})
	s.Equal("zz", w.bodies["usr/bin/m"], "the first path in tar order holds the bytes")
	s.Equal([]any{byte(tar.TypeLink), "usr/bin/m"}, []any{w.header("usr/bin/z").Typeflag, w.header("usr/bin/z").Linkname})

	z, _ := s.over(w).Lookup("/usr/bin/z")
	s.Equal(IndexEntry{Path: "/usr/bin/z", Kind: EntryFile, Mode: 0o755, Size: 2, Digest: digest.FromString("zz"), HardLink: "/usr/bin/m"}, z)
}

func (s *processLayerSuite) TestProcessLayerKeepsSecurityCapability() {
	w := s.write([]string{"/bin/tool"}, exportAfter(nil,
		withXattr(fileAt("bin/tool", "tool", 0o755), "security.capability", capability),
	))
	s.Equal([]string{"bin/tool", "bin/tool2"}, w.names())
	s.Equal(capability, w.header("bin/tool").PAXRecords[paxXattr+"security.capability"])
	s.Equal(byte(tar.TypeLink), w.header("bin/tool2").Typeflag)

	tool2, _ := s.over(w).Lookup("/bin/tool2")
	s.Equal(map[string]string{"security.capability": capability}, tool2.Xattrs)
}

func (s *processLayerSuite) TestProcessLayerKeepsModeZeroAndSetuid() {
	w := s.write([]string{"/etc/gshadow", "/etc/motd", "/usr/bin/passwd"}, exportAfter(nil,
		fileAt("etc/gshadow", "g", 0),
		fileAt("etc/motd", "hello", 0),
		fileAt("usr/bin/passwd", "p", 0o4755),
	))
	s.Equal([]string{"etc/gshadow", "etc/motd", "usr/bin/passwd"}, w.names())
	s.Equal(int64(0), w.header("etc/gshadow").Mode)
	s.Equal(int64(0), w.header("etc/motd").Mode, "a mode-only change is kept")
	s.Equal(int64(0o4755), w.header("usr/bin/passwd").Mode)
}

func (s *processLayerSuite) TestProcessLayerWritesOneWhiteoutForADeletedFile() {
	w := s.write([]string{"/etc", "/etc/motd"}, exportAfter([]string{"/etc/motd"}))
	s.Equal([]string{"etc/.wh.motd"}, w.names())
	s.Equal(1, w.layer.Whiteouts)
	_, ok := s.over(w).Lookup("/etc/motd")
	s.False(ok)
}

func (s *processLayerSuite) TestProcessLayerWritesOneWhiteoutForADeletedDirectory() {
	w := s.write([]string{"/opt", "/opt/a", "/opt/b"}, exportAfter([]string{"/opt"}))
	s.Equal([]string{".wh.opt"}, w.names(), "one whiteout for the topmost deleted path, none below it")
}

func (s *processLayerSuite) TestProcessLayerWritesAnOpaqueWhiteout() {
	w := s.write([]string{"/opt", "/opt/new"}, exportAfter([]string{"/opt"}, dirAt("opt"), fileAt("opt/new", "n", 0o644)))
	s.Equal([]string{"opt/", "opt/.wh..wh..opq", "opt/new"}, w.names(), "a directory removed and made again")
	for _, h := range w.headers {
		s.Equal(int64(0), h.ModTime.Unix(), h.Name)
	}
	s.Equal(digest.FromBytes(w.tar), w.layer.DiffID)
	s.Equal(digest.FromBytes(w.blob), w.layer.Digest)
	s.Equal(processHistory, w.layer.History.CreatedBy)

	got := []string{}
	for _, e := range s.over(w).Children("/opt") {
		got = append(got, e.Path)
	}
	s.Equal([]string{"/opt/new"}, got)
}

func (s *processLayerSuite) TestProcessLayerReplacesAPathThatChangedKind() {
	w := s.write([]string{"/etc/motd", "/etc/motd/x"}, exportAfter([]string{"/etc/motd"}, dirAt("etc/motd"), fileAt("etc/motd/x", "x", 0o644)))
	s.Equal([]string{"etc/.wh.motd", "etc/motd/", "etc/motd/x"}, w.names(), "the whiteout comes before the new entry at its path")
	motd, _ := s.over(w).Lookup("/etc/motd")
	s.Equal(EntryDirectory, motd.Kind)
}

func (s *processLayerSuite) TestProcessLayerSkipsTheContainerAPIsPathsAndATimeOnlyChange() {
	w := s.write([]string{"/etc", "/etc/hosts", "/etc/motd", "/.dockerenv"}, exportAfter(nil,
		fileAt("etc/hosts", "127.0.0.1 box", 0o644),
		fileAt(".dockerenv", "", 0o755),
	))
	s.Empty(w.names())
	s.Equal([]string{"/.dockerenv", "/etc/hosts"}, w.layer.Skipped)
}

func (s *processLayerSuite) TestProcessLayerRefusesAFifoItWouldKeep() {
	fifo := fixture{hdr: tar.Header{Name: "run/fifo", Typeflag: tar.TypeFifo, Mode: 0o644}}
	_, err := ProcessLayer(s.T().Context(), io.Discard, s.parent(), []string{"/run/fifo"}, bytes.NewReader(tarBytes(s.T(), exportAfter(nil, fifo)...)), processHistory)
	s.Require().ErrorContains(err, "/run/fifo: a device node or a fifo is refused")
}

func (s *processLayerSuite) TestProcessLayerRefusesABadCall() {
	_, err := ProcessLayer(s.T().Context(), io.Discard, Index{}, []string{"opt/"}, strings.NewReader(""), processHistory)
	s.Require().EqualError(err, `image.process-layer: changed[0] "opt/": want an absolute clean path`)
	_, err = ProcessLayer(s.T().Context(), io.Discard, Index{}, nil, nil, processHistory)
	s.Require().EqualError(err, "image.process-layer: export is nil")
	_, err = ProcessLayer(s.T().Context(), io.Discard, Index{}, nil, strings.NewReader(""), "")
	s.Require().EqualError(err, "image.process-layer: createdBy is empty")
}

func (s *processLayerSuite) TestHistoryHoldsNoEnvValue() {
	got, err := ProcessCreatedBy("build",
		[]string{"/bin/bash", "-euo", "pipefail", "-c", "make install"},
		[]string{"TOKEN=hunter2", "PATH", "CC", "TOKEN"},
	)
	s.Require().NoError(err)
	s.Equal(`build env=CC,PATH,TOKEN -- /bin/bash -euo pipefail -c "make install"`, got)
	s.NotContains(got, "hunter2")
	bare, err := ProcessCreatedBy("build", []string{"", "a"}, nil)
	s.Require().NoError(err)
	s.Equal(`build -- "" a`, bare)
	_, err = ProcessCreatedBy("", []string{"a"}, nil)
	s.Require().ErrorContains(err, "command is empty")
}
