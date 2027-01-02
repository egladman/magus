package draw

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/egladman/magus/libs/pine/device"
)

// Renderer shows one program's screen and reports what a person uses. A host
// may show several programs, each on a Renderer of its own. All but Post
// belongs to the one thread that draws.
type Renderer interface {
	Views

	// Open shows first and returns at once. send may only be called on the
	// thread that draws, and returns after any Draw it causes. An event sent
	// while Open or Draw is running is dropped, since it is the renderer
	// hearing its own change.
	Open(first Start, send func(Event)) error

	// Draw replaces what is on screen. An id that is still there is the same
	// thing and keeps its focus, scroll and typed text. Draw never waits for
	// the person: a Sheet is opened, not run.
	Draw(s Screen) error

	// Post queues fn for the thread that draws and returns at once. Any thread
	// may call it, that one included. fn must not wait. After Close, fn is
	// dropped.
	Post(fn func())

	// Close takes the screen away. Nothing is drawn or sent after it.
	Close()
}

// Looper is the thread that draws, for an app that has none of its own. An
// editor, say, already has one, and runs there what its Renderers are posted.
type Looper interface {
	// Loop owns the thread it is called on. It blocks until the person closes
	// the last window or ctx ends.
	Loop(ctx context.Context) error
}

// Views is one method for each kind of screen. A renderer that has no way to
// draw one returns Refuse.
type Views interface {
	// Opening is the platform's own sign that an app is on its way.
	Opening() error
	Broken(says string) error
	List(l List, d Detail) error
	Home(h Home) error
	Guide(g Guide) error
	Stage(g Stage) error
}

// Command is an entry in the menus. Key is one character, or "" for none. It is
// pressed with Command on a Mac and Control elsewhere, and with Shift too when
// that is set. Send ID when it is used.
type Command struct {
	ID, Label, Key string
	Shift          bool
}

// Start is what is known before a screen opens.
type Start struct {
	Name   string
	Screen Screen
	// Commands never change. Screen.Can says which can be used.
	Commands []Command
	// Dark says the app is for a dark room. The window is then dark whatever
	// the device says, with its bars, and nothing in it is bright.
	Dark bool

	// Fetch gets a Picture's bytes. It waits, so a renderer calls it away from
	// the thread that draws and brings the answer back with Post.
	Fetch func(ctx context.Context, source string) ([]byte, error)
}

// Event is what a person used, and what it holds now. Value is the whole text
// of a field, and On whether a box is ticked. Rows is the ids of every Row now
// selected, and Files what was picked.
type Event struct {
	ID    string `draw:"needed"`
	Value string
	On    bool
	Rows  []string
	Files []device.File `buzz:"-"`
}

// Front is the ID to send when a person comes back to the window, or the
// computer wakes with it in front.
const Front = "front"

// Acted is the ID to send each time a person presses a key, points or scrolls,
// whether or not that uses anything. pine brings them a Sheet only once they
// have stopped.
const Acted = "acted"

// ErrRefused is under every error Refuse returns.
var ErrRefused = errors.New("not drawn")

// Shapes is every enum and struct a Screen or an Event leads to, each once. It
// leaves out a field tagged buzz:"-", which no program sees.
func Shapes() (enums, objects []reflect.Type) {
	seen := map[reflect.Type]bool{}
	var visit func(t reflect.Type)
	visit = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
			t = t.Elem()
		}
		if t.PkgPath() == "" || seen[t] {
			return
		}
		seen[t] = true
		if t.Kind() != reflect.Struct {
			enums = append(enums, t)
			return
		}
		objects = append(objects, t)
		for f := range t.Fields() {
			if f.Tag.Get("buzz") != "-" {
				visit(f.Type)
			}
		}
	}
	visit(reflect.TypeFor[Screen]())
	visit(reflect.TypeFor[Event]())
	return enums, objects
}

// Refuse is the error for something a renderer has no way to draw.
func Refuse(renderer, what string) error {
	return fmt.Errorf("%w: the %s renderer has no way to show %s", ErrRefused, renderer, what)
}

// Show calls the one method of v that draws the middle of s. The renderer
// draws the rest itself: Places, Actions, Period, Status, Sheet and Review.
func (s Screen) Show(v Views) error {
	switch {
	case s.Broken != "":
		return v.Broken(s.Broken)
	case s.Opening:
		return v.Opening()
	case s.Guide != nil:
		return v.Guide(*s.Guide)
	case s.Home != nil:
		return v.Home(*s.Home)
	case s.Stage != nil:
		return v.Stage(*s.Stage)
	case s.List != nil && s.Detail != nil:
		return v.List(*s.List, *s.Detail)
	}
	return errors.New("the screen shows no list with a detail, no home, no guide and no stage")
}
