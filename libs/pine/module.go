package pine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/pine/device"
	"github.com/egladman/magus/libs/pine/draw"
	"github.com/egladman/magus/libs/result"
)

// LabelWASM marks a module that runs in a browser.
const LabelWASM = "wasm"

// events are the DOM events a handler can name, matching the On enum.
var events = []string{"click", "input", "change", "keydown", "focusin", "focusout"}

// hiddenEvent is the hosted event a page gets when it goes out of sight.
const hiddenEvent = "pine:hidden"

// closingEvent is the hosted event a program gets before it ends.
const closingEvent = "pine:closing"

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
	shown   func(err error)
}

// WithEventLimit stops an update that runs longer than limit, and likewise the
// redraw after it. The page keeps its last view. Mounting has no limit of its
// own. The module refuses to bind with a limit that is not positive.
func WithEventLimit(limit time.Duration) Option {
	return func(s *settings) { s.limit = limit }
}

// WithShown calls fn once for each program, when its first view is on the page,
// or with why it cannot be. Until then the page holds nothing of the program's,
// so the host shows that it is opening.
func WithShown(fn func(err error)) Option {
	return func(s *settings) { s.shown = fn }
}

// WithMounted calls fn with each program once it has started, so the host can
// send it events.
func WithMounted(fn func(rootID string, a App)) Option {
	return func(s *settings) { s.mounted = fn }
}

// App is a mounted program as its host reaches it. The zero App answers nothing.
type App struct {
	hear func(name, value string) bool
	end  func()
}

// Deliver answers the Hosted event called name, value arriving as event.value.
// It reports false when the program does not list name now. It returns once the
// page is redrawn, or at once when called during another event, which it then
// follows. Call it from the goroutine that drives the DOM.
func (a App) Deliver(name, value string) bool {
	return a.hear != nil && a.hear(name, value)
}

// Close ends the program: it stops what lasts, takes the screen away and drops
// what is still on its way. Call it where Deliver is called. Another Close
// does nothing.
func (a App) Close() {
	if a.end != nil {
		a.end()
	}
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
	to := showing{lacks: "a DOM"}
	if dom != nil {
		to = onPage(dom)
	}
	return module(to, dev, opts)
}

// showing is where a program is going to be shown.
type showing struct {
	// lacks names what Module was not given, or is "".
	lacks string
	// given is what the host tells the program under key.
	given func(key string) (string, bool)
	// open makes the painter. hear takes what it hears from then on.
	open func(hear func(delivery), is standing) (painter, error)
}

// standing is what a program says once, when it starts.
type standing struct {
	// commands is what the menus hold.
	commands []draw.Command
	// dark says the program is for a dark room.
	dark bool
}

// painter puts a program's view in front of a person and hears what they use.
// It is a page or a window. Only Post may be called from any goroutine.
type painter interface {
	Page
	// paint shows v, with over on top, and returns the outside events v
	// answers. The keyboard focus moves as it does for Focus of a DOM.
	paint(v vm.Value, over sign, focus, others []string) ([]binding, error)
	// listen starts hearing a person, once the first view is up. front hears
	// each time they come back or leave.
	// acted hears each time they do anything at all.
	listen(front func(front bool), acted func())
	// on is the id of what has the keyboard focus, or "".
	on() string
	// opening shows that there is no view yet, and failed that there will be
	// none.
	opening() error
	failed()
	// under is what the host made, which may do more than it has to.
	under() any
	Post(fn func())
	Sign(words string)
	ListenMicrophone(fn func(on, asking bool))
	PreviewURL(fileID int) (string, error)
	Report(err error)
	Close()
}

func module(to showing, dev device.Device, opts []Option) buzz.Module {
	set := settings{limit: DefaultEventLimit}
	for _, opt := range opts {
		opt(&set)
	}
	return buzz.Module{
		Name:   ModulePath,
		Labels: []string{LabelWASM},
		Bind: func(s *buzz.Session, _ buzz.ModuleEnv) error {
			if to.lacks != "" {
				return fmt.Errorf("pine: Module needs %s", to.lacks)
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
					return given(to, args)
				}),
				"PineRun": vm.DirectValue("pine.PineRun", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
					return vm.Null, mount(ctx, s, to, dev, set, args)
				}),
			})
			return nil
		},
	}
}

