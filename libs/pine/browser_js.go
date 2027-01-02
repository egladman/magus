//go:build js && wasm

package pine

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall/js"
	"time"

	"github.com/egladman/magus/libs/pine/device"
)

// Browser is the DOM of the page this wasm module runs in, and what the
// browser can do besides draw it. Pass both to Module. Its listeners stay
// registered for the life of the page.
func Browser() (DOM[browserElement], device.Device) {
	doc := js.Global().Get("document")
	b := &browser{doc: doc, voice: make(chan struct{}, 1), measure: doc.Get("documentElement").Call("hasAttribute", "data-pine-measure").Bool()}
	if b.measure {
		js.Global().Set("pineMemStats", js.FuncOf(memStats))
	}
	return b, device.Device{Platform: "a web page", Net: b, Clock: b, Clipboard: b, Files: b, Kept: b, Wake: b, Microphone: b, Sound: b}
}

// memStats answers the page's pineMemStats() with the Go heap's size in
// bytes and what its collector has cost so far.
func memStats(js.Value, []js.Value) any {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return map[string]any{
		"heapAlloc":    float64(m.HeapAlloc),
		"heapObjects":  float64(m.HeapObjects),
		"totalAlloc":   float64(m.TotalAlloc),
		"mallocs":      float64(m.Mallocs),
		"collections":  float64(m.NumGC),
		"pauseTotalMs": float64(m.PauseTotalNs) / 1e6,
		"nextGC":       float64(m.NextGC),
	}
}

// Phase adds a "pine:<name>" entry to the browser's performance timeline
// when the page's html element carries data-pine-measure.
func (b *browser) Phase(name string, took time.Duration) {
	if !b.measure {
		return
	}
	perf := js.Global().Get("performance")
	opts := js.Global().Get("Object").New()
	opts.Set("end", perf.Call("now"))
	opts.Set("duration", float64(took)/float64(time.Millisecond))
	perf.Call("measure", "pine:"+name, opts)
}

// ShowFailure puts why the program could not start at the top of the page. The
// console also gets what the browser itself said.
func ShowFailure(err error) {
	console := js.Global().Get("console")
	console.Call("error", err.Error())
	if raw := errors.Unwrap(err); raw != nil {
		console.Call("error", raw.Error())
	}
	doc := js.Global().Get("document")
	alert := doc.Call("createElement", "p")
	alert.Call("setAttribute", "role", "alert")
	alert.Set("textContent", err.Error())
	doc.Get("body").Call("prepend", alert)
}

// thrown is what a browser threw, as an error.
func thrown(what js.Value) error {
	return errors.New(js.Global().Get("String").Invoke(what).String())
}

// FetchText waits for url's body. Call it only from main's goroutine: a
// wait inside an event callback would stop the page's event loop.
func FetchText(url string) (string, error) {
	type answer struct {
		text string
		err  error
	}
	done := make(chan answer, 1)
	failed := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- answer{err: &device.Failure{Says: url + " could not be loaded; check the connection", Raw: thrown(args[0])}}
		return nil
	})
	defer failed.Release()
	gotText := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- answer{text: args[0].String()}
		return nil
	})
	defer gotText.Release()
	gotResponse := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if !args[0].Get("ok").Bool() {
			done <- answer{err: fmt.Errorf("fetch %s: the server answered %d", url, args[0].Get("status").Int())}
			return nil
		}
		args[0].Call("text").Call("then", gotText, failed)
		return nil
	})
	defer gotResponse.Release()
	js.Global().Call("fetch", url).Call("then", gotResponse, failed)
	got := <-done
	return got.text, got.err
}

// browser is both halves of the platform, since a request may send a file
// that was picked on the page.
type browser struct {
	doc js.Value
	// measure turns Phase on.
	measure bool
	// files holds each picked File object; a File's ID is its index.
	files []js.Value
	// voice is full while the page listens or speaks.
	voice chan struct{}
	// signed is what Sign last put before the title.
	signed string
}

type browserElement struct{ v js.Value }

func (b *browser) Root(id string) (browserElement, map[string]string, error) {
	el := b.doc.Call("getElementById", id)
	if !el.Truthy() {
		return browserElement{}, nil, fmt.Errorf("the page has no element with id %q", id)
	}
	flags := map[string]string{}
	attrs := el.Get("attributes")
	for i := range attrs.Length() {
		a := attrs.Index(i)
		if name, ok := strings.CutPrefix(a.Get("name").String(), "data-"); ok {
			flags[name] = a.Get("value").String()
		}
	}
	// The page may show a loading line in the root; the program replaces it.
	el.Call("replaceChildren")
	return browserElement{el}, flags, nil
}

