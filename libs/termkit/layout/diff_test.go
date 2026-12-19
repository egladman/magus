package layout_test

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/termkit/layout"
)

type DiffSuite struct {
	suite.Suite
}

func TestDiffSuite(t *testing.T) {
	suite.Run(t, new(DiffSuite))
}

func entries(paths ...string) []layout.Entry {
	out := make([]layout.Entry, len(paths))
	for i, p := range paths {
		out[i] = layout.Entry{Path: p}
	}
	return out
}

func (s *DiffSuite) TestDiffMarksWhatOnlyOneSideHolds() {
	got := layout.Diff(entries("pkg/a", "pkg/b"), entries("pkg/b", "pkg/c"))
	s.Equal([]string{
		" pkg/",
		"-├── a",
		" ╰── b",
	}, texts(layout.Tree(got.Before, false, "")))
	s.Equal([]string{
		" pkg/",
		" ├── b",
		"+╰── c",
	}, texts(layout.Tree(got.After, false, "")))
}

func (s *DiffSuite) TestDiffMovesAPathWithTheSameBaseNameAndKey() {
	got := layout.Diff(
		[]layout.Entry{{Path: "internal/foo/codec", Key: "k1"}, {Path: "internal/keep", Key: "k2"}},
		[]layout.Entry{{Path: "internal/bar/codec", Key: "k1"}, {Path: "internal/keep", Key: "k2"}},
	)
	s.Equal([]string{
		" internal/",
		" ├── foo/",
		"~│   ╰── codec (moves to internal/bar/codec)",
		" ╰── keep",
	}, texts(layout.Tree(got.Before, false, "")))
	s.Equal([]string{
		" internal/",
		" ├── bar/",
		"~│   ╰── codec (was internal/foo/codec)",
		" ╰── keep",
	}, texts(layout.Tree(got.After, false, "")))
}

func (s *DiffSuite) TestDiffNeverMovesOnADifferentKey() {
	got := layout.Diff(
		[]layout.Entry{{Path: "pkg/a/codec", Key: "k1"}, {Path: "pkg/keep"}},
		[]layout.Entry{{Path: "pkg/b/codec", Key: "k2"}, {Path: "pkg/keep"}},
	)
	s.Equal(layout.ChangeRemoved, changeOf(got.Before, "codec"))
	s.Equal(layout.ChangeAdded, changeOf(got.After, "codec"))
}

func (s *DiffSuite) TestDiffNeverMovesOnAnEmptyKey() {
	got := layout.Diff(entries("pkg/a/codec", "pkg/keep"), entries("pkg/b/codec", "pkg/keep"))
	s.Equal(layout.ChangeRemoved, changeOf(got.Before, "codec"))
	s.Equal(layout.ChangeAdded, changeOf(got.After, "codec"))
}

func (s *DiffSuite) TestDiffLeavesAnAmbiguousMoveAsAddedAndRemoved() {
	got := layout.Diff(
		[]layout.Entry{{Path: "pkg/a/codec", Key: "k"}, {Path: "pkg/keep"}},
		[]layout.Entry{{Path: "pkg/b/codec", Key: "k"}, {Path: "pkg/c/codec", Key: "k"}, {Path: "pkg/keep"}},
	)
	s.Equal(layout.ChangeRemoved, changeOf(got.Before, "codec"))
	for _, b := range got.After {
		if label(b) == "codec" {
			s.Equal(layout.ChangeAdded, b.Change)
			s.Empty(b.Note)
		}
	}
}

func (s *DiffSuite) TestDiffOfEqualTreesMarksNothing() {
	got := layout.Diff(entries("x/a", "x/b"), entries("x/b", "x/a"))
	s.Equal(got.Before, got.After)
	s.Equal([]string{"x/", "├── a", "╰── b"}, texts(layout.Tree(got.After, false, "")))
}

func label(b layout.Branch) string {
	return texts(layout.Tree([]layout.Branch{{Label: b.Label}}, false, ""))[0]
}

func changeOf(branches []layout.Branch, name string) layout.Change {
	for _, b := range branches {
		if label(b) == name {
			return b.Change
		}
	}
	return "not found"
}
