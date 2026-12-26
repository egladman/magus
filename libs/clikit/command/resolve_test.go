package command

import (
	"testing"

	"github.com/stretchr/testify/suite"
)

type ResolveSuite struct{ suite.Suite }

func TestResolveSuite(t *testing.T) { suite.Run(t, new(ResolveSuite)) }

var resolveTree = Command{Name: "tool", Closed: true, Children: []Command{
	{Name: "ls", Children: []Command{{Name: "jobs"}}},
	{Name: "job", Closed: true, Children: []Command{{Name: "exec"}, {Name: "exit"}}},
}}

func (s *ResolveSuite) TestTheWalkStopsAtALeaf() {
	s.Equal(Resolution{
		Path:  []string{"job", "exec"},
		Chain: []Command{resolveTree.Children[1], resolveTree.Children[1].Children[0]},
	}, Resolve(resolveTree, []string{"job", "exec", "row"}))
}

func (s *ResolveSuite) TestAnOpenCommandReadsAnUnknownWordAsAnOperand() {
	s.Equal(Resolution{Path: []string{"ls"}, Chain: []Command{resolveTree.Children[0]}},
		Resolve(resolveTree, []string{"ls", "internal/guard"}))
}

func (s *ResolveSuite) TestAClosedCommandRefusesAWordNamingNoChild() {
	s.Equal(Resolution{Path: []string{"job"}, Chain: []Command{resolveTree.Children[1]}, Unknown: "exce"},
		Resolve(resolveTree, []string{"job", "exce"}))
	s.Equal(Resolution{Unknown: "jbo"}, Resolve(resolveTree, []string{"jbo"}))
}

func (s *ResolveSuite) TestCheckRefusesAClosedUsageListingOtherWordsThanItsChildren() {
	job := Command{Name: "job", Usage: "tool job <exec|exit|rm>", Closed: true, Children: []Command{{Name: "exec"}, {Name: "exit"}}}
	s.ErrorContains(Check(Command{Name: "tool", Children: []Command{job}}),
		"command:job is Closed and its Usage lists <exec|exit|rm>, but its children are <exec|exit>")
}

func (s *ResolveSuite) TestCheckRefusesAClosedCommandWithNoChildren() {
	s.ErrorContains(Check(Command{Name: "tool", Closed: true}), "command:tool is Closed with no Children")
}

func (s *ResolveSuite) TestCheckTakesAClosedUsageListingItsChildrenInAnyOrder() {
	s.NoError(Check(Command{Name: "tool", Usage: "tool <ls|job> [flags]", Closed: true, Children: resolveTree.Children}))
}

func (s *ResolveSuite) TestAHiddenChildResolvesAndAClosedUsageLeavesItOut() {
	worker := Command{Name: "rotate", Hidden: true}
	server := Command{Name: "server", Usage: "tool server <start> [flags]", Closed: true, Children: []Command{{Name: "start"}, worker}}
	root := Command{Name: "tool", Children: []Command{server}}
	s.Equal(Resolution{Path: []string{"server", "rotate"}, Chain: []Command{server, worker}}, Resolve(root, []string{"server", "rotate"}))
	s.NoError(Check(root))
}

func (s *ResolveSuite) TestVisibleLeavesOutEveryHiddenDescendant() {
	root := Command{Name: "tool", Children: []Command{
		{Name: "server", Children: []Command{{Name: "start"}, {Name: "rotate", Hidden: true}}},
		{Name: "debug", Hidden: true},
	}}
	s.Equal(Command{Name: "tool", Children: []Command{{Name: "server", Children: []Command{{Name: "start"}}}}}, root.Visible())
}

func (s *ResolveSuite) TestNoWordsResolveNothing() {
	s.Equal(Resolution{}, Resolve(resolveTree, nil))
}