// Build calls into JavaScript once, because each call costs more than the
// element it would make.
func (b *browser) Build(steps string) browserElement {
	return browserElement{js.Global().Call("pineBuild", steps)}
}

// afterPress answers a way to hold work back until no finger or button is
// down. Leaving a field may redraw the page, and the press that left it has
// to reach what it was aimed at first.
func (b *browser) afterPress() func(work func()) {
	var waits []func()
	down := false
	var end js.Func
	end = js.FuncOf(func(js.Value, []js.Value) any {
		if down {
			return nil
		}
		all := waits
		waits = nil
		for _, work := range all {
			work()
		}
		return nil
	})
	pressed := func(name string, now bool) {
		b.doc.Call("addEventListener", name, js.FuncOf(func(js.Value, []js.Value) any {
			down = now
			if !down {
				js.Global().Call("setTimeout", end)
			}
			return nil
		}), true)
	}
	pressed("pointerdown", true)
	pressed("pointerup", false)
	pressed("pointercancel", false)
	return func(work func()) {
		waits = append(waits, work)
		js.Global().Call("setTimeout", end)
	}
}

func (b *browser) Listen(root browserElement, event string, fn func(key string, ev Event)) {
	el := root.v
	later := func(work func()) { work() }
	if event == "focusout" {
		later = b.afterPress()
	}
	el.Call("addEventListener", event, js.FuncOf(func(_ js.Value, args []js.Value) any {
		target := args[0].Get("target")
		if target.Get("closest").Type() != js.TypeFunction {
			return nil
		}
		holder := target.Call("closest", "[data-on-"+event+"]")
		if !holder.Truthy() || !el.Call("contains", holder).Bool() {
			return nil
		}
		ev := b.event(args[0])
		later(func() { fn(holder.Call("getAttribute", "data-on-"+event).String(), ev) })
		return nil
	}))
}

// ListenKeys listens on the document, so a press reaches the page wherever
// focus is. A press under a data-on-keydown element in root is that
// element's to answer.
func (b *browser) ListenKeys(root browserElement, fn func(press KeyPress) bool) {
	b.doc.Call("addEventListener", "keydown", js.FuncOf(func(_ js.Value, args []js.Value) any {
		e := args[0]
		if e.Get("defaultPrevented").Bool() {
			return nil
		}
		target := e.Get("target")
		if target.Get("closest").Type() == js.TypeFunction {
			if holder := target.Call("closest", "[data-on-keydown]"); holder.Truthy() && root.v.Call("contains", holder).Bool() {
				return nil
			}
		}
		press := KeyPress{
			Key:      e.Get("key").String(),
			Typing:   typing(target),
			Modified: e.Get("ctrlKey").Bool() || e.Get("altKey").Bool() || e.Get("metaKey").Bool(),
			Shift:    e.Get("shiftKey").Bool(),
			Command:  (e.Get("ctrlKey").Bool() || e.Get("metaKey").Bool()) && !e.Get("altKey").Bool(),
		}
		if target.Get("closest").Type() == js.TypeFunction {
			if area := target.Call("closest", "[data-keys]"); area.Truthy() {
				press.Area = area.Call("getAttribute", "data-keys").String()
			}
		}
		if fn(press) {
			e.Call("preventDefault")
		}
		return nil
	}))
}

func (b *browser) ListenFront(fn func(front bool)) {
	b.doc.Call("addEventListener", "visibilitychange", js.FuncOf(func(js.Value, []js.Value) any {
		fn(!b.hidden())
		return nil
	}))
}

func (b *browser) ListenPage(name string, fn func(detail string)) {
	b.doc.Call("addEventListener", name, js.FuncOf(func(_ js.Value, args []js.Value) any {
		detail := ""
		if d := args[0].Get("detail"); d.Type() == js.TypeString {
			detail = d.String()
		}
		fn(detail)
		return nil
	}))
}

func (b *browser) Announce(name, detail string) {
	init := js.Global().Get("Object").New()
	init.Set("detail", detail)
	b.doc.Call("dispatchEvent", js.Global().Get("CustomEvent").New(name, init))
}

func (b *browser) Now() int {
	return int(js.Global().Get("performance").Call("now").Float())
}

// Time asks the browser for the offset each time. Go reads it once, when the
// page starts.
func (b *browser) Time() time.Time {
	west := js.Global().Get("Date").New().Call("getTimezoneOffset").Int()
	return time.Now().In(time.FixedZone("", -west*60))
}