// app is one mounted program.
type app struct {
	sess    *buzz.Session
	painter painter
	dev     device.Device
	limit   time.Duration
	render  vm.Value
	step    vm.Value
	runner  vm.Value
	stopper vm.Value
	// signed is what is said over everything about the microphone.
	signed sign
	// own is what pine's listening says, and script what a script on the page
	// that uses the microphone makes pine say.
	own, script string
	hosted      []binding
	// painted is true once a view is up, and closed once the program ended.
	painted, closed bool
	// cancel ends the work still on its way.
	cancel context.CancelFunc
	// hear answers a hosted event for the life of the page.
	hear func(name, value string) bool
	// listening names the custom events the page is already subscribed to.
	listening map[string]bool
	// view pins what the handlers, keys and hosted events came from, which only
	// this struct holds between events.
	view *vm.Pin
	// during is the lasting work the view lists, and lasts what runs of it.
	during   []vm.Value
	lasts    map[string]*lasting
	queue    []delivery
	draining bool
	// focus is where the focus goes once the next view is on the page. others
	// is for when none of those can take it and nothing has it.
	focus, others []string
	// touched is when the person last did anything, and -1 before that. from is
	// what led to the step being answered, or to the last one.
	touched int
	from    origin
	// shown hears that the first view is on the page, and is nil after that.
	shown func(err error)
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
	with vm.Value
	// work names the work that answers, for a failure nobody asked about.
	work string
	// made says msg is a function that makes the message, for the element id.
	made bool
	id   string
	// rows is every row selected now, where a person chose some.
	rows []string
	// hold keeps msg and with while the delivery waits: an earlier answer's
	// calls would otherwise leave nothing naming them.
	hold  *vm.Pin
	event Event
	// loaded and total say how far a file has got.
	loaded, total int
	response      *device.Response
	// failure is for a person, and raw what the platform said about it.
	failure string
	raw     error
	// never says that trying again cannot help.
	never bool
	// at and time are when the page got the event, before any wait in the
	// queue.
	at   int
	time time.Time
	// phrase is what the microphone heard.
	phrase device.Phrase
	// recalled says this is what the device kept, or why it cannot be read.
	recalled bool
	// redraw says there is no message, only something new to show.
	redraw bool
	// used says a person did this themself, and from is what led to it.
	used bool
	from origin
}

// origin is when a person asked for something. The zero value is for what
// nobody asked for, such as a tick of a clock.
type origin struct {
	person bool
	at     int
}

// fail keeps err for the message to carry, in words a person can read.
func (d *delivery) fail(err error) {
	var told *device.Failure
	if !errors.As(err, &told) {
		told = &device.Failure{Says: "something on this device did not work", Raw: err}
	}
	d.failure, d.raw, d.never = told.Says, told.Raw, told.Never
}

// failed is why the work has no good answer, or "".
func (d delivery) failed() string {
	if r := d.response; r != nil && (r.Status < 200 || r.Status > 299) {
		return fmt.Sprintf("the server answered %d", r.Status)
	}
	return d.failure
}

// named is the work f holds as its failure names it. A query may hold what a
// person typed, so it is left out.
func named(f map[string]vm.Value) string {
	if method := f["method"]; method.IsString() && method.AsString() != "" {
		return method.AsString() + " " + f["url"].AsString()
	}
	_, kind, _ := f["kind"].EnumCase()
	return kind
}

// given backs PineGiven(key).
func given(to showing, args []vm.Value) (vm.Value, error) {
	if len(args) != 1 || !args[0].IsString() {
		return vm.Null, errors.New("pine: PineGiven takes (key)")
	}
	value, ok := to.given(args[0].AsString())
	if !ok {
		return vm.Null, nil
	}
	return vm.StringValue(value), nil
}

