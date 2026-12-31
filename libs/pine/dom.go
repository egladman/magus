package pine

// Page is the document around the roots: its custom events and its clock.
type Page interface {
	// ListenPage calls fn with the detail of each custom event named name
	// that a script dispatches on the document.
	ListenPage(name string, fn func(detail string))
	// Announce dispatches a custom event on the document. A program that
	// lists the same event hears it after the current update.
	Announce(name, detail string)
	// Now reports milliseconds since the page loaded and never runs backwards.
	Now() int
	// After calls fn once, delay milliseconds from now, and returns at once.
	// A delay below zero counts as zero.
	After(delay int, fn func())
}

// DOM is the page as the runtime drives it, its elements of type E. Browser
// backs it with the real document and Recorder with an in-memory tree.
// Every method is called from one goroutine at a time.
type DOM[E Element[E]] interface {
	Page
	// Root finds the element a program mounts into. flags holds its data-
	// attributes, keyed without the prefix. A missing element is an error.
	Root(id string) (root E, flags map[string]string, err error)
	CreateElement(tag string) E
	CreateText(content string) E
	// Listen calls fn for each event of that name under root. key is the
	// data-on-<event> value of the nearest element at or above the target;
	// an event with no such element is dropped.
	Listen(root E, event string, fn func(key string, ev Event))
	// ListenKeys calls fn for each key press on the page that no
	// data-on-keydown element under root answered. When fn reports it used
	// the press, the browser's own handling of it is cancelled.
	ListenKeys(root E, fn func(press KeyPress) bool)
	// Focus moves the keyboard focus to the first element named in ids that
	// can take it. When none can, focus stays put.
	Focus(root E, ids []string)
	// Copy puts text on the clipboard, then calls report exactly once, with
	// nil when it worked.
	Copy(text string, report func(error))
	// PreviewURL returns an address an img can load the file from.
	PreviewURL(fileID int) (string, error)
	// Upload posts the file and returns at once. It calls report for each
	// progress step, then exactly once with Done or Err set.
	Upload(req UploadRequest, report func(UploadState))
	// Send sends req to the page's own origin and returns at once. It calls
	// progress, when not nil, for each step of a file body's upload, then
	// report exactly once.
	Send(req Request, progress func(loaded, total int), report func(Response))
	// Report shows the person operating the page an error the program
	// could not answer.
	Report(err error)
}

// Element is one node of the page, taking children of its own type E. Child
// indexes count every child node.
type Element[E any] interface {
	SetAttr(name, value string)
	RemoveAttr(name string)
	SetText(content string)
	Append(child E)
	ReplaceChild(index int, child E)
	RemoveChild(index int)
}

// Event is what the page reported with a click, input, change or keydown.
// Key is the key's name, set only by a keydown. Shift and Command report keys
// held during a click or a press; Command is Meta or Control.
type Event struct {
	Value   string
	Key     string
	Checked bool
	Shift   bool
	Command bool
	Files   []File
}

// KeyPress is a key press no element answered. Typing reports focus in a
// text field, Modified a held Control, Alt or Meta. Command is Meta or
// Control without Alt. Area is the data-keys value nearest above the focus.
type KeyPress struct {
	Key      string
	Typing   bool
	Modified bool
	Shift    bool
	Command  bool
	Area     string
}

// File names a picked file. ID is the DOM's handle for PreviewURL and Upload.
type File struct {
	ID   int
	Name string
	Size int
	MIME string
}

// UploadRequest posts one file as a multipart form field.
type UploadRequest struct {
	FileID int
	URL    string
	Field  string
}

// BodyKind says what a Request's Body sends, matching pine.buzz's BodyKind.
type BodyKind int

const (
	BodyNone BodyKind = iota
	BodyJSON
	BodyFile
)

// Body is what a Request sends: Text as application/json, or the picked
// file FileID whole, typed with its MIME type.
type Body struct {
	Kind   BodyKind
	Text   string
	FileID int
}

// Request is one request to the page's own origin. URL carries the query
// already encoded.
type Request struct {
	Method string
	URL    string
	Body   Body
}

// Response is how a Request ended. Err is set when no response came;
// otherwise the rest hold what the server answered, whatever the status.
type Response struct {
	Status  int
	Body    string
	Headers map[string]string
	Err     error
}

// UploadState is one report from an upload. Status is the HTTP status, 0
// before a response arrives.
type UploadState struct {
	Loaded int
	Total  int
	Status int
	Done   bool
	Err    error
}
