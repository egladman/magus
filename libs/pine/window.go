package pine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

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
	// Picked gets the bytes of a file a person picked, by its ID, to show one
	// before it is sent.
	Picked func(ctx context.Context, fileID int) ([]byte, error)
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
		open: func(hear func(delivery), is standing) (painter, error) {
			return &window{Renderer: w.Renderer, made: w, is: is, hear: hear, used: vm.Null}, nil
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
	is   standing
	hear func(delivery)
	read reader
	// used makes the message for each thing a person uses on the screen.
	used vm.Value
	// drawing is true while the screen changes, when what the Renderer hears
	// is its own doing.
	opened, drawing bool
	// boxes is what each field on screen holds, by id.
	boxes map[string]box
	// front hears each time a person comes back or leaves.
	front func(front bool)
	// acted hears each time a person does anything, and last is the id of what
	// they last used.
	acted func()
	last  string
}

// box is what is in a field, and how often pine has replaced it.
type box struct {
	value string
	set   int
}

// pickedFile starts the source of a picture that is a picked file.
const pickedFile = "picked:"

// fill sets Set on every Field under v, which is part of a screen about to be
// drawn, and notes what each then holds.
func (w *window) fill(v reflect.Value, next map[string]box) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			w.fill(v.Elem(), next)
		}
	case reflect.Slice:
		// A long list has no fields in its rows.
		if v.Type() == reflect.TypeFor[[]draw.Row]() {
			return
		}
		for i := range v.Len() {
			w.fill(v.Index(i), next)
		}
	case reflect.Struct:
		if f, ok := v.Addr().Interface().(*draw.Field); ok {
			b, known := w.boxes[f.ID]
			if known && b.value != f.Value {
				b.set++
			}
			b.value, f.Set = f.Value, b.set
			next[f.ID] = b
			return
		}
		for i := range v.NumField() {
			w.fill(v.Field(i), next)
		}
	}
}

func (w *window) opening() error {
	if w.opened {
		return nil
	}
	return w.show(draw.Screen{Title: w.made.Name, Opening: true})
}

func (w *window) failed() {
	if err := w.show(draw.Screen{Title: w.made.Name, Broken: "This app could not open."}); err != nil {
		w.Report(err)
	}
}

func (w *window) paint(v vm.Value, over sign, focus, others []string) ([]binding, error) {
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
	over.on(&screen)
	for _, id := range focus {
		if id != "" {
			screen.Focus = append(screen.Focus, id)
		}
	}
	if len(screen.Focus) > 0 {
		screen.FocusElse = others
	}
	boxes := map[string]box{}
	w.fill(reflect.ValueOf(&screen), boxes)
	if err := w.show(screen); err != nil {
		return nil, fmt.Errorf("drawing the screen: %w", err)
	}
	w.used, w.boxes = used, boxes
	return hosted, nil
}

func (w *window) show(s draw.Screen) error {
	w.drawing = true
	defer func() { w.drawing = false }()
	if w.opened {
		return w.Draw(s)
	}
	if err := w.Open(draw.Start{Name: w.made.Name, Screen: s, Commands: w.is.commands, Dark: w.is.dark, Fetch: w.fetch}, w.send); err != nil {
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
	if e.ID == draw.Acted {
		if w.acted != nil {
			w.acted()
		}
		return
	}
	// Nothing can be used before there is a view.
	if w.used.IsNull() {
		return
	}
	if b, ok := w.boxes[e.ID]; ok {
		b.value = e.Value
		w.boxes[e.ID] = b
	}
	w.last = e.ID
	w.hear(delivery{msg: w.used, with: vm.Null, made: true, id: e.ID, rows: e.Rows, event: Event{Value: e.Value, Checked: e.On, Files: e.Files}, used: true})
}

func (w *window) fetch(ctx context.Context, source string) ([]byte, error) {
	if number, ok := strings.CutPrefix(source, pickedFile); ok {
		id, err := strconv.Atoi(number)
		if err != nil {
			return nil, fmt.Errorf("pine: %s names no picked file: %w", source, err)
		}
		if w.made.Picked == nil {
			return nil, errors.New("pine: this Window has no Picked to get picked files with")
		}
		return w.made.Picked(ctx, id)
	}
	if w.made.Fetch == nil {
		return nil, errors.New("pine: this Window has no Fetch to get pictures with")
	}
	return w.made.Fetch(ctx, source)
}

// ListenMicrophone does nothing, since a window runs no script.
func (w *window) ListenMicrophone(func(on, asking bool)) {}

// Sign does nothing, since the screen says it in Microphone.
func (w *window) Sign(string) {}

func (w *window) Report(err error) { w.made.Report(err) }

// ListenPage does nothing. A host sends outside events with App.Deliver.
func (w *window) ListenPage(string, func(string)) {}

func (w *window) Announce(name, _ string) {
	w.Report(fmt.Errorf("pine: announce %s: a window has no page to hear it", name))
}

// PreviewURL is a source that fetch answers, since a window has no addresses.
func (w *window) PreviewURL(fileID int) (string, error) {
	return pickedFile + strconv.Itoa(fileID), nil
}

func (w *window) listen(front func(front bool), acted func()) { w.front, w.acted = front, acted }

func (w *window) on() string { return w.last }

func (w *window) under() any { return w.Renderer }
