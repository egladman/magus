package pine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/libs/pine/device"
)

// Recorder is a DOM held in memory, for testing a program without a browser.
// It logs each change made to the page and lets a test fire events and answer
// requests by hand. Its Device stands for the rest of the platform. It is not
// safe for concurrent use.
type Recorder struct {
	roots     map[string]*recorded
	flags     map[string]map[string]string
	listeners map[*recorded]map[string]func(string, Event)
	keys      map[*recorded]func(KeyPress) bool
	page      map[string][]func(detail string)
	fronts    []func(front bool)
	acts      []func()
	active    string
	announced []Announcement
	focused   []string
	others    []string
	copied    []string
	now       int
	started   time.Time
	timers    []timer
	files     map[int]bool
	kept      map[string]string
	full      error
	unread    error
	picking   chan opened
	holds     []context.Context
	title     string
	dim       bool
	mics      []func(on, asking bool)
	hearing   *hearing
	speaking  *speaking
	spoken    []string
	requests  []device.Request
	answers   map[int]chan answer
	routes    map[string]device.Response
	steps     map[int]func(loaded, total int)
	errs      []error
	ops       []string
	posts     []func()
	// idle hears when the one goroutine at work waits or ends. The test's own
	// goroutine stands still until then, so only one of the two ever runs.
	idle chan struct{}
}

// answer is how a request ended.
type answer struct {
	resp device.Response
	err  error
}

// opened is what a person did with the file picker.
type opened struct {
	file device.Opened
	err  error
}

// Announcement is a custom event a program dispatched on the document.
type Announcement struct {
	Name   string
	Detail string
}

// hearing is a microphone in use, until ctx ends or a test ends it with over.
type hearing struct {
	ctx   context.Context
	heard func(device.Phrase)
	over  chan error
}

// speaking is words being said, until ctx ends or a test ends them with over.
type speaking struct {
	ctx  context.Context
	over chan error
}

type timer struct {
	due  int
	over chan struct{}
}

// recorded is one element or text node of a Recorder's page.
type recorded struct {
	rec      *Recorder
	text     bool
	tag      string
	content  string
	attrs    []pair
	children []*recorded
	parent   *recorded
}

// NewRecorder returns an empty page. Give it a root with AddRoot before a
// program mounts.
func NewRecorder() *Recorder {
	return &Recorder{
		roots:     map[string]*recorded{},
		flags:     map[string]map[string]string{},
		listeners: map[*recorded]map[string]func(string, Event){},
		keys:      map[*recorded]func(KeyPress) bool{},
		page:      map[string][]func(detail string){},
		files:     map[int]bool{},
		kept:      map[string]string{},
		answers:   map[int]chan answer{},
		routes:    map[string]device.Response{},
		steps:     map[int]func(loaded, total int){},
		idle:      make(chan struct{}),
		started:   time.Unix(0, 0).UTC(),
	}
}

// Device is the rest of the recorder's platform. Only a mounted program may
// call it. A call waits until the test answers it and ignores its ctx.
func (r *Recorder) Device() device.Device {
	return device.Device{Platform: "a recorder", Net: r, Clock: r, Clipboard: r, Files: r, Kept: r, Wake: r, Microphone: r, Sound: r}
}

// begin runs work until it waits or ends, then whatever it posted.
func (r *Recorder) begin(work func()) {
	go func() {
		work()
		r.idle <- struct{}{}
	}()
	r.settle()
}

func (r *Recorder) settle() {
	<-r.idle
	r.runPosts()
}

func (r *Recorder) runPosts() {
	posts := r.posts
	r.posts = nil
	for _, fn := range posts {
		fn()
	}
}

func (r *Recorder) Post(fn func()) { r.posts = append(r.posts, fn) }

// Handle answers every later request matching pattern with resp at once.
// pattern is "METHOD /path", matched against the URL without its query.
func (r *Recorder) Handle(pattern string, resp device.Response) {
	r.routes[pattern] = resp
}

