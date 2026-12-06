package pine

import (
	"fmt"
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
	files     map[int]bool
	pending   map[int]func(UploadState)
	uploads   []UploadRequest
	errs      []error
	ops       []string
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
		files:     map[int]bool{},
		pending:   map[int]func(UploadState){},
	}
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
func (r *Recorder) Uploads() []UploadRequest { return r.uploads }

// Errors lists what the runtime reported, oldest first.
func (r *Recorder) Errors() []error { return r.errs }

// Dispatch fires event at the element selector names under the root. A
// selector is a tag, or tag[n] for the n-th such element in document order
// counting from 0. Files the event carries become known to PreviewURL and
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

func (r *Recorder) Root(id string) (Element, map[string]string, error) {
	root, ok := r.roots[id]
	if !ok {
		return nil, nil, fmt.Errorf("the page has no element with id %q", id)
	}
	return root, r.flags[id], nil
}

func (r *Recorder) CreateElement(tag string) Element {
	return &recorded{rec: r, tag: tag}
}

func (r *Recorder) CreateText(content string) Element {
	return &recorded{rec: r, text: true, content: content}
}

func (r *Recorder) Listen(root Element, event string, fn func(key string, ev Event)) {
	el := root.(*recorded)
	if r.listeners[el] == nil {
		r.listeners[el] = map[string]func(string, Event){}
	}
	r.listeners[el][event] = fn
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

func (n *recorded) Append(child Element) {
	c := child.(*recorded)
	n.log("%s append %s", n.name(), c.name())
	c.parent = n
	n.children = append(n.children, c)
}

func (n *recorded) ReplaceChild(index int, child Element) {
	c := child.(*recorded)
	n.log("%s replace %d with %s", n.name(), index, c.name())
	c.parent = n
	n.children[index] = c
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
		b.WriteString(" " + a.name + `="` + escaper.Replace(a.value) + `"`)
	}
	b.WriteString(">")
	if n.tag == "img" || n.tag == "input" {
		return
	}
	for _, c := range n.children {
		c.write(b)
	}
	b.WriteString("</" + n.tag + ">")
}
