package web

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

// stage draws the same elements at every moment. A clock then changes only its
// own words, and the focus stays where it was.
func stage(s draw.Screen, g draw.Stage) *Node {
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