// Post uses a microtask. The browser starts one only when every goroutine is
// waiting, so fn never meets a program in the middle of a call.
func (b *browser) Post(fn func()) {
	var cb js.Func
	cb = js.FuncOf(func(js.Value, []js.Value) any {
		cb.Release()
		fn()
		return nil
	})
	js.Global().Call("queueMicrotask", cb)
}

// Wait uses the browser's timers and not Go's, which may swap two that end
// together.
func (b *browser) Wait(ctx context.Context, d time.Duration) error {
	over := make(chan struct{}, 1)
	cb := js.FuncOf(func(js.Value, []js.Value) any {
		over <- struct{}{}
		return nil
	})
	defer cb.Release()
	id := js.Global().Call("setTimeout", cb, d.Milliseconds())
	select {
	case <-over:
		return nil
	case <-ctx.Done():
		js.Global().Call("clearTimeout", id)
		return ctx.Err()
	}
}

// typing reports whether target takes typed text.
func typing(target js.Value) bool {
	switch target.Get("tagName").String() {
	case "INPUT", "TEXTAREA", "SELECT":
		return true
	}
	return target.Get("isContentEditable").Bool()
}

// event reads what an input or a key reports; other elements report nothing.
func (b *browser) event(e js.Value) Event {
	var ev Event
	if k := e.Get("key"); k.Type() == js.TypeString {
		ev.Key = k.String()
	}
	ev.Shift = e.Get("shiftKey").Truthy()
	ev.Command = e.Get("metaKey").Truthy() || e.Get("ctrlKey").Truthy()
	target := e.Get("target")
	if v := target.Get("value"); v.Type() == js.TypeString {
		ev.Value = v.String()
	}
	if v := target.Get("checked"); v.Type() == js.TypeBoolean {
		ev.Checked = v.Bool()
	}
	if files := target.Get("files"); files.Truthy() {
		for i := range files.Length() {
			ev.Files = append(ev.Files, b.hold(files.Index(i)))
		}
		// A browser says nothing when the file it already holds is picked again.
		if target.Call("hasAttribute", "data-again").Bool() {
			target.Set("value", "")
		}
	}
	return ev
}

func (b *browser) file(id int) (js.Value, error) {
	if id < 0 || id >= len(b.files) {
		return js.Undefined(), &device.Failure{Says: "that file is gone; pick it again", Raw: fmt.Errorf("no file %d was picked", id)}
	}
	return b.files[id], nil
}

func (b *browser) Focus(root browserElement, ids, others []string) {
	if b.take(root, ids) {
		return
	}
	at := b.doc.Get("activeElement")
	if !at.Truthy() || at.Equal(b.doc.Get("body")) || !root.v.Call("contains", at).Bool() || !reachable(at) {
		b.take(root, others)
	}
}

func (b *browser) Active(root browserElement) string {
	at := b.doc.Get("activeElement")
	if !at.Truthy() || at.Get("id").Type() != js.TypeString || !root.v.Call("contains", at).Bool() || !reachable(at) {
		return ""
	}
	return at.Get("id").String()
}

// ListenActs hears every act before the page does, so a click is never older
// than the press it is part of. A key that is only held with another is none.
func (b *browser) ListenActs(fn func()) {
	heard := js.FuncOf(func(_ js.Value, args []js.Value) any {
		switch key := args[0].Get("key"); {
		case key.Type() != js.TypeString:
			fn()
		case key.String() != "Shift" && key.String() != "Control" && key.String() != "Alt" && key.String() != "Meta":
			fn()
		}
		return nil
	})
	how := map[string]any{"capture": true, "passive": true}
	for _, event := range []string{"keydown", "pointerdown", "wheel"} {
		b.doc.Call("addEventListener", event, heard, how)
	}
}

// reachable reports whether el may keep the focus. A browser takes it from an
// element that was hidden, covered or disabled only when it next paints, and
// until then calls that element active.
func reachable(el js.Value) bool {
	// checkVisibility would say the first two, and Safari 16 has none.
	return el.Call("getClientRects").Length() > 0 &&
		js.Global().Call("getComputedStyle", el).Get("visibility").String() == "visible" &&
		!el.Call("closest", "[inert]").Truthy() &&
		!el.Call("matches", ":disabled").Bool()
}

// take gives the focus to the first of ids that keeps it, and reports whether
// one did.
func (b *browser) take(root browserElement, ids []string) bool {
	for _, id := range ids {
		el := b.doc.Call("getElementById", id)
		if !el.Truthy() || !root.v.Call("contains", el).Bool() {
			continue
		}
		el.Call("focus")
		if b.doc.Get("activeElement").Equal(el) && reachable(el) {
			return true
		}
	}
	return false
}

