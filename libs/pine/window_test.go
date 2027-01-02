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

const postSource = `import "pine";

enum Msg { pick }

object Model { picked: [str] = ["a"] }

fun update(model: Model, msg: Msg, event: pine\Event) > void { model.picked = event.rows; }

fun row(id: str, name: str) > pine\Row { return pine\Row{ id = id, name = name }; }

fun view(model: Model) > pine\Screen {
    return pine\Screen{
        title = "Post", labels = { "name": "Name" },
        list = pine\List{
            headings = pine\Headings{ name = "name" },
            parts = [pine\Part{ heading = "Now", rows = [row("a", name: "Letter"), row("b", name: "Parcel"), row("c", name: "Card")] }],
            selected = model.picked,
            selects = Msg.pick,
            empty = pine\Empty{ why = "No post." },
            detail = pine\Detail{ name = if (model.picked.len() == 1 and model.picked[0] == "a") "Letter" else model.picked.join(", ") },
        },
    };
}

fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view); }
`

// desk is an app with a loop of its own, which shows each program in a tile.
type desk struct {
	rec   *Recorder
	errs  []error
	tiles []*tile
}

// tile draws a Stage, and of a Home only what comes next.
type tile struct {
	draw.Views
	desk   *desk
	app    App
	name   string
	menus  []draw.Command
	dark   bool
	can    []string
	send   func(draw.Event)
	sign   string
	status string
	waits  string
	screen draw.Screen
	stage  draw.Stage
	list   draw.List
	detail draw.Detail
	lists  bool
	broken string
	begun  int
	focus  []string
	draws  int
	closed bool
}

func (t *tile) Open(first draw.Start, send func(draw.Event)) error {
	t.name, t.menus, t.dark, t.send = first.Name, first.Commands, first.Dark, send
	return t.Draw(first.Screen)
}

func (t *tile) Opening() error {
	t.begun++
	return nil
}

func (t *tile) Broken(says string) error {
	t.broken = says
	return nil
}

func (t *tile) Draw(s draw.Screen) error {
	t.sign, t.focus, t.status, t.waits, t.can = s.Microphone, s.Focus, s.Status.Says, s.Status.Waiting, s.Can
	t.screen = s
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

func (t *tile) Home(h draw.Home) error {
	t.stage.Controls = []draw.Action{*h.Next}
	return nil
}

func (t *tile) List(l draw.List, d draw.Detail) error {
	if !t.lists {
		return draw.Refuse("tile", "a list")
	}
	t.list, t.detail = l, d
	return nil
}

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
	t := &tile{desk: d, lists: source == postSource || source == gallerySource || strings.Contains(source, `title = "Eggs"`)}
	w.Renderer, w.Report = t, func(err error) { d.errs = append(d.errs, err) }
	return t, start(source, WindowModule(w, d.rec.Device(), WithMounted(func(_ string, a App) { t.app = a })))
}

func start(source string, m buzz.Module) error {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithoutFileImports(), buzz.WithCollection(), buzz.WithParseCache(sources))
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

func (s *WindowSuite) TestComingBackIsHeard() {
	t, err := s.desk.show(lastingSource, Window{})
	s.Require().NoError(err)
	s.Equal("nothing", t.stage.Says.Text)
	t.send(draw.Event{ID: draw.Front})
	s.Equal("back", t.stage.Says.Text)
	s.Empty(s.desk.errs)
}

func (s *WindowSuite) TestAWindowSaysWhenAPersonMovedOn() {
	t, err := s.desk.show(arrivalsSource, Window{})
	s.Require().NoError(err)
	t.press("Export")
	s.desk.rec.Advance(200)
	t.send(draw.Event{ID: draw.Acted})
	s.desk.rec.Advance(3000)
	s.Nil(t.screen.Sheet)
	s.Equal("Export Ready is waiting.", t.screen.Status.Says)

	t.send(draw.Event{ID: t.screen.Status.Opens.ID})
	s.Require().NotNil(t.screen.Sheet)
	s.Equal("cancel", t.screen.Focus[0])
}

func (s *WindowSuite) TestALateSheetComesToAWindowInTwoSteps() {
	t, err := s.desk.show(arrivalsSource, Window{})
	s.Require().NoError(err)
	t.press("Export")
	s.desk.rec.Advance(1500)
	s.Require().NotNil(t.screen.Sheet)
	s.True(t.screen.Sheet.Coming)
	s.Empty(t.screen.Focus)
	s.desk.rec.Advance(500)
	s.False(t.screen.Sheet.Coming)
	s.Equal("cancel", t.screen.Focus[0])
}