// AddRoot puts an empty div with this id on the page. flags are its data-
// attributes, keyed without the prefix.
func (r *Recorder) AddRoot(id string, flags map[string]string) {
	r.roots[id] = &recorded{rec: r, tag: "div"}
	r.flags[id] = flags
}

// Ops returns the changes made to the page since the last call, oldest
// first, and forgets them.
func (r *Recorder) Ops() []string {
	ops := r.ops
	r.ops = nil
	return ops
}

// HTML renders what the root holds. An unknown root renders as "".
func (r *Recorder) HTML(rootID string) string {
	root, ok := r.roots[rootID]
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, c := range root.children {
		c.write(&b)
	}
	return b.String()
}

// Requests lists every request sent, uploads included, oldest first. A
// request's index here is how Respond and Fail name it; one a Handle route
// answered is listed too.
func (r *Recorder) Requests() []device.Request { return slices.Clone(r.requests) }

// Respond ends request index with resp, as a server would. It fails when
// that request has no answer pending.
func (r *Recorder) Respond(index int, resp device.Response) error {
	return r.answer(index, answer{resp: resp})
}

// Fail ends request index with cause, as a network that got no response
// would. A person reads cause only when it is a *device.Failure. Fail itself
// fails when that request has no answer pending.
func (r *Recorder) Fail(index int, cause error) error {
	return r.answer(index, answer{err: cause})
}

func (r *Recorder) answer(index int, a answer) error {
	waiting, ok := r.answers[index]
	if !ok {
		return fmt.Errorf("pine: request %d is not waiting for a response", index)
	}
	delete(r.answers, index)
	delete(r.steps, index)
	waiting <- a
	r.settle()
	return nil
}

// Progress reports an upload step for request index, as the network would.
// It fails when that request is not waiting or no progress message asked
// for steps.
func (r *Recorder) Progress(index, loaded, total int) error {
	step, ok := r.steps[index]
	if !ok {
		return fmt.Errorf("pine: request %d takes no progress", index)
	}
	step(loaded, total)
	r.runPosts()
	return nil
}

// PressKey presses a key no element answered, as a keydown reaching the
// page would. It reports whether the program used the press, and fails
// when nothing is mounted on the root.
func (r *Recorder) PressKey(rootID string, press KeyPress) (bool, error) {
	root, ok := r.roots[rootID]
	if !ok {
		return false, fmt.Errorf("pine: no root %q", rootID)
	}
	fn := r.keys[root]
	if fn == nil {
		return false, fmt.Errorf("pine: nothing listens for keys on %q", rootID)
	}
	r.Act()
	return fn(press), nil
}

// Announced lists the custom events programs dispatched, oldest first.
func (r *Recorder) Announced() []Announcement { return slices.Clone(r.announced) }

// DispatchPage dispatches a custom event on the document, as a script on the
// page would. It fails when no program ever listed name.
func (r *Recorder) DispatchPage(name, detail string) error {
	if len(r.page[name]) == 0 {
		return fmt.Errorf("pine: nothing listens for page event %q", name)
	}
	for _, fn := range r.page[name] {
		fn(detail)
	}
	return nil
}

// Advance moves the clock on by ms, ending each Wait that is over by then, in
// order. One begun along the way counts too.
func (r *Recorder) Advance(ms int) {
	target := r.now + ms
	for {
		next := -1
		for i, t := range r.timers {
			if t.due <= target && (next < 0 || t.due < r.timers[next].due) {
				next = i
			}
		}
		if next < 0 {
			break
		}
		t := r.timers[next]
		r.timers = slices.Delete(r.timers, next, next+1)
		r.now = t.due
		t.over <- struct{}{}
		r.settle()
	}
	r.now = target
}

// Errors lists what the runtime reported, oldest first.
func (r *Recorder) Errors() []error { return slices.Clone(r.errs) }

