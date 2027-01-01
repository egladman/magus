package pine

import (
	"context"
	"errors"
	"strings"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/pine/device"
	"github.com/egladman/magus/libs/pine/draw"
	"github.com/stretchr/testify/suite"
)

// desk is an app with a loop of its own, which shows each program in a tile.
type desk struct {
	rec   *Recorder
	errs  []error
	tiles []*tile
}

// tile draws only a Stage.
type tile struct {
	draw.Views
	desk   *desk
	app    App
	name   string
	send   func(draw.Event)
	sign   string
	stage  draw.Stage
	draws  int
	closed bool
}

func (t *tile) Open(first draw.Start, send func(draw.Event)) error {
	t.name, t.send = first.Name, send
	return t.Draw(first.Screen)
}

func (t *tile) Draw(s draw.Screen) error {
	t.sign = s.Microphone
	t.draws++
	// A toolkit that tells of its own changes as if a person made them.
	if t.draws > 1 {
		t.press("More")
	}
	return s.Show(t)
}

func (t *tile) Stage(s draw.Stage) error {
	t.stage = s
	return nil
}

func (t *tile) List(draw.List, draw.Detail) error { return draw.Refuse("tile", "a list") }

func (t *tile) Post(fn func()) {
	t.desk.rec.Post(func() {
		if !t.closed {
			fn()
		}
	})
}

func (t *tile) begin(work func()) { t.desk.rec.begin(work) }

func (t *tile) Close() { t.closed = true }

func (t *tile) press(label string) {
	for _, a := range t.stage.Controls {
		if a.Label == label {
			t.send(draw.Event{ID: a.ID})
			return
		}
	}
}

// show runs source in a new tile, in a session of its own.
func (d *desk) show(source string, w Window) (*tile, error) {
	t := &tile{desk: d}
	w.Renderer, w.Report = t, func(err error) { d.errs = append(d.errs, err) }
	return t, start(source, WindowModule(w, d.rec.Device(), WithMounted(func(_ string, a App) { t.app = a })))
}

func start(source string, m buzz.Module) error {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithoutFileImports(), buzz.WithCollection())
	std.Register(sess)
	if err := sess.Provide(buzz.ModuleEnv{Ctx: ctx}, m); err != nil {
		return err
	}
	if err := sess.Exec(ctx, source); err != nil {
		return err
	}
	_, err := sess.CallValue(ctx, sess.GetGlobal("main"), []vm.Value{vm.ListValue(nil)})
	return err
}

type WindowSuite struct {
	suite.Suite
	desk *desk
}

func TestWindowSuite(t *testing.T) { suite.Run(t, new(WindowSuite)) }

func (s *WindowSuite) SetupTest() { s.desk = &desk{rec: NewRecorder()} }

func (s *WindowSuite) TestTwoCountersShareOneHost() {
	left, err := s.desk.show(counterSource, Window{Name: "Left"})
	s.Require().NoError(err)
	right, err := s.desk.show(counterSource, Window{Name: "Right"})
	s.Require().NoError(err)
	s.Equal([]string{"Left", "Right"}, []string{left.name, right.name})

	left.press("More")
	left.press("More")
	right.press("Fewer")
	s.Equal([]string{"2", "-1"}, []string{left.stage.Says.Text, right.stage.Says.Text})

	left.app.Close()
	left.app.Close()
	s.True(left.closed)
	left.press("More")
	right.press("Fewer")
	s.Equal([]string{"2", "-2"}, []string{left.stage.Says.Text, right.stage.Says.Text})
	s.Empty(s.desk.errs)
}

func (s *WindowSuite) TestClosingEndsWhatLasts() {
	t, err := s.desk.show(voiceSource, Window{Given: map[string]string{"show": "listening"}})
	s.Require().NoError(err)
	s.Equal("Listening", t.sign)
	t.app.Close()
	s.Error(s.desk.rec.Say(device.Phrase{Words: "leaves"}))
	s.NotContains(t.stage.Note, "leaves")
	s.False(t.app.Deliver("titled", "late"))
	s.Empty(s.desk.errs)
}

// slow is a store whose writes wait until they are let go.
type slow struct{ begun, let, wrote chan error }

func (k slow) Read(context.Context, string) (string, error) { return "", nil }

func (k slow) Write(ctx context.Context, _, _ string) error {
	k.begun <- nil
	<-k.let
	k.wrote <- ctx.Err()
	return nil
}

func (s *WindowSuite) TestClosingLetsKeptTextBeWritten() {
	kept := slow{begun: make(chan error, 1), let: make(chan error), wrote: make(chan error, 1)}
	dev := s.desk.rec.Device()
	dev.Kept = kept
	var app App
	w := Window{Renderer: &quiet{tile{desk: s.desk}}, Report: func(err error) { s.NoError(err) }}
	source := strings.Replace(counterSource, "view: view)", `view: view, first: [pine\keep("count", text: "3")])`, 1)
	s.Require().NoError(start(source, WindowModule(w, dev, WithMounted(func(_ string, a App) { app = a }))))
	<-kept.begun
	app.Close()
	close(kept.let)
	s.NoError(<-kept.wrote)
}

// quiet is a tile whose work runs as it does on a real toolkit.
type quiet struct{ tile }

func (q *quiet) begin(work func()) { go work() }

func (q *quiet) Post(func()) {}

func (s *WindowSuite) TestAPageProgramIsRefused() {
	_, err := s.desk.show(buttonsSource, Window{})
	s.ErrorContains(err, "a window shows a Screen")
}

func (s *WindowSuite) TestARendererMayRefuseAView() {
	_, err := s.desk.show(rulesSource, Window{})
	s.Require().ErrorIs(err, draw.ErrRefused)
	s.ErrorContains(err, "the tile renderer has no way to show a list")
}

func (s *WindowSuite) TestAWindowSaysWhatItLacks() {
	s.ErrorContains(start(counterSource, WindowModule(Window{}, s.desk.rec.Device())), "needs a Window with a Renderer")
	s.ErrorContains(start(counterSource, WindowModule(Window{Renderer: &tile{}}, s.desk.rec.Device())), "needs a Window with a Report")
}

func (s *WindowSuite) TestPicturesComeFromTheHost() {
	w := &window{}
	_, err := w.fetch(context.Background(), "a.png")
	s.Require().ErrorContains(err, "no Fetch")
	gone := errors.New("gone")
	w.made.Fetch = func(context.Context, string) ([]byte, error) { return nil, gone }
	_, err = w.fetch(context.Background(), "a.png")
	s.ErrorIs(err, gone)
}
