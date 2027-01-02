package view

import (
	"strconv"

	"github.com/egladman/magus/libs/pine/draw"
)

func columns(h draw.Headings) *Node {
	return node("div", "cols", []*Node{
		words("span", "name", h.Name),
		words("span", "code", h.Code),
		words("span", "who", h.Who),
		words("span", "where", h.Where),
		words("span", "next", h.Next),
		words("span", "value", h.Value),
		words("span", "floor", h.Floor),
		words("span", "date", h.Date),
	}, Attr{"aria-hidden", "true"})
}

func named(r draw.Row) *Node {
	name := []*Node{text(r.Name)}
	if r.More != "" {
		name = append(name, words("span", "soft", ", "+r.More))
	}
	return node("span", "name", name)
}

func row(l draw.List, r draw.Row) *Node {
	first := picture(r.Picture)
	if l.Selecting {
		first = node("span", "tick", []*Node{symbol("check")})
	}
	return press(r.ID, "row", []*Node{
		first,
		named(r),
		words("span", "code", r.Code),
		node("span", "at", []*Node{words("span", "who", r.Who), words("span", "where", r.Where)}),
		words("span", either(r.Due, "next due", "next"), r.Next),
		words("span", "value", r.Value),
		words("span", "floor", r.Floor),
		words("span", "date", r.Date),
	},
		Attr{"role", "option"},
		Attr{"aria-selected", yes(r.On)},
		Attr{"aria-label", r.Spoken},
		Attr{"tabindex", either(r.ID == l.Cursor, "0", "-1")},
	)
}

func part(l draw.List, p draw.Part) *Node {
	if len(p.Rows) == 0 {
		return node("div", "part", []*Node{words("div", "grp", p.Heading), words("p", "why soft", p.Why)},
			Attr{"role", "group"}, Attr{"aria-label", p.Heading + ". " + p.Why})
	}
	count := strconv.Itoa(len(p.Rows))
	drawn := make([]*Node, 0, 1+len(p.Rows))
	drawn = append(drawn, node("div", "grp", []*Node{text(p.Heading), words("span", "soft", count)}, Attr{"aria-hidden", "true"}))
	for _, r := range p.Rows {
		drawn = append(drawn, row(l, r))
	}
	return node("div", "part", drawn, Attr{"role", "group"}, Attr{"aria-label", p.Heading + ", " + count})
}

func list(s draw.Screen, l draw.List) *Node {
	if e := l.Empty; e != nil {
		why := append([]*Node{words("p", "why", e.Why)}, maybe(e.Act)...)
		return node("div", "list", []*Node{node("div", "none", why)}, under(s)...)
	}
	parts := make([]*Node, 0, len(l.Parts))
	for _, p := range l.Parts {
		parts = append(parts, part(l, p))
	}
	table := node("div", either(l.Selecting || l.Pictured, "table", "table bare"), []*Node{
		columns(l.Headings),
		node("div", "rows", parts,
			Attr{"role", "listbox"}, Attr{"aria-multiselectable", yes(l.All != "")},
			Attr{"aria-label", l.Name}, Attr{"data-keys", "rows"}),
	})
	return node("div", "list", []*Node{table}, under(s)...)
}

func leading(r draw.Row) *Node {
	return press(r.ID, "row", []*Node{
		picture(r.Picture),
		named(r),
		words("span", either(r.Due, "next due", "next"), r.Next),
		words("span", "value", r.Value),
	})
}

func job(j draw.Job) *Node {
	name := text(j.Name)
	if j.Opens != "" {
		name = press(j.Opens, "link", []*Node{text(j.Name)})
	}
	drawn := []*Node{
		node("div", "about", []*Node{node("h3", "", []*Node{name}), words("p", "reason", j.Why), problem(j.Problem)}),
		node("div", "does", append([]*Node{act(j.Act)}, maybe(j.Other)...)),
	}
	if j.Picture != nil {
		drawn = append([]*Node{picture(j.Picture)}, drawn...)
	}
	return node("li", "job", drawn)
}

func home(s draw.Screen, h draw.Home) *Node {
	first := []*Node{words("h2", "title why", h.Says)}
	if len(h.Blocks) > 0 {
		first = append(first, node("div", "blocks", asked(h.Blocks), Attr{"data-keys", "home"}), problem(h.Problem))
	}
	drawn := []*Node{node("div", "none", append(first, maybe(h.Next)...))}
	if h.Paused != nil {
		drawn = append(drawn, node("div", "resume", []*Node{words("p", "", h.Paused.Says), act(h.Paused.Act)}))
	}
	parts := make([]*Node, 0, len(h.Parts))
	for _, p := range h.Parts {
		lines := []*Node{words("h3", "grp", p.Heading)}
		for _, r := range p.Rows {
			lines = append(lines, leading(r))
		}
		parts = append(parts, node("div", "part", lines))
	}
	if len(h.Jobs) > 0 {
		cards := make([]*Node, 0, len(h.Jobs))
		for _, j := range h.Jobs {
			cards = append(cards, job(j))
		}
		drawn = append(drawn, node("div", "todo", append([]*Node{
			node("ul", "jobs", cards, Attr{"role", "list"}),
		}, maybe(h.More)...)))
	}
	if len(parts) > 0 {
		drawn = append(drawn, node("div", either(h.Pictured, "table", "table bare"), parts))
	}
	return node("div", "list", []*Node{node("div", "home", drawn)}, under(s)...)
}

func guide(s draw.Screen, g draw.Guide) *Node {
	drawn := []*Node{
		track(g.Progress),
		node("div", "", []*Node{
			node("h2", "title", []*Node{words("span", "heard", g.Count+". "), text(g.Asks)},
				Attr{"id", "guide-step"}, Attr{"tabindex", "-1"}),
			words("p", "", g.Says),
		}),
		node("div", "blocks", asked(g.Blocks), Attr{"data-keys", "guide"}),
		problem(g.Problem),
	}
	if g.Act != nil {
		drawn = append(drawn, node("div", "", maybe(g.Act)))
	}
	ways := append([]*Node{act(g.Leave)}, maybe(g.Back)...)
	drawn = append(drawn, node("div", "answers", append(ways, act(g.Next))))
	return node("div", "list", []*Node{node("section", "home guide", drawn, Attr{"aria-label", g.Title})}, under(s)...)
}

func track(p draw.Progress) *Node {
	drawn := make([]*Node, 0, len(p.Steps))
	for i, name := range p.Steps {
		class, mark := "", text(strconv.Itoa(i+1))
		var at []Attr
		switch {
		case i < p.At:
			class, mark = "past", symbol("check")
		case i == p.At:
			class, at = either(p.Needed, "now needed", "now"), []Attr{{"aria-current", "step"}}
		}
		said := []*Node{node("i", "", []*Node{mark}, Attr{"aria-hidden", "true"}), words("span", "", name)}
		if i < p.At {
			said = append(said, words("span", "heard", ", done"))
		}
		drawn = append(drawn, node("li", class, said, at...))
	}
	return node("ol", "track", drawn, Attr{"aria-label", "Progress"}, Attr{"role", "list"})
}
