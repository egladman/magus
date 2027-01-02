package view

import (
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/libs/pine/draw"
)

// control is where a person gives f's value.
func control(f draw.Field) *Node {
	drawn := entry(f)
	if f.Enters != "" {
		drawn.Also = []Sent{{"focusin", f.Enters}, {"focusout", f.Exits}}
	}
	return drawn
}

// field is a labeled control with what it offers under it. keys names the area
// its key presses come from.
func field(f draw.Field, keys ...Attr) []*Node {
	drawn := []*Node{node("label", "line asked", []*Node{words("span", "of", f.Label), control(f)}, keys...)}
	if f.Offer != nil {
		drawn = append(drawn, node("div", "offer", []*Node{words("span", "soft", f.Offer.Says), act(f.Offer.Act)}))
	}
	return drawn
}

func entry(f draw.Field) *Node {
	attrs := []Attr{{"id", f.ID}}
	if f.Kind == draw.File {
		attrs = append(attrs, Attr{"type", "file"})
		if f.Accept != "" {
			attrs = append(attrs, Attr{"accept", f.Accept})
		}
		return &Node{Tag: "input", Attrs: attrs, On: []string{"change"}, ID: f.ID}
	}
	if f.Kind == draw.OneOf {
		options := make([]*Node, 0, len(f.Options))
		for _, o := range f.Options {
			options = append(options, &Node{Tag: "option", Attrs: []Attr{{"value", o.Value}}, Children: []*Node{text(o.Label)}})
		}
		return &Node{Tag: "select", Attrs: append(attrs, Attr{"value", f.Value}), On: []string{"change"}, ID: f.ID, Children: options}
	}
	attrs = append(attrs, Attr{"placeholder", f.Empty}, Attr{"value", f.Value})
	if f.Wants {
		attrs = append(attrs, Attr{"class", "wants"})
	}
	if f.Guards {
		attrs = append(attrs, Attr{"aria-describedby", holdsID})
	}
	return &Node{
		Tag:   either(f.Kind == draw.Lines, "textarea", "input"),
		Attrs: append(attrs, typing(f.Kind)...),
		On:    []string{"input", "change"},
		ID:    f.ID,
	}
}

// typing is what tells a browser which keyboard and which help a kind wants.
func typing(kind draw.Kind) []Attr {
	switch kind {
	case draw.Secret:
		return []Attr{{"type", "password"}, {"autocomplete", "off"}}
	case draw.Number:
		return []Attr{{"inputmode", "decimal"}, {"autocomplete", "off"}}
	case draw.Lines:
		return []Attr{{"rows", "4"}, {"data-keys", "lines"}, {"autocomplete", "off"}}
	case draw.Code:
		return []Attr{{"autocomplete", "one-time-code"}, {"autocapitalize", "characters"}, {"spellcheck", "false"}}
	case draw.Words:
		return []Attr{{"autocomplete", "off"}}
	case draw.File, draw.OneOf:
	}
	return nil
}

// line is a record's fact or field. A record holds no other block.
func line(b draw.Block) []*Node {
	if f := b.Field; f != nil {
		return []*Node{node("label", either(f.Kind == draw.Lines, "line tall", "line"), []*Node{words("span", "of", f.Label), control(*f)})}
	}
	if b.Fact != nil {
		return []*Node{fact(*b.Fact)}
	}
	return nil
}

func choice(c draw.Choice, alone bool) *Node {
	drawn := make([]*Node, 0, len(c.Options))
	for _, o := range c.Options {
		attrs := []Attr{{"type", either(c.Several, "checkbox", "radio")}, {"name", c.Name}, {"value", o.Value}, {"id", o.ID}}
		if o.On {
			attrs = append(attrs, Attr{"checked", ""})
		}
		drawn = append(drawn, node("label", "option", []*Node{
			{Tag: "input", Attrs: attrs, On: []string{"change"}, ID: o.ID},
			words("span", "label", o.Label),
			words("span", "soft", o.Note),
		}))
	}
	return node("fieldset", "choices", []*Node{words("legend", either(alone, "heard", "of"), c.Label), node("div", "options", drawn)})
}