// Copy cannot be called back once it has started, so it outlives its ctx.
func (b *browser) Copy(_ context.Context, text string) error {
	clipboard := js.Global().Get("navigator").Get("clipboard")
	if !clipboard.Truthy() {
		return &device.Failure{Says: "this page may not use the clipboard", Never: true}
	}
	if _, err := settled(clipboard.Call("writeText", text)); err != nil {
		return &device.Failure{Says: "nothing was copied, because this browser did not allow it", Raw: err}
	}
	return nil
}

// settled waits for a promise and answers what it holds.
func settled(promise js.Value) (js.Value, error) {
	var got js.Value
	ended := make(chan error, 1)
	done := js.FuncOf(func(_ js.Value, args []js.Value) any {
		got = args[0]
		ended <- nil
		return nil
	})
	defer done.Release()
	failed := js.FuncOf(func(_ js.Value, args []js.Value) any {
		ended <- thrown(args[0])
		return nil
	})
	defer failed.Release()
	promise.Call("then", done, failed)
	err := <-ended
	return got, err
}

// heard are the listeners of one piece of work, released together.
type heard []listener

// listener is cb as target calls it for event.
type listener struct {
	target js.Value
	event  string
	cb     js.Func
}

// on calls fn for each event of that name on target.
func (h *heard) on(target js.Value, event string, fn func()) {
	h.told(target, event, func(js.Value) { fn() })
}

// told is on for a fn that reads the event.
func (h *heard) told(target js.Value, event string, fn func(e js.Value)) {
	cb := js.FuncOf(func(_ js.Value, args []js.Value) any {
		fn(args[0])
		return nil
	})
	*h = append(*h, listener{target: target, event: event, cb: cb})
	target.Call("addEventListener", event, cb)
}

// release takes each listener off first, since its target may outlive the work
// and a browser cannot call a function that was released.
func (h *heard) release() {
	for _, l := range *h {
		l.target.Call("removeEventListener", l.event, l.cb)
		l.cb.Release()
	}
}

// Open fails when no press came just before it, because a browser then shows
// no picker and says nothing.
func (b *browser) Open(ctx context.Context, atMost int) (device.Opened, error) {
	if now := js.Global().Get("navigator").Get("userActivation"); now.Truthy() && !now.Get("isActive").Bool() {
		return device.Opened{}, &device.Failure{Says: "a browser lets a person pick a file only right after a press"}
	}
	input := b.doc.Call("createElement", "input")
	input.Set("type", "file")
	picked := make(chan struct{}, 1)
	closed := make(chan struct{}, 1)
	var funcs heard
	defer funcs.release()
	funcs.on(input, "change", func() { picked <- struct{}{} })
	funcs.on(input, "cancel", func() { closed <- struct{}{} })
	input.Call("click")
	select {
	case <-picked:
	case <-closed:
		return device.Opened{}, device.ErrClosed
	case <-ctx.Done():
		return device.Opened{}, ctx.Err()
	}
	if input.Get("files").Length() == 0 {
		return device.Opened{}, device.ErrClosed
	}
	from := input.Get("files").Index(0)
	opened := device.Opened{File: b.hold(from)}
	if err := opened.File.Fits(atMost); err != nil {
		return opened, err
	}
	text, err := settled(from.Call("text"))
	if err != nil {
		return opened, &device.Failure{Says: opened.File.Name + " could not be read", Raw: err}
	}
	opened.Text = text.String()
	return opened, nil
}

// hold keeps f, so a request or a preview can name it later.
func (b *browser) hold(f js.Value) device.File {
	b.files = append(b.files, f)
	return device.File{ID: len(b.files) - 1, Name: f.Get("name").String(), Size: f.Get("size").Int(), MIME: f.Get("type").String()}
}

// shelf is the one table of an app's database.
const shelf = "kept"

func (b *browser) Read(_ context.Context, name string) (string, error) {
	got, err := b.kept("readonly", func(table js.Value) js.Value { return table.Call("get", name) })
	if err != nil || got.Type() != js.TypeString {
		return "", err
	}
	return got.String(), nil
}

func (b *browser) ReadAll(_ context.Context, prefix string) ([]string, error) {
	got, err := b.kept("readonly", func(table js.Value) js.Value {
		return table.Call("getAll", js.Global().Get("IDBKeyRange").Call("bound", prefix, prefix+"\uffff"))
	})
	if err != nil {
		return nil, err
	}
	texts := make([]string, got.Length())
	for i := range texts {
		texts[i] = got.Index(i).String()
	}
	return texts, nil
}

