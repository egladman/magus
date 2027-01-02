package view

import (
	"errors"
	"strconv"

	"github.com/egladman/magus/libs/pine/draw"
)

// Screen draws all of s as a page that look styles. It decides nothing about
// what is on screen: every word and every id arrives ready. It fails when s is
// neither Broken nor has Places, since the page is built around them.
func Screen(s draw.Screen, look string) (*Node, error) {
	if s.Broken != "" {
		broken := &Node{Tag: "p", Attrs: []Attr{{"role", "alert"}}, Children: []*Node{text(s.Broken)}}
		if s.Microphone == "" {
			return broken, nil
		}
		return node("div", "", []*Node{node("p", "", []*Node{text(s.Microphone)}), broken}), nil
	}
	if s.Places == nil {
		return nil, errors.New("drawing a screen that has no places")
	}
	panes := []*Node{places(*s.Places), top(s)}
	if s.Guide != nil {
		panes = append(panes, guide(s, *s.Guide))
	}
	if s.Home != nil {
		panes = append(panes, home(s, *s.Home))
	}
	if s.Stage != nil {
		panes = append(panes, stage(s, *s.Stage))
	}
	if s.List != nil {
		panes = append(panes, list(s, *s.List))
	}
	panes = append(panes, status(s))
	if s.Detail != nil {
		panes = append(panes, detail(s, *s.Detail))
	}
	var covered []Attr
	if modal(s) || s.Review != nil {
		covered = []Attr{{"inert", ""}}
	}
	parts := []*Node{
		{Tag: "style", Children: []*Node{text(look)}},
		node("div", either(s.List != nil, "app", "app whole"), panes, covered...),
	}
	if s.Sheet != nil {
		parts = append(parts, sheet(*s.Sheet))
	}
	if s.Review != nil {
		parts = append(parts, review(*s.Review))
	}
	// It comes last, so that nothing before it moves when it goes.
	if s.Microphone != "" {
		says := []*Node{text(s.Microphone)}
		if s.Hears != "" {
			says = append(says, words("span", "because", s.Hears))
		}
		parts = append(parts, node("p", "ear", says, Attr{"role", "status"}))
	}
	class := "screen"
	if s.Microphone != "" {
		class += " hearing"
	}
	if s.Microphone != "" && s.Hears != "" {
		class += " reasoned"
	}
	if s.Status.News {
		class += " telling"
	}
	if s.Open {
		class += " open"
	}
	if s.List != nil && s.List.Selecting {
		class += " selecting"
	}
	return node("div", class, parts), nil
}

// Key is a key that sends ID. Typing answers while a person types in a field.
// Command wants Meta or Control held. Area is the only data-keys value a press
// may come from, or "" for any.
type Key struct {
	Name    string
	ID      string
	Typing  bool
	Command bool
	Area    string
}

// modal reports whether a sheet has the keyboard to itself.
func modal(s draw.Screen) bool { return s.Sheet != nil && !s.Sheet.Coming }

// Keys is what the keyboard does on s. A list takes the arrows only while the
// focus is among its rows.
func Keys(s draw.Screen) []Key {
	var all []Key
	if s.Leave != "" {
		all = append(all, Key{Name: "Escape", ID: s.Leave, Typing: true})
	}
	if s.Enter != "" {
		area := "home"
		if modal(s) {
			area = "sheet"
		} else if s.Guide != nil {
			area = "guide"
		} else if s.Stage != nil {
			area = "ask"
		}
		all = append(all, Key{Name: "Enter", ID: s.Enter, Typing: true, Area: area})
	}
	if modal(s) && s.Sheet.Lines != nil {
		all = append(all, Key{Name: "ArrowDown", ID: s.Sheet.Lines.Down, Area: "lines"}, Key{Name: "ArrowUp", ID: s.Sheet.Lines.Up, Area: "lines"})
	}
	if modal(s) || s.Review != nil || s.List == nil {
		return all
	}
	if s.List.Down != "" {
		all = append(all, Key{Name: "ArrowDown", ID: s.List.Down, Area: "rows"})
	}
	if s.List.Up != "" {
		all = append(all, Key{Name: "ArrowUp", ID: s.List.Up, Area: "rows"})
	}
	if s.List.All != "" {
		all = append(all, Key{Name: "a", ID: s.List.All, Command: true, Area: "rows"})
	}
	return all
}

