package pine

import (
	"context"
	"errors"
	"fmt"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/pine/device"
	"github.com/egladman/magus/libs/pine/draw"
)

// Window is where a program is shown outside a browser. Renderer and Report
// are needed.
type Window struct {
	// Name is the app's own name.
	Name     string
	Renderer draw.Renderer
	// Given is what pine\given answers.
	Given map[string]string
	// Fetch gets a picture's bytes. Without one, every picture fails.
	Fetch func(ctx context.Context, source string) ([]byte, error)
	// Report takes an error the program could not answer.
	Report func(error)
}

// WindowModule is Module for a program a Renderer draws. Everything that runs
// the program stays on the thread that draws. An app with a loop of its own
// makes one for each program it shows, each with its own session and Renderer.
func WindowModule(w Window, dev device.Device, opts ...Option) buzz.Module {
	to := showing{
		given: func(key string) (string, bool) {
			value, ok := w.Given[key]
			return value, ok
		},
		open: func(hear func(delivery)) (painter, error) {
			return &window{Renderer: w.Renderer, made: w, hear: hear}, nil
		},
	}
	switch {
	case w.Renderer == nil:
		to.lacks = "a Window with a Renderer"
	case w.Report == nil:
		to.lacks = "a Window with a Report"
	}
	return module(to, dev, opts)
}

// window is a program shown by a Renderer.
type window struct {
	draw.Renderer
	made Window
	hear func(delivery)
	read reader
	// used makes the message for each thing a person uses on the screen.
	used vm.Value
	// drawing is true while the screen changes, when what the Renderer hears
	// is its own doing.
	opened, drawing bool
	// front hears each time a person comes back or leaves.
	front func(front bool)
}

func (w *window) paint(v vm.Value, sign string, focus []string) ([]binding, error) {
	f := fields(v)
	if _, ok := f["screen"]; !ok {
		return nil, errors.New("pine: a window shows a Screen, and this view is elements for a page")
	}
	screen, used, err := w.read.screen(v)
	if err != nil {
		return nil, err
	}
	hosted, err := bindings("hosted", f["hosted"])
	if err != nil {
		return nil, err
	}
	screen.Microphone = sign
	for _, id := range focus {
		if id != "" {
			screen.Focus = append(screen.Focus, id)
		}
	}
	if err := w.show(screen); err != nil {
		return nil, fmt.Errorf("drawing the screen: %w", err)
	}
	w.used = used
	return hosted, nil
}

func (w *window) show(s draw.Screen) error {
	w.drawing = true
	defer func() { w.drawing = false }()
	if w.opened {
		return w.Draw(s)
	}
	if err := w.Open(draw.Start{Name: w.made.Name, Screen: s, Fetch: w.fetch}, w.send); err != nil {
		return err
	}
	w.opened = true
	return nil
}

func (w *window) send(e draw.Event) {
	if w.drawing {
		return
	}
	if e.ID == draw.Front {
		if w.front != nil {
			w.front(true)
		}
		return
	}
	w.hear(delivery{msg: w.used, with: vm.Null, made: true, id: e.ID, rows: e.Rows, event: Event{Value: e.Value, Checked: e.On, Files: e.Files}})
}

func (w *window) fetch(ctx context.Context, source string) ([]byte, error) {
	if w.made.Fetch == nil {
		return nil, errors.New("pine: this Window has no Fetch to get pictures with")
	}
	return w.made.Fetch(ctx, source)
}

// Sign does nothing, since the screen says it in Microphone.
func (w *window) Sign(string) {}

func (w *window) Report(err error) { w.made.Report(err) }

// ListenPage does nothing. A host sends outside events with App.Deliver.
func (w *window) ListenPage(string, func(string)) {}

func (w *window) Announce(name, _ string) {
	w.Report(fmt.Errorf("pine: announce %s: a window has no page to hear it", name))
}

func (w *window) PreviewURL(int) (string, error) {
	return "", errors.New("pine: a window has no address for a file")
}

func (w *window) listen(front func(front bool)) { w.front = front }

func (w *window) under() any { return w.Renderer }