// commands is what the menus hold. An ID is the place in all, as pine.buzz has it.
func commands(all vm.Value) []draw.Command {
	var out []draw.Command
	for i, c := range all.ListItems() {
		f := fields(c)
		out = append(out, draw.Command{ID: fmt.Sprintf("command-%d", i), Label: f["label"].AsString(), Key: f["key"].AsString(), Shift: f["shift"].AsBool()})
	}
	return out
}

// mount backs PineRun(model, start, render, step, run, stop, commands, dark). It fails when the page
// cannot hold the program, when model cannot change, and with whatever the
// first view raises.
func mount(ctx context.Context, s *buzz.Session, to showing, dev device.Device, set settings, args []vm.Value) error {
	if len(args) != 8 || !args[7].IsBool() {
		return errors.New("pine: PineRun takes (model, start, render, step, run, stop, commands, dark)")
	}
	if model := args[0]; !model.IsMutableObject() {
		name := cmp.Or(model.ObjectTypeName(), "Model")
		return fmt.Errorf("pine: run was given a model that cannot change, so write mut %s{ … } there", name)
	}
	// Events arrive long after the call that mounted returns.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	a := &app{
		sess:      s,
		dev:       dev,
		limit:     set.limit,
		render:    args[2],
		step:      args[3],
		runner:    args[4],
		stopper:   args[5],
		shown:     set.shown,
		lasts:     map[string]*lasting{},
		listening: map[string]bool{},
		cancel:    cancel,
		touched:   -1,
	}
	acted := func() { a.touched = dev.Clock.Now() }
	shown, err := to.open(func(d delivery) {
		if d.used {
			acted()
			d.from = origin{person: true, at: a.touched}
		}
		a.deliver(ctx, d)
	}, standing{commands: commands(args[6]), dark: args[7].AsBool()})
	if err != nil {
		cancel()
		return fmt.Errorf("pine: %w", err)
	}
	a.painter = shown
	a.hear = func(name, value string) bool {
		for _, h := range a.hosted {
			if h.name == name {
				a.deliver(ctx, delivery{msg: h.msg.value, with: vm.Null, event: Event{Value: value}})
				return true
			}
		}
		return false
	}
	// The page keeps these for its life, so the pins are never released.
	for _, fn := range []vm.Value{a.render, a.step, a.runner, a.stopper} {
		s.Pin(fn)
	}
	if err := a.draw(ctx); err != nil {
		cancel()
		return err
	}
	a.painter.listen(func(front bool) {
		if front {
			a.returned(ctx)
			return
		}
		a.hear(hiddenEvent, "")
	}, acted)
	first, err := s.CallValue(ctx, args[1], nil)
	if err != nil {
		cancel()
		return fmt.Errorf("pine: start: %w", err)
	}
	// The first work may deliver before the rest starts, replacing the value
	// that holds it.
	held := s.Pin(first)
	defer held.Release()
	// Whoever opened the app asked for what it does first.
	a.from = origin{person: true, at: dev.Clock.Now()}
	for _, work := range first.ListItems() {
		if err := a.start(ctx, work); err != nil {
			a.painter.failed()
			cancel()
			return err
		}
	}
	if a.focus != nil {
		a.queue = append(a.queue, delivery{redraw: true})
	}
	a.draining = true
	a.follow(ctx)
	a.draining = false
	a.drain(ctx)
	a.opened(nil)
	if set.mounted != nil {
		set.mounted(rootID, App{hear: a.hear, end: func() { a.close(ctx) }})
	}
	return nil
}

// close ends the lasting work and takes the screen away. What is still on its
// way is dropped when it arrives. Everything a person typed is handed over first.
func (a *app) close(ctx context.Context) {
	if a.closed {
		return
	}
	a.hear(closingEvent, "")
	a.closed = true
	for _, key := range slices.Sorted(maps.Keys(a.lasts)) {
		a.lasts[key].end()
	}
	for _, d := range a.queue {
		if d.hold != nil {
			d.hold.Release()
		}
	}
	a.queue, a.during, a.hosted = nil, nil, nil
	clear(a.lasts)
	a.cancel()
	a.painter.Close()
	if a.view != nil {
		a.view.Release()
		a.view = nil
	}
}

