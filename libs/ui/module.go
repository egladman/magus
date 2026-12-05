package ui

import (
	"context"
	"errors"
	"fmt"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/result"
)

// LabelWASM marks a module that runs in a browser.
const LabelWASM = "wasm"

// events are the DOM events a handler can name, matching the On enum.
var events = []string{"click", "input", "change"}

// Module is the ui module rendering into dom. It provides the result module
// too when the session has none, since ui's types name it.
func Module(dom DOM) buzz.Module {
	return buzz.Module{
		Name:   ModulePath,
		Labels: []string{LabelWASM},
		Bind: func(s *buzz.Session, _ buzz.ModuleEnv) error {
			if dom == nil {
				return errors.New("ui: Module needs a DOM")
			}
			if !s.HasModuleDecls(result.ModulePath) {
				s.SetModuleDecls(result.ModulePath, result.Source)
			}
			s.SetModuleDecls(ModulePath, Source)
			s.SetPrivateNatives(ModulePath, map[string]vm.Value{
				"UiMount": vm.DirectValue("ui.UiMount", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
					return mount(ctx, s, dom, args)
				}),
			})
			return nil
		},
	}
}

// app is one mounted program.
type app struct {
	ctx      context.Context
	sess     *buzz.Session
	dom      DOM
	root     Element
	render   vm.Value
	step     vm.Value
	tree     *node
	handlers map[string]vm.Value
	queue    []delivery
	draining bool
	// failed stops a program whose update or view raised: its model and the
	// page may disagree.
	failed bool
}

// delivery is one message on its way to update, with the event it carries.
type delivery struct {
	msg     vm.Value
	event   Event
	state   UploadState
	failure string
}

// mount backs UiMount(rootId, init, render, step). It answers "" or why the
// page cannot hold the program; a raising init or view is returned as raised.
func mount(ctx context.Context, s *buzz.Session, dom DOM, args []vm.Value) (vm.Value, error) {
	if len(args) != 4 || !args[0].IsString() {
		return vm.Null, errors.New("ui: UiMount takes (rootId, init, render, step)")
	}
	root, flags, err := dom.Root(args[0].AsString())
	if err != nil {
		return vm.StringValue(err.Error()), nil
	}
	a := &app{
		// Events arrive long after the call that mounted returns.
		ctx:    context.WithoutCancel(ctx),
		sess:   s,
		dom:    dom,
		root:   root,
		render: args[2],
		step:   args[3],
	}
	given := vm.NewMap()
	for k, v := range flags {
		given.MapSet(k, vm.StringValue(v))
	}
	if _, err := s.CallValue(a.ctx, args[1], []vm.Value{given}); err != nil {
		return vm.Null, fmt.Errorf("ui: init: %w", err)
	}
	if err := a.draw(); err != nil {
		return vm.Null, err
	}
	for _, event := range events {
		dom.Listen(root, event, func(key string, ev Event) {
			if msg, ok := a.handlers[event+" "+key]; ok {
				a.deliver(delivery{msg: msg, event: ev})
			}
		})
	}
	return vm.StringValue(""), nil
}

// deliver runs update for d and redraws. A delivery made while another is
// being answered waits its turn, so update never re-enters.
func (a *app) deliver(d delivery) {
	if a.failed {
		return
	}
	a.queue = append(a.queue, d)
	if a.draining {
		return
	}
	a.draining = true
	defer func() { a.draining = false }()
	for len(a.queue) > 0 {
		next := a.queue[0]
		a.queue = a.queue[1:]
		if err := a.answer(next); err != nil {
			a.fail(err)
			return
		}
	}
	if err := a.draw(); err != nil {
		a.fail(err)
	}
}

// fail replaces the page's content with the error and stops the program.
func (a *app) fail(err error) {
	a.failed = true
	a.queue = nil
	a.dom.Report(err)
	if a.tree != nil {
		a.root.RemoveChild(0)
		a.tree = nil
	}
	alert := a.dom.CreateElement("p")
	alert.SetAttr("role", "alert")
	alert.Append(a.dom.CreateText(err.Error()))
	a.root.Append(alert)
}

// answer calls the program's update through step and starts its effects.
func (a *app) answer(d delivery) error {
	ids := make([]vm.Value, len(d.event.Files))
	names := make([]vm.Value, len(d.event.Files))
	sizes := make([]vm.Value, len(d.event.Files))
	mimes := make([]vm.Value, len(d.event.Files))
	for i, f := range d.event.Files {
		ids[i] = vm.IntValue(int64(f.ID))
		names[i] = vm.StringValue(f.Name)
		sizes[i] = vm.IntValue(int64(f.Size))
		mimes[i] = vm.StringValue(f.MIME)
	}
	effects, err := a.sess.CallValue(a.ctx, a.step, []vm.Value{
		d.msg,
		vm.StringValue(d.event.Value),
		vm.BoolValue(d.event.Checked),
		vm.ListValue(ids),
		vm.ListValue(names),
		vm.ListValue(sizes),
		vm.ListValue(mimes),
		vm.IntValue(int64(d.state.Loaded)),
		vm.IntValue(int64(d.state.Total)),
		vm.IntValue(int64(d.state.Status)),
		vm.StringValue(d.failure),
	})
	if err != nil {
		return fmt.Errorf("ui: update: %w", err)
	}
	for _, effect := range effects.ListItems() {
		if err := a.start(effect); err != nil {
			return err
		}
	}
	return nil
}

// start runs one Effect value.
func (a *app) start(effect vm.Value) error {
	f := fields(effect)
	_, kind, ok := f["kind"].EnumCase()
	if !ok {
		return errors.New("ui: update returned a value that is not an Effect")
	}
	file := fields(f["file"])
	if !file["id"].IsInt() {
		return errors.New("ui: an Effect carries no File")
	}
	id := int(file["id"].AsInt())
	done, failed := f["done"], f["failed"]
	switch kind {
	case "preview":
		url, err := a.dom.PreviewURL(id)
		if err != nil {
			a.deliver(delivery{msg: failed, failure: err.Error()})
			return nil
		}
		a.deliver(delivery{msg: done, event: Event{Value: url}})
	case "upload":
		progress := f["progress"]
		req := UploadRequest{FileID: id, URL: f["url"].AsString(), Field: f["field"].AsString()}
		a.dom.Upload(req, func(state UploadState) {
			switch {
			case state.Err != nil:
				a.deliver(delivery{msg: failed, state: state, failure: state.Err.Error()})
			case state.Done:
				a.deliver(delivery{msg: done, state: state})
			case !progress.IsNull():
				a.deliver(delivery{msg: progress, state: state})
			}
		})
	default:
		return fmt.Errorf("ui: unknown effect kind %q", kind)
	}
	return nil
}

// draw calls the program's view and patches the page to match.
func (a *app) draw() error {
	v, err := a.sess.CallValue(a.ctx, a.render, nil)
	if err != nil {
		return fmt.Errorf("ui: view: %w", err)
	}
	handlers := map[string]vm.Value{}
	next, err := snapshot(v, "0", handlers)
	if err != nil {
		return err
	}
	a.patch(a.root, 0, a.tree, next)
	a.tree = next
	a.handlers = handlers
	return nil
}

// fields reads an object instance into a map by field name. Anything else
// reads as no fields.
func fields(v vm.Value) map[string]vm.Value {
	names := v.ObjectFieldNames()
	out := make(map[string]vm.Value, len(names))
	if !v.IsObject() {
		return out
	}
	for i, name := range names {
		if field, ok := v.ObjectFieldAt(i); ok {
			out[name] = field
		}
	}
	return out
}
