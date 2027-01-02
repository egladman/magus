package view

import (
	"strconv"
	"unicode/utf8"

	"github.com/egladman/magus/libs/pine/draw"
)

// short is the most letters words may have to be drawn at the largest size, as
// a count or a time is.
const short = 8

// said is one line of a stage, to press when it has an id.
func said(l draw.Line, class string) *Node {
	if l.ID == "" {
		return words("p", class, l.Text)
	}
	return press(l.ID, class+" pick", []*Node{text(l.Text)}, Attr{"aria-label", l.Spoken})
}

func lines(all []draw.Line) *Node {
	drawn := make([]*Node, 0, len(all))
	for _, l := range all {
		drawn = append(drawn, said(l, "near"))
	}
	return node("div", "nears", drawn)
}

func ask(a draw.Ask) *Node {
	return node("div", "question", []*Node{
		node("label", "line asked", []*Node{words("span", "of", a.Field.Label), control(a.Field)}, Attr{"data-keys", "ask"}),
		node("p", "soft", []*Node{text(a.Says)}, Attr{"role", "status"}),
		node("div", "acts", acted(a.Answers)),
	})
}

// brief is the most letters that surely fit the two lines a strip has.
const brief = 60

// told is the strip for g's news. Words too long for it open when pressed, but
// a problem is shown whole, since its end says what to do.
func told(g draw.Stage) *Node {
	says, class := g.Said, "tell"
	if g.Problem != "" {
		says, class = g.Problem, "tell due"
	}
	drawn := text(says)
	if g.Problem == "" && utf8.RuneCountInString(says) > brief {
		drawn = &Node{Tag: "details", Children: []*Node{{Tag: "summary", Children: []*Node{drawn}}}}
	}
	return node("div", class, []*Node{drawn}, Attr{"role", "status"})
}

// card is a scanned thing, open. Enter in one of its fields means its Next.
func card(c draw.Card) *Node {
	drawn := []*Node{
		node("h2", "", []*Node{text(c.Name)}, Attr{"id", c.ID}, Attr{"tabindex", "-1"}),
		words("p", "soft about", c.About),
	}
	drawn = append(drawn, asked(c.Blocks, Attr{"data-keys", "ask"})...)
	drawn = append(drawn, problem(c.Problem), node("div", "acts", maybe(c.Next)))
	return node("section", "scanned", drawn, Attr{"aria-labelledby", c.ID})
}

// scene is a stage that shows a picture or cards. The picture comes first and
// its place never changes, so nothing under it can move or restart it.
func scene(s draw.Screen, g draw.Stage) *Node {
	var sight []*Node
	if g.Live != nil {
		sight = append(sight, live(*g.Live))
	}
	sight = append(sight, node("div", "steer", acted(g.Controls)), told(g))
	drawn := []*Node{node("div", "sight", sight)}
	if k := g.Stack; k != nil {
		var cards []*Node
		if k.Open != nil {
			cards = append(cards, card(*k.Open))
		}
		for _, l := range k.Closed {
			cards = append(cards, said(l, "closed"))
		}
		if len(cards) == 0 {
			cards = append(cards, words("p", "soft", k.Empty))
		}
		drawn = append(drawn, node("div", "cards", cards))
	}
	drawn = append(drawn, node("p", "heard", []*Node{text(g.Heard)}, Attr{"role", "status"}))
	return node("div", "list", []*Node{node("section", "scene", drawn, Attr{"aria-label", s.Title})}, under(s)...)
}

// stage draws the same elements at every moment. A clock then changes only its
// own words, and the focus stays where it was.
func stage(s draw.Screen, g draw.Stage) *Node {
	if g.Live != nil || g.Stack != nil {
		return scene(s, g)
	}
	big := "says"
	if utf8.RuneCountInString(g.Says.Text) <= short {
		big = "says short"
	}
	middle := []*Node{lines(g.Before), said(g.Says, big), lines(g.After)}
	if g.Length > 0 {
		middle = append(middle, &Node{Tag: "progress", Attrs: []Attr{
			{"value", strconv.Itoa(g.Passed)}, {"max", strconv.Itoa(g.Length)}, {"aria-label", "How far through"},
		}})
	}
	middle = append(middle, words("p", "note soft", g.Note))
	drawn := []*Node{
		node("div", "billing", []*Node{words("h2", "title", g.Name), words("p", "soft", g.About)}),
		node("div", "saying", middle),
	}
	if g.Ask != nil {
		drawn = append(drawn, ask(*g.Ask))
	}
	// Four go two by two. Any other count goes three across.
	drawn = append(drawn,
		node("div", either(len(g.Controls) == 4, "reach four", "reach"), acted(g.Controls)),
		node("p", "heard", []*Node{text(g.Heard)}, Attr{"role", "status"}),
	)
	name := g.Name
	if name == "" {
		name = s.Title
	}
	return node("div", "list", []*Node{node("section", "glance", drawn, Attr{"aria-label", name})}, under(s)...)
}