// pairing keeps its last line in the page from the start, so a screen reader
// hears the device arrive.
func pairing(p draw.Pairing) *Node {
	joined := func(children ...*Node) *Node { return node("p", "joined", children, Attr{"role", "status"}) }
	if p.Joined != "" {
		return node("div", "pairing", []*Node{joined(symbol("check"), text(p.Joined))})
	}
	typed := []*Node{words("p", "", p.Says), words("p", "soft", p.Visit), words("p", "way", p.Address)}
	if p.Code != "" {
		typed = append(typed, words("p", "soft", p.Enter), coded(p.Code, "way"))
	}
	tries := make([]*Node, 0, len(p.Checks))
	for _, c := range p.Checks {
		tries = append(tries, words("li", "", c))
	}
	return node("div", "pairing", []*Node{
		node("div", "ways", []*Node{
			node("img", "scan", nil, Attr{"src", p.Scan.Source}, Attr{"alt", p.Scan.Alt}),
			node("div", "typed", typed),
		}),
		node("div", "checks", []*Node{words("h3", "", p.Failing), node("ol", "", tries)}),
		joined(),
	})
}

// taker is a button over the browser's own picker, which needs no leave to use
// the camera. With camera it goes straight there. slot is one that takes a
// single picture, drawn as its sign.
func taker(a draw.Action, camera, slot bool) *Node {
	attrs := []Attr{
		{"id", a.ID}, {"type", "file"}, {"accept", "image/*"}, {"data-again", ""},
		{"aria-label", either(a.Spoken == "", a.Label, a.Spoken)},
	}
	if camera {
		attrs = append(attrs, Attr{"capture", "environment"})
	}
	if !slot && !camera {
		attrs = append(attrs, Attr{"multiple", ""})
	}
	class, shows := "b "+either(camera, "take", "choose"), words("span", "label", a.Label)
	if slot {
		class, shows = class+" slot", symbol(either(camera, "camera", "add"))
	}
	return node("span", class, []*Node{shows, {Tag: "input", Attrs: attrs, On: []string{"change"}, ID: a.ID}})
}

func shot(s draw.Shot) *Node {
	about := []*Node{node("h3", "", []*Node{text(s.Name)}, Attr{"id", s.ID}, Attr{"tabindex", "-1"})}
	if s.Says != "" {
		about = append(about, words("p", "soft", s.Says))
	}
	about = append(about, node("p", either(s.Failed, "stage problem", "stage soft"), []*Node{text(s.State)}, Attr{"role", "status"}))
	if s.Total > 0 {
		about = append(about, &Node{Tag: "progress", Attrs: []Attr{
			{"value", strconv.Itoa(s.Loaded)}, {"max", strconv.Itoa(s.Total)}, {"aria-label", s.Name + ", sent so far"},
		}})
	}
	if s.Take != nil && s.Choose != nil {
		return node("li", "taken", []*Node{taker(*s.Take, true, true), taker(*s.Choose, false, true), node("div", "", about)})
	}
	ways := append(maybe(s.Resend), maybe(s.Remove)...)
	if s.Failed {
		return node("li", "taken failed", []*Node{picture(&s.Picture), node("div", "", append(about, node("div", "acts", ways)))})
	}
	drawn := []*Node{picture(&s.Picture), node("div", "", about)}
	if len(ways) > 0 {
		drawn = append(drawn, node("div", "acts", ways))
	}
	return node("li", "taken", drawn)
}

func shots(s draw.Shots) *Node {
	var drawn, ways []*Node
	if len(s.All) > 0 {
		each := make([]*Node, 0, len(s.All))
		for _, one := range s.All {
			each = append(each, shot(one))
		}
		drawn = append(drawn, node("ul", "takes", each))
	}
	if s.Take != nil {
		ways = append(ways, taker(*s.Take, true, false))
	}
	if s.Choose != nil {
		ways = append(ways, taker(*s.Choose, false, false))
	}
	if len(ways) > 0 {
		drawn = append(drawn, node("div", "acts", ways))
	}
	return node("div", "waits", drawn)
}

func live(l draw.Live) *Node {
	view := &Node{Tag: "canvas", Attrs: []Attr{
		{"id", "camera"}, {"width", "960"}, {"height", either(l.Wide, "480", "960")},
		{"role", "img"}, {"aria-label", "What the camera sees"},
	}}
	if l.Refused != "" {
		view = words("p", "problem", l.Refused)
	}
	return node("div", "live", []*Node{view, node("p", "seen", []*Node{text(l.Seen)}, Attr{"role", "status"})})
}

