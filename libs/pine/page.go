package pine

import (
	"context"
	"errors"
	"fmt"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/pine/draw"
	"github.com/egladman/magus/libs/pine/on/web/view"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// page is a program shown in a browser's document, as elements.
type page[E Element[E]] struct {
	DOM[E]
	hear     func(delivery)
	root     E
	tree     *node[E]
	snap     snapshotter[E]
	handlers map[string]message
	keys     []binding
	// steps is kept between builds, so a long list allocates it once.
	steps []byte
	// drawing is true while the page changes. A browser reports some of those
	// changes as if a person had made them.
	drawing bool
	// touched is the handler key of the control a person last changed. The
	// page may show what they chose while the view still says otherwise.
	touched string
}

// onPage shows a program in dom. A page with no root gives nothing, and the
// run that follows says it has none.
func onPage[E Element[E]](dom DOM[E]) showing {
	// Finding the root empties it, so what it was given is read once.
	var flags map[string]string
	read := false
	return showing{
		given: func(key string) (string, bool) {
			if !read {
				_, got, err := dom.Root(rootID)
				if err != nil {
					return "", false
				}
				flags, read = got, true
			}
			value, ok := flags[key]
			return value, ok
		},
		open: func(hear func(delivery), is standing) (painter, error) {
			root, got, err := dom.Root(rootID)
			if err != nil {
				return nil, err
			}
			flags, read = got, true
			if is.dark {
				dom.Dim()
			}
			return &page[E]{DOM: dom, root: root, hear: hear}, nil
		},
	}
}

func (p *page[E]) paint(v vm.Value, over sign, focus, others []string) ([]binding, error) {
	start := time.Now()
	p.snap.sign = over
	next, handlers, err := p.snap.tree(v)
	if err != nil {
		return nil, err
	}
	start = timed(p.DOM, "snapshot", start)
	old, was := p.tree, p.Active(p.root)
	p.drawing = true
	p.patch(old, next)
	p.drawing = false
	p.touched = ""
	timed(p.DOM, "patch", start)
	p.tree, p.handlers, p.keys = next, handlers, p.snap.keys
	if len(focus) > 0 {
		p.Focus(p.root, focus, others)
	} else if was != "" && p.Active(p.root) != was {
		p.Focus(p.root, []string{was}, old.beside(was))
	}
	return p.snap.hosted, nil
}

func (p *page[E]) on() string { return p.Active(p.root) }

// beside is the ids of what can have the focus nearest to id under n, and last
// the title.
func (n *node[E]) beside(id string) []string {
	var ids []string
	at := -1
	var walk func(n *node[E])
	walk = func(n *node[E]) {
		if one, ok := n.attr("id"); ok && n.focusable() {
			if one == id {
				at = len(ids)
			}
			ids = append(ids, one)
		}
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(n)
	var near []string
	for by := 1; at >= 0 && by < 9; by++ {
		if at-by >= 0 {
			near = append(near, ids[at-by])
		}
		if at+by < len(ids) {
			near = append(near, ids[at+by])
		}
	}
	return append(near, "title")
}

// focusable reports whether a person can use n, and so give it the focus.
func (n *node[E]) focusable() bool {
	return slices.ContainsFunc(n.attrs, func(a pair) bool { return strings.HasPrefix(a.name, "data-on-") })
}

func (p *page[E]) listen(front func(front bool), acted func()) {
	p.ListenActs(acted)
	for _, event := range events {
		p.Listen(p.root, event, func(key string, ev Event) {
			if msg, ok := p.handlers[fmt.Sprintf("%s %s", event, key)]; ok && !p.drawing {
				if event == "change" {
					p.touched = key
				}
				p.hear(delivery{msg: msg.value, with: msg.with, made: msg.made, id: msg.id, event: ev, used: !strings.HasPrefix(event, "focus")})
			}
		})
	}
	p.ListenKeys(p.root, p.press)
	p.ListenFront(front)
}

// press delivers the message of the first key binding k matches, and
// reports whether there was one.
func (p *page[E]) press(k KeyPress) bool {
	for _, b := range p.keys {
		if b.matches(k) {
			p.hear(delivery{msg: b.msg.value, with: b.msg.with, made: b.msg.made, id: b.msg.id, event: Event{Key: k.Key, Shift: k.Shift, Command: k.Command}, used: true})
			return true
		}
	}
	return false
}

// opening does nothing. The host keeps its own sign up until WithShown.
func (p *page[E]) opening() error { return nil }

func (p *page[E]) failed() {}

func (p *page[E]) under() any { return p.DOM }

// Close takes the program's elements off the page.
func (p *page[E]) Close() {
	if p.tree != nil {
		p.root.RemoveChild(p.tree.index)
	}
	p.tree, p.handlers, p.keys = nil, nil, nil
}

// message is what an event sends the program: value itself, or, when made, what
// the function value answers for the element with id.
type message struct {
	value vm.Value
	// with is what the message is about.
	with vm.Value
	made bool
	id   string
}

// message is what d sends the program's update.
func (a *app) message(ctx context.Context, d delivery) (vm.Value, error) {
	if !d.made {
		return d.msg, nil
	}
	rows := make([]vm.Value, len(d.rows))
	for i, id := range d.rows {
		rows[i] = vm.StringValue(id)
	}
	msg, err := a.sess.CallValue(a.limited(ctx), d.msg, []vm.Value{
		vm.StringValue(d.id), vm.StringValue(d.event.Value), vm.BoolValue(d.event.Checked), vm.ListValue(rows),
	})
	if err != nil {
		return vm.Null, fmt.Errorf("pine: used: %w", err)
	}
	return msg, nil
}

// page draws the screen v, a Drawn, holds, with the keys it answers.
func (s *snapshotter[E]) page(v vm.Value) (*node[E], error) {
	screen, used, err := s.read.screen(v)
	if err != nil {
		return nil, err
	}
	s.sign.on(&screen)
	drawn, err := view.Screen(screen, look)
	if err != nil {
		return nil, err
	}
	for _, k := range view.Keys(screen) {
		s.keys = append(s.keys, binding{name: k.Name, msg: message{value: used, with: vm.Null, made: true, id: k.ID}, typing: k.Typing, command: k.Command, area: k.Area})
	}
	return s.drawn(drawn, used), nil
}

// drawn copies a page web made. used makes the message for each event on it.
func (s *snapshotter[E]) drawn(from *view.Node, used vm.Value) *node[E] {
	if from.Tag == "" {
		return &node[E]{text: true, content: from.Text}
	}
	n := &node[E]{tag: from.Tag, attrs: make([]pair, 0, len(from.Attrs)+len(from.On)+len(from.Also))}
	for _, a := range from.Attrs {
		n.attrs = append(n.attrs, pair{name: a.Name, value: a.Value})
	}
	if len(from.On) > 0 {
		path := string(s.path)
		for _, event := range from.On {
			s.handlers[event+" "+path] = message{value: used, with: vm.Null, made: true, id: from.ID}
			n.attrs = append(n.attrs, pair{name: "data-on-" + event, value: path})
		}
	}
	for _, also := range from.Also {
		path := string(s.path)
		s.handlers[also.Event+" "+path] = message{value: used, with: vm.Null, made: true, id: also.ID}
		n.attrs = append(n.attrs, pair{name: "data-on-" + also.Event, value: path})
	}
	if len(from.Children) > 0 {
		n.children = make([]*node[E], 0, len(from.Children))
	}
	for i, c := range from.Children {
		mark := len(s.path)
		s.path = strconv.AppendInt(append(s.path, '.'), int64(i), 10)
		n.add(s.drawn(c, used))
		s.path = s.path[:mark]
	}
	return n
}

// reader copies Buzz objects into the Go structs their types were generated
// from. It finds where each field sits once for each struct type.
type reader struct {
	at      map[reflect.Type][]int
	drawnAt layout
}

// screen is the screen v, a Drawn, holds, and what makes the message for each
// thing a person uses on it.
func (r *reader) screen(v vm.Value) (draw.Screen, vm.Value, error) {
	var screen draw.Screen
	at, ok := r.drawnAt.of(v, "screen", "used")
	if !ok {
		return screen, vm.Null, errors.New("pine: a page holds no way to say what a person used")
	}
	held, _ := v.ObjectFieldAt(at[0])
	used, _ := v.ObjectFieldAt(at[1])
	if err := r.into(held, reflect.ValueOf(&screen).Elem()); err != nil {
		return screen, vm.Null, fmt.Errorf("reading the screen: %w", err)
	}
	return screen, used, nil
}

// into copies v to to, which has to be settable. A null leaves a pointer nil.
// A value of another shape is an error that names the field.
func (r *reader) into(v vm.Value, to reflect.Value) error {
	switch to.Kind() {
	case reflect.Pointer:
		if v.IsNull() {
			return nil
		}
		to.Set(reflect.New(to.Type().Elem()))
		return r.into(v, to.Elem())
	case reflect.Slice:
		return r.list(v, to)
	case reflect.Struct:
		return r.object(v, to)
	case reflect.String:
		// An enum's Go type is a string holding its case's value.
		if value, ok := v.EnumValue(); ok {
			v = value
		}
		if !v.IsString() {
			return errors.New("is not a string")
		}
		to.SetString(v.AsString())
		return nil
	case reflect.Bool:
		if !v.IsBool() {
			return errors.New("is not a bool")
		}
		to.SetBool(v.AsBool())
		return nil
	case reflect.Int:
		if !v.IsInt() {
			return errors.New("is not an int")
		}
		to.SetInt(v.AsInt())
		return nil
	default:
		return fmt.Errorf("has a type pine cannot read, %s", to.Type())
	}
}

func (r *reader) list(v vm.Value, to reflect.Value) error {
	if !v.IsList() {
		return errors.New("is not a list")
	}
	items := v.ListItems()
	to.Set(reflect.MakeSlice(to.Type(), len(items), len(items)))
	for i, item := range items {
		if err := r.into(item, to.Index(i)); err != nil {
			return fmt.Errorf("%d: %w", i, err)
		}
	}
	return nil
}

func (r *reader) object(v vm.Value, to reflect.Value) error {
	if !v.IsObject() {
		return errors.New("is not an object")
	}
	t := to.Type()
	at, ok := r.at[t]
	if !ok {
		have := v.ObjectFieldNames()
		for i := range t.NumField() {
			at = append(at, slices.Index(have, spelling(t.Field(i).Name)))
		}
		if r.at == nil {
			r.at = map[reflect.Type][]int{}
		}
		r.at[t] = at
	}
	for i, place := range at {
		field, ok := v.ObjectFieldAt(place)
		if !ok {
			return fmt.Errorf("has no %s", spelling(t.Field(i).Name))
		}
		if err := r.into(field, to.Field(i)); err != nil {
			return fmt.Errorf("%s: %w", spelling(t.Field(i).Name), err)
		}
	}
	return nil
}

// spelling is a Go field's name in the generated Buzz.
func spelling(name string) string {
	if name == "ID" {
		return "id"
	}
	return strings.ToLower(name[:1]) + name[1:]
}
