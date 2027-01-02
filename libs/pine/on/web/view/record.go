package view

import (
	"strings"

	"github.com/egladman/magus/libs/pine/draw"
)

func hidden(shows string) *Node {
	return node("span", "sign", []*Node{text(shows)}, Attr{"aria-hidden", "true"})
}

func marked(tag, shows, heard string, side []draw.Piece) *Node {
	content := ""
	if len(side) > 0 {
		content = side[0].Said
	}
	// The sign never parts from the first word when a line breaks.
	first, _, _ := strings.Cut(content, " ")
	return node(tag, "", []*Node{
		words("span", "heard", heard),
		node("span", "held", []*Node{hidden(shows), text(first)}),
		text(content[len(first):]),
	})
}

// version is one side of a long change as a whole text.
func version(all []draw.Piece, tag, class, shows, heard string) *Node {
	var drawn []*Node
	for _, p := range all {
		if len(drawn) > 0 {
			drawn = append(drawn, text(" "))
		}
		if p.Marked {
			drawn = append(drawn, words(tag, "", p.Said))
		} else {
			drawn = append(drawn, text(p.Said))
		}
	}
	if len(drawn) == 0 {
		drawn = append(drawn, words("span", "soft", "None"))
	}
	return node("span", class, []*Node{words("span", "heard", heard), hidden(shows), node("span", "", drawn)})
}

// sides is a short change on one line, or a long one as two texts.
func sides(c draw.Change) *Node {
	if c.Long {
		return node("span", "is diff", []*Node{
			version(c.Was, "del", "version was", "−", "was "),
			version(c.Now, "ins", "version", "+", "now "),
		})
	}
	drawn := []*Node{marked("del", "−", "was ", c.Was), text(" "), marked("ins", "+", "now ", c.Now)}
	if c.By != "" {
		drawn = append(drawn, text(" "), words("span", "soft", c.By))
	}
	return node("span", "is diff", drawn)
}

// change is one beside its label. What undoes it stands with the label, so it
// is never lost in the middle of a long text.
func change(c draw.Change) *Node {
	drawn := []*Node{words("span", "of", c.Label)}
	if c.Long {
		return node("div", "line long", append(append(drawn, maybe(c.Undo)...), sides(c)))
	}
	return node("div", "line", append(append(drawn, sides(c)), maybe(c.Undo)...))
}

func stored(all []draw.Stored) *Node {
	lines := make([]*Node, 0, len(all))
	for _, l := range all {
		class, said := "", l.Said
		switch l.Side {
		case draw.Was:
			class, said = "cut", "−"+l.Said
		case draw.Now:
			class, said = "new", "+"+l.Said
		case draw.Both:
		}
		lines = append(lines, words("div", class, said))
	}
	return node("div", "stored", lines)
}

func modes(all []draw.Mode) *Node {
	drawn := make([]*Node, 0, len(all))
	for _, m := range all {
		drawn = append(drawn, press(m.ID, "mode", []*Node{words("span", "label", m.Label)}, Attr{"aria-pressed", yes(m.On)}))
	}
	return node("div", "modes", drawn, Attr{"role", "group"}, Attr{"aria-label", "Show changes as"})
}

func phrase(t draw.Text) *Node {
	if t.Link != nil {
		drawn := []*Node{press(t.Link.ID, "link", []*Node{text(t.Said)})}
		if len(t.Link.Card) > 0 {
			lines := []*Node{words("b", "", t.Said)}
			for _, p := range t.Link.Card {
				lines = append(lines, node("span", "fact", []*Node{words("span", "soft", p.Label), words("span", "", p.Value)}))
			}
			drawn = append(drawn, node("span", "card", lines, Attr{"aria-hidden", "true"}))
		}
		return node("span", "hold", drawn)
	}
	if t.Address == "" {
		return text(t.Said)
	}
	return node("a", "link", []*Node{text(t.Said), symbol("away"), words("span", "heard", ", opens in the browser")},
		Attr{"href", t.Address}, Attr{"target", "_blank"}, Attr{"rel", "noopener noreferrer"})
}

func fact(f draw.Fact) *Node {
	if f.Change != nil && f.Change.Long {
		return change(*f.Change)
	}
	class := "is"
	if f.Due {
		class = "is due"
	} else if f.None {
		class = "is soft"
	}
	said := []*Node{phrase(f.Value)}
	if f.Note != "" {
		said = append(said, words("span", "soft", ", "+f.Note))
	}
	value := node("span", class, said)
	if f.Change != nil {
		value = sides(*f.Change)
	}
	drawn := []*Node{node("span", "of", []*Node{phrase(f.Label)}), value}
	if f.Act == nil {
		return node("div", "line", drawn)
	}
	return node("div", either(len(f.Value.Said) > 24, "line told", "line"), append(drawn, act(*f.Act)),
		Attr{"role", "group"}, Attr{"aria-label", f.Label.Said})
}

func pictures(p draw.Pictures) *Node {
	if len(p.Fan) > 0 {
		fan := make([]*Node, 0, len(p.Fan))
		for i := range p.Fan {
			fan = append(fan, picture(&p.Fan[i]))
		}
		return node("div", "fan", fan)
	}
	var drawn []*Node
	if p.Large != nil {
		drawn = append(drawn, node("div", "large", []*Node{picture(p.Large)}))
	}
	var rest []*Node
	for _, t := range p.Rest {
		rest = append(rest, press(t.ID, "shot", []*Node{picture(&t.Picture)}, Attr{"aria-label", t.Spoken}))
	}
	if p.Adds != nil {
		rest = append(rest, sign(*p.Adds, "shot add", "add"))
	}
	return node("div", either(p.Large == nil, "shots bare", "shots"), append(drawn, node("div", "strip", rest)))
}

