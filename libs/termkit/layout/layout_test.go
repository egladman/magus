package layout_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/termkit"
	"github.com/egladman/magus/libs/termkit/layout"
	"github.com/egladman/magus/libs/termkit/screen"
)

type TreeSuite struct {
	suite.Suite
}

func TestTreeSuite(t *testing.T) {
	suite.Run(t, new(TreeSuite))
}

func branch(depth int, label string) layout.Branch {
	return layout.Branch{Depth: depth, Label: []termkit.Span{{Text: label}}}
}

func fixture() []layout.Branch {
	return []layout.Branch{
		branch(0, "root"),
		branch(1, "a"),
		branch(2, "a1"),
		branch(2, "a2"),
		branch(1, "b"),
		branch(2, "b1"),
	}
}

func texts(lines []termkit.Line) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		var b strings.Builder
		for _, sp := range l.SpansCopy() {
			b.WriteString(sp.Text)
		}
		out[i] = b.String()
	}
	return out
}

func (s *TreeSuite) TestTreeClosesTheLastSiblingAtEveryDepth() {
	s.Equal([]string{
		"root",
		"├── a",
		"│   ├── a1",
		"│   ╰── a2",
		"╰── b",
		"    ╰── b1",
	}, texts(layout.Tree(fixture(), false, "")))
}

func (s *TreeSuite) TestTreeDrawsTheASCIISetAtTheSameWidth() {
	s.Equal([]string{
		"root",
		"|-- a",
		"|   |-- a1",
		"|   `-- a2",
		"`-- b",
		"    `-- b1",
	}, texts(layout.Tree(fixture(), true, "")))
}

func (s *TreeSuite) TestGuidesHaveOneWidthInBothModes() {
	for _, ascii := range []bool{false, true} {
		g := layout.GuidesFor(ascii)
		for _, glyph := range []string{g.Fork, g.Last, g.Continue, g.Space} {
			s.Equal(4, layout.Cols(glyph), "ascii=%v glyph %q", ascii, glyph)
		}
	}
}

func (s *TreeSuite) TestTreeWritesNoTrailingSpace() {
	branches := append(fixture(),
		layout.Branch{Depth: 1},
		layout.Branch{Depth: 2, Change: layout.ChangeAdded},
		layout.Branch{Depth: 0, Change: layout.ChangeNone},
	)
	for _, ascii := range []bool{false, true} {
		term := screen.New(40, len(branches)+1)
		for _, row := range texts(layout.Tree(branches, ascii, "")) {
			_, err := term.Write([]byte(row + "\r\n"))
			s.Require().NoError(err)
		}
		s.Empty(term.TrailingSpaceRows(), "ascii=%v", ascii)
	}
}

func (s *TreeSuite) TestTreeDrawsNoGutterWhenNothingChanges() {
	rows := texts(layout.Tree(fixture(), false, ""))
	s.Equal("root", rows[0])
	s.Equal("├── a", rows[1])
}

func (s *TreeSuite) TestTreeGutterCarriesTheChangeGlyph() {
	branches := []layout.Branch{
		branch(0, "root"),
		{Depth: 1, Label: []termkit.Span{{Text: "new"}}, Change: layout.ChangeAdded},
		{Depth: 1, Label: []termkit.Span{{Text: "old"}}, Change: layout.ChangeRemoved},
		{Depth: 1, Label: []termkit.Span{{Text: "here"}}, Change: layout.ChangeMoved, Note: "was there"},
	}
	s.Equal([]string{
		" root",
		"+├── new",
		"-├── old",
		"~╰── here (was there)",
	}, texts(layout.Tree(branches, false, "")))
}

func (s *TreeSuite) TestTreeWritesTagsAsTrailingWords() {
	branches := []layout.Branch{
		branch(0, "api"),
		{Depth: 1, Label: []termkit.Span{{Text: "auth"}}, Tag: layout.TagRepeat},
		{Depth: 1, Label: []termkit.Span{{Text: "api"}}, Tag: layout.TagCycle, Change: layout.ChangeMoved, Note: "was cmd/api"},
	}
	s.Equal([]string{
		" api",
		" ├── auth (repeat)",
		"~╰── api (was cmd/api) (cycle)",
	}, texts(layout.Tree(branches, false, "")))
}

func (s *TreeSuite) TestAMovedBranchWithoutANoteSaysSo() {
	branches := []layout.Branch{{Label: []termkit.Span{{Text: "pkg"}}, Change: layout.ChangeMoved}}
	s.Equal([]string{"~pkg (moved)"}, texts(layout.Tree(branches, false, "")))
}

func (s *TreeSuite) TestTreeStylesTheGuidesAndKeepsTheLabelStyle() {
	branches := []layout.Branch{
		branch(0, "root"),
		{Depth: 1, Label: []termkit.Span{{Text: "leaf", Style: termkit.SGRBold}}},
	}
	spans := layout.Tree(branches, false, termkit.SGRDim)[1].SpansCopy()
	s.Equal([]termkit.Span{
		{Text: "╰── ", Style: termkit.SGRDim},
		{Text: "leaf", Style: termkit.SGRBold},
	}, spans)
}

func (s *TreeSuite) TestASingleBranchIsItsLabel() {
	s.Equal([]string{"only"}, texts(layout.Tree([]layout.Branch{branch(0, "only")}, true, "")))
}

func (s *TreeSuite) TestPathNodesRootsAtTheCommonDirectory() {
	got := layout.PathNodes([]string{"internal/b", "internal/a/x.go"})
	s.Equal([]string{
		"internal/",
		"├── a/",
		"│   ╰── x.go",
		"╰── b",
	}, texts(layout.Tree(got, false, "")))
	s.Equal([]int{0, 1, 2, 1}, depths(got))
}

func (s *TreeSuite) TestPathNodesEndsADirectoryThatIsNotANodeInASlash() {
	got := texts(layout.Tree(layout.PathNodes([]string{"lib", "lib/x/y", "tools"}), false, ""))
	s.Equal([]string{
		"lib",
		"╰── x/",
		"    ╰── y",
		"tools",
	}, got)
}

func (s *TreeSuite) TestPathNodesOfASinglePathIsOneNode() {
	s.Equal([]string{"internal/cache/band.go"},
		texts(layout.Tree(layout.PathNodes([]string{"internal/cache/band.go"}), false, "")))
}

func depths(branches []layout.Branch) []int {
	out := make([]int, len(branches))
	for i, b := range branches {
		out[i] = b.Depth
	}
	return out
}
