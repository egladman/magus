package view

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/pine/draw"
)

type ScreenSuite struct{ suite.Suite }

func TestScreen(t *testing.T) { suite.Run(t, new(ScreenSuite)) }

// all is every node under n whose attribute name is value, n included.
func all(n *Node, name, value string) []*Node {
	var found []*Node
	for _, a := range n.Attrs {
		if a.Name == name && a.Value == value {
			found = append(found, n)
		}
	}
	for _, c := range n.Children {
		found = append(found, all(c, name, value)...)
	}
	return found
}

func (s *ScreenSuite) draw(screen draw.Screen) *Node {
	drawn, err := Screen(screen, "p{}")
	s.Require().NoError(err)
	return drawn
}

func (s *ScreenSuite) TestAScreenNeedsPlacesUnlessItIsBroken() {
	_, err := Screen(draw.Screen{Title: "Items"}, "")
	s.Require().Error(err)
	drawn := s.draw(draw.Screen{Broken: "two rows share an id"})
	s.Equal("alert", drawn.Attrs[0].Value)
	s.Equal("two rows share an id", drawn.Children[0].Text)
}

func (s *ScreenSuite) TestEveryControlSendsTheIDItCarries() {
	drawn := s.draw(draw.Screen{
		Places:  &draw.Places{},
		Actions: []draw.Action{{ID: "scan", Label: "Scan"}},
		Sheet: &draw.Sheet{Answer: &draw.Action{ID: "save", Label: "Save"}, Blocks: []draw.Block{
			{Field: &draw.Field{ID: "price", Kind: draw.Number}},
			{Field: &draw.Field{ID: "photo", Kind: draw.File}},
			{Choice: &draw.Choice{Options: []draw.Option{{ID: "size-s", Value: "s"}}}},
		}},
	})
	events := map[string][]string{"scan": {"click"}, "save": {"click"}, "price": {"input", "change"}, "photo": {"change"}, "size-s": {"change"}}
	for id, on := range events {
		found := all(drawn, "id", id)
		s.Require().Len(found, 1, id)
		s.Equal(id, found[0].ID)
		s.Equal(on, found[0].On, id)
	}
}

func (s *ScreenSuite) TestASheetTakesTheKeysFromTheListUnderIt() {
	screen := draw.Screen{Leave: "back", List: &draw.List{Down: "next", All: "every"}}
	s.Equal([]Key{
		{Name: "Escape", ID: "back", Typing: true},
		{Name: "ArrowDown", ID: "next", Area: "rows"},
		{Name: "a", ID: "every", Command: true, Area: "rows"},
	}, Keys(screen))
	screen.Sheet, screen.Enter = &draw.Sheet{}, "save"
	s.Equal([]Key{
		{Name: "Escape", ID: "back", Typing: true},
		{Name: "Enter", ID: "save", Typing: true, Area: "sheet"},
	}, Keys(screen))
}

func (s *ScreenSuite) TestWhatIsCoveredIsInert() {
	open := s.draw(draw.Screen{Places: &draw.Places{Open: true}})
	s.Len(all(open, "inert", ""), 2, "the header and the status")
	asked := s.draw(draw.Screen{Places: &draw.Places{}, Sheet: &draw.Sheet{}})
	s.Len(all(asked, "inert", ""), 1, "all but the sheet")
}

func (s *ScreenSuite) TestAChangeFromNothingStillDraws() {
	drawn := change(draw.Change{Label: "Note", Now: []draw.Piece{{Said: "Torn cuff"}}})
	s.Len(all(drawn, "class", "held"), 2)
}
