package pine

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Recorder is a DOM held in memory, for testing a program without a
// browser. It logs each change made to the page and lets a test fire events
// and finish uploads by hand. It is not safe for concurrent use.
type Recorder struct {
	roots     map[string]*recorded
	flags     map[string]map[string]string
	listeners map[*recorded]map[string]func(string, Event)
	keys      map[*recorded]func(KeyPress) bool
	page      map[string][]func(detail string)
	announced []Announcement
	focused   []string
	copied    []string
	now       int
	timers    []timer
	files     map[int]bool
	pending   map[int]func(UploadState)
	uploads   []UploadRequest
	requests  []Request
	answers   map[int]func(Response)
	routes    map[string]Response
	steps     map[int]func(loaded, total int)
	errs      []error
	ops       []string
}

// Announcement is a custom event a program dispatched on the document.
type Announcement struct {
	Name   string
	Detail string
}

type timer struct {
	due int
	fn  func()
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
		pending:   map[int]func(UploadState){},
		answers:   map[int]func(Response){},
		routes:    map[string]Response{},
		steps:     map[int]func(loaded, total int){},
	}
}

// Handle answers every later request matching pattern with resp at once.
// pattern is "METHOD /path", matched against the URL without its query.
func (r *Recorder) Handle(pattern string, resp Response) {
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

// Uploads lists every upload started, oldest first.
func (r *Recorder) Uploads() []UploadRequest { return slices.Clone(r.uploads) }

// Requests lists every request sent, oldest first. A request's index here
// is how Respond names it; one a Handle route answered is listed too.
func (r *Recorder) Requests() []Request { return slices.Clone(r.requests) }

// Respond ends request index with resp, as the network would. It fails when
// that request has no answer pending.
func (r *Recorder) Respond(index int, resp Response) error {
	report, ok := r.answers[index]
	if !ok {
		return fmt.Errorf("pine: request %d is not waiting for a response", index)
	}
	delete(r.answers, index)
	delete(r.steps, index)
	report(resp)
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

// Advance moves the page's clock on by ms, calling each After whose delay
// ends in that time, in order. One set along the way counts too.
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
		t.fn()
	}
	r.now = target
}

// Errors lists what the runtime reported, oldest first.
func (r *Recorder) Errors() []error { return slices.Clone(r.errs) }

// Dispatch fires event at the element selector names under the root. A
// selector is a tag, tag[n] for the n-th such element in document order
// counting from 0, or #id. Files the event carries become known to PreviewURL and
// Upload. It fails when no element matches or none at or above it handles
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
			fn(key, ev)
			return nil
		}
	}
	return fmt.Errorf("pine: nothing handles %s at %q", event, selector)
}

// ReportUpload reports state for the upload of fileID, as the network
// would. It fails when no such upload is running.
func (r *Recorder) ReportUpload(fileID int, state UploadState) error {
	report, ok := r.pending[fileID]
	if !ok {
		return fmt.Errorf("pine: no upload of file %d is running", fileID)
	}
	if state.Done || state.Err != nil {
		delete(r.pending, fileID)
	}
	report(state)
	return nil
}

func (r *Recorder) Root(id string) (*recorded, map[string]string, error) {
	root, ok := r.roots[id]
	if !ok {
		return nil, nil, fmt.Errorf("the page has no element with id %q", id)
	}
	return root, r.flags[id], nil
}

func (r *Recorder) CreateElement(tag string) *recorded {
	return &recorded{rec: r, tag: tag}
}

func (r *Recorder) CreateText(content string) *recorded {
	return &recorded{rec: r, text: true, content: content}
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

func (r *Recorder) ListenPage(name string, fn func(detail string)) {
	r.page[name] = append(r.page[name], fn)
}

func (r *Recorder) Announce(name, detail string) {
	r.announced = append(r.announced, Announcement{Name: name, Detail: detail})
	for _, fn := range r.page[name] {
		fn(detail)
	}
}

func (r *Recorder) Focus(_ *recorded, ids []string) { r.focused = ids }

// Focused returns the ids the last focus effect named, first choice first. A
// recorder has no layout, so it cannot say which of them took the focus.
func (r *Recorder) Focused() []string { return slices.Clone(r.focused) }

func (r *Recorder) Copy(text string, report func(error)) {
	r.copied = append(r.copied, text)
	report(nil)
}

// Copied returns each text the program copied, in order.
func (r *Recorder) Copied() []string { return slices.Clone(r.copied) }

func (r *Recorder) Now() int { return r.now }

func (r *Recorder) After(delay int, fn func()) {
	r.timers = append(r.timers, timer{due: r.now + max(delay, 0), fn: fn})
}

func (r *Recorder) Send(req Request, progress func(loaded, total int), report func(Response)) {
	r.requests = append(r.requests, req)
	path, _, _ := strings.Cut(req.URL, "?")
	if resp, ok := r.routes[fmt.Sprintf("%s %s", req.Method, path)]; ok {
		report(resp)
		return
	}
	index := len(r.requests) - 1
	r.answers[index] = report
	if progress != nil {
		r.steps[index] = progress
	}
}

func (r *Recorder) PreviewURL(fileID int) (string, error) {
	if !r.files[fileID] {
		return "", fmt.Errorf("no file %d was picked", fileID)
	}
	return fmt.Sprintf("blob:recorder/%d", fileID), nil
}

func (r *Recorder) Upload(req UploadRequest, report func(UploadState)) {
	r.uploads = append(r.uploads, req)
	if !r.files[req.FileID] {
		report(UploadState{Err: fmt.Errorf("no file %d was picked", req.FileID)})
		return
	}
	r.pending[req.FileID] = report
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
