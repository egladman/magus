package pine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/pine/device"
	"github.com/egladman/magus/libs/result"
)

// LabelWASM marks a module that runs in a browser.
const LabelWASM = "wasm"

// events are the DOM events a handler can name, matching the On enum.
var events = []string{"click", "input", "change", "keydown"}

// methods are the ones a request may have.
var methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}

// rootID is the id of the element a program runs in.
const rootID = "app"

// DefaultEventLimit is how long an update or a redraw may run when the host
// sets no WithEventLimit.
const DefaultEventLimit = time.Second

// Option changes how a Module runs the programs it mounts.
type Option func(*settings)

type settings struct {
	limit   time.Duration
	mounted func(rootID string, a App)
}

// WithEventLimit stops an update that runs longer than limit, and likewise the
// redraw after it. The page keeps its last view. Mounting has no limit of its
// own. The module refuses to bind with a limit that is not positive.
func WithEventLimit(limit time.Duration) Option {
	return func(s *settings) { s.limit = limit }
}

// WithMounted calls fn with each program once it is on the page, so the host
// can send it events.
func WithMounted(fn func(rootID string, a App)) Option {
	return func(s *settings) { s.mounted = fn }
}

// App is a mounted program as its host reaches it. The zero App answers nothing.
type App struct {
	hear func(name, value string) bool
}

// Deliver answers the Hosted event called name, value arriving as event.value.
// It reports false when the program does not list name now. It returns once the
// page is redrawn, or at once when called during another event, which it then
// follows. Call it from the goroutine that drives the DOM.
func (a App) Deliver(name, value string) bool {
	return a.hear != nil && a.hear(name, value)
}

// deadline is a context that ends by the clock: a page has one thread, so no
// timer fires while a program loops. Done changes once the time is up, so ask
// again at each check.
type deadline struct {
	value func(key any) any
	at    time.Time
}

var ended = func() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

func (d deadline) Deadline() (time.Time, bool) { return d.at, true }

func (d deadline) Done() <-chan struct{} {
	if d.Err() != nil {
		return ended
	}
	return nil
}

func (d deadline) Err() error {
	if time.Now().Before(d.at) {
		return nil
	}
	return context.DeadlineExceeded
}

func (d deadline) Value(key any) any { return d.value(key) }

