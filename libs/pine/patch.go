package pine

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// pair is one attribute.
type pair struct{ name, value string }

// node is the Go copy of one rendered Node, kept to diff the next render
// against. el is the page element it was drawn as.
type node[E Element[E]] struct {
	text     bool
	tag      string
	content  string
	attrs    []pair
	children []*node[E]
	el       E
}

func (n *node[E]) attr(name string) (string, bool) {
	for _, a := range n.attrs {
		if a.name == name {
			return a.value, true
		}
	}
	return "", false
}

// set gives name one value; a repeated name keeps its first position and
// its last value.
func (n *node[E]) set(name, value string) {
	for i, a := range n.attrs {
		if a.name == name {
			n.attrs[i].value = value
			return
		}
	}
	n.attrs = append(n.attrs, pair{name, value})
}

// layout is where each field a snapshot reads sits in one object type. It
// is read from the first value seen, since a view runs once per event.
type layout struct{ at []int }

func (l *layout) of(v vm.Value, names ...string) ([]int, bool) {
	if l.at != nil {
		return l.at, true
	}
	have := v.ObjectFieldNames()
	at := make([]int, len(names))
	for i, want := range names {
		at[i] = slices.Index(have, want)
		if at[i] < 0 {
			return nil, false
		}
	}
	l.at = at
	return at, true
}

// snapshotter copies a Buzz Node tree. Each handler lands in handlers under
// "<event> <path>", path being its node's position from the root. The
// node's element carries data-on-<event>=<path> for Listen to report.
type snapshotter[E Element[E]] struct {
	nodeAt, attrAt, handlerAt, pageAt layout
	handlers                          map[string]message
	// keys is what the keyboard does, and hosted what the page hears.
	keys, hosted []binding
	read         reader
	path         []byte
}

var errNotNode = errors.New("pine: view returned a value that is not a Screen or a Node")

// tree draws v, a Drawn or the Node a page is made of, collecting its handlers,
// keys and hosted events.
func (s *snapshotter[E]) tree(v vm.Value) (*node[E], map[string]message, error) {
	s.handlers = map[string]message{}
	s.keys = nil
	s.path = append(s.path[:0], '0')
	f := fields(v)
	draw := s.node
	_, isPage := f["screen"]
	if isPage {
		draw = s.page
	}
	n, err := draw(v)
	if err != nil {
		return nil, nil, err
	}
	if !isPage {
		if s.keys, err = bindings("keys", f["keys"]); err != nil {
			return nil, nil, err
		}
	}
	s.hosted, err = bindings("hosted", f["hosted"])
	return n, s.handlers, err
}

func (s *snapshotter[E]) node(v vm.Value) (*node[E], error) {
	at, ok := s.nodeAt.of(v, "kind", "tag", "content", "attrs", "handlers", "children")
	if !ok {
		return nil, errNotNode
	}
	kindValue, _ := v.ObjectFieldAt(at[0])
	_, kind, ok := kindValue.EnumCase()
	if !ok {
		return nil, errNotNode
	}
	if kind == "text" {
		content, _ := v.ObjectFieldAt(at[2])
		return &node[E]{text: true, content: content.AsString()}, nil
	}
	tag, _ := v.ObjectFieldAt(at[1])
	n := &node[E]{tag: tag.AsString()}
	if n.tag == "" {
		return nil, errors.New("pine: an element Node has no tag")
	}
	attrs, _ := v.ObjectFieldAt(at[3])
	handlers, _ := v.ObjectFieldAt(at[4])
	n.attrs = make([]pair, 0, len(attrs.ListItems())+len(handlers.ListItems()))
	for _, a := range attrs.ListItems() {
		aat, ok := s.attrAt.of(a, "name", "value")
		if !ok {
			return nil, errors.New("pine: a Node's attrs hold a value that is not an Attr")
		}
		name, _ := a.ObjectFieldAt(aat[0])
		value, _ := a.ObjectFieldAt(aat[1])
		n.set(name.AsString(), value.AsString())
	}
	for _, h := range handlers.ListItems() {
		hat, ok := s.handlerAt.of(h, "on", "msg", "with")
		if !ok {
			return nil, errors.New("pine: a Node's handlers hold a value that is not a Handler")
		}
		on, _ := h.ObjectFieldAt(hat[0])
		_, event, ok := on.EnumCase()
		if !ok {
			return nil, errors.New("pine: a Handler names no event")
		}
		msg, _ := h.ObjectFieldAt(hat[1])
		with, _ := h.ObjectFieldAt(hat[2])
		path := string(s.path)
		s.handlers[fmt.Sprintf("%s %s", event, path)] = message{value: msg, with: with.AsString()}
		n.set("data-on-"+event, path)
	}
	children, _ := v.ObjectFieldAt(at[5])
	items := children.ListItems()
	if len(items) > 0 {
		n.children = make([]*node[E], 0, len(items))
	}
	for i, c := range items {
		mark := len(s.path)
		s.path = strconv.AppendInt(append(s.path, '.'), int64(i), 10)
		child, err := s.node(c)
		s.path = s.path[:mark]
		if err != nil {
			return nil, err
		}
		n.children = append(n.children, child)
	}
	return n, nil
}

// build creates next's element and everything under it.
func (a *app[E]) build(next *node[E]) E {
	if next.text {
		next.el = a.dom.CreateText(next.content)
		return next.el
	}
	next.el = a.dom.CreateElement(next.tag)
	for _, at := range next.attrs {
		next.el.SetAttr(at.name, at.value)
	}
	for _, c := range next.children {
		next.el.Append(a.build(c))
	}
	// A select takes its value only once it holds the option.
	if value, ok := next.attr("value"); ok && next.tag == "select" {
		next.el.SetAttr("value", value)
	}
	return next.el
}

// sameControl reports whether next may reuse old's element. A form control
// holds what a person typed, so one with another id is another control.
func sameControl[E Element[E]](old, next *node[E]) bool {
	switch next.tag {
	case "input", "select", "textarea":
		was, _ := old.attr("id")
		is, _ := next.attr("id")
		return was == is
	}
	return true
}

// patch makes parent's child at index match next, given old was drawn
// there. Nodes are matched by position: an element whose tag is unchanged
// is kept, so a focused input survives a redraw.
func (a *app[E]) patch(parent E, index int, old, next *node[E]) {
	if old == nil {
		parent.Append(a.build(next))
		return
	}
	if old.text != next.text || old.tag != next.tag || !sameControl(old, next) {
		parent.ReplaceChild(index, a.build(next))
		return
	}
	next.el = old.el
	if next.text {
		if old.content != next.content {
			next.el.SetText(next.content)
		}
		return
	}
	for _, at := range next.attrs {
		if was, ok := old.attr(at.name); !ok || was != at.value {
			next.el.SetAttr(at.name, at.value)
		}
	}
	for _, at := range old.attrs {
		if _, ok := next.attr(at.name); !ok {
			next.el.RemoveAttr(at.name)
		}
	}
	shared := min(len(old.children), len(next.children))
	for i := range shared {
		a.patch(next.el, i, old.children[i], next.children[i])
	}
	for i := shared; i < len(next.children); i++ {
		a.patch(next.el, i, nil, next.children[i])
	}
	for i := len(old.children) - 1; i >= len(next.children); i-- {
		next.el.RemoveChild(i)
	}
	// The page may show what a person chose where the view kept its value.
	key, changed := next.attr("data-on-change")
	value, ok := next.attr("value")
	if ok && (next.tag == "select" || (changed && key == a.touched)) {
		next.el.SetAttr("value", value)
	}
}