// Dispatch fires event at the element selector names under the root. A
// selector is a tag, tag[n] for the n-th such element in document order
// counting from 0, or #id. Files the event carries become known to PreviewURL and
// Send. It fails when no element matches or none at or above it handles
// the event.
func (r *Recorder) Dispatch(rootID, selector, event string, ev Event) error {
	root, ok := r.roots[rootID]
	if !ok {
		return fmt.Errorf("pine: no root %q", rootID)
	}
	tag, nth := selector, 0
	if open := strings.IndexByte(selector, '['); open >= 0 && strings.HasSuffix(selector, "]") {
		n, err := strconv.Atoi(selector[open+1 : len(selector)-1])
		if err != nil {
			return fmt.Errorf("pine: selector %q: %w", selector, err)
		}
		tag, nth = selector[:open], n
	}
	target := root.find(tag, &nth)
	if id, ok := strings.CutPrefix(selector, "#"); ok {
		target = root.byID(id)
	}
	if target == nil {
		return fmt.Errorf("pine: no element matches %q", selector)
	}
	fn := r.listeners[root][event]
	for at := target; at != nil && at != root; at = at.parent {
		if key, has := at.attr("data-on-" + event); has && fn != nil {
			for _, f := range ev.Files {
				r.files[f.ID] = true
			}
			if id, named := target.attr("id"); named {
				r.active = id
			}
			fn(key, ev)
			return nil
		}
	}
	return fmt.Errorf("pine: nothing handles %s at %q", event, selector)
}

func (r *Recorder) Root(id string) (*recorded, map[string]string, error) {
	root, ok := r.roots[id]
	if !ok {
		return nil, nil, fmt.Errorf("the page has no element with id %q", id)
	}
	root.children = nil
	return root, r.flags[id], nil
}

// Build makes what pine.js would from the same steps.
func (r *Recorder) Build(steps string) *recorded {
	var all []any
	if err := json.Unmarshal([]byte(steps), &all); err != nil {
		r.Report(fmt.Errorf("pine: a new part of the page: %w", err))
	}
	next := func() any {
		if len(all) == 0 {
			return nil
		}
		v := all[0]
		all = all[1:]
		return v
	}
	word := func() string { s, _ := next().(string); return s }
	count := func() int { n, _ := next().(float64); return int(n) }
	var build func() *recorded
	build = func() *recorded {
		n := &recorded{rec: r, tag: word()}
		if n.tag == "" {
			n.text, n.content = true, word()
			return n
		}
		for range count() {
			n.attrs = append(n.attrs, pair{word(), word()})
		}
		for range count() {
			child := build()
			child.parent = n
			n.children = append(n.children, child)
		}
		return n
	}
	return build()
}

func (r *Recorder) Listen(root *recorded, event string, fn func(key string, ev Event)) {
	if r.listeners[root] == nil {
		r.listeners[root] = map[string]func(string, Event){}
	}
	r.listeners[root][event] = fn
}

func (r *Recorder) ListenKeys(root *recorded, fn func(press KeyPress) bool) {
	r.keys[root] = fn
}

func (r *Recorder) ListenFront(fn func(front bool)) { r.fronts = append(r.fronts, fn) }

// Return brings a person back to the page after it was out of sight.
func (r *Recorder) Return() {
	for _, fn := range r.fronts {
		fn(true)
	}
}

// Hide puts the page out of sight.
func (r *Recorder) Hide() {
	for _, fn := range r.fronts {
		fn(false)
	}
}

func (r *Recorder) ListenPage(name string, fn func(detail string)) {
	r.page[name] = append(r.page[name], fn)
}

func (r *Recorder) Announce(name, detail string) {
	r.announced = append(r.announced, Announcement{Name: name, Detail: detail})
	for _, fn := range r.page[name] {
		fn(detail)
	}
}

// Focus gives the focus to the first of ids on the page, or else of others. A
// recorder has no layout, so it takes an element that is hidden or covered.
func (r *Recorder) Focus(root *recorded, ids, others []string) {
	r.focused, r.others = ids, others
	if r.take(root, ids) || r.Active(root) != "" {
		return
	}
	r.take(root, others)
}