// Module is the pine module rendering into dom, with dev for whatever else a
// program asks for. Work that needs an ability dev lacks fails and says so,
// but dev must have a Clock. Module provides the result module too when the
// session has none, since pine's types name it.
func Module[E Element[E]](dom DOM[E], dev device.Device, opts ...Option) buzz.Module {
	set := settings{limit: DefaultEventLimit}
	for _, opt := range opts {
		opt(&set)
	}
	return buzz.Module{
		Name:   ModulePath,
		Labels: []string{LabelWASM},
		Bind: func(s *buzz.Session, _ buzz.ModuleEnv) error {
			if dom == nil {
				return errors.New("pine: Module needs a DOM")
			}
			if dev.Clock == nil {
				return errors.New("pine: Module needs a Device with a Clock")
			}
			if set.limit <= 0 {
				return fmt.Errorf("pine: the event limit is %s, want more than 0", set.limit)
			}
			if !s.HasModuleDecls(result.ModulePath) {
				s.SetModuleDecls(result.ModulePath, result.Source)
			}
			s.SetModuleDecls(ModulePath, Source)
			s.SetModuleDecls(PortraitPath, Portrait)
			s.SetModuleDecls(ScanPath, Scan)
			s.SetModuleDecls(DrawPath, Draw)
			s.SetModuleDecls(ElementPath, Elements)
			s.SetPrivateNatives(ModulePath, map[string]vm.Value{
				"PineGiven": vm.DirectValue("pine.PineGiven", func(_ context.Context, args []vm.Value) (vm.Value, error) {
					return given(dom, args)
				}),
				"PineRun": vm.DirectValue("pine.PineRun", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
					return vm.Null, mount(ctx, s, dom, dev, set, args)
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
	dev      device.Device
	root     E
	limit    time.Duration
	render   vm.Value
	step     vm.Value
	runner   vm.Value
	tree     *node[E]
	snap     snapshotter[E]
	handlers map[string]message
	keys     []binding
	hosted   []binding
	// hear answers a hosted event for the life of the page.
	hear func(name, value string) bool
	// listening names the custom events the page is already subscribed to.
	listening map[string]bool
	// view pins what the handlers, keys and hosted events came from, which only
	// this struct holds between events.
	view     *vm.Pin
	queue    []delivery
	draining bool
	// focus is where the focus goes once the next view is on the page.
	focus []string
	// touched is the handler key of the control a person last changed. The
	// page may show what they chose while the view still says otherwise.
	touched string
}

// binding is one Key or Hosted value the program lists.
type binding struct {
	name   string
	msg    message
	typing bool
	// command wants Meta or Control held. area, when set, is the only
	// data-keys value a press may come from.
	command bool
	area    string
}

// matches reports whether b answers p. A press made while typing or with a
// modifier belongs to the browser unless b asks for it.
func (b binding) matches(p KeyPress) bool {
	if b.name != p.Key || (b.area != "" && b.area != p.Area) {
		return false
	}
	if b.command {
		return p.Command && (b.typing || !p.Typing)
	}
	return b.typing || (!p.Typing && !p.Modified)
}

// delivery is one message on its way to update, with the event it carries.
type delivery struct {
	msg vm.Value
	// with is what msg is about, as the program said it.
	with string
	// made says msg is a function that makes the message, for the element id.
	made bool
	id   string
	// hold keeps msg while the delivery waits: an earlier answer's calls would
	// otherwise leave nothing naming it.
	hold  *vm.Pin
	event Event
	// loaded and total say how far a file has got.
	loaded, total int
	response      *device.Response
	failure       string
	// at is when the page got the event, before any wait in the queue.
	at int
}

// given backs PineGiven(key). A page with no root gave nothing, and the run
// that follows says it has none.
func given[E Element[E]](dom DOM[E], args []vm.Value) (vm.Value, error) {
	if len(args) != 1 || !args[0].IsString() {
		return vm.Null, errors.New("pine: PineGiven takes (key)")
	}
	_, flags, err := dom.Root(rootID)
	if err != nil {
		return vm.Null, nil
	}
	value, ok := flags[args[0].AsString()]
	if !ok {
		return vm.Null, nil
	}
	return vm.StringValue(value), nil
}

// mount backs PineRun(model, start, render, step, run). It fails when the page
// cannot hold the program, when model cannot change, and with whatever the
// first view raises.
func mount[E Element[E]](ctx context.Context, s *buzz.Session, dom DOM[E], dev device.Device, set settings, args []vm.Value) error {
	if len(args) != 5 {
		return errors.New("pine: PineRun takes (model, start, render, step, run)")
	}
	if model := args[0]; !model.IsMutableObject() {
		name := cmp.Or(model.ObjectTypeName(), "Model")
		return fmt.Errorf("pine: run was given a model that cannot change, so write mut %s{ … } there", name)
	}
	root, _, err := dom.Root(rootID)
	if err != nil {
		return fmt.Errorf("pine: %w", err)
	}
	// Events arrive long after the call that mounted returns.
	ctx = context.WithoutCancel(ctx)
	a := &app[E]{
		sess:      s,
		dom:       dom,
		dev:       dev,
		root:      root,
		limit:     set.limit,
		render:    args[2],
		step:      args[3],
		runner:    args[4],
		listening: map[string]bool{},
	}
	a.hear = func(name, value string) bool {
		for _, h := range a.hosted {
			if h.name == name {
				a.deliver(ctx, delivery{msg: h.msg.value, event: Event{Value: value}})
				return true
			}
		}
		return false
	}
	// The page keeps these for its life, so the pins are never released.
	s.Pin(a.render)
	s.Pin(a.step)
	s.Pin(a.runner)
	if err := a.draw(ctx); err != nil {
		return err
	}
	for _, event := range events {
		dom.Listen(root, event, func(key string, ev Event) {
			if msg, ok := a.handlers[fmt.Sprintf("%s %s", event, key)]; ok {
				if event == "change" {
					a.touched = key
				}
				a.deliver(ctx, delivery{msg: msg.value, with: msg.with, made: msg.made, id: msg.id, event: ev})
			}
		})
	}
	dom.ListenKeys(root, func(p KeyPress) bool { return a.press(ctx, p) })
	first, err := s.CallValue(ctx, args[1], nil)
	if err != nil {
		return fmt.Errorf("pine: start: %w", err)
	}
	// The first work may deliver before the rest starts, replacing the value
	// that holds it.
	held := s.Pin(first)
	defer held.Release()
	for _, work := range first.ListItems() {
		if err := a.start(ctx, work); err != nil {
			return err
		}
	}
	if set.mounted != nil {
		set.mounted(rootID, App{hear: a.hear})
	}
	return nil
}

// press delivers the message of the first key binding p matches, and
// reports whether there was one.
func (a *app[E]) press(ctx context.Context, p KeyPress) bool {
	for _, b := range a.keys {
		if b.matches(p) {
			a.deliver(ctx, delivery{msg: b.msg.value, with: b.msg.with, made: b.msg.made, id: b.msg.id, event: Event{Key: p.Key, Shift: p.Shift, Command: p.Command}})
			return true
		}
	}
	return false
}

// deliver runs update for d and redraws. A delivery made while another is
// being answered waits its turn, so update never re-enters. An update that
// raised may have changed half the model, so its result is not drawn.
func (a *app[E]) deliver(ctx context.Context, d delivery) {
	// The work's answer was asked for by nobody.
	if d.msg.IsNull() {
		return
	}
	d.at = a.dev.Clock.Now()
	d.hold = a.sess.Pin(d.msg)
	a.queue = append(a.queue, d)
	if a.draining {
		return
	}
	a.draining = true
	defer func() { a.draining = false }()
	stale := false
	for len(a.queue) > 0 {
		next := a.queue[0]
		a.queue = a.queue[1:]
		err := a.answer(ctx, next)
		next.hold.Release()
		if err != nil {
			a.dom.Report(err)
		}
		stale = err != nil
	}
	if stale {
		return
	}
	if err := a.draw(a.limited(ctx)); err != nil {
		a.dom.Report(err)
		return
	}
	if ids := a.focus; ids != nil {
		a.focus = nil
		a.dom.Focus(a.root, ids)
	}
}

// limited is ctx ending when one event's time is up. ctx itself must never end.
func (a *app[E]) limited(ctx context.Context) context.Context {
	return deadline{value: ctx.Value, at: time.Now().Add(a.limit)}
}

// answer calls the program's update through step and starts its work. Only the
// call is limited: work may answer long after it.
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
	status, body, headers := 0, "", vm.NewMap()
	if r := d.response; r != nil {
		status, body = r.Status, r.Body
		for name, value := range r.Headers {
			headers.MapSet(name, vm.StringValue(value))
		}
	}
	start := time.Now()
	defer func() { a.timed("update", start) }()
	msg, err := a.message(ctx, d)
	if err != nil {
		return err
	}
	sent := a.sess.Pin(msg)
	defer sent.Release()
	returned, err := a.sess.CallValue(a.limited(ctx), a.step, []vm.Value{
		msg,
		vm.StringValue(d.with),
		vm.StringValue(d.event.Value),
		vm.StringValue(d.event.Key),
		vm.BoolValue(d.event.Checked),
		vm.ListValue(ids),
		vm.ListValue(names),
		vm.ListValue(sizes),
		vm.ListValue(mimes),
		vm.IntValue(int64(d.loaded)),
		vm.IntValue(int64(d.total)),
		vm.IntValue(int64(status)),
		vm.StringValue(body),
		headers,
		vm.StringValue(d.failure),
		vm.IntValue(int64(d.at)),
		vm.BoolValue(d.event.Shift),
		vm.BoolValue(d.event.Command),
	})
	if err != nil {
		return fmt.Errorf("pine: update: %w", err)
	}
	// A Runner calls back into the program, replacing the value that holds
	// the work after it.
	held := a.sess.Pin(returned)
	defer held.Release()
	for _, work := range returned.ListItems() {
		if err := a.start(ctx, work); err != nil {
			return err
		}
	}
	return nil
}

// start does one Work value.
func (a *app[E]) start(ctx context.Context, work vm.Value) error {
	f := fields(work)
	_, kind, ok := f["kind"].EnumCase()
	if !ok {
		return errors.New("pine: update returned a value that is not Work")
	}
	reply := delivery{msg: f["then"], with: f["with"].AsString()}
	switch kind {
	case "send":
		return a.send(ctx, work, f, reply)
	case "start":
		return a.run(ctx, work, reply)
	case "after":
		delay := time.Duration(f["delay"].AsInt()) * time.Millisecond
		a.await(ctx, work, func() (delivery, error) {
			return reply, a.dev.Clock.Wait(ctx, delay)
		})
	case "announce":
		a.dom.Announce(f["event"].AsString(), f["detail"].AsString())
	case "focus":
		a.focus = nil
		for _, id := range f["ids"].ListItems() {
			a.focus = append(a.focus, id.AsString())
		}
	case "copy":
		text := f["detail"].AsString()
		a.await(ctx, work, func() (delivery, error) {
			if err := a.copy(ctx, text); err != nil {
				reply.failure = err.Error()
			}
			return reply, nil
		})
	case "preview":
		file := fields(f["file"])
		if !file["id"].IsInt() {
			return errors.New("pine: a preview carries no File")
		}
		a.preview(ctx, int(file["id"].AsInt()), reply)
	default:
		return fmt.Errorf("pine: unknown kind of Work %q", kind)
	}
	return nil
}

// await does work away from the page's goroutine and delivers its answer back
// on it. An error is reported and answers nothing.
func (a *app[E]) await(ctx context.Context, work vm.Value, do func() (delivery, error)) {
	// The answer comes long after the call that returned work is replaced.
	held := a.sess.Pin(work)
	a.begin(func() {
		d, err := do()
		a.dom.Post(func() {
			defer held.Release()
			if err != nil {
				a.dom.Report(err)
				return
			}
			a.deliver(ctx, d)
		})
	})
}

// beginner is a DOM that starts work its own way, as a Recorder does.
type beginner interface {
	begin(work func())
}

// begin starts work on a goroutine of its own. A page has one thread, so work
// reaches its first wait before begin returns. Two requests then leave in the
// order the program gave them.
func (a *app[E]) begin(work func()) {
	if b, ok := a.dom.(beginner); ok {
		b.begin(work)
		return
	}
	started := make(chan struct{})
	go func() {
		close(started)
		work()
	}()
	<-started
}

func (a *app[E]) copy(ctx context.Context, text string) error {
	if a.dev.Clipboard == nil {
		return a.dev.Missing("the clipboard")
	}
	return a.dev.Clipboard.Copy(ctx, text)
}

// transfer sends req, delivering progress, unless its message is null, for each
// step of a file on its way.
func (a *app[E]) transfer(ctx context.Context, req device.Request, progress delivery) (device.Response, error) {
	if a.dev.Net == nil {
		return device.Response{}, a.dev.Missing("the network")
	}
	if progress.msg.IsNull() {
		return a.dev.Net.Send(ctx, req, nil)
	}
	return a.dev.Net.Send(ctx, req, func(loaded, total int) {
		step := progress
		step.loaded, step.total = loaded, total
		a.dom.Post(func() { a.deliver(ctx, step) })
	})
}

// run runs the Runner work carries. Its answer may come during the call or
// long after it. Only the first counts.
func (a *app[E]) run(ctx context.Context, work vm.Value, reply delivery) error {
	held := a.sess.Pin(work)
	settled := false
	settle := func(value, failure string) {
		if settled {
			return
		}
		settled = true
		reply.event.Value, reply.failure = value, failure
		a.deliver(ctx, reply)
		held.Release()
	}
	answered := vm.DirectValue("pine.answered", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) != 3 {
			return vm.Null, errors.New("pine: a Runner answers with (value, failed, why)")
		}
		if args[1].AsBool() {
			settle("", cmp.Or(args[2].AsString(), "the work failed and gave no reason"))
			return vm.Null, nil
		}
		settle(args[0].AsString(), "")
		return vm.Null, nil
	})
	_, err := a.sess.CallValue(a.limited(ctx), a.runner, []vm.Value{work, answered})
	if err == nil {
		return nil
	}
	if settled {
		return fmt.Errorf("pine: run: %w", err)
	}
	settle("", err.Error())
	return nil
}

// send sends the request f describes. Any response is an answer, a 404 or 500
// included; only a missing one is a failure.
func (a *app[E]) send(ctx context.Context, work vm.Value, f map[string]vm.Value, reply delivery) error {
	req, err := request(f)
	if err != nil {
		return err
	}
	a.await(ctx, work, func() (delivery, error) {
		resp, err := a.transfer(ctx, req, delivery{msg: f["progress"], with: reply.with})
		if err != nil {
			reply.failure = err.Error()
			return reply, nil
		}
		reply.response = &resp
		return reply, nil
	})
	return nil
}

// request reads the request in a Work's fields, encoding its query into the
// URL.
func request(f map[string]vm.Value) (device.Request, error) {
	req := device.Request{Method: f["method"].AsString(), URL: f["url"].AsString()}
	if !slices.Contains(methods, req.Method) {
		return device.Request{}, fmt.Errorf("pine: a request to %s has the method %q, want one of %s", req.URL, req.Method, strings.Join(methods, ", "))
	}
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
	file, field := fields(f["file"]), f["field"].AsString()
	switch {
	case file["id"].IsInt() && field != "":
		req.Body = device.Body{Kind: device.BodyForm, FileID: int(file["id"].AsInt()), Field: field}
	case file["id"].IsInt():
		req.Body = device.Body{Kind: device.BodyFile, FileID: int(file["id"].AsInt())}
	case field != "":
		return device.Request{}, fmt.Errorf("pine: a request to %s names the form field %s and carries no File", req.URL, field)
	case f["json"].IsString():
		req.Body = device.Body{Kind: device.BodyJSON, Text: f["json"].AsString()}
	}
	return req, nil
}

// preview answers with the file's address, or with why there is none. A
// missing preview is the program's to answer, not a fault.
func (a *app[E]) preview(ctx context.Context, id int, reply delivery) {
	address, err := a.dom.PreviewURL(id)
	if err != nil {
		reply.failure = err.Error()
	}
	reply.event.Value = address
	a.deliver(ctx, reply)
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
	a.touched = ""
	a.timed("patch", start)
	a.tree = next
	a.handlers = handlers
	if a.view != nil {
		a.view.Release()
	}
	a.view = a.sess.Pin(v)
	a.keys, a.hosted = a.snap.keys, a.snap.hosted
	for _, h := range a.hosted {
		if a.listening[h.name] {
			continue
		}
		a.listening[h.name] = true
		a.dom.ListenPage(h.name, func(detail string) { a.hear(h.name, detail) })
	}
	return nil
}

// bindings reads list, what a view gave as its field called name.
func bindings(name string, list vm.Value) ([]binding, error) {
	items := list.ListItems()
	found := make([]binding, 0, len(items))
	for _, item := range items {
		f := fields(item)
		if !f["name"].IsString() {
			return nil, fmt.Errorf("pine: %s holds a value that names no event", name)
		}
		b := binding{name: f["name"].AsString(), msg: message{value: f["msg"]}, typing: f["typing"].IsBool() && f["typing"].AsBool()}
		if f["with"].IsString() {
			b.msg.with = f["with"].AsString()
		}
		b.command = f["command"].IsBool() && f["command"].AsBool()
		if f["area"].IsString() {
			b.area = f["area"].AsString()
		}
		found = append(found, b)
	}
	return found, nil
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
