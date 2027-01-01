package draw

import (
	"context"
	"errors"
	"fmt"
)

// Renderer puts one window in front of a person and reports what they use.
type Renderer interface {
	Views

	// Run shows first and blocks until the person closes the window or ctx
	// ends. It owns the thread it is called on. send may only be called there,
	// and returns after any Draw it causes. An event sent while Draw is
	// running is dropped, since it is the renderer hearing its own change.
	Run(ctx context.Context, first Start, send func(Event)) error

	// Draw replaces what is on screen. An id that is still there is the same
	// thing and keeps its focus, scroll and typed text. Draw never waits for
	// the person: a Sheet is opened, not run.
	Draw(s Screen) error

	// Post queues fn for Run's thread and returns at once. Any thread may call
	// it, Run's included. fn must not wait. Once Run has returned, fn is
	// dropped.
	Post(fn func())
}

// Views is one method for each kind of screen. A renderer that has no way to
// draw one returns Refuse.
type Views interface {
	Broken(says string) error
	List(l List, d Detail) error
	Home(h Home) error
	Guide(g Guide) error
	Stage(g Stage) error
}

// Start is what is known before a window opens.
type Start struct {
	Name   string
	Screen Screen

	// Fetch gets a Picture's bytes. It waits, so a renderer calls it away from
	// Run's thread and brings the answer back with Post.
	Fetch func(ctx context.Context, source string) ([]byte, error)
}

// Event is what a person used, and what it holds now: the whole text of a
// field, or whether a box is ticked.
type Event struct {
	ID    string `draw:"needed"`
	Value string
	On    bool
}

// ErrRefused is under every error Refuse returns.
var ErrRefused = errors.New("not drawn")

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