// asked is blocks to answer. The camera goes before the rest, so none of them
// can move it.
func asked(blocks []draw.Block, keys ...Attr) []*Node {
	var drawn []*Node
	for _, b := range blocks {
		if b.Live != nil {
			drawn = append(drawn, live(*b.Live))
		}
	}
	for _, b := range blocks {
		if b.Pairing != nil {
			drawn = append(drawn, pairing(*b.Pairing))
		}
		if b.Shots != nil {
			drawn = append(drawn, shots(*b.Shots))
		}
		if b.Choice != nil {
			drawn = append(drawn, choice(*b.Choice, len(blocks) == 1))
		}
		if b.Fact != nil {
			drawn = append(drawn, fact(*b.Fact))
		}
		if b.Field != nil {
			drawn = append(drawn, field(*b.Field, keys...)...)
		}
	}
	return drawn
}

// pickable is lines of which Tab reaches one and the arrow keys the rest.
func pickable(l draw.LineList, name string) *Node {
	drawn := make([]*Node, 0, len(l.Lines))
	for _, one := range l.Lines {
		attrs := []Attr{{"tabindex", either(one.ID == l.Cursor, "0", "-1")}}
		if one.ID == l.At {
			attrs = append(attrs, Attr{"aria-current", "true"})
		}
		drawn = append(drawn, press(one.ID, "pick", []*Node{text(one.Text)}, attrs...))
	}
	return node("div", "lines", drawn, Attr{"role", "group"}, Attr{"aria-label", name}, Attr{"data-keys", "lines"})
}

// holdsID names the words that say what an answer waits for.
const holdsID = "sheet-holds"

func sheet(s draw.Sheet) *Node {
	var named, alert []Attr
	if s.Urgent {
		named = []Attr{{"id", "sheet-about"}}
		if s.Coming {
			alert = []Attr{{"role", "alert"}}
		}
	}
	about := []*Node{words("h2", "title", s.Title)}
	if s.About != "" {
		about = append(about, node("p", "soft", []*Node{text(s.About)}, named...))
	}
	if s.Code != "" {
		about = append(about, coded(s.Code, "mark"))
	}
	if s.Word != "" {
		about = append(about, words("p", "mark word", s.Word))
	}
	var drawn []*Node
	if s.Progress != nil {
		drawn = append(drawn, track(*s.Progress))
	}
	drawn = append(drawn, node("div", "", about, alert...))
	if s.Text != "" {
		var told []*Node
		for p := range strings.SplitSeq(s.Text, "\n\n") {
			told = append(told, words("p", "", p))
		}
		drawn = append(drawn, node("div", "text", told,
			Attr{"id", "sheet-text"}, Attr{"tabindex", "0"}, Attr{"role", "region"}, Attr{"aria-label", s.Title}))
	}
	if s.Lines != nil {
		drawn = append(drawn, pickable(*s.Lines, s.Title))
	}
	drawn = append(drawn, node("div", "blocks", asked(s.Blocks), Attr{"data-keys", "sheet"}))
	if s.Holds != "" {
		drawn = append(drawn, node("p", "holds soft", []*Node{text(s.Holds)}, Attr{"id", holdsID}, Attr{"role", "status"}))
	}
	drawn = append(drawn, problem(s.Problem))
	last := append(maybe(s.Cancel), maybe(s.Back)...)
	if s.Answer == nil && len(s.Answers) > 0 {
		drawn = append(drawn, node("div", "equals", acted(s.Answers)))
	} else if s.Answer != nil {
		answer := act(*s.Answer)
		if s.Holds != "" {
			answer.Attrs = append(answer.Attrs, Attr{"aria-describedby", holdsID})
		}
		last = append(append(last, acted(s.Answers)...), answer)
	}
	drawn = append(drawn, node("div", "answers", last))
	wide := s.Text != ""
	for _, b := range s.Blocks {
		wide = wide || b.Pairing != nil
	}
	over := dialog(s.Title, either(wide, "sheet wide", "sheet"), drawn)
	section := over.Children[0]
	if s.Coming {
		section.Attrs = slices.DeleteFunc(section.Attrs, func(a Attr) bool { return a.Name == "aria-modal" })
	}
	if s.Urgent {
		for i, a := range section.Attrs {
			if a.Name == "role" {
				section.Attrs[i].Value = "alertdialog"
			}
		}
		if s.About != "" {
			section.Attrs = append(section.Attrs, Attr{"aria-describedby", "sheet-about"})
		}
	}
	return over
}