func (r *Recorder) take(root *recorded, ids []string) bool {
	for _, id := range ids {
		if root.byID(id) != nil {
			r.active = id
			return true
		}
	}
	return false
}

// Active is where the last Dispatch or Focus left the focus, while that is
// still on the page.
func (r *Recorder) Active(root *recorded) string {
	if r.active == "" || root.byID(r.active) == nil {
		return ""
	}
	return r.active
}

func (r *Recorder) ListenActs(fn func()) { r.acts = append(r.acts, fn) }

// Act is a person who presses a key, points or scrolls where nothing answers.
func (r *Recorder) Act() {
	for _, fn := range r.acts {
		fn()
	}
}

// FocusedElse returns where the last focus effect goes when none of Focused
// can take it and what had the focus is gone.
func (r *Recorder) FocusedElse() []string { return slices.Clone(r.others) }

// Focused returns the ids the last focus effect named, first choice first. A
// recorder has no layout, so it cannot say which of them took the focus.
func (r *Recorder) Focused() []string { return slices.Clone(r.focused) }

func (r *Recorder) Copy(_ context.Context, text string) error {
	r.copied = append(r.copied, text)
	return nil
}

// Copied returns each text the program copied, in order.
func (r *Recorder) Copied() []string { return slices.Clone(r.copied) }

// Keep puts text on the device under name, as an earlier run would have.
func (r *Recorder) Keep(name, text string) { r.kept[name] = text }

// Kept returns what the device keeps under name, or "".
func (r *Recorder) Kept(name string) string { return r.kept[name] }

// Fill makes every later write fail with cause, as a full device would. With a
// nil cause there is room again.
func (r *Recorder) Fill(cause error) { r.full = cause }

// Lock makes every later ReadAll fail with cause, as a browser that blocks
// what it keeps would.
func (r *Recorder) Lock(cause error) { r.unread = cause }

func (r *Recorder) Read(_ context.Context, name string) (string, error) { return r.kept[name], nil }

func (r *Recorder) Write(_ context.Context, texts map[string]string) error {
	if r.full != nil {
		return r.full
	}
	for name, text := range texts {
		if text == "" {
			delete(r.kept, name)
			continue
		}
		r.kept[name] = text
	}
	return nil
}

// ReadAll is the kept text whose name starts with prefix.
func (r *Recorder) ReadAll(_ context.Context, prefix string) ([]string, error) {
	if r.unread != nil {
		return nil, r.unread
	}
	var texts []string
	for _, name := range slices.Sorted(maps.Keys(r.kept)) {
		if strings.HasPrefix(name, prefix) {
			texts = append(texts, r.kept[name])
		}
	}
	return texts, nil
}

func (r *Recorder) Open(_ context.Context, atMost int) (device.Opened, error) {
	picking := make(chan opened)
	r.picking = picking
	r.idle <- struct{}{}
	got := <-picking
	if got.err != nil {
		return device.Opened{}, got.err
	}
	if err := got.file.File.Fits(atMost); err != nil {
		return device.Opened{File: got.file.File}, err
	}
	return got.file, nil
}

// PickFile picks file in the open picker. It fails when none is open.
func (r *Recorder) PickFile(file device.Opened) error {
	r.files[file.File.ID] = true
	return r.pick(opened{file: file})
}

// ClosePicker closes the open picker with nothing picked. It fails when none
// is open.
func (r *Recorder) ClosePicker() error { return r.pick(opened{err: device.ErrClosed}) }

func (r *Recorder) pick(did opened) error {
	picking := r.picking
	if picking == nil {
		return errors.New("pine: no file picker is open")
	}
	r.picking = nil
	picking <- did
	r.settle()
	return nil
}

func (r *Recorder) Hold(ctx context.Context) error {
	r.holds = append(r.holds, ctx)
	r.idle <- struct{}{}
	<-ctx.Done()
	// The test's goroutine goes on without waiting for this one.
	runtime.Goexit()
	return nil
}