func (b *browser) Write(_ context.Context, texts map[string]string) error {
	_, err := b.kept("readwrite", func(table js.Value) js.Value {
		// A browser clears other text first when it runs low. A refusal changes
		// nothing.
		if stores := js.Global().Get("navigator").Get("storage"); stores.Truthy() && stores.Get("persist").Truthy() {
			stores.Call("persist")
		}
		var last js.Value
		for name, text := range texts {
			if text == "" {
				last = table.Call("delete", name)
				continue
			}
			last = table.Call("put", text, name)
		}
		return last
	})
	return err
}

// kept does one thing to this page's own database. Other apps can share the
// address, so the page's path is in the name. A browser opens one database in
// the order it was asked to, which keeps writes in order.
func (b *browser) kept(mode string, do func(table js.Value) js.Value) (got js.Value, err error) {
	// syscall/js panics with whatever a browser throws, as it does where a
	// person turned storage off.
	defer func() {
		if cause := recover(); cause != nil {
			err = fmt.Errorf("%v", cause)
		}
		if err != nil {
			err = &device.Failure{Says: unkept(mode, err), Raw: err}
		}
	}()
	var funcs heard
	defer funcs.release()
	path := strings.TrimSuffix(js.Global().Get("location").Get("pathname").String(), "index.html")
	ended := make(chan error, 1)
	opening := js.Global().Get("indexedDB").Call("open", "pine "+path, 1)
	funcs.on(opening, "upgradeneeded", func() { opening.Get("result").Call("createObjectStore", shelf) })
	funcs.on(opening, "success", func() { ended <- nil })
	funcs.on(opening, "error", func() { ended <- refusal(opening) })
	if err := <-ended; err != nil {
		return js.Undefined(), err
	}
	db := opening.Get("result")
	defer db.Call("close")
	work := db.Call("transaction", shelf, mode)
	// A full device ends the work with an abort.
	funcs.on(work, "complete", func() { ended <- nil })
	funcs.on(work, "abort", func() { ended <- refusal(work) })
	asked := do(work.Call("objectStore", shelf))
	if err := <-ended; err != nil {
		return js.Undefined(), err
	}
	return asked.Get("result"), nil
}

// unkept tells a person what it means that reading or writing kept text failed.
func unkept(mode string, err error) string {
	switch {
	case mode == "readonly":
		return "what was kept on this device could not be read"
	case strings.HasPrefix(err.Error(), "QuotaExceededError"):
		return "this device is full, so this was not kept"
	}
	return "this was not kept on this device, so it is gone once the page closes"
}

// refusal is why a database refused from.
func refusal(from js.Value) error {
	if cause := from.Get("error"); cause.Truthy() {
		return thrown(cause)
	}
	return errors.New("this browser did not say why it keeps nothing")
}

// Hold asks again each time the page is seen, because a browser lets the
// screen go whenever the page is hidden.
func (b *browser) Hold(ctx context.Context) error {
	lock := js.Global().Get("navigator").Get("wakeLock")
	if !lock.Truthy() {
		return &device.Failure{Says: "this browser cannot keep the screen on, so it may go dark", Never: true}
	}
	for {
		if !b.seen(ctx) {
			return nil
		}
		held, err := settled(lock.Call("request", "screen"))
		if err != nil {
			if b.hidden() {
				continue
			}
			return &device.Failure{Says: "this device will not keep the screen on, so it may go dark", Raw: err}
		}
		if !takenBack(ctx, held) {
			return nil
		}
	}
}

// takenBack waits until the browser ends held itself, and answers false once
// ctx has ended.
func takenBack(ctx context.Context, held js.Value) bool {
	var funcs heard
	defer funcs.release()
	gone := make(chan struct{}, 1)
	funcs.on(held, "release", func() { gone <- struct{}{} })
	select {
	case <-gone:
		return true
	case <-ctx.Done():
		held.Call("release")
		<-gone
		return false
	}
}

// Sign leaves what the page itself calls its title alone.
func (b *browser) Sign(words string) {
	title := b.doc.Get("title").String()
	if b.signed != "" {
		title = strings.TrimPrefix(title, b.signed+": ")
	}
	if words != "" {
		title = words + ": " + title
	}
	b.signed = words
	b.doc.Set("title", title)
}