// opened tells the host that the first view is on the page, or why it cannot be.
func (a *app) opened(err error) {
	if a.shown == nil || (!a.painted && err == nil) {
		return
	}
	tell := a.shown
	a.shown = nil
	tell(err)
}

// deliver runs update for d and redraws. A delivery made while another is
// being answered waits its turn, so update never re-enters. An update that
// raised may have changed half the model, so its result is not drawn.
func (a *app) deliver(ctx context.Context, d delivery) {
	if a.closed {
		return
	}
	if d.raw != nil {
		a.painter.Report(fmt.Errorf("pine: %s: %s: %w", d.work, d.failure, d.raw))
	}
	if d.msg.IsNull() {
		if why := d.failed(); why != "" {
			a.painter.Report(fmt.Errorf("pine: %s failed and has no then: %s", d.work, why))
		}
		return
	}
	d.at, d.time = a.dev.Clock.Now(), a.dev.Clock.Time()
	d.hold = a.sess.Pin(vm.ListValue([]vm.Value{d.msg, d.with}))
	a.queue = append(a.queue, d)
	if !a.draining {
		a.drain(ctx)
	}
}

// drain answers what is queued, redraws and follows the new view, until
// nothing is left.
func (a *app) drain(ctx context.Context) {
	a.draining = true
	defer func() { a.draining = false }()
	for len(a.queue) > 0 {
		stale := false
		for len(a.queue) > 0 {
			next := a.queue[0]
			a.queue = a.queue[1:]
			if next.redraw {
				continue
			}
			err := a.answer(ctx, next)
			next.hold.Release()
			if err != nil {
				a.painter.Report(err)
			}
			stale = err != nil
		}
		if a.closed || (stale && a.painted) {
			return
		}
		if err := a.draw(a.limited(ctx)); err != nil {
			a.painter.Report(err)
			if !a.painted {
				a.painter.failed()
				a.opened(err)
			}
			return
		}
		a.follow(ctx)
		a.opened(nil)
	}
}

// lasting is work that goes on for as long as the view lists it.
type lasting struct {
	end func()
	// front is the message for coming back to the app, where it asks for one.
	front *delivery
	// failed is set once the work has ended by failing.
	failed bool
}

