package device

import (
	"context"
	"fmt"
	"time"
)

// Device is what one platform can do for an app besides draw it. A nil
// ability is one the platform lacks. Every call waits for its answer and ends
// early when its ctx does, so make it away from the thread that draws.
type Device struct {
	// Platform names the platform in an error, as in "Linux".
	Platform  string
	Net       Net
	Clock     Clock
	Clipboard Clipboard
}

// Missing is the error for an ability d lacks, such as "the clipboard".
func (d Device) Missing(ability string) error {
	return fmt.Errorf("%s is not available on %s", ability, d.Platform)
}

// Net sends requests to the server the app came from.
type Net interface {
	// Send answers with whatever the server said, a 404 or 500 included. An
	// error means no response came. It calls progress, when not nil, for each
	// step of a file's upload, from any goroutine and never after it returns.
	Send(ctx context.Context, req Request, progress func(loaded, total int)) (Response, error)
}

// Clock tells the time and waits.
type Clock interface {
	// Now reports milliseconds since the app started and never runs backwards.
	Now() int
	// Wait returns nil once d has passed. A d below zero counts as zero.
	Wait(ctx context.Context, d time.Duration) error
}

// Clipboard holds what a person copied.
type Clipboard interface {
	Copy(ctx context.Context, text string) error
}

// File names a file a person picked. ID is the platform's handle for it.
type File struct {
	ID   int
	Name string
	Size int
	MIME string
}

// BodyKind says what a Request's Body sends.
type BodyKind int

const (
	BodyNone BodyKind = iota
	// BodyJSON sends Text as application/json.
	BodyJSON
	// BodyFile sends the picked file FileID whole, typed with its MIME type.
	BodyFile
	// BodyForm sends the picked file FileID as the multipart form field Field.
	BodyForm
)

// Body is what a Request sends. Kind says which of the other fields count.
type Body struct {
	Kind   BodyKind
	Text   string
	FileID int
	Field  string
}

// Request is one request. URL carries the query already encoded.
type Request struct {
	Method string
	URL    string
	Body   Body
}

// Response is what the server answered. Header names are lowercase.
type Response struct {
	Status  int
	Body    string
	Headers map[string]string
}
