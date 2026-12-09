package pine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/result"
)

// LabelWASM marks a module that runs in a browser.
const LabelWASM = "wasm"

// events are the DOM events a handler can name, matching the On enum.
var events = []string{"click", "input", "change", "keydown"}

// Module is the pine module rendering into dom. It provides the result module
// too when the session has none, since pine's types name it.
func Module[E Element[E]](dom DOM[E]) buzz.Module {
	return buzz.Module{
		Name:   ModulePath,
		Labels: []string{LabelWASM},
		Bind: func(s *buzz.Session, _ buzz.ModuleEnv) error {
			if dom == nil {
				return errors.New("pine: Module needs a DOM")
			}
			if !s.HasModuleDecls(result.ModulePath) {
				s.SetModuleDecls(result.ModulePath, result.Source)
			}
			s.SetModuleDecls(ModulePath, Source)
			s.SetPrivateNatives(ModulePath, map[string]vm.Value{
				"PineMount": vm.DirectValue("pine.PineMount", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
					return mount(ctx, s, dom, args)
				}),
			})
			return nil
		},
	}
}

// app is one mounted program.
type app[E Element[E]] struct {
	sess     *buzz.Session
	dom      DOM[E]
	root     E
	render   vm.Value
	keyed    vm.Value
	step     vm.Value
	tree     *node[E]
	snap     snapshotter[E]
	handlers map[string]vm.Value
	keys     []binding
	// view pins the tree the handlers came from, which only this struct holds
	// between events. bound does the same for the keys.
	view     *vm.Pin
	bound    *vm.Pin
	queue    []delivery
	draining bool
	// failed stops a program whose update or view raised: its model and the
	// page may disagree.
	failed bool
}

// binding is one Key value from the program's keys.
type binding struct {
	name   string
	msg    vm.Value
	typing bool
}

// matches reports whether b answers p. A press made while typing or with a
// modifier belongs to the browser unless b asks for it.
func (b binding) matches(p KeyPress) bool {
	return b.name == p.Key && (b.typing || (!p.Typing && !p.Modified))
}

// delivery is one message on its way to update, with the event it carries.
type delivery struct {
	msg vm.Value
	// hold keeps msg while the delivery waits: an earlier answer's calls would
	// otherwise leave nothing naming it.
	hold     *vm.Pin
	event    Event
	state    UploadState
	response *Response
	failure  string
}

// mount backs PineMount(rootId, init, start, render, keys, step). It answers
// "" or why the page cannot hold the program; a raising init, start, view or
// keys is returned as raised.
func mount[E Element[E]](ctx context.Context, s *buzz.Session, dom DOM[E], args []vm.Value) (vm.Value, error) {
	if len(args) != 6 || !args[0].IsString() {
		return vm.Null, errors.New("pine: PineMount takes (rootId, init, start, render, keys, step)")
	}
	root, flags, err := dom.Root(args[0].AsString())
	if err != nil {
		return vm.StringValue(err.Error()), nil
	}
	// Events arrive long after the call that mounted returns.
	ctx = context.WithoutCancel(ctx)
	a := &app[E]{
		sess:   s,
		dom:    dom,
		root:   root,
		render: args[3],
		keyed:  args[4],
		step:   args[5],
	}
	// The page keeps these for its life, so the pins are never released.
	s.Pin(a.render)
	s.Pin(a.keyed)
	s.Pin(a.step)
	given := vm.NewMap()
	for k, v := range flags {
		given.MapSet(k, vm.StringValue(v))
	}
	if _, err := s.CallValue(ctx, args[1], []vm.Value{given}); err != nil {
		return vm.Null, fmt.Errorf("pine: init: %w", err)
	}
	if err := a.draw(ctx); err != nil {
		return vm.Null, err
	}
	for _, event := range events {
		dom.Listen(root, event, func(key string, ev Event) {
			if msg, ok := a.handlers[fmt.Sprintf("%s %s", event, key)]; ok {
				a.deliver(ctx, delivery{msg: msg, event: ev})
			}
		})
	}
	dom.ListenKeys(root, func(p KeyPress) bool { return a.press(ctx, p) })
	effects, err := s.CallValue(ctx, args[2], nil)
	if err != nil {
		return vm.Null, fmt.Errorf("pine: start: %w", err)
	}
	// The first effect may deliver before the rest start, replacing the
	// value that holds them.
	held := s.Pin(effects)
	defer held.Release()
	for _, effect := range effects.ListItems() {
		if err := a.start(ctx, effect); err != nil {
			return vm.Null, err
		}
	}
	return vm.StringValue(""), nil
}

