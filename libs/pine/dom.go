package pine

// DOM is the page as the runtime drives it, its elements of type E. Browser
// backs it with the real document and Recorder with an in-memory tree.
// Every method is called from one goroutine at a time.
type DOM[E Element[E]] interface {
	// Root finds the element a program mounts into. flags holds its data-
	// attributes, keyed without the prefix. A missing element is an error.
	Root(id string) (root E, flags map[string]string, err error)
	CreateElement(tag string) E
	CreateText(content string) E
	// Listen calls fn for each event of that name under root. key is the
	// data-on-<event> value of the nearest element at or above the target;
	// an event with no such element is dropped.
	Listen(root E, event string, fn func(key string, ev Event))
	// PreviewURL returns an address an img can load the file from.
	PreviewURL(fileID int) (string, error)
	// Upload posts the file and returns at once. It calls report for each
	// progress step, then exactly once with Done or Err set.
	Upload(req UploadRequest, report func(UploadState))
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

// Event is what the page reported with a click, input or change.
type Event struct {
	Value   string
	Checked bool
	Files   []File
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

// UploadState is one report from an upload. Status is the HTTP status, 0
// before a response arrives.
type UploadState struct {
	Loaded int
	Total  int
	Status int
	Done   bool
	Err    error
}
