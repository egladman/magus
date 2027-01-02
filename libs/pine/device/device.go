package device

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Failure is an error a person can read. Says tells them what it means for
// them. Raw is what the platform said, or nil, and is never shown. Never says
// that trying again on this device cannot help.
type Failure struct {
	Says  string
	Raw   error
	Never bool
}

func (f *Failure) Error() string { return f.Says }

func (f *Failure) Unwrap() error { return f.Raw }

// Device is what one platform can do for an app besides draw it. A nil
// ability is one the platform lacks. Every call waits for its answer and ends
// early when its ctx does, so make it away from the thread that draws. An error
// that is not a *Failure reaches a person only as words that fit any.
type Device struct {
	// Platform names the platform in an error, as in "Linux".
	Platform   string
	Net        Net
	Clock      Clock
	Clipboard  Clipboard
	Files      Files
	Kept       Kept
	Wake       Wake
	Microphone Microphone
	Sound      Sound
}

// Missing is the error for an ability d lacks, such as "the clipboard".
func (d Device) Missing(ability string) error {
	return &Failure{Says: fmt.Sprintf("%s is not available on %s", ability, d.Platform), Never: true}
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
	// Time is the time of day where the person is. Its zone is the offset in
	// force now, so it follows a trip and the change to summer time.
	Time() time.Time
	// Wait returns nil once d has passed. A d below zero counts as zero.
	Wait(ctx context.Context, d time.Duration) error
}

// Clipboard holds what a person copied.
type Clipboard interface {
	Copy(ctx context.Context, text string) error
}

// ErrClosed is what Open answers when a person picked nothing.
var ErrClosed = errors.New("the file picker was closed")

// Files lets a person hand the app a file.
type Files interface {
	// Open shows the platform's picker and reads the one file picked as text.
	// The error is ErrClosed when nothing was picked, and the one Fits gives
	// when the file is over atMost bytes. That file is named and not read.
	Open(ctx context.Context, atMost int) (Opened, error)
}

// Opened is a file a person picked and what it says.
type Opened struct {
	File File
	Text string
}

// Kept is text the app keeps on the device between runs, each under a name.
// Calls take effect in the order they were made.
type Kept interface {
	// Read answers "" when nothing is kept under name.
	Read(ctx context.Context, name string) (string, error)
	// ReadAll answers every text whose name starts with prefix, in the order
	// of their names.
	ReadAll(ctx context.Context, prefix string) ([]string, error)
	// Write keeps each text under its name, and returns once they would
	// outlive the app. An empty text forgets its name. A failed Write changes
	// nothing.
	Write(ctx context.Context, texts map[string]string) error
}

// Wake keeps the screen on.
type Wake interface {
	// Hold keeps the screen on until ctx ends, and then answers nil. An error
	// says why the screen may go off sooner.
	Hold(ctx context.Context) error
}

// Hearing is how far a Microphone has got.
type Hearing int

const (
	// Preparing comes before the microphone is on.
	Preparing Hearing = iota
	// Listening is from when the microphone is on.
	Listening
)

// Phrase is what a Microphone heard. Confidence is how sure it is that Words
// are right, between 0 and 1. Both ends stand for not knowing, since a
// recognizer with no measure of its own reports one of them.
type Phrase struct {
	Words      string
	Confidence float64
}

// Sure is p's Confidence, and false where that is not known.
func (p Phrase) Sure() (float64, bool) {
	if p.Confidence > 0 && p.Confidence < 1 {
		return p.Confidence, true
	}
	return 0, false
}

// Microphone turns speech into words on the device. It never sends the sound
// anywhere, and fails where it cannot promise that.
type Microphone interface {
	// Hear calls now as it gets ready and as the microphone turns on, and
	// heard with each finished phrase, from any goroutine. It answers nil when
	// ctx ends. An error says why it stopped sooner, such as a refusal.
	Hear(ctx context.Context, now func(Hearing), heard func(Phrase)) error
}

// Sound speaks with a voice on the device. It never sends the words anywhere,
// and fails where it cannot promise that.
type Sound interface {
	// Speak returns nil once words are said, and stops when ctx ends.
	Speak(ctx context.Context, words string) error
}

// File names a file a person picked. ID is the platform's handle for it.
type File struct {
	ID   int
	Name string
	Size int
	MIME string
}

// Fits is the error for a file over atMost bytes, and otherwise nil.
func (f File) Fits(atMost int) error {
	if f.Size <= atMost {
		return nil
	}
	return &Failure{Says: fmt.Sprintf("%s is larger than %s", f.Name, size(atMost))}
}

// size is a count of bytes as a person says it.
func size(bytes int) string {
	tenths := func(unit int) string { return strconv.FormatFloat(float64(bytes*10/unit)/10, 'f', -1, 64) }
	switch {
	case bytes >= 1e6:
		return tenths(1e6) + " MB"
	case bytes >= 1e3:
		return tenths(1e3) + " KB"
	}
	return strconv.Itoa(bytes) + " bytes"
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