func acts(all []draw.Action) *Node {
	var lead, rest []*Node
	for _, a := range all {
		if a.Filled {
			lead = append(lead, act(a))
		} else {
			rest = append(rest, act(a))
		}
	}
	return node("div", "acts", []*Node{node("div", "lead", lead), node("div", "rest", rest)})
}

func bar(b draw.Bar) *Node {
	var drawn []*Node
	if b.Doing != "" {
		drawn = append(drawn, words("b", "doing", b.Doing))
	}
	if len(b.Modes) > 0 {
		drawn = append(drawn, modes(b.Modes))
	}
	drawn = append(append(drawn, acted(b.Ways)...), acted(b.Acts)...)
	return node("div", "bar", drawn, Attr{"role", "group"}, Attr{"aria-label", "Record"})
}

func history(h draw.History) *Node {
	drawn := make([]*Node, 0, len(h.Entries))
	for _, e := range h.Entries {
		top := []*Node{node("span", "when", []*Node{words("b", "", e.When), words("span", "soft", " "+e.Who)})}
		lines := []*Node{node("div", "head", append(top, maybe(e.Back)...))}
		if e.Said != "" {
			lines = append(lines, words("p", "", e.Said))
		}
		if len(e.Stored) > 0 {
			lines = append(lines, stored(e.Stored))
		}
		for _, c := range e.Changes {
			lines = append(lines, change(c))
		}
		drawn = append(drawn, node("li", "group", lines))
	}
	return node("ol", "log", drawn, Attr{"role", "list"}, Attr{"aria-label", "History, newest first"})
}

func review(r draw.Review) *Node {
	groups := make([]*Node, 0, len(r.Records))
	for _, each := range r.Records {
		lines := []*Node{node("div", "whose", []*Node{
			picture(each.Picture),
			node("div", "", []*Node{words("b", "", each.Name), words("p", "soft", each.Goes)}),
		})}
		if len(each.Stored) > 0 {
			lines = append(lines, stored(each.Stored))
		}
		for _, w := range each.Changes {
			lines = append(lines, waiting(w)...)
		}
		groups = append(groups, node("div", "group", lines))
	}
	return dialog(r.Title, "sheet wide", []*Node{
		node("div", "head", []*Node{words("h2", "title", r.Title), modes(r.Modes)}),
		node("div", "waits", groups),
		node("div", "answers", []*Node{act(r.Discard), act(r.Cancel), act(r.Apply)}),
	})
}

func waiting(w draw.Waiting) []*Node {
	var lines []*Node
	if w.Change != nil {
		lines = append(lines, change(*w.Change))
	}
	if w.Problem != "" {
		lines = append(lines, words("p", "due", w.Problem))
	}
	if w.Asks != "" {
		lines = append(lines, words("p", "due", w.Asks))
	}
	if len(w.Answers) > 0 {
		lines = append(lines, node("div", "ask", acted(w.Answers)))
	}
	return lines
}

func heading(r draw.Record) *Node {
	about := []*Node{words("h2", "title", r.Name)}
	var meta []*Node
	if a := r.Code; a != nil {
		meta = append(meta, press(a.ID, "code", []*Node{text(a.Label), symbol("copy")}, Attr{"aria-label", a.Spoken}, Attr{"title", a.Hint}))
	}
	if r.Date != "" {
		meta = append(meta, words("span", "", r.Date))
	}
	if len(meta) > 0 {
		about = append(about, node("p", "meta", meta))
	}
	if r.About != "" {
		about = append(about, words("p", "soft", r.About))
	}
	if r.Face != nil {
		return node("div", "about whose", []*Node{picture(r.Face), node("div", "", about)})
	}
	return node("div", "about", about)
}

func record(r draw.Record, offers bool) []*Node {
	var drawn []*Node
	if r.Pictures != nil {
		drawn = append(drawn, pictures(*r.Pictures))
	}
	drawn = append(drawn, heading(r))
	if len(r.Warnings) > 0 {
		lines := make([]*Node, 0, len(r.Warnings))
		for _, w := range r.Warnings {
			lines = append(lines, node("li", "", []*Node{symbol("warn"), words("span", "", w)}))
		}
		drawn = append(drawn, node("ul", "warnings", lines, Attr{"role", "list"}, Attr{"aria-label", "Warnings"}))
	}
	// A narrow window moves the bar's acts in here, so the room is kept for them.
	if len(r.Acts) > 0 || offers {
		drawn = append(drawn, acts(r.Acts))
	}
	if r.Progress != nil {
		drawn = append(drawn, track(*r.Progress))
	}
	for _, g := range r.Groups {
		var lines []*Node
		if g.Heading != "" {
			lines = append(lines, words("h3", "", g.Heading))
		}
		for _, b := range g.Blocks {
			lines = append(lines, line(b)...)
		}
		if g.Note != "" {
			lines = append(lines, words("p", "soft", g.Note))
		}
		drawn = append(drawn, node("div", "group", lines))
	}
	if r.Note != "" {
		drawn = append(drawn, words("p", "soft", r.Note))
	}
	return drawn
}

func detail(s draw.Screen, d draw.Detail) *Node {
	drawn := []*Node{bar(d.Bar)}
	if d.Says != "" {
		drawn = append(drawn, words("p", "soft", d.Says))
	}
	if d.History != nil {
		drawn = append(drawn, words("h2", "title", d.History.Name), history(*d.History))
	}
	if d.Record != nil {
		drawn = append(drawn, record(*d.Record, len(d.Bar.Acts) > 0)...)
	}
	return node("section", "detail", drawn, under(s, Attr{"aria-label", "Selected"})...)
}