// press delivers the message of the first key binding p matches, and
// reports whether there was one.
func (a *app[E]) press(ctx context.Context, p KeyPress) bool {
	if a.failed {
		return false
	}
	for _, b := range a.keys {
		if b.matches(p) {
			a.deliver(ctx, delivery{msg: b.msg, event: Event{Key: p.Key}})
			return true
		}
	}
	return false
}

// deliver runs update for d and redraws. A delivery made while another is
// being answered waits its turn, so update never re-enters.
func (a *app[E]) deliver(ctx context.Context, d delivery) {
	if a.failed {
		return
	}
	d.hold = a.sess.Pin(d.msg)
	a.queue = append(a.queue, d)
	if a.draining {
		return
	}
	a.draining = true
	defer func() { a.draining = false }()
	for len(a.queue) > 0 {
		next := a.queue[0]
		a.queue = a.queue[1:]
		err := a.answer(ctx, next)
		next.hold.Release()
		if err != nil {
			a.fail(err)
			return
		}
	}
	if err := a.draw(ctx); err != nil {
		a.fail(err)
	}
}

// fail replaces the page's content with the error and stops the program.
func (a *app[E]) fail(err error) {
	a.failed = true
	for _, d := range a.queue {
		d.hold.Release()
	}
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
func (a *app[E]) answer(ctx context.Context, d delivery) error {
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
	status, body, headers := d.state.Status, "", vm.NewMap()
	if r := d.response; r != nil {
		status, body = r.Status, r.Body
		for name, value := range r.Headers {
			headers.MapSet(name, vm.StringValue(value))
		}
	}
	start := time.Now()
	defer func() { a.timed("update", start) }()
	effects, err := a.sess.CallValue(ctx, a.step, []vm.Value{
		d.msg,
		vm.StringValue(d.event.Value),
		vm.StringValue(d.event.Key),
		vm.BoolValue(d.event.Checked),
		vm.ListValue(ids),
		vm.ListValue(names),
		vm.ListValue(sizes),
		vm.ListValue(mimes),
		vm.IntValue(int64(d.state.Loaded)),
		vm.IntValue(int64(d.state.Total)),
		vm.IntValue(int64(status)),
		vm.BoolValue(d.response != nil),
		vm.StringValue(body),
		headers,
		vm.StringValue(d.failure),
	})
	if err != nil {
		return fmt.Errorf("pine: update: %w", err)
	}
	for _, effect := range effects.ListItems() {
		if err := a.start(ctx, effect); err != nil {
			return err
		}
	}
	return nil
}

// start runs one Effect value.
func (a *app[E]) start(ctx context.Context, effect vm.Value) error {
	f := fields(effect)
	_, kind, ok := f["kind"].EnumCase()
	if !ok {
		return errors.New("pine: update returned a value that is not an Effect")
	}
	done, failed := f["done"], f["failed"]
	if kind == "send" {
		return a.send(ctx, effect, f)
	}
	file := fields(f["file"])
	if !file["id"].IsInt() {
		return fmt.Errorf("pine: a %s Effect carries no File", kind)
	}
	id := int(file["id"].AsInt())
	switch kind {
	case "preview":
		a.preview(ctx, id, done, failed)
	case "upload":
		progress := f["progress"]
		req := UploadRequest{FileID: id, URL: f["url"].AsString(), Field: f["field"].AsString()}
		// The transfer reports long after this call's result is replaced.
		held := a.sess.Pin(effect)
		a.dom.Upload(req, func(state UploadState) {
			switch {
			case state.Err != nil:
				a.deliver(ctx, delivery{msg: failed, state: state, failure: state.Err.Error()})
				held.Release()
			case state.Done:
				a.deliver(ctx, delivery{msg: done, state: state})
				held.Release()
			case !progress.IsNull():
				a.deliver(ctx, delivery{msg: progress, state: state})
			}
		})
	default:
		return fmt.Errorf("pine: unknown effect kind %q", kind)
	}
	return nil
}

// send sends the Request a send effect carries. Any response is done's to
// answer, a 404 or 500 included; only a missing response is failed.
func (a *app[E]) send(ctx context.Context, effect vm.Value, f map[string]vm.Value) error {
	req, err := request(f["request"])
	if err != nil {
		return err
	}
	done, failed, progress := f["done"], f["failed"], f["progress"]
	var onProgress func(loaded, total int)
	if !progress.IsNull() {
		onProgress = func(loaded, total int) {
			a.deliver(ctx, delivery{msg: progress, state: UploadState{Loaded: loaded, Total: total}})
		}
	}
	// The response arrives long after this call's result is replaced.
	held := a.sess.Pin(effect)
	a.dom.Send(req, onProgress, func(resp Response) {
		defer held.Release()
		if resp.Err != nil {
			a.deliver(ctx, delivery{msg: failed, failure: resp.Err.Error()})
			return
		}
		a.deliver(ctx, delivery{msg: done, response: &resp})
	})
	return nil
}

// request reads a Request value, encoding its query into the URL.
func request(v vm.Value) (Request, error) {
	f := fields(v)
	method, ok := f["method"].EnumValue()
	if !ok || !method.IsString() || !f["url"].IsString() {
		return Request{}, errors.New("pine: a send Effect carries no Request")
	}
	req := Request{Method: method.AsString(), URL: f["url"].AsString()}
	if query := f["query"]; query.IsMap() && len(query.MapKeys()) > 0 {
		values := url.Values{}
		for i, name := range query.MapKeys() {
			values.Set(name, query.MapValues()[i].AsString())
		}
		sep := "?"
		if strings.Contains(req.URL, "?") {
			sep = "&"
		}
		req.URL += sep + values.Encode()
	}
	body := fields(f["body"])
	_, kind, _ := body["kind"].EnumCase()
	switch kind {
	case "json":
		req.Body = Body{Kind: BodyJSON, Text: body["text"].AsString()}
	case "file":
		picked := fields(body["file"])
		if !picked["id"].IsInt() {
			return Request{}, errors.New("pine: a file Body carries no File")
		}
		req.Body = Body{Kind: BodyFile, FileID: int(picked["id"].AsInt())}
	}
	return req, nil
}

// preview delivers done with the file's address, or failed with why there is
// none. A missing preview is the program's to answer, not a fault.
func (a *app[E]) preview(ctx context.Context, id int, done, failed vm.Value) {
	url, err := a.dom.PreviewURL(id)
	if err != nil {
		a.deliver(ctx, delivery{msg: failed, failure: err.Error()})
		return
	}
	a.deliver(ctx, delivery{msg: done, event: Event{Value: url}})
}

// phaseTimer is a DOM that records how long each phase of a delivery took.
type phaseTimer interface {
	Phase(name string, took time.Duration)
}

// timed reports the time since start as phase name and returns the new start.
func (a *app[E]) timed(name string, start time.Time) time.Time {
	now := time.Now()
	if t, ok := a.dom.(phaseTimer); ok {
		t.Phase(name, now.Sub(start))
	}
	return now
}

// draw calls the program's view and patches the page to match.
func (a *app[E]) draw(ctx context.Context) error {
	start := time.Now()
	v, err := a.sess.CallValue(ctx, a.render, nil)
	if err != nil {
		return fmt.Errorf("pine: view: %w", err)
	}
	start = a.timed("view", start)
	next, handlers, err := a.snap.tree(v)
	if err != nil {
		return err
	}
	start = a.timed("snapshot", start)
	a.patch(a.root, 0, a.tree, next)
	a.timed("patch", start)
	a.tree = next
	a.handlers = handlers
	if a.view != nil {
		a.view.Release()
	}
	a.view = a.sess.Pin(v)
	return a.bind(ctx)
}

// bind reads the program's key bindings for the model as it now stands.
func (a *app[E]) bind(ctx context.Context) error {
	v, err := a.sess.CallValue(ctx, a.keyed, nil)
	if err != nil {
		return fmt.Errorf("pine: keys: %w", err)
	}
	items := v.ListItems()
	keys := make([]binding, 0, len(items))
	for _, item := range items {
		k := fields(item)
		if !k["name"].IsString() {
			return errors.New("pine: keys returned a value that is not a Key")
		}
		keys = append(keys, binding{name: k["name"].AsString(), msg: k["msg"], typing: k["typing"].IsBool() && k["typing"].AsBool()})
	}
	a.keys = keys
	if a.bound != nil {
		a.bound.Release()
	}
	a.bound = a.sess.Pin(v)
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
