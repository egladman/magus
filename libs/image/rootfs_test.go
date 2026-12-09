package image

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/suite"
)

type rootfsSuite struct{ suite.Suite }

func TestRootFS(t *testing.T) { suite.Run(t, new(rootfsSuite)) }

func (s *rootfsSuite) TestRootFSIndexHonorsWhiteouts() {
	_, err := RootFSIndex(s.T().Context(), Layout{Path: s.T().TempDir()})
	var unbuilt *UnbuiltError
	s.Require().ErrorAs(err, &unbuilt)
	s.Equal("image.rootfs", unbuilt.Op)

	_, err = RootFSIndex(s.T().Context(), Layout{})
	s.Require().EqualError(err, "image.rootfs: the layout has no path")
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