func (r *Recorder) Sign(words string) { r.title = words }

// ListenMicrophone keeps fn for UseMicrophone.
func (r *Recorder) ListenMicrophone(fn func(on, asking bool)) { r.mics = append(r.mics, fn) }

// UseMicrophone is a script on the page that asks for the microphone, has it,
// or, with neither, has let go of it.
func (r *Recorder) UseMicrophone(on, asking bool) {
	for _, fn := range r.mics {
		fn(on, asking)
	}
}

// Dim records that the page is for a dark room.
func (r *Recorder) Dim() { r.dim = true }

// Dimmed reports whether the page was made fit for a dark room.
func (r *Recorder) Dimmed() bool { return r.dim }

// Signed returns what the page's title says before its own words, or "".
func (r *Recorder) Signed() string { return r.title }

func (r *Recorder) Hear(ctx context.Context, now func(device.Hearing), heard func(device.Phrase)) error {
	now(device.Preparing)
	now(device.Listening)
	h := &hearing{ctx: ctx, heard: heard, over: make(chan error)}
	r.hearing = h
	r.idle <- struct{}{}
	return outcome(ctx, h.over)
}

// outcome answers what over holds. The test's goroutine goes on without waiting
// for this one once ctx has ended.
func outcome(ctx context.Context, over chan error) error {
	select {
	case err := <-over:
		return err
	case <-ctx.Done():
		runtime.Goexit()
		return nil
	}
}

// Say says phrase to the program. It fails when nothing listens.
func (r *Recorder) Say(phrase device.Phrase) error {
	if r.hearing == nil || r.hearing.ctx.Err() != nil {
		return errors.New("pine: nothing is listening")
	}
	r.hearing.heard(phrase)
	r.runPosts()
	return nil
}

// Deafen ends listening with cause, as a refused microphone would. A person
// reads cause only when it is a *device.Failure. Deafen itself fails when
// nothing listens.
func (r *Recorder) Deafen(cause error) error {
	h := r.hearing
	if h == nil || h.ctx.Err() != nil {
		return errors.New("pine: nothing is listening")
	}
	r.hearing = nil
	h.over <- cause
	r.settle()
	return nil
}

func (r *Recorder) Speak(ctx context.Context, words string) error {
	r.spoken = append(r.spoken, words)
	s := &speaking{ctx: ctx, over: make(chan error)}
	r.speaking = s
	r.idle <- struct{}{}
	return outcome(ctx, s.over)
}

// Spoken returns everything the program began to say, in order.
func (r *Recorder) Spoken() []string { return slices.Clone(r.spoken) }

// EndSpeech ends what is being said: with its last word for nil, or else with
// cause. It fails when nothing is being said.
func (r *Recorder) EndSpeech(cause error) error {
	s := r.speaking
	if s == nil || s.ctx.Err() != nil {
		return errors.New("pine: nothing is being said")
	}
	r.speaking = nil
	s.over <- cause
	r.settle()
	return nil
}

// Awake reports whether the program keeps the screen on now.
func (r *Recorder) Awake() bool {
	return slices.ContainsFunc(r.holds, func(ctx context.Context) bool { return ctx.Err() == nil })
}

func (r *Recorder) Now() int { return r.now }

// Time begins at midnight on January 1, 1970 in UTC, moves on with Advance, and
// follows Jump.
func (r *Recorder) Time() time.Time {
	return r.started.Add(time.Duration(r.now) * time.Millisecond)
}

// Jump makes the time of day t, in t's zone, as setting the clock or a trip
// would. No Wait ends early.
func (r *Recorder) Jump(t time.Time) {
	r.started = t.Add(-time.Duration(r.now) * time.Millisecond)
}

func (r *Recorder) Wait(_ context.Context, d time.Duration) error {
	over := make(chan struct{})
	r.timers = append(r.timers, timer{due: r.now + max(int(d.Milliseconds()), 0), over: over})
	r.idle <- struct{}{}
	<-over
	return nil
}