func (s *WindowSuite) TestAToolkitSelectsRows() {
	t, err := s.desk.show(postSource, Window{})
	s.Require().NoError(err)
	rows := t.list.Parts[0].Rows
	s.Require().Len(rows, 3)
	s.Equal("Letter", t.detail.Record.Name)

	t.send(draw.Event{ID: t.list.Chosen, Rows: []string{rows[2].ID, "gone", rows[1].ID}})
	s.Equal("b, c", t.detail.Record.Name)
	s.Equal(rows[2].ID, t.list.Cursor)
	s.Empty(t.focus, "the toolkit's list has the focus already")

	t.send(draw.Event{ID: t.list.Chosen, Rows: []string{rows[1].ID}})
	s.Equal("b", t.detail.Record.Name)
	s.Equal([]string{"back"}, t.focus)

	t.send(draw.Event{ID: t.list.Down})
	s.Equal("c", t.detail.Record.Name)
	s.Equal([]string{rows[2].ID}, t.focus)
	s.Empty(s.desk.errs)
}

func (s *WindowSuite) TestAWindowOpensBeforeTheFirstView() {
	t, err := s.desk.show(lastingSource, Window{Name: "Lasting"})
	s.Require().NoError(err)
	s.Equal(1, t.begun)
	s.Equal("nothing", t.stage.Says.Text)
	s.Empty(t.broken)
}

func (s *WindowSuite) TestAWindowSaysItCouldNotOpen() {
	source := strings.Replace(lastingSource, `ringing: bool = false,`, `ringing: bool = false, read: str? = null,`, 1)
	t, err := s.desk.show(strings.Replace(source, `title = "Lasting",`, `title = "Lasting {model.read!}",`, 1), Window{})
	s.Require().NoError(err)
	s.Equal("This app could not open.", t.broken)
	s.Require().NotEmpty(s.desk.errs)
	s.ErrorContains(s.desk.errs[0], "force-unwrap of null")
}

func (s *WindowSuite) TestTypedTextIsReplacedOnlyByPine() {
	t, err := s.desk.show(scannerSource, Window{Given: map[string]string{"found": "G5ZK"}})
	s.Require().NoError(err)
	ask := func() draw.Field { return *t.stage.Stack.Open.Blocks[0].Field }
	t.send(draw.Event{ID: ask().Enters})
	t.send(draw.Event{ID: ask().ID, Value: "70.50"})
	s.Equal("70.50", ask().Value)
	s.Zero(ask().Set, "a person typed it")
	t.send(draw.Event{ID: t.stage.Stack.Open.Next.ID})
	t.send(draw.Event{ID: ask().Exits})
	s.Equal("70", ask().Value)
	s.Equal(1, ask().Set)
	s.Empty(s.desk.errs)
}

func (s *WindowSuite) TestACommandDoesWhatItsButtonDoes() {
	t, err := s.desk.show(commanded(`[
		pine\command("Thin", does: Msg.ask, asks: true, key: "t"),
		pine\command("Ann", does: Msg.ann, key: "t", shift: true),
		pine\command("Stop", does: Msg.stop),
	]`), Window{})
	s.Require().NoError(err)
	s.Require().Empty(t.broken)
	s.Equal([]draw.Command{
		{ID: "command-0", Label: "Thin…", Key: "t"},
		{ID: "command-1", Label: "Ann", Key: "t", Shift: true},
		{ID: "command-2", Label: "Stop"},
	}, t.menus)
	s.Equal([]string{"command-0", "command-1"}, t.can, "no button on screen stops anything")

	t.send(draw.Event{ID: "command-0"})
	s.Empty(t.can, "a sheet covers the buttons")
	t.send(draw.Event{ID: "command-2"})
	s.Empty(t.can, "one that cannot be used does nothing")
	t.send(draw.Event{ID: "leave"})
	s.Equal([]string{"command-0", "command-1"}, t.can)
	s.Empty(s.desk.errs)
}

func (s *WindowSuite) TestACommandNeedsOneButtonThatCanBeUsed() {
	source := commanded(`[pine\command("Ann", does: Msg.ann)]`)
	button := `pine\action("Ann", does: Msg.ann),`
	can := func(buttons string) []string {
		t, err := s.desk.show(strings.Replace(source, button, buttons, 1), Window{})
		s.Require().NoError(err)
		s.Require().Empty(t.broken)
		return t.can
	}
	s.Empty(can(`pine\Action{ label = "Ann", does = Msg.ann, enabled = false },`))
	s.Empty(can(button+`pine\Action{ label = "Ann Again", does = Msg.ann, with = "b" },`), "they are about two things")
	s.Equal([]string{"command-0"}, can(button+`pine\action("Ann Again", does: Msg.ann),`))
}

