package pine

import "github.com/egladman/magus/libs/pine/device"

// Page is the document around the roots, as its custom events reach it.
type Page interface {
	// ListenPage calls fn with the detail of each custom event named name
	// that a script dispatches on the document.
	ListenPage(name string, fn func(detail string))
	// Announce dispatches a custom event on the document. A program that
	// lists the same event hears it after the current update.
	Announce(name, detail string)
}

// DOM is the page as the runtime drives it, its elements of type E. Browser
// backs it with the real document and Recorder with an in-memory tree.
// Every method but Post is called from one goroutine at a time.
type DOM[E Element[E]] interface {
	Page
	// Post queues fn for the goroutine that drives the page and returns at
	// once. Any goroutine may call it. Functions run in the order posted.
	Post(fn func())
	// Root finds the element a program mounts into and empties it. flags holds
	// its data- attributes, keyed without the prefix. A missing element is an
	// error.
	Root(id string) (root E, flags map[string]string, err error)
	// Build makes a new part of the page from steps, a JSON list. An element
	// is its tag, how many attributes it has, each name and value, how many
	// children it has, and each child. A text is "" and what it says.
	Build(steps string) E
	// Listen calls fn for each event of that name under root. key is the
	// data-on-<event> value of the nearest element at or above the target;
	// an event with no such element is dropped.
	Listen(root E, event string, fn func(key string, ev Event))
	// ListenKeys calls fn for each key press on the page that no
	// data-on-keydown element under root answered. When fn reports it used
	// the press, the browser's own handling of it is cancelled.
	ListenKeys(root E, fn func(press KeyPress) bool)
	// ListenFront calls fn each time a person comes back to the page after it
	// was out of sight.
	ListenFront(fn func(front bool))
	// ListenActs calls fn each time a person presses a key, points or scrolls,
	// whether or not anything on the page answers.
	ListenActs(fn func())
	// Active is the id of the element in root that has the keyboard focus. It
	// is "" when none has, or when the one that has it cannot be used.
	Active(root E) string
	// Focus moves the keyboard focus to the first element named in ids that
	// can take it. When none can, focus stays put, or goes to the first of
	// others that can take it if nothing in root has it.
	Focus(root E, ids, others []string)
	// Sign puts words before the page's title, in place of the last ones. ""
	// takes them away.
	Sign(words string)
	// ListenMicrophone calls fn when a script on the page starts asking for the
	// microphone, has it, and has let go of all of it. Calling this is what lets
	// scripts have it at all, so the sign has to be ready.
	ListenMicrophone(fn func(on, asking bool))
	// Dim makes the page, and the browser's own bars, fit for a dark room. It
	// is called once, before anything is drawn.
	Dim()
	// PreviewURL returns an address an img can load the file from.
	PreviewURL(fileID int) (string, error)
	// Report shows the person operating the page an error the program
	// could not answer.
	Report(err error)
}

// Element is one node of the page, taking children of its own type E. Child
// indexes count every child node.
type Element[E any] interface {
	Child(index int) E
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
	Files   []device.File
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