// under keeps Tab out of what the open places cover.
func under(s draw.Screen, more ...Attr) []Attr {
	if s.Places == nil || !s.Places.Open {
		return more
	}
	return append(more, Attr{"inert", ""})
}

// places draws them once. A wide window lists all, a middling one keeps them
// behind the header's button, and a phone shows four and More.
func places(p draw.Places) *Node {
	count := len(p.All)
	many := count > 5
	var drawn []*Node
	if count > 0 {
		drawn = append(drawn, press(p.Close.ID, "place close", []*Node{words("span", "label", p.Close.Label)}))
	}
	group, far := "", false
	for i, each := range p.All {
		beyond := many && i > 3
		far = far || (beyond && each.Here)
		if each.Group != group {
			group = each.Group
			drawn = append(drawn, words("div", "cap", group))
		}
		said := []*Node{symbol(string(each.Symbol)), words("span", "label", each.Label)}
		if each.Count != nil {
			said = append(said, words("span", "count", strconv.Itoa(*each.Count)))
		}
		var here []Attr
		if each.Here {
			here = []Attr{{"aria-current", "page"}}
		}
		drawn = append(drawn, press(each.ID, either(beyond, "place far", "place"), said, here...))
	}
	if many {
		drawn = append(drawn, press(p.More.ID, either(far, "place more here", "place more"),
			[]*Node{symbol("drawer"), words("span", "label", p.More.Label)}, Attr{"aria-expanded", yes(p.Open)}))
	}
	class := "places"
	switch {
	case count < 9:
		class = "places eight"
	case count == 9:
		class = "places nine"
	case count == 10:
		class = "places ten"
	}
	if p.Open {
		class += " all"
	}
	return node("nav", class, drawn, Attr{"aria-label", "Places"})
}

func top(s draw.Screen) *Node {
	var drawn []*Node
	if p := s.Places; p != nil && len(p.All) > 0 {
		drawn = append(drawn, sign(p.Menu, "b sq menu", "drawer", Attr{"aria-expanded", yes(p.Open)}))
	}
	drawn = append(drawn, node("h1", "", []*Node{text(s.Title)}, Attr{"id", "title"}, Attr{"tabindex", "-1"}))
	if p := s.Period; p != nil {
		drawn = append(drawn, node("div", "period", []*Node{
			sign(p.Earlier, "b sq", "back"),
			node("span", "", []*Node{text(p.Name)}, Attr{"role", "status"}),
			sign(p.Later, "b sq", "ahead"),
		}))
	}
	if s.Tally != "" {
		drawn = append(drawn, words("span", "tally", s.Tally))
	}
	drawn = append(drawn, acted(s.Actions)...)
	return node("header", either(s.Period == nil && len(s.Actions) == 1, "top lone", "top"), drawn, under(s)...)
}

func status(s draw.Screen) *Node {
	now := s.Status
	var drawn []*Node
	if now.Says != "" || now.Waiting == "" {
		drawn = append(drawn, words("span", "", now.Says))
	}
	drawn = append(drawn, maybe(now.Opens)...)
	if now.Waiting != "" {
		drawn = append(drawn, words("b", "", now.Waiting))
	}
	drawn = append(drawn, maybe(now.Review)...)
	if now.Undo != nil {
		drawn = append(drawn, press(now.Undo.ID, "undo", []*Node{text(now.Undo.Label)}))
	}
	return node("div", "status", drawn, under(s, Attr{"role", "status"})...)
}
