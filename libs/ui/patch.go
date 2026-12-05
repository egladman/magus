package ui

import (
	"errors"
	"fmt"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
)

// pair is one attribute.
type pair struct{ name, value string }

// node is the Go copy of one rendered Node, kept to diff the next render
// against. el is the page element it was drawn as.
type node struct {
	text     bool
	tag      string
	content  string
	attrs    []pair
	children []*node
	el       Element
}

func (n *node) attr(name string) (string, bool) {
	for _, a := range n.attrs {
		if a.name == name {
			return a.value, true
		}
	}
	return "", false
}

// set gives name one value; a repeated name keeps its first position and
// its last value.
func (n *node) set(name, value string) {
	for i, a := range n.attrs {
		if a.name == name {
			n.attrs[i].value = value
			return
		}
	}
	n.attrs = append(n.attrs, pair{name, value})
}

// snapshot copies a Buzz Node tree. path is the node's position from the
// root. Each handler lands in handlers under "<event> <path>", and its
// element carries data-on-<event>=<path> for Listen to report.
func snapshot(v vm.Value, path string, handlers map[string]vm.Value) (*node, error) {
	f := fields(v)
	_, kind, ok := f["kind"].EnumCase()
	if !ok {
		return nil, errors.New("ui: view returned a value that is not a Node")
	}
	if kind == "text" {
		return &node{text: true, content: f["content"].AsString()}, nil
	}
	n := &node{tag: f["tag"].AsString()}
	if n.tag == "" {
		return nil, errors.New("ui: an element Node has no tag")
	}
	for _, a := range f["attrs"].ListItems() {
		af := fields(a)
		n.set(af["name"].AsString(), af["value"].AsString())
	}
	for _, h := range f["handlers"].ListItems() {
		hf := fields(h)
		_, event, ok := hf["on"].EnumCase()
		if !ok {
			return nil, errors.New("ui: a Handler names no event")
		}
		handlers[event+" "+path] = hf["msg"]
		n.set("data-on-"+event, path)
	}
	for i, c := range f["children"].ListItems() {
		child, err := snapshot(c, fmt.Sprintf("%s.%d", path, i), handlers)
		if err != nil {
			return nil, err
		}
		n.children = append(n.children, child)
	}
	return n, nil
}

// build creates next's element and everything under it.
func (a *app) build(next *node) Element {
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
	return next.el
}

// patch makes parent's child at index match next, given old was drawn
// there. Nodes are matched by position: an element whose tag is unchanged
// is kept, so a focused input survives a redraw.
func (a *app) patch(parent Element, index int, old, next *node) {
	if old == nil {
		parent.Append(a.build(next))
		return
	}
	if old.text != next.text || old.tag != next.tag {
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
}