// follow ends the lasting work the view has dropped and starts what is
// new. Call it only while draining, since work may answer at once.
func (a *app) follow(ctx context.Context) {
	listed := map[string]vm.Value{}
	for _, one := range a.during {
		f := fields(one)
		listed[f["key"].AsString()] = f["work"]
	}
	for _, key := range slices.Sorted(maps.Keys(a.lasts)) {
		if _, ok := listed[key]; !ok {
			a.lasts[key].end()
			delete(a.lasts, key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(listed)) {
		if a.lasts[key] != nil {
			continue
		}
		begun, err := a.last(ctx, listed[key])
		if err != nil {
			a.painter.Report(err)
			continue
		}
		a.lasts[key] = begun
	}
}

// last starts one piece of lasting work. life ends when the work does, while
// ctx outlives it, because an answer may start work of its own.
func (a *app) last(ctx context.Context, work vm.Value) (*lasting, error) {
	f := fields(work)
	_, kind, _ := f["kind"].EnumCase()
	reply := delivery{msg: f["then"], with: f["with"], work: named(f)}
	life, cancel := context.WithCancel(ctx)
	held := a.sess.Pin(work)
	begun := &lasting{end: func() { cancel(); held.Release() }}
	switch kind {
	case "every":
		a.every(ctx, life, time.Duration(f["delay"].AsInt())*time.Millisecond, reply)
	case "awake":
		a.begin(func() {
			err := a.awake(life)
			a.painter.Post(func() {
				if err == nil || life.Err() != nil {
					return
				}
				reply.fail(err)
				a.deliver(ctx, reply)
			})
		})
	case "listen":
		begun.end = func() {
			cancel()
			held.Release()
			a.sign(ctx, "")
		}
		a.listen(ctx, life, reply)
	case "speak":
		reply.from = a.from
		words := f["detail"].AsString()
		a.begin(func() {
			err := a.speak(life, words)
			a.painter.Post(func() {
				if life.Err() != nil {
					return
				}
				if err != nil {
					reply.fail(err)
				}
				a.deliver(ctx, reply)
			})
		})
	case "front":
		begun.front = &reply
	case "start":
		reply.from = a.from
		begun.end = func() {
			cancel()
			if _, err := a.sess.CallValue(a.limited(ctx), a.stopper, []vm.Value{work}); err != nil {
				a.painter.Report(fmt.Errorf("pine: stop: %w", err))
			}
			held.Release()
		}
		a.ask(ctx, work, func(value, failure string) {
			if life.Err() != nil {
				return
			}
			begun.failed = failure != ""
			step := reply
			step.event.Value, step.failure = value, failure
			a.deliver(ctx, step)
		})
	default:
		begun.end()
		return nil, fmt.Errorf("pine: a screen lists the work %q in during", kind)
	}
	return begun, nil
}

// signs is what the page says while the microphone is in use.
var signs = map[device.Hearing]string{device.Preparing: "Getting Ready to Listen", device.Listening: "Listening"}

// What the sign says while a script on the page has the microphone, and while
// it asks for it.
const (
	microphoneOn    = "Microphone On"
	microphoneAsked = "Microphone Not On Yet"
)

// sign is what is said over everything about the microphone. script is true
// when a script of the app uses it, which the app then gives the reason for.
type sign struct {
	words  string
	script bool
}

// on puts s over screen.
func (s sign) on(screen *draw.Screen) {
	screen.Microphone = s.words
	if !s.script {
		screen.Hears = ""
	}
}

// sign says what pine's own listening does, or nothing for "".
func (a *app) sign(ctx context.Context, words string) {
	a.own = words
	a.resign(ctx)
}

// scripted says what a script on the page does with the microphone.
func (a *app) scripted(ctx context.Context, on, asking bool) {
	a.script = ""
	if on {
		a.script = microphoneOn
	} else if asking {
		a.script = microphoneAsked
	}
	a.resign(ctx)
}

// resign shows the sign over everything and in the title. A microphone that is
// on is said before one that is about to be.
func (a *app) resign(ctx context.Context) {
	now := sign{words: a.own, script: a.script != ""}
	if a.script == microphoneOn && a.own != signs[device.Listening] || a.own == "" {
		now.words = a.script
	}
	if a.closed || a.signed == now {
		return
	}
	a.signed = now
	a.painter.Sign(now.words)
	a.queue = append(a.queue, delivery{redraw: true})
	if !a.draining {
		a.drain(ctx)
	}
}

// listen delivers reply with each phrase heard, until life ends.
func (a *app) listen(ctx, life context.Context, reply delivery) {
	// What was heard before life ended may arrive after it.
	post := func(fn func()) {
		a.painter.Post(func() {
			if life.Err() == nil {
				fn()
			}
		})
	}
	a.begin(func() {
		err := a.dev.Missing("listening")
		if a.dev.Microphone != nil {
			err = a.dev.Microphone.Hear(life, func(h device.Hearing) {
				post(func() { a.sign(ctx, signs[h]) })
			}, func(phrase device.Phrase) {
				post(func() {
					a.touched = a.dev.Clock.Now()
					said := reply
					said.from = origin{person: true, at: a.touched}
					said.event.Value, said.phrase = phrase.Words, phrase
					a.deliver(ctx, said)
				})
			})
		}
		post(func() {
			a.sign(ctx, "")
			if err != nil {
				reply.fail(err)
				a.deliver(ctx, reply)
			}
		})
	})
}

func (a *app) speak(life context.Context, words string) error {
	if a.dev.Sound == nil {
		return a.dev.Missing("speaking")
	}
	return a.dev.Sound.Speak(life, words)
}

// every delivers reply each time d has passed, until life ends. The next wait
// begins once the last answer is on the page, so answers never pile up.
func (a *app) every(ctx, life context.Context, d time.Duration, reply delivery) {
	a.begin(func() {
		err := a.dev.Clock.Wait(life, d)
		a.painter.Post(func() {
			if life.Err() != nil {
				return
			}
			if err != nil {
				a.painter.Report(err)
				return
			}
			a.deliver(ctx, reply)
			if life.Err() == nil {
				a.every(ctx, life, d, reply)
			}
		})
	})
}

func (a *app) awake(life context.Context) error {
	if a.dev.Wake == nil {
		return a.dev.Missing("keeping the screen on")
	}
	return a.dev.Wake.Hold(life)
}

// returned answers a person who came back to the app. Work that failed, as a
// camera does once its page is hidden, starts again if it is still listed.
func (a *app) returned(ctx context.Context) {
	if !a.draining {
		for _, key := range slices.Sorted(maps.Keys(a.lasts)) {
			if a.lasts[key].failed {
				a.lasts[key].end()
				delete(a.lasts, key)
			}
		}
		a.draining = true
		a.follow(ctx)
		a.draining = false
		a.drain(ctx)
	}
	for _, key := range slices.Sorted(maps.Keys(a.lasts)) {
		if one := a.lasts[key]; one != nil && one.front != nil {
			a.deliver(ctx, *one.front)
		}
	}
}

// limited is ctx ending when one event's time is up. ctx itself must never end.
func (a *app) limited(ctx context.Context) context.Context {
	return deadline{value: ctx.Value, at: time.Now().Add(a.limit)}
}

// answer calls the program's update through step and starts its work. Only the
// call is limited: work may answer long after it.
func (a *app) answer(ctx context.Context, d delivery) error {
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
	confidence := vm.Null
	if sure, known := d.phrase.Sure(); known {
		confidence = vm.FloatValue(sure)
	}
	a.from = d.from
	by := -1
	if d.from.person {
		by = d.from.at
	}
	_, east := d.time.Zone()
	returned, err := a.sess.CallValue(a.limited(ctx), a.step, []vm.Value{
		msg,
		d.with,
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
		vm.IntValue(d.time.UnixMilli()),
		vm.IntValue(int64(east / 60)),
		vm.BoolValue(d.event.Shift),
		vm.BoolValue(d.event.Command),
		vm.BoolValue(d.recalled),
		confidence,
		vm.BoolValue(d.never),
		vm.IntValue(int64(by)),
		vm.IntValue(int64(a.touched)),
		vm.StringValue(a.painter.on()),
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
func (a *app) start(ctx context.Context, work vm.Value) error {
	f := fields(work)
	_, kind, ok := f["kind"].EnumCase()
	if !ok {
		return errors.New("pine: update returned a value that is not Work")
	}
	reply := delivery{msg: f["then"], with: f["with"], work: named(f), from: a.from}
	switch kind {
	case "send":
		return a.send(ctx, work, f, reply)
	case "start":
		a.run(ctx, work, reply)
	case "after":
		delay := time.Duration(f["delay"].AsInt()) * time.Millisecond
		a.await(ctx, work, func() (delivery, error) {
			return reply, a.dev.Clock.Wait(ctx, delay)
		})
	case "announce":
		a.painter.Announce(f["event"].AsString(), f["detail"].AsString())
	case "focus":
		a.focus = nil
		for _, id := range f["ids"].ListItems() {
			a.focus = append(a.focus, id.AsString())
		}
		a.others = nil
		for _, id := range f["others"].ListItems() {
			a.others = append(a.others, id.AsString())
		}
	case "copy":
		text := f["detail"].AsString()
		a.await(ctx, work, func() (delivery, error) {
			if err := a.copy(ctx, text); err != nil {
				reply.fail(err)
			}
			return reply, nil
		})
	case "open":
		atMost := int(f["atMost"].AsInt())
		a.await(ctx, work, func() (delivery, error) {
			picked := a.open(ctx, atMost, reply)
			picked.from = origin{person: true, at: a.dev.Clock.Now()}
			return picked, nil
		})
	case "recall":
		name := f["name"].AsString()
		reply.recalled = true
		a.await(ctx, work, func() (delivery, error) {
			text, err := a.recall(ctx, name)
			if err != nil {
				reply.fail(err)
			}
			reply.event.Value = text
			return reply, nil
		})
	case "gather":
		prefix := f["name"].AsString()
		a.await(ctx, work, func() (delivery, error) {
			texts, err := a.gather(ctx, prefix)
			if err != nil {
				reply.fail(err)
			}
			reply.event.Value = strings.Join(texts, "\n")
			return reply, nil
		})
	case "keep":
		texts := map[string]string{}
		for i, name := range f["texts"].MapKeys() {
			texts[name] = f["texts"].MapValues()[i].AsString()
		}
		a.await(ctx, work, func() (delivery, error) {
			if err := a.keep(ctx, texts); err != nil {
				reply.fail(err)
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
func (a *app) await(ctx context.Context, work vm.Value, do func() (delivery, error)) {
	// The answer comes long after the call that returned work is replaced.
	held := a.sess.Pin(work)
	a.begin(func() {
		d, err := do()
		a.painter.Post(func() {
			defer held.Release()
			if err != nil {
				a.painter.Report(err)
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
func (a *app) begin(work func()) {
	if b, ok := a.painter.under().(beginner); ok {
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

// open answers with the file a person picked, or with no message when they
// picked none.
func (a *app) open(ctx context.Context, atMost int, reply delivery) delivery {
	if a.dev.Files == nil {
		reply.fail(a.dev.Missing("opening a file"))
		return reply
	}
	got, err := a.dev.Files.Open(ctx, atMost)
	if errors.Is(err, device.ErrClosed) {
		reply.msg = vm.Null
		return reply
	}
	if err != nil {
		reply.fail(err)
	}
	if got.File.Name != "" {
		reply.event.Files = []device.File{got.File}
	}
	reply.event.Value = got.Text
	return reply
}

func (a *app) recall(ctx context.Context, name string) (string, error) {
	if a.dev.Kept == nil {
		return "", a.dev.Missing("kept text")
	}
	return a.dev.Kept.Read(ctx, name)
}

func (a *app) gather(ctx context.Context, prefix string) ([]string, error) {
	if a.dev.Kept == nil {
		return nil, a.dev.Missing("kept text")
	}
	return a.dev.Kept.ReadAll(ctx, prefix)
}

func (a *app) keep(ctx context.Context, texts map[string]string) error {
	if a.dev.Kept == nil {
		return a.dev.Missing("kept text")
	}
	// Text on its way to the device is written even when the program ends.
	return a.dev.Kept.Write(context.WithoutCancel(ctx), texts)
}

func (a *app) copy(ctx context.Context, text string) error {
	if a.dev.Clipboard == nil {
		return a.dev.Missing("the clipboard")
	}
	return a.dev.Clipboard.Copy(ctx, text)
}

// transfer sends req, delivering progress, unless its message is null, for each
// step of a file on its way.
func (a *app) transfer(ctx context.Context, req device.Request, progress delivery) (device.Response, error) {
	if a.dev.Net == nil {
		return device.Response{}, a.dev.Missing("the network")
	}
	if progress.msg.IsNull() {
		return a.dev.Net.Send(ctx, req, nil)
	}
	return a.dev.Net.Send(ctx, req, func(loaded, total int) {
		step := progress
		step.loaded, step.total = loaded, total
		a.painter.Post(func() { a.deliver(ctx, step) })
	})
}

// run runs the Runner work carries. Its answer may come during the call or
// long after it. Only the first counts.
func (a *app) run(ctx context.Context, work vm.Value, reply delivery) {
	held := a.sess.Pin(work)
	settled := false
	a.ask(ctx, work, func(value, failure string) {
		if settled {
			return
		}
		settled = true
		reply.event.Value, reply.failure = value, failure
		a.deliver(ctx, reply)
		held.Release()
	})
}

// ask calls the Runner work carries. answer hears each answer it gives. One
// that raised gives that as an answer, or has it reported after its first.
func (a *app) ask(ctx context.Context, work vm.Value, answer func(value, failure string)) {
	gave := false
	answered := vm.DirectValue("pine.answered", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) != 3 {
			return vm.Null, errors.New("pine: a Runner answers with (value, failed, why)")
		}
		gave = true
		if args[1].AsBool() {
			answer("", cmp.Or(args[2].AsString(), "the work failed and gave no reason"))
			return vm.Null, nil
		}
		answer(args[0].AsString(), "")
		return vm.Null, nil
	})
	_, err := a.sess.CallValue(a.limited(ctx), a.runner, []vm.Value{work, answered})
	if err != nil && gave {
		a.painter.Report(fmt.Errorf("pine: run: %w", err))
	} else if err != nil {
		answer("", err.Error())
	}
}

// send sends the request f describes. Any response is an answer, a 404 or 500
// included; only a missing one is a failure.
func (a *app) send(ctx context.Context, work vm.Value, f map[string]vm.Value, reply delivery) error {
	req, err := request(f)
	if err != nil {
		return err
	}
	a.await(ctx, work, func() (delivery, error) {
		resp, err := a.transfer(ctx, req, delivery{msg: f["progress"], with: reply.with, from: reply.from})
		if err != nil {
			reply.fail(err)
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
func (a *app) preview(ctx context.Context, id int, reply delivery) {
	address, err := a.painter.PreviewURL(id)
	if err != nil {
		reply.fail(err)
	}
	reply.event.Value = address
	a.deliver(ctx, reply)
}

// phaseTimer is a DOM that records how long each phase of a delivery took.
type phaseTimer interface {
	Phase(name string, took time.Duration)
}

// timed reports the time since start as phase name and returns the new start.
func (a *app) timed(name string, start time.Time) time.Time {
	return timed(a.painter.under(), name, start)
}

func timed(host any, name string, start time.Time) time.Time {
	now := time.Now()
	if t, ok := host.(phaseTimer); ok {
		t.Phase(name, now.Sub(start))
	}
	return now
}

// draw calls the program's view and has it painted.
func (a *app) draw(ctx context.Context) error {
	start := time.Now()
	v, err := a.sess.CallValue(ctx, a.render, nil)
	if err != nil {
		return fmt.Errorf("pine: view: %w", err)
	}
	// The program is still opening.
	if v.IsNull() {
		return a.painter.opening()
	}
	a.timed("view", start)
	hosted, err := a.painter.paint(v, a.signed, a.focus, a.others)
	if err != nil {
		return err
	}
	a.focus = nil
	if !a.painted {
		a.painter.ListenMicrophone(func(on, asking bool) { a.scripted(ctx, on, asking) })
	}
	a.painted, a.hosted = true, hosted
	if a.view != nil {
		a.view.Release()
	}
	a.view = a.sess.Pin(v)
	a.during = nil
	// A Node a view answers has none.
	if during, ok := fields(v)["during"]; ok {
		a.during = during.ListItems()
	}
	for _, h := range a.hosted {
		if a.listening[h.name] {
			continue
		}
		a.listening[h.name] = true
		a.painter.ListenPage(h.name, func(detail string) { a.hear(h.name, detail) })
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
		b := binding{name: f["name"].AsString(), msg: message{value: f["msg"], with: vm.Null}, typing: f["typing"].IsBool() && f["typing"].AsBool()}
		// A Hosted event has no with.
		if with, ok := f["with"]; ok {
			b.msg.with = with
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
