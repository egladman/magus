package layout

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type DiffSuite struct {
	suite.Suite
}

func TestDiffSuite(t *testing.T) {
	suite.Run(t, new(DiffSuite))
}

func entries(paths ...string) []Entry {
	out := make([]Entry, len(paths))
	for i, p := range paths {
		out[i] = Entry{Path: p}
	}
	return out
}

func (s *DiffSuite) TestDiffMarksWhatOnlyOneSideHolds() {
	got := Diff(entries("pkg/a", "pkg/b"), entries("pkg/b", "pkg/c"))
	s.Equal([]string{
		" pkg/",
		"-├── a",
		" ╰── b",
	}, texts(Tree(got.Before, false, "")))
	s.Equal([]string{
		" pkg/",
		" ├── b",
		"+╰── c",
	}, texts(Tree(got.After, false, "")))
}

func (s *DiffSuite) TestDiffMovesAPathWithTheSameBaseNameAndKey() {
	got := Diff(
		[]Entry{{Path: "internal/foo/codec", Key: "k1"}, {Path: "internal/keep", Key: "k2"}},
		[]Entry{{Path: "internal/bar/codec", Key: "k1"}, {Path: "internal/keep", Key: "k2"}},
	)
	s.Equal([]string{
		" internal/",
		" ├── foo/",
		"~│   ╰── codec (moves to internal/bar/codec)",
		" ╰── keep",
	}, texts(Tree(got.Before, false, "")))
	s.Equal([]string{
		" internal/",
		" ├── bar/",
		"~│   ╰── codec (was internal/foo/codec)",
		" ╰── keep",
	}, texts(Tree(got.After, false, "")))
}

func (s *DiffSuite) TestDiffNeverMovesOnADifferentKey() {
	got := Diff(
		[]Entry{{Path: "pkg/a/codec", Key: "k1"}, {Path: "pkg/keep"}},
		[]Entry{{Path: "pkg/b/codec", Key: "k2"}, {Path: "pkg/keep"}},
	)
	s.Equal(ChangeRemoved, changeNamed(got.Before, "codec"))
	s.Equal(ChangeAdded, changeNamed(got.After, "codec"))
}

func (s *DiffSuite) TestDiffNeverMovesOnAnEmptyKey() {
	got := Diff(entries("pkg/a/codec", "pkg/keep"), entries("pkg/b/codec", "pkg/keep"))
	s.Equal(ChangeRemoved, changeNamed(got.Before, "codec"))
	s.Equal(ChangeAdded, changeNamed(got.After, "codec"))
}

func (s *DiffSuite) TestDiffLeavesAnAmbiguousMoveAsAddedAndRemoved() {
	got := Diff(
		[]Entry{{Path: "pkg/a/codec", Key: "k"}, {Path: "pkg/keep"}},
		[]Entry{{Path: "pkg/b/codec", Key: "k"}, {Path: "pkg/c/codec", Key: "k"}, {Path: "pkg/keep"}},
	)
	s.Equal(ChangeRemoved, changeNamed(got.Before, "codec"))
	for _, b := range got.After {
		if label(b) == "codec" {
			s.Equal(ChangeAdded, b.Change)
			s.Empty(b.Note)
		}
	}
}

func (s *DiffSuite) TestDiffOfEqualTreesMarksNothing() {
	got := Diff(entries("x/a", "x/b"), entries("x/b", "x/a"))
	s.Equal(got.Before, got.After)
	s.Equal([]string{"x/", "├── a", "╰── b"}, texts(Tree(got.After, false, "")))
}

func label(b Branch) string {
	return texts(Tree([]Branch{{Label: b.Label}}, false, ""))[0]
}

func changeNamed(branches []Branch, name string) Change {
	for _, b := range branches {
		if label(b) == name {
			return b.Change
		}
	}
	return "not found"
}
