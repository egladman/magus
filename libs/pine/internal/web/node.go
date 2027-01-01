package web

import (
	"strings"

	"github.com/egladman/magus/libs/pine/draw"
)

// Attr is one attribute of an element.
type Attr struct{ Name, Value string }

// Node is one element of a page, or the text Text when it has no Tag. Each
// event named in On sends what the element with id ID now holds. Each in Also
// has an id of its own.
type Node struct {
	Tag      string
	Text     string
	Attrs    []Attr
	On       []string
	ID       string
	Also     []Sent
	Children []*Node
}

// Sent is an event that sends ID in place of its element's own.
type Sent struct{ Event, ID string }

func text(content string) *Node { return &Node{Text: content} }

func node(tag, class string, children []*Node, more ...Attr) *Node {
	attrs := make([]Attr, 0, 1+len(more))
	attrs = append(attrs, Attr{"class", class})
	return &Node{Tag: tag, Attrs: append(attrs, more...), Children: children}
}

func words(tag, class, content string) *Node {
	return node(tag, class, []*Node{text(content)})
}

func symbol(name string) *Node {
	return node("span", "ic "+name, nil, Attr{"aria-hidden", "true"})
}

// spelled is a code as a screen reader says it, one letter at a time.
func spelled(code string) string { return strings.Join(strings.Split(code, ""), ", ") }

func picture(p *draw.Picture) *Node {
	if p == nil {
		return node("span", "pic blank", nil)
	}
	if p.Source == "" {
		return node("span", "pic", nil)
	}
	class := "pic"
	if p.Face {
		class = "pic face"
	}
	return node("img", class, nil, Attr{"src", p.Source}, Attr{"alt", p.Alt})
}

func press(id, class string, children []*Node, more ...Attr) *Node {
	attrs := make([]Attr, 0, 3+len(more))
	attrs = append(attrs, Attr{"class", class}, Attr{"id", id})
	attrs = append(attrs, more...)
	return &Node{Tag: "button", Attrs: append(attrs, Attr{"type", "button"}), On: []string{"click"}, ID: id, Children: children}
}

func act(a draw.Action) *Node {
	var drawn []*Node
	if a.Destructive {
		drawn = append(drawn, symbol("bin"))
	} else if a.Symbol != draw.None {
		drawn = append(drawn, symbol(string(a.Symbol)))
	}
	drawn = append(drawn, words("span", "label", a.Label))
	var more []Attr
	if a.Spoken != "" {
		more = append(more, Attr{"aria-label", a.Spoken})
	}
	if a.Hint != "" {
		more = append(more, Attr{"title", a.Hint})
	}
	class := "b"
	if a.Destructive {
		class = "b bad"
	} else if a.Filled {
		class = "b main"
	}
	return press(a.ID, class, drawn, append(more, disabled(a)...)...)
}

func disabled(a draw.Action) []Attr {
	if !a.Disabled {
		return nil
	}
	return []Attr{{"disabled", ""}}
}

// sign is an action drawn as its picture alone.
func sign(a draw.Action, class, shows string, more ...Attr) *Node {
	all := append([]Attr{{"aria-label", a.Label}, {"title", a.Label}}, disabled(a)...)
	return press(a.ID, class, []*Node{symbol(shows)}, append(all, more...)...)
}

func acted(all []draw.Action) []*Node {
	drawn := make([]*Node, 0, len(all))
	for _, a := range all {
		drawn = append(drawn, act(a))
	}
	return drawn
}

// maybe is a drawn, or nothing when there is none.
func maybe(a *draw.Action) []*Node {
	if a == nil {
		return nil
	}
	return []*Node{act(*a)}
}

// yes is how an aria attribute says whether on holds.
func yes(on bool) string {
	if on {
		return "true"
	}
	return "false"
}

// either is a when on holds, and otherwise b.
func either(on bool, a, b string) string {
	if on {
		return a
	}
	return b
}

func problem(says string) *Node {
	return node("p", "problem", []*Node{text(says)}, Attr{"role", "status"})
}

// coded is a code to read, spelled for a screen reader.
func coded(code, class string) *Node {
	return node("p", class, []*Node{
		node("span", "", []*Node{text(code)}, Attr{"aria-hidden", "true"}),
		words("span", "heard", spelled(code)),
	})
}

func dialog(title, class string, children []*Node) *Node {
	return node("div", "veil", []*Node{node("section", class, children,
		Attr{"role", "dialog"}, Attr{"aria-modal", "true"}, Attr{"aria-label", title})})
}
