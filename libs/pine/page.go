package pine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/pine/draw"
	"github.com/egladman/magus/libs/pine/internal/web"
)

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
func (a *app[E]) message(ctx context.Context, d delivery) (vm.Value, error) {
	if !d.made {
		return d.msg, nil
	}
	msg, err := a.sess.CallValue(a.limited(ctx), d.msg, []vm.Value{
		vm.StringValue(d.id), vm.StringValue(d.event.Value), vm.BoolValue(d.event.Checked),
	})
	if err != nil {
		return vm.Null, fmt.Errorf("pine: used: %w", err)
	}
	return msg, nil
}

// page draws the screen v, a Drawn, holds, with the keys it answers.
func (s *snapshotter[E]) page(v vm.Value) (*node[E], error) {
	at, ok := s.pageAt.of(v, "screen", "used")
	if !ok {
		return nil, errors.New("pine: a page holds no way to say what a person used")
	}
	held, _ := v.ObjectFieldAt(at[0])
	used, _ := v.ObjectFieldAt(at[1])
	var screen draw.Screen
	if err := s.read.into(held, reflect.ValueOf(&screen).Elem()); err != nil {
		return nil, fmt.Errorf("reading the screen: %w", err)
	}
	screen.Microphone = s.sign
	drawn, err := web.Screen(screen, look)
	if err != nil {
		return nil, err
	}
	for _, k := range web.Keys(screen) {
		s.keys = append(s.keys, binding{name: k.Name, msg: message{value: used, with: vm.Null, made: true, id: k.ID}, typing: k.Typing, command: k.Command, area: k.Area})
	}
	return s.drawn(drawn, used), nil
}

// drawn copies a page web made. used makes the message for each event on it.
func (s *snapshotter[E]) drawn(from *web.Node, used vm.Value) *node[E] {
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
type reader struct{ at map[reflect.Type][]int }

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