func (s *WindowSuite) TestAWrongCommandIsRefused() {
	says := func(commands string) string {
		t, err := s.desk.show(commanded(commands), Window{})
		s.Require().NoError(err)
		return t.broken
	}
	s.Contains(says(`[pine\command("", does: Msg.ann)]`), "has no label")
	s.Contains(says(`[pine\command("Ann…", does: Msg.ann)]`), "say asks: true")
	s.Contains(says(`[pine\command("Ann", does: "ann")]`), "not one of this app's messages")
	s.Contains(says(`[pine\command("Ann", does: Msg.ann), pine\command("Her", does: Msg.ann)]`), "does what another one does")
	s.Contains(says(`[pine\command("Ann", does: Msg.ann, key: "F5")]`), "A key is one character")
	s.Contains(says(`[pine\command("Ann", does: Msg.ann, key: "N")]`), "Write n and say shift: true")
	s.Contains(says(`[pine\command("Ann", does: Msg.ann, key: "c")]`), "the platform uses already")
	s.Contains(says(`[pine\command("Ann", does: Msg.ann, key: "n"), pine\command("Nora", does: Msg.nora, key: "n")]`), "which another one has")
	s.Contains(says(`[pine\command("Thin", does: Msg.ask)]`), "only one says that it asks")
}

func (s *WindowSuite) TestAWindowKnowsItsRoom() {
	usual, err := s.desk.show(peopleSource, Window{})
	s.Require().NoError(err)
	s.False(usual.dark)
	dark, err := s.desk.show(strings.Replace(peopleSource, "view: view);", `view: view, room: pine\Room.dark);`, 1), Window{})
	s.Require().NoError(err)
	s.True(dark.dark)
}

// commanded is people.buzz with commands in its menus.
func commanded(commands string) string {
	return strings.Replace(peopleSource, "view: view);", "view: view, commands: "+commands+");", 1)
}

func (s *WindowSuite) TestClosingKeepsARoundOfEdits() {
	t, err := s.desk.show(gallerySource, Window{Given: map[string]string{"selected": "G5ZK"}})
	s.Require().NoError(err)
	t.send(draw.Event{ID: "change"})
	t.send(draw.Event{ID: "field-ask", Value: "129"})
	s.NotContains(t.status, "not applied")
	t.app.Close()
	s.Equal("1 change not applied", t.waits)
	s.Empty(s.desk.errs)
}

func (s *WindowSuite) TestAWindowBringsBackAnUnfinishedEdit() {
	open := Window{Given: map[string]string{"selected": "G5ZK"}}
	t, err := s.desk.show(gallerySource, open)
	s.Require().NoError(err)
	t.send(draw.Event{ID: "change"})
	t.send(draw.Event{ID: "field-ask", Value: "129"})
	t.app.Close()
	again, err := s.desk.show(gallerySource, open)
	s.Require().NoError(err)
	s.Equal("1 change not applied", again.waits)
	s.Equal("Brought back 1 change you had not applied.", again.status)
	s.Empty(s.desk.errs)
}

func (s *WindowSuite) TestTwoWindowsKeepEachOthersChanges() {
	open := Window{Given: map[string]string{"selected": "G5ZK"}}
	one, err := s.desk.show(gallerySource, open)
	s.Require().NoError(err)
	two, err := s.desk.show(gallerySource, open)
	s.Require().NoError(err)
	one.send(draw.Event{ID: "change"})
	two.send(draw.Event{ID: "change"})
	one.send(draw.Event{ID: "field-ask", Value: "129"})
	two.send(draw.Event{ID: "field-title", Value: "Work jacket"})
	one.app.Close()
	two.app.Close()
	s.Len(s.desk.rec.kept, 2)
	again, err := s.desk.show(gallerySource, open)
	s.Require().NoError(err)
	s.Equal("2 changes not applied", again.waits)
}

func (s *WindowSuite) TestPickedFilesReachTheProgram() {
	var got delivery
	w := &window{hear: func(d delivery) { got = d }}
	w.send(draw.Event{ID: "file", Files: []device.File{{ID: 3, Name: "a.txt"}}})
	s.Equal([]device.File{{ID: 3, Name: "a.txt"}}, got.event.Files)
}

// slow is a store whose writes wait until they are let go.
type slow struct{ begun, let, wrote chan error }

func (k slow) Read(context.Context, string) (string, error) { return "", nil }

func (k slow) ReadAll(context.Context, string) ([]string, error) { return nil, nil }

func (k slow) Write(ctx context.Context, _ map[string]string) error {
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

func (s *WindowSuite) TestClosingHandsOverWhatWasTyped() {
	t, err := s.desk.show(scannerSource, Window{Given: map[string]string{"found": "G5ZK"}})
	s.Require().NoError(err)
	t.send(draw.Event{ID: t.stage.Stack.Open.Blocks[0].Field.ID, Value: "72"})
	s.Empty(t.status)
	t.app.Close()
	s.Equal("G5ZK 72", t.status)
	s.Empty(s.desk.errs)
}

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
	s.Require().ErrorIs(err, gone)

	picked, err := w.PreviewURL(3)
	s.Require().NoError(err)
	_, err = w.fetch(context.Background(), picked)
	s.Require().ErrorContains(err, "no Picked")
	w.made.Picked = func(_ context.Context, id int) ([]byte, error) { return []byte{byte(id)}, nil }
	got, err := w.fetch(context.Background(), picked)
	s.Require().NoError(err)
	s.Equal([]byte{3}, got)
}