func (r *Recorder) Send(_ context.Context, req device.Request, progress func(loaded, total int)) (device.Response, error) {
	r.requests = append(r.requests, req)
	if kind := req.Body.Kind; (kind == device.BodyFile || kind == device.BodyForm) && !r.files[req.Body.FileID] {
		return device.Response{}, fmt.Errorf("no file %d was picked", req.Body.FileID)
	}
	path, _, _ := strings.Cut(req.URL, "?")
	if resp, ok := r.routes[fmt.Sprintf("%s %s", req.Method, path)]; ok {
		return resp, nil
	}
	index := len(r.requests) - 1
	waiting := make(chan answer)
	r.answers[index] = waiting
	if progress != nil {
		r.steps[index] = progress
	}
	r.idle <- struct{}{}
	got := <-waiting
	return got.resp, got.err
}

func (r *Recorder) PreviewURL(fileID int) (string, error) {
	if !r.files[fileID] {
		return "", fmt.Errorf("no file %d was picked", fileID)
	}
	return fmt.Sprintf("blob:recorder/%d", fileID), nil
}

func (r *Recorder) Report(err error) { r.errs = append(r.errs, err) }

// name is how a node reads in the log.
func (n *recorded) name() string {
	if n.text {
		return "text"
	}
	return n.tag
}

func (n *recorded) log(format string, args ...any) {
	n.rec.ops = append(n.rec.ops, fmt.Sprintf(format, args...))
}

func (n *recorded) attr(name string) (string, bool) {
	for _, a := range n.attrs {
		if a.name == name {
			return a.value, true
		}
	}
	return "", false
}

func (n *recorded) byID(id string) *recorded {
	for _, c := range n.children {
		if has, ok := c.attr("id"); ok && has == id {
			return c
		}
		if hit := c.byID(id); hit != nil {
			return hit
		}
	}
	return nil
}

// find returns the nth element under n with this tag, in document order.
func (n *recorded) find(tag string, nth *int) *recorded {
	for _, c := range n.children {
		if !c.text && c.tag == tag {
			if *nth == 0 {
				return c
			}
			*nth--
		}
		if hit := c.find(tag, nth); hit != nil {
			return hit
		}
	}
	return nil
}

func (n *recorded) SetAttr(name, value string) {
	n.log("%s set %s=%q", n.name(), name, value)
	for i, a := range n.attrs {
		if a.name == name {
			n.attrs[i].value = value
			return
		}
	}
	n.attrs = append(n.attrs, pair{name, value})
}

func (n *recorded) RemoveAttr(name string) {
	n.log("%s unset %s", n.name(), name)
	for i, a := range n.attrs {
		if a.name == name {
			n.attrs = append(n.attrs[:i], n.attrs[i+1:]...)
			return
		}
	}
}

func (n *recorded) SetText(content string) {
	n.log("text = %q", content)
	n.content = content
}

func (n *recorded) Child(index int) *recorded { return n.children[index] }

func (n *recorded) Append(child *recorded) {
	n.log("%s append %s", n.name(), child.name())
	child.parent = n
	n.children = append(n.children, child)
}

func (n *recorded) ReplaceChild(index int, child *recorded) {
	n.log("%s replace %d with %s", n.name(), index, child.name())
	child.parent = n
	n.children[index] = child
}

func (n *recorded) RemoveChild(index int) {
	n.log("%s remove %d", n.name(), index)
	n.children = append(n.children[:index], n.children[index+1:]...)
}

var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func (n *recorded) write(b *strings.Builder) {
	if n.text {
		b.WriteString(escaper.Replace(n.content))
		return
	}
	b.WriteString("<" + n.tag)
	for _, a := range n.attrs {
		fmt.Fprintf(b, ` %s="%s"`, a.name, escaper.Replace(a.value))
	}
	b.WriteString(">")
	if n.tag == "img" || n.tag == "input" {
		return
	}
	for _, c := range n.children {
		c.write(b)
	}
	fmt.Fprintf(b, "</%s>", n.tag)
}