// takeVoice waits for what is being said or heard to end, and answers false
// once ctx has ended.
func (b *browser) takeVoice(ctx context.Context) bool {
	select {
	case b.voice <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	if ctx.Err() != nil {
		<-b.voice
		return false
	}
	return true
}

// quiet is how long a browser gets to say that it has stopped.
const quiet = time.Second

// language is the page's own, or the browser's where the page names none, and
// its name in English.
func (b *browser) language() (tag, name string) {
	tag = b.doc.Get("documentElement").Get("lang").String()
	if tag == "" {
		tag = js.Global().Get("navigator").Get("language").String()
	}
	kind := map[string]any{"type": "language"}
	base, _, _ := strings.Cut(tag, "-")
	return tag, js.Global().Get("Intl").Get("DisplayNames").New([]any{"en"}, kind).Call("of", base).String()
}

var errAway = &device.Failure{Says: "this browser cannot turn speech into words without sending the sound away", Never: true}

// Hear uses only recognition the browser promises to do on the device.
func (b *browser) Hear(ctx context.Context, now func(device.Hearing), heard func(device.Phrase)) (err error) {
	// syscall/js panics with whatever a browser throws.
	defer func() {
		if cause := recover(); cause != nil {
			err = &device.Failure{Says: "this browser cannot listen", Raw: fmt.Errorf("%v", cause)}
		}
	}()
	if !b.takeVoice(ctx) {
		return nil
	}
	defer func() { <-b.voice }()
	maker := js.Global().Get("SpeechRecognition")
	if !maker.Truthy() {
		maker = js.Global().Get("webkitSpeechRecognition")
	}
	// A browser without the switch ignores it and may use a server.
	if !maker.Truthy() || !js.Global().Get("Reflect").Call("has", maker.Get("prototype"), "processLocally").Bool() ||
		maker.Get("available").Type() != js.TypeFunction || maker.Get("install").Type() != js.TypeFunction {
		return errAway
	}
	tag, name := b.language()
	now(device.Preparing)
	if err := installed(maker, tag, name); err != nil {
		return err
	}
	for ctx.Err() == nil {
		began := b.Now()
		if err := b.hearOnce(ctx, maker, tag, now, heard); err != nil {
			return err
		}
		// One that ends at once would otherwise start again without a pause.
		if b.Now()-began < int(quiet.Milliseconds()) {
			_ = b.Wait(ctx, quiet/4)
		}
	}
	return nil
}

// installed gets the words of a language onto the device. A browser hides
// that they are there already until a page has asked to install them.
func installed(maker js.Value, tag, name string) error {
	which := map[string]any{"langs": []any{tag}, "processLocally": true}
	has, err := settled(maker.Call("available", which))
	if err != nil {
		return &device.Failure{Says: "this browser cannot listen", Raw: err}
	}
	switch has.String() {
	case "available":
		return nil
	case "unavailable":
		return &device.Failure{Says: fmt.Sprintf("this browser cannot turn %s into words without sending the sound away", name), Never: true}
	}
	done, err := settled(maker.Call("install", which))
	if err != nil && strings.HasPrefix(err.Error(), "NotAllowedError") {
		return &device.Failure{Says: fmt.Sprintf("this browser has to download %s first; press something on the page and try again", name), Raw: err}
	}
	if err != nil || !done.Bool() {
		return &device.Failure{Says: fmt.Sprintf("this browser could not download %s for listening", name), Raw: err}
	}
	return nil
}

// deafness is what each of a recognizer's errors means. Silence is not one.
var deafness = map[string]string{
	"":                       "",
	"no-speech":              "",
	"not-allowed":            "the microphone was refused; allow it for this page in the browser's settings",
	"audio-capture":          "no microphone was found",
	"aborted":                "something else took the microphone",
	"service-not-allowed":    errAway.Error(),
	"language-not-supported": errAway.Error(),
}

// hearOnce listens until the browser stops by itself or ctx ends.
func (b *browser) hearOnce(ctx context.Context, maker js.Value, tag string, now func(device.Hearing), said func(device.Phrase)) error {
	ear := maker.New()
	ear.Set("lang", tag)
	ear.Set("continuous", true)
	ear.Set("processLocally", true)
	if !ear.Get("processLocally").Bool() {
		return errAway
	}
	var funcs heard
	defer funcs.release()
	code := ""
	over := make(chan struct{}, 1)
	funcs.on(ear, "start", func() { now(device.Listening) })
	funcs.told(ear, "error", func(e js.Value) { code = e.Get("error").String() })
	funcs.on(ear, "end", func() { over <- struct{}{} })
	funcs.told(ear, "result", func(e js.Value) {
		results := e.Get("results")
		for i := e.Get("resultIndex").Int(); i < results.Length(); i++ {
			best := results.Index(i).Index(0)
			phrase := device.Phrase{Words: strings.TrimSpace(best.Get("transcript").String())}
			if sure := best.Get("confidence"); sure.Type() == js.TypeNumber {
				phrase.Confidence = sure.Float()
			}
			if results.Index(i).Get("isFinal").Bool() && phrase.Words != "" {
				said(phrase)
			}
		}
	})
	ear.Call("start")
	select {
	case <-over:
	case <-ctx.Done():
		ear.Call("abort")
		select {
		case <-over:
		case <-time.After(quiet):
		}
		return nil
	}
	says, known := deafness[code]
	if !known {
		says = "this browser stopped listening"
	}
	if says == "" {
		return nil
	}
	return &device.Failure{Says: says, Raw: errors.New(code), Never: says == errAway.Says}
}

// Speak uses only a voice the browser says is on the device.
func (b *browser) Speak(ctx context.Context, words string) (err error) {
	// syscall/js panics with whatever a browser throws.
	defer func() {
		if cause := recover(); cause != nil {
			err = &device.Failure{Says: "this browser cannot speak", Raw: fmt.Errorf("%v", cause)}
		}
	}()
	mouth := js.Global().Get("speechSynthesis")
	if !mouth.Truthy() {
		return &device.Failure{Says: "this browser cannot speak", Never: true}
	}
	if !b.takeVoice(ctx) {
		return nil
	}
	defer func() { <-b.voice }()
	tag, name := b.language()
	voice := b.localVoice(ctx, mouth, tag)
	if ctx.Err() != nil {
		return nil
	}
	if !voice.Truthy() {
		return &device.Failure{Says: fmt.Sprintf("this browser cannot speak %s without sending the words away", name)}
	}
	said := js.Global().Get("SpeechSynthesisUtterance").New(words)
	said.Set("voice", voice)
	said.Set("lang", voice.Get("lang"))
	var funcs heard
	defer funcs.release()
	over := make(chan string, 2)
	funcs.on(said, "end", func() { over <- "" })
	funcs.told(said, "error", func(e js.Value) { over <- e.Get("error").String() })
	mouth.Call("speak", said)
	select {
	case code := <-over:
		switch code {
		case "":
			return nil
		case "not-allowed":
			return &device.Failure{Says: "this browser speaks only after something on the page is pressed", Raw: errors.New(code)}
		}
		return &device.Failure{Says: "this browser stopped speaking", Raw: errors.New(code)}
	case <-ctx.Done():
		mouth.Call("cancel")
		select {
		case <-over:
		case <-time.After(quiet):
		}
		return nil
	}
}

// localVoice is a voice on the device for the language tag, or undefined. A
// browser may list its voices only some time after it is first asked.
func (b *browser) localVoice(ctx context.Context, mouth js.Value, tag string) js.Value {
	var funcs heard
	defer funcs.release()
	listed := make(chan struct{}, 1)
	funcs.on(mouth, "voiceschanged", func() {
		select {
		case listed <- struct{}{}:
		default:
		}
	})
	if mouth.Call("getVoices").Length() == 0 {
		select {
		case <-listed:
		case <-ctx.Done():
		case <-time.After(2 * quiet):
		}
	}
	base, _, _ := strings.Cut(strings.ToLower(tag), "-")
	best, rank := js.Undefined(), 0
	voices := mouth.Call("getVoices")
	for i := range voices.Length() {
		voice := voices.Index(i)
		// Android writes en_US.
		speaks := strings.ReplaceAll(strings.ToLower(voice.Get("lang").String()), "_", "-")
		if first, _, _ := strings.Cut(speaks, "-"); !voice.Get("localService").Bool() || first != base {
			continue
		}
		score := 1
		if speaks == strings.ToLower(tag) {
			score += 1
		}
		if voice.Get("default").Bool() {
			score += 2
		}
		if score > rank {
			best, rank = voice, score
		}
	}
	return best
}

func (b *browser) hidden() bool { return b.doc.Get("visibilityState").String() == "hidden" }

// seen waits until a person can see the page, and answers false once ctx has
// ended.
func (b *browser) seen(ctx context.Context) bool {
	var funcs heard
	defer funcs.release()
	changed := make(chan struct{}, 1)
	funcs.on(b.doc, "visibilitychange", func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	for b.hidden() {
		select {
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
	return ctx.Err() == nil
}

func (b *browser) PreviewURL(fileID int) (string, error) {
	f, err := b.file(fileID)
	if err != nil {
		return "", err
	}
	return js.Global().Get("URL").Call("createObjectURL", f).String(), nil
}

func (b *browser) Send(ctx context.Context, req device.Request, progress func(loaded, total int)) (device.Response, error) {
	var body any
	// what names the work in an error a person may read.
	what := "request"
	xhr := js.Global().Get("XMLHttpRequest").New()
	xhr.Call("open", req.Method, req.URL)
	switch req.Body.Kind {
	case device.BodyJSON:
		xhr.Call("setRequestHeader", "Content-Type", "application/json")
		body = req.Body.Text
	case device.BodyFile, device.BodyForm:
		f, err := b.file(req.Body.FileID)
		if err != nil {
			return device.Response{}, err
		}
		body = f
		if req.Body.Kind == device.BodyForm {
			what = "upload"
			form := js.Global().Get("FormData").New()
			form.Call("append", req.Body.Field, f, f.Get("name"))
			body = form
		}
	}

	var funcs heard
	defer funcs.release()
	ended := make(chan error, 1)
	if progress != nil {
		funcs.told(xhr.Get("upload"), "progress", func(e js.Value) {
			progress(e.Get("loaded").Int(), e.Get("total").Int())
		})
	}
	funcs.on(xhr, "load", func() { ended <- nil })
	funcs.on(xhr, "error", func() { ended <- &device.Failure{Says: fmt.Sprintf("the %s could not reach the server", what)} })
	funcs.on(xhr, "abort", func() { ended <- &device.Failure{Says: fmt.Sprintf("the %s was cancelled", what)} })
	xhr.Call("send", body)
	select {
	case err := <-ended:
		if err != nil {
			return device.Response{}, err
		}
	case <-ctx.Done():
		xhr.Call("abort")
		return device.Response{}, ctx.Err()
	}
	return device.Response{
		Status:  xhr.Get("status").Int(),
		Body:    xhr.Get("responseText").String(),
		Headers: headers(xhr.Call("getAllResponseHeaders").String()),
	}, nil
}

// headers reads getAllResponseHeaders' CRLF-separated "name: value" lines.
// Names arrive lowercased.
func headers(raw string) map[string]string {
	out := map[string]string{}
	for line := range strings.SplitSeq(raw, "\r\n") {
		if name, value, ok := strings.Cut(line, ": "); ok {
			out[name] = value
		}
	}
	return out
}

func (b *browser) Report(err error) {
	js.Global().Get("console").Call("error", err.Error())
}

func (b *browser) ListenMicrophone(fn func(on, asking bool)) {
	watch := js.Global().Get("pineMicrophone")
	// A host that loads no pine.js has nothing that watches.
	if !watch.Truthy() {
		return
	}
	watch.Invoke(js.FuncOf(func(_ js.Value, args []js.Value) any {
		use := args[0].String()
		b.Post(func() { fn(use == "on", use == "asking") })
		return nil
	}))
}

// dimBar is the --back of a dark room in views.css. A browser takes no variable
// for the color of its bars.
const dimBar = "#12100e"

// Dim reports a page that was white while it loaded, since nothing here runs
// early enough to change that.
func (b *browser) Dim() {
	b.doc.Get("documentElement").Get("dataset").Set("room", "dark")
	bar := b.doc.Call("createElement", "meta")
	bar.Set("name", "theme-color")
	bar.Set("content", dimBar)
	b.doc.Get("head").Call("prepend", bar)
	early := b.doc.Call("querySelector", `meta[name="color-scheme"]`)
	if !early.Truthy() || early.Get("content").String() != "dark" {
		b.Report(errors.New(`pine: this app is for a dark room, and its page is white until it starts: put <meta name="color-scheme" content="dark"> in its head`))
	}
}

func (e browserElement) SetAttr(name, value string) {
	switch name {
	case "value":
		// Writing an input's value moves its caret, so skip a write that
		// changes nothing.
		if e.v.Get("value").Type() == js.TypeString && e.v.Get("value").String() != value {
			e.v.Set("value", value)
		}
	case "checked":
		e.v.Set("checked", true)
	}
	e.v.Call("setAttribute", name, value)
}

func (e browserElement) RemoveAttr(name string) {
	if name == "checked" {
		e.v.Set("checked", false)
	}
	e.v.Call("removeAttribute", name)
}

func (e browserElement) SetText(content string) { e.v.Set("nodeValue", content) }

func (e browserElement) Child(index int) browserElement {
	return browserElement{e.v.Get("childNodes").Index(index)}
}

func (e browserElement) Append(child browserElement) {
	e.v.Call("appendChild", child.v)
}

func (e browserElement) ReplaceChild(index int, child browserElement) {
	e.v.Call("replaceChild", child.v, e.v.Get("childNodes").Index(index))
}

func (e browserElement) RemoveChild(index int) {
	e.v.Call("removeChild", e.v.Get("childNodes").Index(index))
}
