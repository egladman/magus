package pine

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"
	"time"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/std"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/pine/device"
	"github.com/stretchr/testify/suite"
)

//go:embed gallery/counter.buzz
var counterSource string

//go:embed gallery/player.buzz
var playerSource string

//go:embed gallery/captions.buzz
var captionsSource string

//go:embed gallery/voice.buzz
var voiceSource string

const lastingSource = `import "pine";
import "result";

enum Msg { recalled, keep, forget, copy, open, opened, returned, start, stop, rang }

// Bell answers twice and goes on until it is stopped.
object<pine\Runner, pine\StoppableWork> Bell {
    stops: {str: int},

    fun run(answer: fun (got: result\Result::<str>) > void) > void {
        answer(result\ok::<str>("once"));
        answer(result\ok::<str>("twice"));
    }

    fun stop() > void { this.stops["bell"] = (this.stops["bell"] ?? 0) + 1; }
}

object Model {
    says: str = "nothing",
    ringing: bool = false,
    stops: {str: int},
}

fun update(model: Model, msg: Msg, event: pine\Event) > [pine\Work]? {
    match (msg) {
        .recalled -> { if (event.value != "") { model.says = event.value; } },
        .keep -> { return [pine\keep("note", text: "milk")]; },
        .forget -> { return [pine\keep("note", text: "")]; },
        .copy -> { return [pine\copy("milk")]; },
        .open -> { return [pine\open(atMost: 10, then: Msg.opened)]; },
        .opened -> { model.says = "{event.file!.name}: {event.text().error?.message ?? event.value}"; },
        .returned -> { model.says = "back"; },
        .start -> { model.ringing = true; },
        .stop -> { model.ringing = false; },
        .rang -> { model.says = "ringing {event.value}"; },
    }
    return null;
}

fun view(model: Model) > pine\Screen {
    final during = mut [pine\front(Msg.returned)];
    if (model.ringing) { during.append(pine\start(Bell{ stops = model.stops }, then: Msg.rang)); }
    return pine\Screen{
        title = "Lasting",
        stage = pine\Stage{
            says = model.says,
            note = "the bell stopped {model.stops["bell"] ?? 0} time",
            controls = [
                pine\action("Keep", does: Msg.keep),
                pine\action("Forget", does: Msg.forget),
                pine\action("Copy", does: Msg.copy),
                pine\action("Open", does: Msg.open),
                if (model.ringing) pine\action("Stop", does: Msg.stop) else pine\action("Start", does: Msg.start),
            ],
        },
        during = during,
    };
}

fun main() > void {
    pine\run(mut Model{ stops = mut {<str: int>} }, messages: Msg, update: update, view: view, first: [pine\recall("note", then: Msg.recalled)]);
}
`

const buttonsSource = `import "pine";
import "pine/element";

enum Msg { fewer, more }

object Model { count: int = 0 }

fun update(model: Model, msg: Msg) > void {
    match (msg) {
        .fewer -> { model.count = model.count - 1; },
        .more -> { model.count = model.count + 1; },
    }
}

fun view(model: Model) > element\Node {
    return element\div([], children: [
        element\button([], click: Msg.fewer, children: [element\text("-")]),
        element\text("{model.count}"),
        element\button([], click: Msg.more, children: [element\text("+")]),
    ]);
}

fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view); }
`

const formSource = `import "pine";
import "pine/element";

enum Msg { named, agreed }

object Model {
    name: str = "",
    agreed: bool = false,
}

fun update(model: Model, msg: Msg, event: pine\Event) > void {
    match (msg) {
        .named -> { model.name = event.value; },
        .agreed -> { model.agreed = event.checked; },
    }
}

fun view(model: Model) > element\Node {
    final box = element\on(
        element\element("input", attrs: [element\attr("type", value: "checkbox")], children: []),
        event: element\On.change,
        msg: Msg.agreed,
    );
    final rows = mut [
        element\textInput("Name", attrs: [element\attr("id", value: "name")], value: model.name, input: Msg.named),
        element\label([], children: [box, element\text("Agree")]),
    ];
    if (model.agreed) {
        rows.append(element\image("/hello.png", alt: "Hello {model.name}"));
    }
    return element\list([], items: rows);
}

fun main() > void { pine\run(mut Model{ name = pine\given("name") ?? "" }, messages: Msg, update: update, view: view); }
`

//go:embed gallery/jobs.buzz
var jobsSource string

//go:embed gallery/arrivals.buzz
var arrivalsSource string

//go:embed gallery/scanner.buzz
var scannerSource string

//go:embed gallery/words.buzz
var wordsSource string

//go:embed gallery/capture.buzz
var captureSource string

const loaderSource = `import "pine";
import "pine/element";

enum Msg { loaded, saved, save, skip, typed, keyed, picked, sent, step }

object Model {
    name: str = "",
    draft: str = "",
    status: str = "Loading.",
    skipped: int = 0,
    sent: int = 0,
}

fun update(model: Model, msg: Msg, event: pine\Event) > [pine\Work]? {
    if (event.error -> err) {
        model.status = "Offline: {err.message}";
        return null;
    }
    match (msg) {
        .loaded -> {
            final doc = event.json();
            if (doc.error -> err) {
                model.status = "Bad answer: {event.refusal()?.map()?["error"]?.stringValue() ?? err.message}";
            } else {
                model.name = doc.value!.map()?["name"]?.stringValue() ?? "";
                model.draft = model.name;
                model.status = "Loaded {event.response!.status}.";
            }
        },
        .typed -> { model.draft = event.value; },
        .keyed -> { if (event.key == "Escape") { model.draft = model.name; } },
        .save -> { return [pine\send("PATCH", to: "/v1/items/1", body: { "name": model.draft }, query: { "request_id": "r1" }, then: Msg.saved)]; },
        .saved -> {
            model.name = model.draft;
            model.status = "Saved {event.response!.status}.";
        },
        .skip -> { model.skipped = model.skipped + 1; },
        .picked -> { return [pine\send("POST", to: "/v1/items/1/photos", body: event.pictures[0], query: { "shot": "front" }, then: Msg.sent, progress: Msg.step)]; },
        .step -> { model.status = "Sending {event.loaded} of {event.total}."; },
        .sent -> {
            model.sent = model.sent + 1;
            model.status = "Sent.";
        },
    }
    return null;
}

fun view(model: Model) > element\Node {
    final field = element\on(element\textInput("Name", attrs: [], value: model.draft, input: Msg.typed), event: element\On.keydown, msg: Msg.keyed);
    return element\page(element\div([], children: [
        field,
        element\fileInput("Photo", attrs: [], accept: "image/*", capture: element\Capture.environment, picked: Msg.picked),
        element\status([element\text(model.status)]),
        element\text("Skipped {model.skipped}."),
    ]), keys: [element\key("Enter", msg: Msg.save), element\key("s", msg: Msg.skip)]);
}

fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view, first: [pine\get("/v1/items/1", then: Msg.loaded)]); }
`

const rulesSource = `import "pine";

enum Msg { pick, one, two, three, four, gone }

object Model { gone: bool = false }

fun update(model: Model, msg: Msg) > void { if (msg == Msg.gone) { model.gone = true; } }

fun view(model: Model) > pine\Screen {
    final row = pine\Row{ id = "a", name = "Letter", next = "To send", due = true };
    return pine\Screen{
        title = "Post", labels = { "name": "Name", "next": "Next" },
        list = pine\List{
            headings = pine\Headings{ name = "name", next = "next" },
            parts = [pine\Part{ heading = "Now", rows = if (model.gone) [] else [row] }],
            selected = if (model.gone) [] else ["a"],
            selects = Msg.pick,
            empty = pine\Empty{ why = "No post." },
            detail = pine\Detail{
                name = "Letter",
                actions = [
                    pine\needed("Send", does: Msg.one),
                    pine\action("Archive", does: Msg.two),
                    pine\remove("Delete", does: Msg.gone, undo: null),
                ],
            },
        },
    };
}

fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view); }
`

const peopleSource = `import "pine";

enum Msg { pick, stage, apply, ann, nora, leave, take, mine, ask, stop, toss, saved, old }

object Model {
    who: str? = null,
    price: str = "4",
    staged: [pine\Change] = [],
    asking: bool = false,
    tosses: int = 0,
    picked: [str] = ["a"],
    // old is the price an app's own server had waiting, and heard what saves said.
    old: str,
    heard: [str] = [],
}

fun older(price: str) > [pine\Change] {
    return if (price == "") [] else [pine\Change{ row = "a", name = "A dozen", field = "price", kind = pine\Kind.number, was = "4", now = price }];
}

fun update(model: Model, msg: Msg, event: pine\Event) > [pine\Work]? {
    match (msg) {
        .pick -> { model.picked = event.rows; },
        .stage -> { model.staged = event.staged; },
        .apply -> { model.price = event.staged[0].now; model.staged = []; },
        .ann -> { model.who = "Ann"; model.staged = older(model.old); },
        .old -> { model.staged = older(event.value); },
        .saved -> {
            final prices = mut [<str>];
            foreach (c in event.staged) { prices.append(c.now); }
            model.heard = model.heard + [if (event.error -> e) "not saved, {e.message}" else "saved [{prices.join(" ")}]"];
        },
        .nora -> { model.who = "Nora"; model.staged = []; },
        .leave -> { model.who = null; model.staged = []; },
        // The last person's changes stay, which pine refuses.
        .take -> { model.who = "Nora"; },
        .ask -> { model.asking = true; },
        .stop -> { model.asking = false; },
        // The first is refused, the second leaves the record and the third
        // takes it away.
        .toss -> {
            model.tosses = model.tosses + 1;
            model.asking = model.tosses == 1;
            if (model.tosses == 3) { model.picked = []; }
        },
        .mine -> { return [pine\keep("pine:waiting", text: "no")]; },
    }
    return null;
}

fun view(model: Model) > pine\Screen {
    return pine\Screen{
        title = "Eggs", labels = { "name": "Name", "price": "Price" },
        edits = if (model.who -> who) pine\Edits{
            who = who, staged = model.staged, stages = Msg.stage, applies = Msg.apply, saves = Msg.saved,
            value = fun (_: str, field: str) > str? => if (field == "price") model.price else null,
        } else null,
        sheet = if (model.asking) pine\Sheet{
            title = "Toss One?", problem = if (model.tosses == 1) "Pick an egg first." else "", cancels = Msg.stop,
            answer = pine\Action{ label = "Toss", does = Msg.toss, tone = pine\Tone.destructive },
        } else null,
        hosted = [pine\hosted("old", msg: Msg.old)],
        list = pine\List{
            headings = pine\Headings{ name = "name" },
            parts = [pine\Part{ heading = "Now", rows = [pine\Row{ id = "a", name = "A dozen" }] }],
            selected = model.picked,
            selects = Msg.pick,
            detail = pine\Detail{
                name = "A dozen",
                groups = [pine\Group{ heading = "", blocks = [pine\field("price", value: model.price)], note = "Heard: {model.heard.join(", ")}." }],
                actions = [
                    pine\action("Ann", does: Msg.ann),
                    pine\action("Nora", does: Msg.nora),
                    pine\action("Leave", does: Msg.leave),
                    pine\action("Take", does: Msg.take),
                    pine\action("Mine", does: Msg.mine),
                    pine\action("Thin", does: Msg.ask, asks: true),
                ],
            },
        },
    };
}

fun main() > void { pine\run(mut Model{ old = pine\given("old") ?? "" }, messages: Msg, update: update, view: view); }
`

const clockSource = `import "pine";
import "pine/element";

enum Msg { ticked, looked, reset, heard, muted }

object Model {
    ticks: int = 0,
    at: int = 0,
    heard: str = "none",
    listening: bool = true,
}

// tick is long enough for the VM to check its limit along the way.
fun tick(model: Model) > void {
    foreach (_ in 0..2000) {
        model.ticks = model.ticks + 1;
    }
    model.ticks = model.ticks - 1999;
}

fun update(model: Model, msg: Msg, event: pine\Event) > [pine\Work]? {
    model.at = event.at;
    match (msg) {
        .ticked -> {
            tick(model);
            return [pine\after(250, then: Msg.ticked)];
        },
        .reset -> {
            model.heard = "none";
            return [pine\announce("clock:reset", detail: "now")];
        },
        .heard -> { model.heard = event.value; },
        .muted -> { model.listening = false; },
        .looked -> {},
    }
    return null;
}

fun view(model: Model) > element\Node {
    return element\page(element\div([], children: [
        element\status([element\text("{model.ticks} at {model.at}, heard {model.heard}.")]),
        element\button([], click: Msg.looked, children: [element\text("Look")]),
        element\button([], click: Msg.reset, children: [element\text("Reset")]),
        element\button([], click: Msg.muted, children: [element\text("Mute")]),
    ]), hosted: if (model.listening) [pine\hosted("clock:set", msg: Msg.heard)] else []);
}

fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view, first: [pine\after(100, then: Msg.ticked)]); }
`

//go:embed gallery/gallery.buzz
var gallerySource string

const shelfSource = `namespace shelf;

import "pine";
import "result";

extern fun ShelfAsk(does: str, name: str, text: str, answer: any) > void;

fun ask(does: str, name: str, text: str, answer: fun (got: result\Result::<str>) > void) > void {
    ShelfAsk(does, name: name, text: text, answer: fun (value: str, failure: str) > void {
        answer(if (failure != "") result\fail::<str>(failure) else result\ok::<str>(value));
    });
}

export object<pine\Runner> Read {
    name: str,

    fun run(answer: fun (got: result\Result::<str>) > void) > void {
        ask("read", name: this.name, text: "", answer: answer);
    }
}

export object<pine\Runner> Write {
    name: str,
    text: str,

    fun run(answer: fun (got: result\Result::<str>) > void) > void {
        ask("write", name: this.name, text: this.text, answer: answer);
    }
}

export object<pine\Runner> Break {
    fun run(answer: fun (got: result\Result::<str>) > void) > void {
        ask("break", name: "", text: "", answer: answer);
    }
}

export object<pine\Runner> Instant {
    fun run(answer: fun (got: result\Result::<str>) > void) > void {
        answer(result\ok::<str>("at once"));
    }
}
`

const keeperSource = `import "pine";
import "pine/element";
import "shelf";

enum Msg { save, saveLong, fall, instant, read, wrote }

object Model {
    said: str = "opening",
    answers: int = 0,
}

fun open() > pine\Work { return pine\start(shelf\Read{ name = "note" }, then: Msg.read); }

fun write(text: str) > pine\Work { return pine\start(shelf\Write{ name = "note", text = text }, then: Msg.wrote); }

fun update(model: Model, msg: Msg, event: pine\Event) > [pine\Work]? {
    if (msg == Msg.save) { return [write("eggs")]; }
    if (msg == Msg.saveLong) { return [write("a long list")]; }
    if (msg == Msg.fall) { return [pine\start(shelf\Break{}, then: Msg.read), open()]; }
    if (msg == Msg.instant) { return [pine\start(shelf\Instant{}, then: Msg.read)]; }
    model.answers = model.answers + 1;
    final got = event.text();
    if (got.error -> err) {
        model.said = "failed: {err.message}";
        return null;
    }
    model.said = if (msg == Msg.read) "read {got.value!}" else "wrote";
    return null;
}

fun press(label: str, msg: Msg) > element\Node { return element\button([], click: msg, children: [element\text(label)]); }

fun view(model: Model) > element\Node {
    return element\div([], children: [
        element\status([element\text("{model.said}, answers {model.answers}")]),
        press("Save", msg: Msg.save),
        press("Save a Long One", msg: Msg.saveLong),
        press("Break", msg: Msg.fall),
        press("Read at Once", msg: Msg.instant),
    ]);
}

fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view, first: [open()]); }
`

const faultySource = `import "pine";
import "pine/element";

enum Msg { ok, broken, stuck, hidden }

object Model {
    count: int = 0,
    hidden: bool = false,
}

fun update(model: Model, msg: Msg) > void {
    model.count = model.count + 1;
    model.hidden = msg == Msg.hidden;
    if (msg == Msg.broken) {
        model.count = [1, 2][5];
    }
    while (msg == Msg.stuck) {
        model.count = 0;
    }
}

fun view(model: Model) > element\Node {
    final shown = if (model.hidden) [1, 2][5] else model.count;
    return element\div([], children: [
        element\button([], click: Msg.ok, children: [element\text("count {shown}")]),
        element\button([], click: Msg.broken, children: [element\text("Break update")]),
        element\button([], click: Msg.stuck, children: [element\text("Hang update")]),
        element\button([], click: Msg.hidden, children: [element\text("Break view")]),
    ]);
}

fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view); }
`

var backPhoto = device.File{ID: 7, Name: "back.jpg", Size: 100, MIME: "image/jpeg"}

type ProgramSuite struct {
	suite.Suite
	rec  *Recorder
	dev  device.Device
	opts []Option
	// beside are the modules a program gets as well as pine.
	beside []buzz.Module
}

func TestProgramSuite(t *testing.T) {
	suite.Run(t, new(ProgramSuite))
}

func (s *ProgramSuite) SetupTest() {
	s.rec = NewRecorder()
	s.dev = s.rec.Device()
	s.opts = nil
}

// sources lets every test's session read pine's own source once.
var sources = buzz.NewParseCache(64 << 20)

// run executes a program and returns what its main raised.
func (s *ProgramSuite) run(source string) error {
	ctx := context.Background()
	sess := buzz.NewSession(ctx, buzz.WithoutFileImports(), buzz.WithCollection(), buzz.WithParseCache(sources))
	std.Register(sess)
	s.Require().NoError(sess.Provide(buzz.ModuleEnv{Ctx: ctx}, append([]buzz.Module{Module(s.rec, s.dev, s.opts...)}, s.beside...)...))
	s.Require().NoError(sess.Exec(ctx, source))
	_, err := sess.CallValue(ctx, sess.GetGlobal("main"), []vm.Value{vm.ListValue(nil)})
	return err
}

func (s *ProgramSuite) mount(source string) {
	s.mountWith(source, nil)
}

func (s *ProgramSuite) mountWith(source string, flags map[string]string) {
	s.rec.AddRoot("app", flags)
	s.Require().NoError(s.run(source))
	s.rec.Ops()
}

func (s *ProgramSuite) mountCapture() {
	s.mountWith(captureSource, map[string]string{"upload-url": "/items/42/photos"})
}

func (s *ProgramSuite) click(selector string) {
	s.Require().NoError(s.rec.Dispatch("app", selector, "click", Event{}))
}

func (s *ProgramSuite) pickBack() {
	s.Require().NoError(s.rec.Dispatch("app", "input[1]", "change", Event{Files: []device.File{backPhoto}}))
}

func (s *ProgramSuite) TestCounterDrawsItsFirstView() {
	s.mount(buttonsSource)

	s.Equal(
		`<div><button type="button" data-on-click="0.0">-</button>0<button type="button" data-on-click="0.2">+</button></div>`,
		s.rec.HTML("app"),
	)
}

func (s *ProgramSuite) TestCounterClickChangesOnlyTheCount() {
	s.mount(buttonsSource)

	s.click("button[1]")
	s.click("button[1]")
	s.click("button[0]")

	s.Equal([]string{`text = "1"`, `text = "2"`, `text = "1"`}, s.rec.Ops())
	s.Contains(s.rec.HTML("app"), `</button>1<button`)
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestRunFailsWithoutItsRoot() {
	s.Require().ErrorContains(s.run(buttonsSource), `the page has no element with id "app"`)
}

func (s *ProgramSuite) TestAViewAnswersAScreenOrANode() {
	s.rec.AddRoot("app", nil)
	err := s.run(`import "pine";
enum Msg { one }
object Odd {}
fun update(_: Odd, _: Msg) > void {}
fun view(_: Odd) > Odd { return Odd{}; }
fun main() > void { pine\run(mut Odd{}, messages: Msg, update: update, view: view); }`)
	s.ErrorContains(err, "view returned a value that is not a Screen or a Node")
}

func (s *ProgramSuite) TestTheCounterCounts() {
	s.mount(counterSource)
	s.hit("act-stage-More", Event{})
	s.hit("act-stage-More", Event{})
	s.Contains(s.rec.HTML("app"), `<p class="says short">2</p>`)
	s.hit("act-stage-Fewer", Event{})
	s.Contains(s.rec.HTML("app"), `<p class="says short">1</p>`)
	s.Contains(s.rec.HTML("app"), `<p class="heard" role="status">1</p>`)
}

// other is a message of an enum the programs in these tests do not run with.
const other = `pine\Tone.quiet`

func (s *ProgramSuite) TestAButtonWithAnotherAppsMessageIsNamed() {
	s.Contains(s.broken(`"Archive", does: Msg.two`, `"Archive", does: `+other), "Archive sends Tone.quiet, which is not one of this app's messages.")
	s.Contains(s.broken(`"Archive", does: Msg.two`, `"Archive", does: "two"`), "Archive sends two, which is not one of this app's messages.")
	s.Contains(s.broken(`undo: null`, `undo: `+other), "Undo after Delete sends Tone.quiet,")
}

func (s *ProgramSuite) TestEveryPlaceAMessageCanBeIsChecked() {
	s.Contains(s.broken(`selects = Msg.pick`, `selects = `+other), "Selecting a row sends Tone.quiet,")
	s.Contains(s.broken(`title = "Post",`, `title = "Post", went = `+other+`,`), "A place sends Tone.quiet,")
	s.Contains(s.broken(`title = "Post",`, `title = "Post", hosted = [pine\hosted("rang", msg: `+other+`)],`), "The event rang sends Tone.quiet,")
	s.Contains(s.broken(`title = "Post",`, `title = "Post", period = pine\Period{ name = "May", moves = `+other+`, later = 6 },`), "The period May sends Tone.quiet,")
	s.Contains(s.broken(`title = "Post",`, `title = "Post", sheet = pine\Sheet{ title = "Read", answer = pine\action("Close", does: Msg.three), backs = `+other+`, cancels = Msg.two },`), "Back sends Tone.quiet,")
}

func (s *ProgramSuite) TestWorkThatAnswersWithAnotherAppsMessageIsNamed() {
	s.mount(strings.Replace(rulesSource, `view: view)`, `view: view, first: [pine\after(1, then: `+other+`)])`, 1))
	s.Contains(s.rec.HTML("app"), "The work to after answers with Tone.quiet, which is not one of this app's messages.")
}

func (s *ProgramSuite) TestANodesMessageIsCheckedWhenItArrives() {
	s.mount(strings.Replace(buttonsSource, `click: Msg.more`, `click: `+other, 1))
	s.NotContains(s.rec.HTML("app"), "is not one of")
	s.click("button[1]")
	s.Contains(s.rec.HTML("app"), "The page sent Tone.quiet, which is not one of this app's messages.")
}

func (s *ProgramSuite) TestAnUpdateThatReturnsSomethingElseIsNamed() {
	s.mount(strings.Replace(buttonsSource, `fun update(model: Model, msg: Msg) > void {`, `fun update(_: Model, _: Msg) > int { return 3; }
fun unused(model: Model, msg: Msg) > void {`, 1))
	s.click("button[1]")
	s.Contains(s.rec.HTML("app"), `update returned something that is not a list of pine\Work.`)
}

func (s *ProgramSuite) TestAModelThatCannotChangeIsRefusedAtTheStart() {
	for _, model := range []string{"Model{}", "0", "null"} {
		err := s.run(strings.Replace(counterSource, "mut Model{}", model, 1))
		s.ErrorContains(err, "run was given a model that cannot change, so write mut Model{ … } there", model)
	}
}

func (s *ProgramSuite) TestARequestThatCannotBeSentSaysWhy() {
	returning := func(work string) string {
		return strings.Replace(buttonsSource, `fun update(model: Model, msg: Msg) > void {`, `fun update(_: Model, _: Msg) > [pine\Work] { return [`+work+`]; }
fun unused(model: Model, msg: Msg) > void {`, 1)
	}
	s.mount(returning(`pine\send("PATHC", to: "/a", then: Msg.more)`))
	s.click("button[1]")
	s.Require().Len(s.rec.Errors(), 1)
	s.ErrorContains(s.rec.Errors()[0], `a request to /a has the method "PATHC", want one of GET, POST`)
	s.mount(returning(`pine\send("POST", to: "/a", field: "photo", then: Msg.more)`))
	s.click("button[1]")
	s.Require().Len(s.rec.Errors(), 2)
	s.ErrorContains(s.rec.Errors()[1], "a request to /a names the form field photo and carries no File")
}

// scans starts the scanner with codes found, the last of them open.
func (s *ProgramSuite) scans(codes string) {
	s.rec.AddRoot("app", map[string]string{"found": codes})
	s.Require().NoError(s.run(scannerSource))
	s.Require().Contains(s.rec.HTML("app"), `class="scanned"`)
}

// open is the name of the card that is open.
func (s *ProgramSuite) open() string {
	_, card, _ := strings.Cut(s.rec.HTML("app"), `<h2`)
	_, after, _ := strings.Cut(card, `tabindex="-1">`)
	name, _, _ := strings.Cut(after, "</h2>")
	return name
}

func (s *ProgramSuite) typeIn(id, value string) {
	s.Require().NoError(s.rec.Dispatch("app", "#"+id, "focusin", Event{}))
	s.Require().NoError(s.rec.Dispatch("app", "#"+id, "input", Event{Value: value}))
}

func (s *ProgramSuite) leaveField(id string) {
	s.Require().NoError(s.rec.Dispatch("app", "#"+id, "focusout", Event{}))
}

func (s *ProgramSuite) TestAScanWaitsWhileAPersonTypes() {
	s.scans("M3XD,G5ZK")
	s.typeIn("field-G5ZK-ask", "70.50")
	s.Require().NoError(s.rec.DispatchPage("scan", "K7Q2"))
	s.Equal("Carhartt Detroit jacket", s.open())
	s.Contains(s.rec.HTML("app"), "Patagonia Synchilla fleece is waiting.")
	s.Less(strings.Index(s.rec.HTML("app"), "open-K7Q2"), strings.Index(s.rec.HTML("app"), "open-M3XD"), "the one that waits is next")
	s.NotContains(s.rec.HTML("app"), "G5ZK 70.50", "nobody left the card")

	s.leaveField("field-G5ZK-ask")
	s.Equal("Patagonia Synchilla fleece", s.open())
	s.Contains(s.rec.HTML("app"), "G5ZK 70.50")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestLeavingACardHandsOverWhatWasTypedOnce() {
	s.scans("M3XD,G5ZK")
	s.typeIn("field-G5ZK-ask", "70.50")
	s.hit("act-card-Save", Event{})
	s.Contains(s.rec.HTML("app"), "G5ZK 70.50, saved G5ZK")
	s.Contains(s.rec.HTML("app"), `value="70.50"`, "a person still in the field sees their own text")
	s.change("field-G5ZK-ask", "70.50")
	s.leaveField("field-G5ZK-ask")
	s.Contains(s.rec.HTML("app"), `value="70"`)
	s.hit("open-M3XD", Event{})
	s.Equal("Levi’s 501 jeans", s.open())
	s.Contains(s.rec.HTML("app"), "G5ZK 70.50, saved G5ZK</span>")
}

func (s *ProgramSuite) TestAScanAfterTypingStillHandsItOver() {
	s.scans("M3XD,G5ZK")
	s.typeIn("field-G5ZK-ask", "71")
	s.leaveField("field-G5ZK-ask")
	s.NotContains(s.rec.HTML("app"), "G5ZK 71")
	s.Require().NoError(s.rec.DispatchPage("scan", "K7Q2"))
	s.Equal("Patagonia Synchilla fleece", s.open())
	s.Contains(s.rec.HTML("app"), "G5ZK 71")
}

func (s *ProgramSuite) TestAHiddenPageHandsOverWhatWasTyped() {
	s.scans("G5ZK")
	s.rec.Hide()
	s.typeIn("field-G5ZK-ask", "72")
	s.rec.Hide()
	s.rec.Hide()
	s.Contains(s.rec.HTML("app"), ">G5ZK 72</span>")
}

func (s *ProgramSuite) TestAnOfferIsSentOnlyOnceTaken() {
	s.scans("M3XD,G5ZK")
	s.hit("open-M3XD", Event{})
	s.NotContains(s.rec.HTML("app"), "G5ZK 90")
	s.hit("open-G5ZK", Event{})
	s.hit("use-G5ZK-ask", Event{})
	s.Contains(s.rec.HTML("app"), `value="90"`)
	s.NotContains(s.rec.HTML("app"), "G5ZK 90")
	s.hit("open-M3XD", Event{})
	s.Contains(s.rec.HTML("app"), "G5ZK 90")
}

func (s *ProgramSuite) TestEnterInACardPressesItsButton() {
	s.scans("G5ZK")
	s.typeIn("field-G5ZK-ask", "73")
	s.True(s.press(KeyPress{Key: "Enter", Typing: true, Area: "ask"}))
	s.Contains(s.rec.HTML("app"), "G5ZK 73, saved G5ZK")
}

func (s *ProgramSuite) TestViewsRefuseAStackThatCannotBeUsed() {
	stack := func(cards string) string {
		return `stack = pine\Stack{ opens = Msg.one, keeps = Msg.one, ` + cards + ` }`
	}
	s.Contains(s.onStage(stack(`cards = []`)), "has no cards and does not say why")
	s.Contains(s.onStage(stack(`cards = [pine\Card{ id = "a", name = "A" }, pine\Card{ id = "a", name = "B" }]`)), "Two cards on Post have the id a")
	s.Contains(s.onStage(stack(`open = "b", cards = [pine\Card{ id = "a", name = "A" }]`)), "opens b, which is no card")
	s.Contains(s.onStage(stack(`cards = [pine\Card{ id = "a", name = "A", blocks = [pine\secret("key")] }]`)), "cannot be asked on a card")
	s.Contains(s.onStage(`says = "Hello", live = pine\Live{}`), "has no words of its own")
	s.Contains(s.onStage(`live = pine\Live{}, controls = [act("A"), act("B"), act("C"), act("D")]`), "room for three controls")
}

func (s *ProgramSuite) TestWordsThatLookLikeMarkupStayWords() {
	s.rec.AddRoot("app", map[string]string{"odd": `["<script>run()</script>","a \"b\" & \\ \n\u0001"]`})
	s.Require().NoError(s.run(wordsSource))
	s.Contains(s.rec.HTML("app"), `<p title="&lt;script&gt;run()&lt;/script&gt;">&lt;script&gt;run()&lt;/script&gt;&lt;script&gt;run()&lt;/script&gt;0</p>`)
	s.Contains(s.rec.HTML("app"), "<p title=\"a &quot;b&quot; &amp; \\ \n\u0001\">")

	s.rec.Ops()
	s.click("button[0]")
	s.Contains(s.rec.HTML("app"), `&lt;/script&gt;1</h2>`)
	s.Contains(s.rec.HTML("app"), "\n\u00011</p>")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestWithSaysWhatAnActionIsAbout() {
	source := strings.NewReplacer(
		`object Model { gone: bool = false }`, `object Model { gone: bool = false, said: str = "" }`,
		`fun update(model: Model, msg: Msg) > void { if (msg == Msg.gone) { model.gone = true; } }`,
		`fun update(model: Model, msg: Msg, event: pine\Event) > void { model.said = if (event.with as? int -> n) "{msg} {n + 1}" else "{msg} {event.with}"; }`,
		`title = "Post",`, `title = "Post", said = model.said,`,
		`"Archive", does: Msg.two`, `"Archive", does: Msg.one, with: 41`,
		`"Send", does: Msg.one`, `"Send", does: Msg.one, with: "letter"`,
		`undo: null`, `undo: Msg.three, with: Msg.two`,
	).Replace(rulesSource)
	s.mount(source)
	s.hit("act--Archive", Event{})
	s.Contains(s.rec.HTML("app"), "Msg.one 42", "two words for one message are two acts when they are about different things")
	s.hit("act--Delete", Event{})
	s.Contains(s.rec.HTML("app"), "Msg.gone Msg.two")
	s.hit("undo", Event{})
	s.Contains(s.rec.HTML("app"), "Msg.three Msg.two")
}

func (s *ProgramSuite) TestAServersOwnErrorIsRead() {
	s.mount(loaderSource)
	s.Require().NoError(s.rec.Respond(0, device.Response{Status: 409, Body: `{"error":"someone else has it open"}`}))
	s.Contains(s.rec.HTML("app"), "Bad answer: someone else has it open")

	s.SetupTest()
	s.mount(loaderSource)
	s.Require().NoError(s.rec.Respond(0, device.Response{Status: 502, Body: "<html>"}))
	s.Contains(s.rec.HTML("app"), "Bad answer: the server answered 502")
}

func (s *ProgramSuite) TestWorkThatFailsUnheardInANodeIsReported() {
	s.mount(strings.Replace(loaderSource, "then: Msg.saved", "then: null", 1))
	s.True(s.press(KeyPress{Key: "Enter"}))
	s.Require().NoError(s.rec.Fail(1, &device.Failure{Says: "no network"}))
	s.Require().Len(s.rec.Errors(), 1)
	s.EqualError(s.rec.Errors()[0], "pine: PATCH /v1/items/1 failed and has no then: no network")

	s.True(s.press(KeyPress{Key: "Enter"}))
	s.Require().NoError(s.rec.Respond(2, device.Response{Status: 500}))
	s.Require().Len(s.rec.Errors(), 2)
	s.ErrorContains(s.rec.Errors()[1], "the server answered 500")
}

func (s *ProgramSuite) TestDispatchRefusesAnElementNothingHandles() {
	s.mount(buttonsSource)

	s.Require().ErrorContains(s.rec.Dispatch("app", "div", "click", Event{}), "nothing handles click")
	s.Require().ErrorContains(s.rec.Dispatch("app", "button[2]", "click", Event{}), "no element matches")
}

func (s *ProgramSuite) TestFormReadsItsFlagsAndLabelsItsInput() {
	s.mountWith(formSource, map[string]string{"name": "Ada"})

	s.Equal(
		`<ul><li><label>Name<input id="name" type="text" value="Ada" data-on-input="0.0.0.1"></label></li>`+
			`<li><label><input type="checkbox" data-on-change="0.1.0.0">Agree</label></li></ul>`,
		s.rec.HTML("app"),
	)
}

func (s *ProgramSuite) TestFormInputKeepsTheFieldItTypesInto() {
	s.mount(formSource)

	s.Require().NoError(s.rec.Dispatch("app", "input[0]", "input", Event{Value: "Grace"}))

	s.Equal([]string{`input set value="Grace"`}, s.rec.Ops())
}

func (s *ProgramSuite) TestFormChangeAddsAndRemovesARow() {
	s.mount(formSource)
	s.Require().NoError(s.rec.Dispatch("app", "input[0]", "input", Event{Value: "Grace"}))
	s.rec.Ops()

	s.Require().NoError(s.rec.Dispatch("app", "input[1]", "change", Event{Checked: true}))
	s.Contains(s.rec.HTML("app"), `<li><img src="/hello.png" alt="Hello Grace"></li>`)

	s.Require().NoError(s.rec.Dispatch("app", "input[1]", "change", Event{}))
	s.NotContains(s.rec.HTML("app"), `<img`)
}

func (s *ProgramSuite) TestCaptureListsEveryShotWithACameraInput() {
	s.mountCapture()

	html := s.rec.HTML("app")
	for _, shot := range []string{"Front", "Back", "Tag", "Fabric label", "Flaws"} {
		s.Contains(html, fmt.Sprintf(`<label>Take the %s photo<input type="file" accept="image/*" capture="environment"`, shot))
	}
	s.Contains(html, `<p role="status">0 of 5 uploaded.</p>`)
}

func (s *ProgramSuite) TestCaptureRefusesAPageWithNoUploadAddress() {
	s.mount(captureSource)

	s.Contains(s.rec.HTML("app"), `<p role="alert">This page was given no upload address`)
}

func (s *ProgramSuite) TestCapturePickPreviewsAndUploadsThePhoto() {
	s.mountCapture()

	s.pickBack()

	s.Equal([]device.Request{{
		Method: "POST",
		URL:    "/items/42/photos",
		Body:   device.Body{Kind: device.BodyForm, FileID: 7, Field: "back"},
	}}, s.rec.Requests())
	html := s.rec.HTML("app")
	s.Contains(html, `<img src="blob:recorder/7" alt="Your Back photo">`)
	s.Contains(html, `<label>Retake the Back photo`)
	s.Contains(html, `<p role="status">Uploading <progress value="0" max="100"></progress></p>`)
}

func (s *ProgramSuite) TestCaptureProgressTouchesOnlyTheBar() {
	s.mountCapture()
	s.pickBack()
	s.rec.Ops()

	s.Require().NoError(s.rec.Progress(0, 40, 100))

	s.Equal([]string{`progress set value="40"`}, s.rec.Ops())
}

func (s *ProgramSuite) TestCaptureCountsAFinishedUpload() {
	s.mountCapture()
	s.pickBack()

	s.Require().NoError(s.rec.Respond(0, device.Response{Status: 201}))

	html := s.rec.HTML("app")
	s.Contains(html, `<p role="status">Uploaded.</p>`)
	s.Contains(html, `<p role="status">1 of 5 uploaded.</p>`)
	s.Require().ErrorContains(s.rec.Respond(0, device.Response{Status: 201}), "request 0 is not waiting")
}

func (s *ProgramSuite) TestCaptureShowsAFailedUploadAndRetriesIt() {
	s.mountCapture()
	s.pickBack()

	s.Require().NoError(s.rec.Respond(0, device.Response{Status: 500}))

	s.Contains(s.rec.HTML("app"), `<p role="alert">Upload failed: the server answered 500. <button type="button"`)

	s.click("button[0]")

	s.Len(s.rec.Requests(), 2)
	s.Contains(s.rec.HTML("app"), `<p role="status">Uploading `)
	s.Empty(s.rec.Errors())
}

var frontPhoto = device.File{ID: 9, Name: "front.jpg", Size: 200, MIME: "image/jpeg"}

func (s *ProgramSuite) mountLoaded() {
	s.rec.Handle("GET /v1/items/1", device.Response{Status: 200, Body: `{"name":"coat"}`})
	s.mount(loaderSource)
}

func (s *ProgramSuite) press(press KeyPress) bool {
	used, err := s.rec.PressKey("app", press)
	s.Require().NoError(err)
	return used
}

func (s *ProgramSuite) TestLoaderStartSendsItsLoadOnceTheViewIsUp() {
	s.mount(loaderSource)

	s.Equal([]device.Request{{Method: "GET", URL: "/v1/items/1"}}, s.rec.Requests())
	s.Contains(s.rec.HTML("app"), `<p role="status">Loading.</p>`)

	s.Require().NoError(s.rec.Respond(0, device.Response{Status: 200, Body: `{"name":"coat"}`}))

	html := s.rec.HTML("app")
	s.Contains(html, `value="coat"`)
	s.Contains(html, `<p role="status">Loaded 200.</p>`)
	s.Require().ErrorContains(s.rec.Respond(0, device.Response{}), "request 0 is not waiting")
}

func (s *ProgramSuite) TestLoaderAnErrorStatusIsDoneNotFailed() {
	s.rec.Handle("GET /v1/items/1", device.Response{Status: 500, Body: "oops"})
	s.mount(loaderSource)

	s.Contains(s.rec.HTML("app"), `<p role="status">Bad answer: `)
}

func (s *ProgramSuite) TestLoaderNoResponseIsFailed() {
	s.mount(loaderSource)

	s.Require().NoError(s.rec.Fail(0, &device.Failure{Says: "the request could not reach the server"}))

	s.Contains(s.rec.HTML("app"), `<p role="status">Offline: the request could not reach the server</p>`)
}

func (s *ProgramSuite) TestWorkAPlatformLacksFailsAndNamesBoth() {
	s.dev.Net = nil

	s.mount(loaderSource)

	s.Contains(s.rec.HTML("app"), `<p role="status">Offline: the network is not available on a recorder</p>`)
	s.Empty(s.rec.Requests())
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestModuleRefusesADeviceWithNoClock() {
	s.dev.Clock = nil

	sess := buzz.NewSession(context.Background())
	s.Require().ErrorContains(sess.Provide(buzz.ModuleEnv{Ctx: context.Background()}, Module(s.rec, s.dev)), "needs a Device with a Clock")
}

func (s *ProgramSuite) TestLoaderEnterSavesWithItsQueryAndJSON() {
	s.mountLoaded()
	s.Require().NoError(s.rec.Dispatch("app", "input[0]", "input", Event{Value: "jacket"}))

	s.True(s.press(KeyPress{Key: "Enter"}))

	s.Equal(device.Request{
		Method: "PATCH",
		URL:    "/v1/items/1?request_id=r1",
		Body:   device.Body{Kind: device.BodyJSON, Text: `{"name":"jacket"}`},
	}, s.rec.Requests()[1])
	s.Require().NoError(s.rec.Respond(1, device.Response{Status: 200, Body: "{}"}))
	s.Contains(s.rec.HTML("app"), `<p role="status">Saved 200.</p>`)
}

func (s *ProgramSuite) TestLoaderKeysWaitWhileThePersonTypes() {
	s.mountLoaded()

	s.False(s.press(KeyPress{Key: "s", Typing: true}))
	s.False(s.press(KeyPress{Key: "s", Modified: true}))
	s.False(s.press(KeyPress{Key: "q"}))
	s.Contains(s.rec.HTML("app"), "Skipped 0.")

	s.True(s.press(KeyPress{Key: "s"}))
	s.Contains(s.rec.HTML("app"), "Skipped 1.")
}

func (s *ProgramSuite) TestLoaderInputKeydownCarriesTheKey() {
	s.mountLoaded()
	s.Require().NoError(s.rec.Dispatch("app", "input[0]", "input", Event{Value: "jacket"}))

	s.Require().NoError(s.rec.Dispatch("app", "input[0]", "keydown", Event{Key: "Escape"}))

	s.Contains(s.rec.HTML("app"), `value="coat"`)
}

func (s *ProgramSuite) TestAListenErrorSaysWhetherTryingAgainCanHelp() {
	source := strings.Replace(voiceSource, `got.error?.message ?? "{`, `if (got.error -> e) "{e.message} {if (event.never) "for good" else "for now"}" else "{`, 1)
	hears := func(cause error) string {
		s.mount(source)
		s.hit("act-stage-Ask", Event{})
		s.Require().NoError(s.rec.EndSpeech(nil))
		s.Require().NoError(s.rec.Deafen(cause))
		return s.rec.HTML("app")
	}
	s.Contains(hears(&device.Failure{Says: "no words for Welsh", Never: true}), "no words for Welsh for good")
	s.Contains(hears(&device.Failure{Says: "Welsh is still to download"}), "Welsh is still to download for now")
	s.Contains(hears(device.Device{Platform: "Linux"}.Missing("the microphone")), "the microphone is not available on Linux for good")
}

func (s *ProgramSuite) TestWhatAPlatformThrewIsReportedAndNeverShown() {
	s.mount(strings.Replace(voiceSource, ", with: model.turn", "", 1))
	s.hit("act-stage-Ask", Event{})
	s.Require().NoError(s.rec.EndSpeech(nil))
	s.Require().NoError(s.rec.Deafen(&device.Failure{Says: "the microphone was refused", Raw: errors.New("NotAllowedError")}))
	s.Contains(s.rec.HTML("app"), "the microphone was refused")
	s.NotContains(s.rec.HTML("app"), "NotAllowedError")
	s.Require().Len(s.rec.Errors(), 1)
	s.ErrorContains(s.rec.Errors()[0], "the microphone was refused: NotAllowedError")
}

func (s *ProgramSuite) TestAnErrorInNoWordsForAPersonIsShownAsOneThatIs() {
	s.mount(strings.Replace(voiceSource, ", with: model.turn", "", 1))
	s.hit("act-stage-Ask", Event{})
	s.Require().NoError(s.rec.EndSpeech(nil))
	s.Require().NoError(s.rec.Deafen(errors.New("DOMException")))
	s.Contains(s.rec.HTML("app"), "something on this device did not work")
	s.NotContains(s.rec.HTML("app"), "DOMException")
	s.Require().Len(s.rec.Errors(), 1)
}

func (s *ProgramSuite) TestNoViewIsAskedForBeforeKeptTextIsRead() {
	source := strings.Replace(lastingSource, `ringing: bool = false,`, `ringing: bool = false, names: int = 0, read: str? = null,`, 1)
	source = strings.Replace(source, `.recalled -> {`, `.recalled -> {
            model.names = model.names + 1;
            if (model.names == 1) { return [pine\recall("more", then: Msg.recalled)]; }
            model.read = event.value;`, 1)
	source = strings.Replace(source, `title = "Lasting",`, `title = "Lasting after {model.names}{model.read!}",`, 1)
	s.mount(source)
	s.Contains(s.rec.HTML("app"), "Lasting after 2")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestTheHostHearsOnceThatTheFirstViewIsShown() {
	var told []error
	s.opts = []Option{WithShown(func(err error) { told = append(told, err) })}
	s.mount(lastingSource)
	s.hit("act-stage-Start", Event{})
	s.Equal([]error{nil}, told)
}

func (s *ProgramSuite) TestTheHostHearsWhyThereIsNoFirstView() {
	var told []error
	s.opts = []Option{WithShown(func(err error) { told = append(told, err) })}
	source := strings.Replace(lastingSource, `ringing: bool = false,`, `ringing: bool = false, read: str? = null,`, 1)
	s.mount(strings.Replace(source, `title = "Lasting",`, `title = "Lasting {model.read!}",`, 1))
	s.Require().Len(told, 1)
	s.ErrorContains(told[0], "pine: view")
	s.NotEmpty(s.rec.Errors())
}

func (s *ProgramSuite) TestAPhraseSaysHowSureTheMicrophoneWas() {
	s.mount(strings.Replace(voiceSource, ", with: model.turn", "", 1))
	s.hit("act-stage-Ask", Event{})
	s.Require().NoError(s.rec.EndSpeech(nil))
	s.Require().NoError(s.rec.Say(device.Phrase{Words: "leaves", Confidence: 0.91}))
	s.Require().NoError(s.rec.Say(device.Phrase{Words: "leave", Confidence: 0.3}))
	s.Require().NoError(s.rec.Say(device.Phrase{Words: "sap", Confidence: 1}))
	s.Require().NoError(s.rec.Say(device.Phrase{Words: "bark"}))
	s.Contains(s.rec.HTML("app"), "leaves (clear); leave (doubtful); sap (nobody knows how clear); bark (nobody knows how clear)")
}

func (s *ProgramSuite) TestEveryKindOfEventTellsTheTime() {
	guard := "    if (event.time.milliseconds == 0 and msg != Msg.recalled) { final none: str? = null; final _lost = none!; }\n    match (msg) {"
	s.mount(strings.Replace(lastingSource, "    match (msg) {", guard, 1))
	s.rec.Jump(time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC))
	s.hit("act-stage-Start", Event{})
	s.Contains(s.rec.HTML("app"), "ringing twice", "a Runner answered")
	s.hit("act-stage-Open", Event{})
	s.Require().NoError(s.rec.PickFile(device.Opened{File: device.File{ID: 1, Name: "list.txt", Size: 4}, Text: "milk"}))
	s.Contains(s.rec.HTML("app"), "list.txt: milk", "other work answered")
	s.Empty(s.rec.Errors())

	guard = strings.Replace(guard, " and msg != Msg.recalled", "", 1)
	timed := strings.Replace(captionsSource, "    match (msg) {", guard, 1)
	s.Require().NotEqual(captionsSource, timed)
	s.mount(strings.Replace(timed, `pine\given("film") ?? ""`, `"9"`, 1))
	s.rec.Jump(time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC))
	_, err := s.rec.PressKey("app", KeyPress{Key: "ArrowDown", Area: "lines"})
	s.Require().NoError(err)
	_, err = s.rec.PressKey("app", KeyPress{Key: "Enter", Area: "sheet"})
	s.Require().NoError(err)
	s.NotContains(s.rec.HTML("app"), `class="sheet"`, "a key answered the sheet")
	s.rec.Advance(5000)
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestClockTicksAgainEachTimeItIsAnswered() {
	s.mount(clockSource)

	s.rec.Advance(99)
	s.Contains(s.rec.HTML("app"), "0 at 0")
	s.rec.Advance(1)
	s.Contains(s.rec.HTML("app"), "1 at 100")
	s.rec.Advance(600)
	s.Contains(s.rec.HTML("app"), "3 at 600")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestEveryEventCarriesTheTimeAndTheZone() {
	told := strings.Replace(clockSource, "{model.ticks} at {model.at}", "{model.time.milliseconds} and {model.time.zone}", 1)
	told = strings.Replace(told, "at: int = 0,", "at: int = 0, time: pine\\Time = pine\\Time{},", 1)
	s.mount(strings.Replace(told, "model.at = event.at;", "model.at = event.at; model.time = event.time;", 1))
	newYork := time.FixedZone("", -5*60*60)
	s.rec.Jump(time.Date(2027, time.January, 1, 23, 59, 59, 250_000_000, newYork))

	s.click("button[0]")
	s.Contains(s.rec.HTML("app"), "1798865999250 and -300")

	s.rec.Advance(3000)
	s.click("button[0]")
	s.Contains(s.rec.HTML("app"), "1798866002250 and -300", "the time moves on with the page's clock")

	s.rec.Jump(s.rec.Time().In(time.FixedZone("", 330*60)))
	s.click("button[0]")
	s.Contains(s.rec.HTML("app"), "1798866002250 and 330", "a trip changes the zone and not the moment")
}

func (s *ProgramSuite) TestEveryEventCarriesThePagesClock() {
	s.mount(clockSource)

	s.rec.Advance(70)
	s.click("button[0]")

	s.Contains(s.rec.HTML("app"), "0 at 70")
}

func (s *ProgramSuite) TestATimerMayFireAfterItsUpdatesLimit() {
	s.opts = []Option{WithEventLimit(100 * time.Millisecond)}
	s.mount(clockSource)
	s.rec.Advance(100)

	time.Sleep(120 * time.Millisecond)
	s.rec.Advance(250)

	s.Contains(s.rec.HTML("app"), "2 at 350")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestClockHearsAScriptOnThePage() {
	s.mount(clockSource)

	s.Require().NoError(s.rec.DispatchPage("clock:set", "12"))

	s.Contains(s.rec.HTML("app"), "heard 12.")
	s.Require().ErrorContains(s.rec.DispatchPage("clock:other", "12"), "nothing listens")
}

func (s *ProgramSuite) TestClockHearsItsHostUntilItStopsListing() {
	mounted := map[string]App{}
	s.opts = []Option{WithMounted(func(rootID string, a App) { mounted[rootID] = a })}
	s.mount(clockSource)

	s.True(mounted["app"].Deliver("clock:set", "12"))
	s.Contains(s.rec.HTML("app"), "heard 12.")
	s.False(mounted["app"].Deliver("clock:other", "12"))

	s.click("button[2]")

	s.False(mounted["app"].Deliver("clock:set", "13"))
	s.Require().NoError(s.rec.DispatchPage("clock:set", "14"))
	s.Contains(s.rec.HTML("app"), "heard 12.")
	s.False(App{}.Deliver("clock:set", "15"))
}

func (s *ProgramSuite) TestClockAnnouncesItsReset() {
	s.mount(clockSource)
	s.Require().NoError(s.rec.DispatchPage("clock:set", "12"))

	s.click("button[1]")

	s.Equal([]Announcement{{Name: "clock:reset", Detail: "now"}}, s.rec.Announced())
	s.Contains(s.rec.HTML("app"), "heard none.")
}

// shelf stands in for a package that keeps text on the device. It answers
// each ask when the test calls the next of waiting.
type shelf struct {
	kept    map[string]string
	waiting []func(times int)
	raised  []error
}

func (k *shelf) module() buzz.Module {
	return buzz.Module{Name: "shelf", Bind: func(sess *buzz.Session, _ buzz.ModuleEnv) error {
		sess.SetModuleDecls("shelf", shelfSource)
		sess.SetPrivateNatives("shelf", map[string]vm.Value{
			"ShelfAsk": vm.DirectValue("shelf.ShelfAsk", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
				does, name, text, answer := args[0].AsString(), args[1].AsString(), args[2].AsString(), args[3]
				if does == "break" {
					return vm.Null, errors.New("the shelf fell")
				}
				ctx = context.WithoutCancel(ctx)
				held := sess.Pin(answer)
				k.waiting = append(k.waiting, func(times int) {
					defer held.Release()
					value, failure := k.kept[name], ""
					switch {
					case does == "write" && len(text) > 5:
						failure = "the device is full"
					case does == "write":
						k.kept[name] = text
					}
					for range times {
						if _, err := sess.CallValue(ctx, answer, []vm.Value{vm.StringValue(value), vm.StringValue(failure)}); err != nil {
							k.raised = append(k.raised, err)
						}
					}
				})
				return vm.Null, nil
			}),
		})
		return nil
	}}
}

func (s *ProgramSuite) mountKeeper(kept map[string]string) *shelf {
	k := &shelf{kept: kept}
	s.beside = []buzz.Module{k.module()}
	s.mount(keeperSource)
	return k
}

func (s *ProgramSuite) TestKeeperReadsWhatAPackageKeptBeforeItStarted() {
	k := s.mountKeeper(map[string]string{"note": "milk"})
	s.Contains(s.rec.HTML("app"), "opening")

	s.Require().Len(k.waiting, 1)
	k.waiting[0](1)

	s.Contains(s.rec.HTML("app"), "read milk, answers 1")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestKeeperWritesAndHearsWhyAWriteFailed() {
	k := s.mountKeeper(map[string]string{})
	s.click("button[0]")
	k.waiting[1](1)
	s.Equal("eggs", k.kept["note"])
	s.Contains(s.rec.HTML("app"), "wrote, answers 1")

	s.click("button[1]")
	k.waiting[2](1)
	s.Contains(s.rec.HTML("app"), "failed: the device is full")
	s.Equal("eggs", k.kept["note"])
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestKeeperCountsOnlyARunnersFirstAnswer() {
	k := s.mountKeeper(map[string]string{"note": "milk"})
	k.waiting[0](3)
	s.Contains(s.rec.HTML("app"), "read milk, answers 1")
	s.Empty(k.raised)
}

func (s *ProgramSuite) TestKeeperHearsARunnerThatRaisedAndStillRunsTheNext() {
	k := s.mountKeeper(map[string]string{})
	s.click("button[2]")
	s.Contains(s.rec.HTML("app"), "the shelf fell")
	s.Empty(s.rec.Errors())
	s.Len(k.waiting, 2, "the effect after the raising one ran")
}

func (s *ProgramSuite) TestKeeperHearsARunnerThatAnswersAtOnce() {
	s.mountKeeper(map[string]string{})
	s.click("button[3]")
	s.Contains(s.rec.HTML("app"), "read at once, answers 1")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestARaisingUpdateKeepsTheLastView() {
	s.mount(faultySource)
	before := s.rec.HTML("app")

	s.click("button[1]")

	s.Equal(before, s.rec.HTML("app"))
	s.Require().Len(s.rec.Errors(), 1)
	s.Require().ErrorContains(s.rec.Errors()[0], "pine: update")

	s.click("button[0]")
	s.Contains(s.rec.HTML("app"), "count 2")
}

func (s *ProgramSuite) TestARaisingViewKeepsTheLastOne() {
	s.mount(faultySource)
	before := s.rec.HTML("app")

	s.click("button[3]")

	s.Equal(before, s.rec.HTML("app"))
	s.Require().Len(s.rec.Errors(), 1)
	s.Require().ErrorContains(s.rec.Errors()[0], "pine: view")

	s.click("button[0]")
	s.Contains(s.rec.HTML("app"), "count 2")
}

func (s *ProgramSuite) TestAStuckUpdateEndsAtTheHostsLimit() {
	s.opts = []Option{WithEventLimit(50 * time.Millisecond)}
	s.mount(faultySource)
	before := s.rec.HTML("app")

	start := time.Now()
	s.click("button[2]")

	s.GreaterOrEqual(time.Since(start), 50*time.Millisecond)
	s.Equal(before, s.rec.HTML("app"))
	s.Require().Len(s.rec.Errors(), 1)
	s.Require().ErrorIs(s.rec.Errors()[0], context.DeadlineExceeded)

	s.click("button[0]")
	s.Contains(s.rec.HTML("app"), "count 1")
}

func (s *ProgramSuite) TestModuleRefusesALimitNothingCouldMeet() {
	sess := buzz.NewSession(context.Background())
	s.Require().ErrorContains(
		sess.Provide(buzz.ModuleEnv{Ctx: context.Background()}, Module(s.rec, s.dev, WithEventLimit(0))),
		"the event limit is 0s",
	)
}

func (s *ProgramSuite) mountGallery(flags map[string]string) {
	s.mountWith(gallerySource, flags)
	s.Require().Empty(s.rec.Errors())
}

// page returns the gallery's HTML without its stylesheet.
func (s *ProgramSuite) page() string {
	_, html, found := strings.Cut(s.rec.HTML("app"), "</style>")
	s.Require().True(found)
	return html
}

func (s *ProgramSuite) TestAPlayersClockRunsOnlyWhileItPlays() {
	s.mount(playerSource)
	s.rec.Advance(5000)
	s.Contains(s.rec.HTML("app"), ">21:24<")

	s.hit("act-stage-Play", Event{})
	s.rec.Advance(3000)
	s.Contains(s.rec.HTML("app"), ">21:27<")

	s.hit("act-stage-Pause", Event{})
	s.rec.Advance(5000)
	s.Contains(s.rec.HTML("app"), ">21:27<")
	s.Contains(s.rec.HTML("app"), `<progress value="1287" max="3661" aria-label="How far through">`)
}

func (s *ProgramSuite) TestAPressIsReadOutAndAClockIsNot() {
	s.mount(playerSource)
	s.hit("act-stage-Louder", Event{})
	s.Contains(s.rec.HTML("app"), `<p class="heard" role="status">Volume 7 of 10.</p>`)

	s.hit("act-stage-Play", Event{})
	s.rec.Advance(3000)
	s.Contains(s.rec.HTML("app"), `<p class="heard" role="status"></p>`)
}

func (s *ProgramSuite) TestASheetHasSeveralAnswers() {
	s.mount(playerSource)
	s.hit("act-stage-Sleep Timer", Event{})
	s.NotContains(s.rec.HTML("app"), `class="b main"`)
	s.False(s.press(KeyPress{Key: "Enter", Area: "sheet"}))
	s.hit("act-sheet-30 Minutes", Event{})
	s.NotContains(s.rec.HTML("app"), `class="sheet"`)
	s.Contains(s.rec.HTML("app"), "Stops in 30 minutes.")

	s.hit("act-stage-Sleep Timer", Event{})
	s.hit("act-sheet-End of Episode", Event{})
	s.Contains(s.rec.HTML("app"), "Stops when the episode ends.")
}

func (s *ProgramSuite) TestALineIsPickedOrFoundByItsWords() {
	s.mount(captionsSource)
	s.Contains(s.rec.HTML("app"), `aria-label="Go to: There is no kettle."`)
	s.hit("line-5", Event{})
	s.Contains(s.rec.HTML("app"), "Line 6 of 6")

	s.change("ask", "rain")
	s.Contains(s.rec.HTML("app"), `<p class="soft" role="status">1 line</p>`)
	s.True(s.press(KeyPress{Key: "Enter", Typing: true, Area: "ask"}))
	s.Contains(s.rec.HTML("app"), "Line 1 of 6")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestTheScreenStaysOnOnlyWhileAScreenAsks() {
	s.mount(captionsSource)
	s.False(s.rec.Awake())
	s.hit("act-stage-Play", Event{})
	s.True(s.rec.Awake())
	s.hit("act-stage-Pause", Event{})
	s.False(s.rec.Awake())
}

func (s *ProgramSuite) TestTextIsKeptRecalledAndForgotten() {
	s.rec.Keep("note", "eggs")
	s.mount(lastingSource)
	s.Contains(s.rec.HTML("app"), ">eggs<")

	s.hit("act-stage-Keep", Event{})
	s.Equal("milk", s.rec.Kept("note"))
	s.hit("act-stage-Forget", Event{})
	s.Empty(s.rec.Kept("note"))
}

func (s *ProgramSuite) TestReadingWithAsTheWrongTypeStopsTheProgram() {
	s.mount(`import "pine";
enum Msg { one }
object Model { said: str = "" }
fun update(model: Model, _: Msg, event: pine\Event) > void { model.said = (event.with as? str)!; }
fun view(model: Model) > pine\Screen { return pine\Screen{ title = "Post", stage = pine\Stage{ says = "now {model.said}", controls = [pine\action("Go", does: Msg.one, with: 5)] } }; }
fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view); }`)
	s.Require().NoError(s.rec.Dispatch("app", "#act-stage-Go", "click", Event{}))
	s.Require().Len(s.rec.Errors(), 1)
	s.Contains(s.rec.Errors()[0].Error(), "force-unwrap of null value")
}

func (s *ProgramSuite) TestLastingWorkThatFailedStartsAgainOnReturn() {
	s.mount(strings.Replace(lastingSource, `result\ok::<str>("twice")`, `result\fail::<str>("the camera stopped")`, 1))
	s.hit("act-stage-Start", Event{})
	s.Contains(s.rec.HTML("app"), "the bell stopped 0 time")
	s.rec.Hide()
	s.Contains(s.rec.HTML("app"), "the bell stopped 0 time")
	s.rec.Return()
	s.Contains(s.rec.HTML("app"), "the bell stopped 1 time")
	s.rec.Return()
	s.Contains(s.rec.HTML("app"), "the bell stopped 2 time", "it started again, and failed again")
}

func (s *ProgramSuite) TestWorkNobodyAskedAboutSaysWhyItFailed() {
	s.mount(lastingSource)
	s.rec.Fill(&device.Failure{Says: "the disk is full"})
	s.hit("act-stage-Keep", Event{})
	s.Contains(s.rec.HTML("app"), "The disk is full.")
	s.hit("act-stage-Copy", Event{})
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestAPickedFileArrivesWithItsText() {
	s.mount(lastingSource)
	s.hit("act-stage-Open", Event{})
	s.Require().NoError(s.rec.PickFile(device.Opened{File: device.File{ID: 1, Name: "list.txt", Size: 4}, Text: "tea."}))
	s.Contains(s.rec.HTML("app"), ">list.txt: tea.<")

	s.hit("act-stage-Open", Event{})
	s.Require().NoError(s.rec.PickFile(device.Opened{File: device.File{ID: 2, Name: "film.srt", Size: 11}}))
	s.Contains(s.rec.HTML("app"), ">film.srt: film.srt is larger than 10 bytes<")
}

func (s *ProgramSuite) TestAClosedPickerSendsNothing() {
	s.mount(lastingSource)
	before := s.rec.HTML("app")
	s.hit("act-stage-Open", Event{})
	s.Require().NoError(s.rec.ClosePicker())
	s.Equal(before, s.rec.HTML("app"))
}

func (s *ProgramSuite) TestComingBackToTheAppAnswers() {
	s.mount(lastingSource)
	s.rec.Return()
	s.Contains(s.rec.HTML("app"), ">back<")
}

func (s *ProgramSuite) TestStoppableWorkAnswersUntilTheScreenDropsIt() {
	s.mount(lastingSource)
	s.hit("act-stage-Start", Event{})
	s.Contains(s.rec.HTML("app"), ">ringing twice<")
	s.hit("act-stage-Stop", Event{})
	// The view that dropped the bell was drawn before the bell stopped.
	s.rec.Return()
	s.Contains(s.rec.HTML("app"), "the bell stopped 1 time")
	s.Empty(s.rec.Errors())
}

// mountVoice mounts the voice demo and asks its question.
func (s *ProgramSuite) mountVoice() {
	s.mount(voiceSource)
	s.hit("act-stage-Ask", Event{})
	s.Equal([]string{"What falls from a maple?"}, s.rec.Spoken())
}

func (s *ProgramSuite) TestAnAnswerIsHeardOnceTheQuestionIsSaid() {
	s.mountVoice()
	s.Error(s.rec.Say(device.Phrase{Words: "too soon"}))
	s.Require().NoError(s.rec.EndSpeech(nil))
	s.Error(s.rec.EndSpeech(nil))
	s.Require().NoError(s.rec.Say(device.Phrase{Words: "leaves"}))
	s.Contains(s.rec.HTML("app"), "asked; leaves")
	s.Len(s.rec.Spoken(), 1)
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestThePageSaysWhileTheMicrophoneIsOn() {
	s.mountVoice()
	s.Empty(s.rec.Signed())
	s.Require().NoError(s.rec.EndSpeech(nil))
	s.Equal("Listening", s.rec.Signed())
	s.Contains(s.rec.HTML("app"), `<p class="ear" role="status">Listening</p>`)
	for range 6 {
		s.Require().NoError(s.rec.Say(device.Phrase{Words: "leaves"}))
	}
	s.Error(s.rec.Say(device.Phrase{Words: "more"}))
	s.Empty(s.rec.Signed())
	s.NotContains(s.rec.HTML("app"), `class="ear"`)
}

func (s *ProgramSuite) TestARefusedMicrophoneAnswersOnceAndTakesTheSignAway() {
	// The view goes on listing the same work.
	s.mount(strings.Replace(voiceSource, ", with: model.turn", "", 1))
	s.hit("act-stage-Ask", Event{})
	s.Require().NoError(s.rec.EndSpeech(nil))
	s.Require().NoError(s.rec.Deafen(&device.Failure{Says: "the microphone was refused"}))
	s.Contains(s.rec.HTML("app"), "asked; the microphone was refused")
	s.Error(s.rec.Deafen(nil))
	s.Empty(s.rec.Signed())
}

func (s *ProgramSuite) TestAVoiceThatFailsSaysWhy() {
	s.mountVoice()
	s.Require().NoError(s.rec.EndSpeech(&device.Failure{Says: "no voice"}))
	s.Contains(s.rec.HTML("app"), ">no voice<")
	s.Empty(s.rec.Signed())
}

func (s *ProgramSuite) TestAnAppNeverHearsItself() {
	s.Contains(s.broken(`title = "Post",`, `title = "Post", during = [pine\speak("hello"), pine\listen(then: Msg.one)],`), "during lists speak and listen together. List one at a time, or the app would hear itself.")
	s.Contains(s.broken(`title = "Post",`, `title = "Post", during = [pine\speak("")],`), "speak was given no words to say.")
}

func (s *ProgramSuite) TestLastingAndEndingWorkAreToldApart() {
	s.Contains(s.broken(`title = "Post",`, `title = "Post", during = [pine\after(20, then: Msg.one)],`), "The work to after ends by itself, so return it from update and leave it out of during.")
	s.Contains(s.broken(`title = "Post",`, `title = "Post", during = [pine\every(0, then: Msg.one)],`), "every 0 leaves no time between two answers.")
	s.Contains(s.broken(`title = "Post",`, `title = "Post", during = [pine\awake(), pine\awake()],`), "during lists awake twice")
	s.Contains(s.broken(`title = "Post",`, `title = "Post", during = [pine\every(20, then: `+other+`)],`), "The work to every in during sends Tone.quiet,")
}

func (s *ProgramSuite) TestUpdateMayNotReturnLastingWork() {
	s.mount(strings.Replace(lastingSource, `pine\copy("milk")`, `pine\awake()`, 1))
	s.hit("act-stage-Copy", Event{})
	s.Contains(s.rec.HTML("app"), "The work to awake goes on until it is stopped, so list it in the Screen's during.")
}

func (s *ProgramSuite) TestEnterPressesTheLikelyAnswerAndNotTheOther() {
	s.rec.AddRoot("app", map[string]string{"resuming": "true"})
	s.Require().NoError(s.run(playerSource))
	s.NotContains(s.rec.HTML("app"), `class="equals"`)
	s.Contains(s.rec.HTML("app"), `class="b main"`)
	s.True(s.press(KeyPress{Key: "Enter", Area: "sheet"}))
	s.Contains(s.rec.HTML("app"), ">21:24<")

	s.SetupTest()
	s.rec.AddRoot("app", map[string]string{"resuming": "true"})
	s.Require().NoError(s.run(playerSource))
	s.hit("act-sheet-Start Over", Event{})
	s.Contains(s.rec.HTML("app"), ">0:00<")
}

func (s *ProgramSuite) TestOneTapOnASheetsLineAnswersIt() {
	s.mount(strings.Replace(captionsSource, `pine\given("film") ?? ""`, `"9"`, 1))
	s.Contains(s.rec.HTML("app"), `id="pick-f4" tabindex="0" aria-current="true"`)
	s.Require().NotEmpty(s.rec.Focused(), "a sheet on the first screen takes the focus")
	s.Equal("pick-f4", s.rec.Focused()[0], "it opens at the marked line")

	s.True(s.press(KeyPress{Key: "ArrowDown", Area: "lines"}))
	s.Contains(s.rec.HTML("app"), `id="pick-f5" tabindex="0"`)
	s.Contains(s.rec.HTML("app"), `id="pick-f4" tabindex="-1" aria-current="true"`, "the arrows leave the mark where it is")

	s.hit("pick-f7", Event{})
	s.NotContains(s.rec.HTML("app"), `role="dialog"`)
	s.Contains(s.rec.HTML("app"), "Picked f7")
}

func (s *ProgramSuite) TestADestroyingAnswerWaitsForItsWord() {
	s.mount(strings.Replace(captionsSource, `pine\given("word") ?? ""`, `"maple"`, 1))
	s.Contains(s.rec.HTML("app"), `>Erase works once you type maple.</p>`)
	s.Contains(s.rec.HTML("app"), ` disabled="" type="button" aria-describedby="sheet-holds"`)
	s.NotContains(s.rec.HTML("app"), `placeholder="None"`)
	_, err := s.rec.PressKey("app", KeyPress{Key: "Enter", Typing: true, Area: "sheet"})
	s.Require().NoError(err)
	s.hit("act-sheet-Erase", Event{})
	s.Contains(s.rec.HTML("app"), `class="sheet"`)
	s.Require().NoError(s.rec.Dispatch("app", "#field-sheet-typed", "input", Event{Value: " Maple"}))
	s.Contains(s.rec.HTML("app"), `>Erase can be pressed now.</p>`)
	s.NotContains(s.rec.HTML("app"), ` disabled=""`)
	s.hit("act-sheet-Erase", Event{})
	s.NotContains(s.rec.HTML("app"), `class="sheet"`)
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestEverySheetHasAWayOut() {
	sheet := func(fields string) string {
		return s.broken(`title = "Post",`, `title = "Post", sheet = pine\Sheet{ title = "Read", `+fields+` },`)
	}
	s.Contains(sheet(`answer = pine\action("Keep It", does: Msg.one)`), "Only Keep It leaves the sheet Read. Give it a cancels, or call its answer Done or Close.")
	s.Contains(sheet(`answer = pine\action("Close", does: Msg.one), picks = Msg.two, lines = [pine\Line{ id = "a", text = "One" }]`), "The sheet Read asks something and cannot be cancelled.")
}

func (s *ProgramSuite) TestOnlyADestroyingAnswerWaitsForAWord() {
	sheet := func(fields string) string {
		return s.broken(`title = "Post",`, `title = "Post", sheet = pine\Sheet{ title = "Erase?", word = "maple", cancels = Msg.two, `+fields+` },`)
	}
	erase := `answer = pine\Action{ label = "Erase", does = Msg.one, tone = pine\Tone.destructive }`
	s.Contains(sheet(`blocks = [pine\field("name", value: "")], answer = pine\action("Erase", does: Msg.one)`), "Give its answer the tone destructive.")
	s.Contains(sheet(`blocks = [pine\field("name", value: "maple")], `+erase), "waits for a word that is typed already.")
	s.Contains(sheet(erase), "has no field to type it in.")
}

func (s *ProgramSuite) TestASheetsWordIsReadWhole() {
	s.mount(strings.Replace(captionsSource, `pine\given("word") ?? ""`, `"maple"`, 1))
	s.Contains(s.rec.HTML("app"), `<p class="mark word">maple</p>`)
}

func (s *ProgramSuite) TestViewsRefuseLinesNobodyCanPick() {
	sheet := func(fields string) string {
		return s.broken(`title = "Post",`, `title = "Post", sheet = pine\Sheet{ title = "Lines", cancels = Msg.two, `+fields+` },`)
	}
	line := `pine\Line{ id = "a", text = "One" }`
	s.Contains(sheet(`lines = [`+line+`]`), "The sheet Lines has lines and no picks to answer with.")
	s.Contains(sheet(`picks = Msg.one, lines = [`+line+`, `+line+`]`), "Two lines in the sheet Lines have the id a.")
	s.Contains(sheet(`picks = Msg.one, lines = [pine\Line{ id = "a", text = "" }]`), "A line in the sheet Lines has no words.")
	s.Contains(sheet(`picks = Msg.one, at = "b", lines = [`+line+`]`), "The sheet Lines opens at b, which is not one of its lines.")
	s.Contains(sheet(`word = "maple", code = "M4", answer = pine\action("One", does: Msg.one)`), "The sheet Lines has a word and a code. Give it one of them.")
}

func (s *ProgramSuite) TestViewsRefuseASheetWithNothingToAnswer() {
	sheet := func(fields string) string {
		return s.broken(`title = "Post",`, `title = "Post", sheet = pine\Sheet{ title = "Read", cancels = Msg.two, `+fields+` },`)
	}
	s.Contains(sheet(``), "The sheet Read has no answer.")
	s.Contains(sheet(`answers = [pine\action("One", does: Msg.one)]`), "The sheet Read has no answer.")
}

// onStage is what pine shows for a stage with these fields.
func (s *ProgramSuite) onStage(fields string) string {
	s.mount(`import "pine";
enum Msg { one }
object Model {}
fun update(_: Model, _: Msg) > void {}
fun act(label: str) > pine\Action { return pine\action(label, does: Msg.one); }
fun view(_: Model) > pine\Screen { return pine\Screen{ title = "Post", stage = pine\Stage{ ` + fields + ` } }; }
fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view); }`)
	return s.rec.HTML("app")
}

func (s *ProgramSuite) TestViewsRefuseAStageThatCannotBeUsed() {
	s.Contains(s.onStage(`says = ""`), "The stage of Post says nothing.")
	s.Contains(s.onStage(`says = "1", controls = [act("A"), act("B"), act("C"), act("D"), act("E"), act("F"), act("G")]`), "A stage has room for six controls, and this one has 7.")
	s.Contains(s.onStage(`says = "1", length = -1`), "has 0 passed of -1")
	s.Contains(s.onStage(`says = "1", id = "a", picks = Msg.one`), "can be picked and nothing says what that means")
	s.Contains(s.onStage(`says = "1", id = "a", after = [pine\Line{ id = "a", text = "2" }]`), "Two lines on the stage of Post have the id a.")
	s.Contains(s.onStage(`says = "1", ask = pine\Ask{ label = "Day", value = "", kind = pine\Kind.secret, types = Msg.one }`), "Day is answered as it is typed, so its kind is words, number or code.")
}

func (s *ProgramSuite) TestAShownThingIsOneOfThree() {
	s.Contains(s.broken(`title = "Post",`, `title = "Post", stage = pine\Stage{ says = "1" },`), "shows one of a list, a home and a stage, and it has 2 of them.")
}

func (s *ProgramSuite) hit(id string, ev Event) {
	s.Require().NoError(s.rec.Dispatch("app", "#"+id, "click", ev))
	s.Require().Empty(s.rec.Errors())
}

func (s *ProgramSuite) change(id, value string) {
	s.Require().NoError(s.rec.Dispatch("app", "#"+id, "change", Event{Value: value}))
	s.Require().Empty(s.rec.Errors())
}

// selected returns the ids of the rows drawn as selected.
func (s *ProgramSuite) selected() []string {
	var ids []string
	for _, part := range strings.Split(s.page(), `id="row-`)[1:] {
		id, rest, _ := strings.Cut(part, `"`)
		tag, _, _ := strings.Cut(rest, ">")
		if strings.Contains(tag, `aria-selected="true"`) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *ProgramSuite) TestGalleryDrawsTheDetailOfItsSelection() {
	s.mountGallery(nil)
	html := s.page()
	s.Equal([]string{"D2VJ"}, s.selected())
	s.Contains(html, "Sony WH-1000XM4 headphones, Ready to list, Asking $120, Owner Nora")
	s.Contains(html, ">List on eBay…<", "asks adds the ellipsis")
	s.NotContains(html, "<input", "a value is plain text until it is edited")
	s.Equal(1, strings.Count(html, `class="b main"`))
	s.Contains(html, `<li class="now needed" aria-current="step">`)
}

func (s *ProgramSuite) TestGallerySelectsByClickShiftAndCommand() {
	s.mountGallery(nil)
	s.hit("row-M3XD", Event{})
	s.Equal([]string{"M3XD"}, s.selected())
	s.hit("row-B4HW", Event{Shift: true})
	s.Equal([]string{"M3XD", "R9TA", "B4HW"}, s.selected())
	s.hit("row-R9TA", Event{Command: true})
	s.Equal([]string{"M3XD", "B4HW"}, s.selected())
	s.Contains(s.page(), ">2 Items<")
	s.Contains(s.page(), ">Mixed<", "their owners differ")
}

func (s *ProgramSuite) TestGalleryArrowsAnswerOnlyInTheRows() {
	s.mountGallery(map[string]string{"selected": "K7Q2"})
	s.False(s.press(KeyPress{Key: "ArrowDown"}))
	s.True(s.press(KeyPress{Key: "ArrowDown", Area: "rows"}))
	s.Equal([]string{"M3XD"}, s.selected())
	s.Equal([]string{"row-M3XD"}, s.rec.Focused())
	s.hit("row-M3XD", Event{})
	s.False(s.press(KeyPress{Key: "a", Area: "rows"}))
	s.True(s.press(KeyPress{Key: "a", Area: "rows", Modified: true, Command: true}))
	s.Len(s.selected(), 12)
}

func (s *ProgramSuite) TestGalleryPutsTheRecordsActionsInTheBar() {
	s.mountGallery(nil)
	_, bar, found := strings.Cut(s.page(), `<div class="bar"`)
	s.Require().True(found)
	bar, acts, found := strings.Cut(bar, `<div class="acts"`)
	s.Require().True(found)
	s.Contains(bar, ">History<")
	s.Contains(bar, ">Delete<")
	s.NotContains(bar, ">Print Label…<")
	s.Contains(acts, ">Print Label…<")
	s.NotContains(acts, ">Delete<")
}

func (s *ProgramSuite) TestGalleryShowsEachPictureOnce() {
	s.mountGallery(nil)
	s.NotContains(s.page(), `id="shot-0"`)
	s.hit("shot-2", Event{})
	s.Contains(s.page(), `id="shot-0"`)
	s.NotContains(s.page(), `id="shot-2"`)
}

func (s *ProgramSuite) TestGalleryDeleteActsAtOnceAndUndoes() {
	s.mountGallery(nil)
	s.hit("act--Delete", Event{})
	s.NotContains(s.page(), `id="row-D2VJ"`)
	s.Equal("undo", s.rec.Focused()[0])
	s.hit("undo", Event{})
	s.Contains(s.page(), `id="row-D2VJ"`)
	s.NotContains(s.page(), `id="undo"`)
}

func (s *ProgramSuite) TestGallerySheetTakesTheFocusAndGivesItBack() {
	s.mountGallery(map[string]string{"selected": "K7Q2"})
	s.hit("act--Something Else", Event{})
	s.Contains(s.page(), `<div class="app" inert="">`)
	s.Equal("option-sheet-box-Padded envelope, 6 x 9", s.rec.Focused()[0])
	s.True(s.press(KeyPress{Key: "Escape"}))
	s.Equal("act--Something Else", s.rec.Focused()[0])
	s.hit("act--Something Else", Event{})
	s.change("option-sheet-box-Medium box, 12 x 10 x 4", "Medium box, 12 x 10 x 4")
	s.True(s.press(KeyPress{Key: "Enter", Typing: true, Area: "sheet"}))
	s.Contains(s.page(), `id="link-Packed in"`)
	s.NotContains(s.page(), `role="dialog"`)
}

func (s *ProgramSuite) TestGalleryOpenPlacesKeepTabOutOfTheRest() {
	s.mountGallery(nil)
	s.hit("places-open", Event{})
	s.Contains(s.page(), `<header class="top" inert="">`)
	s.True(s.press(KeyPress{Key: "Escape"}))
	s.NotContains(s.page(), "inert")
	s.Equal("places-open", s.rec.Focused()[0])
}

// sheetsSource is a program where one sheet opens another. The second goes
// back to the first on Cancel, and its answer closes both.
const sheetsSource = `import "pine";
enum Msg { log, wipe, back, done }
object Model { at: int = 0 }
fun update(model: Model, msg: Msg) > void {
    model.at = match (msg) { .log -> 1, .wipe -> 2, .back -> model.at - 1, .done -> 0 };
}
fun view(model: Model) > pine\Screen {
    return pine\Screen{
        title = "Log",
        stage = pine\Stage{ says = "Logged", controls = [pine\action("Open", does: Msg.log, asks: true)] },
        sheet = if (model.at == 0) null else if (model.at == 1) pine\Sheet{
            title = "The log",
            blocks = [pine\reading("Kept", value: "30 days", act: pine\action("Delete", does: Msg.wipe, asks: true))],
            answer = pine\action("Copy", does: Msg.done),
            cancels = Msg.back,
        } else pine\Sheet{
            title = "Delete it?",
            answer = pine\action("Delete All", does: Msg.done),
            cancels = Msg.back,
        },
    };
}
fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view); }`

func (s *ProgramSuite) TestAScriptsMicrophoneHasASign() {
	s.mount(strings.Replace(sheetsSource, `title = "Log",`, `title = "Log", hears = "to hear you move",`, 1))
	s.NotContains(s.rec.HTML("app"), "to hear you move", "the microphone is off")
	s.rec.UseMicrophone(false, true)
	s.Equal("Microphone Not On Yet", s.rec.Signed())
	s.rec.UseMicrophone(true, false)
	s.Equal("Microphone On", s.rec.Signed())
	s.Contains(s.rec.HTML("app"), `role="status">Microphone On<span class="because">to hear you move</span></p>`)
	s.rec.UseMicrophone(false, false)
	s.Empty(s.rec.Signed())
	s.NotContains(s.rec.HTML("app"), "to hear you move")
}

func (s *ProgramSuite) TestAMicrophoneThatIsOnIsSaidFirst() {
	s.mountVoice()
	s.rec.UseMicrophone(true, false)
	s.Equal("Microphone On", s.rec.Signed())
	s.Require().NoError(s.rec.EndSpeech(nil))
	s.Equal("Listening", s.rec.Signed())
	s.rec.UseMicrophone(false, true)
	s.Equal("Listening", s.rec.Signed())
}

func (s *ProgramSuite) TestABrokenScreenStillSaysTheMicrophoneIsOn() {
	s.mount(strings.Replace(sheetsSource, `title = "Delete it?",`, `title = "Delete it?", lines = [pine\Line{ id = "a", text = "A" }],`, 1))
	s.rec.UseMicrophone(true, false)
	s.hit("act-stage-Open", Event{})
	s.hit("act-sheet-Kept-Delete", Event{})
	s.Contains(s.rec.HTML("app"), `role="alert"`)
	s.Contains(s.rec.HTML("app"), "Microphone On")
}

func (s *ProgramSuite) TestTheReasonForTheMicrophoneFitsItsSign() {
	s.mount(strings.Replace(sheetsSource, `title = "Log",`, `title = "Log", hears = "to hear how loud the room is and whether you move",`, 1))
	s.Contains(s.rec.HTML("app"), "The sign has room for 40.")
}

func (s *ProgramSuite) TestAPageKnowsItsRoom() {
	s.mount(sheetsSource)
	s.False(s.rec.Dimmed())
	s.SetupTest()
	s.mount(strings.Replace(sheetsSource, "view: view);", `view: view, room: pine\Room.dark);`, 1))
	s.True(s.rec.Dimmed())
}

func (s *ProgramSuite) TestFocusFollowsOneSheetIntoAnother() {
	s.mount(sheetsSource)
	s.hit("act-stage-Open", Event{})
	s.Equal([]string{"cancel"}, s.rec.Focused())
	inner := regexp.MustCompile(`id="(act-[^"]*Delete)"`).FindStringSubmatch(s.rec.HTML("app"))
	s.Require().Len(inner, 2)

	s.hit(inner[1], Event{})
	s.Contains(s.rec.HTML("app"), "Delete it?")
	s.Equal("cancel", s.rec.Focused()[0], "the second sheet takes the focus")
	s.True(s.press(KeyPress{Key: "Escape"}))
	s.Contains(s.rec.HTML("app"), "The log")
	s.Equal([]string{inner[1], "cancel"}, s.rec.Focused(), "the first gets it back where it was")

	s.hit(inner[1], Event{})
	s.hit("act-sheet-Delete All", Event{})
	s.NotContains(s.rec.HTML("app"), `role="dialog"`)
	s.Equal("act-stage-Open", s.rec.Focused()[0], "the button under both gets it back")
}

func (s *ProgramSuite) TestAViewMayAskWhatThePageWasGiven() {
	s.mount(strings.Replace(sheetsSource, `says = "Logged"`, `says = pine\given("words") ?? "Logged"`, 1))
	s.hit("act-stage-Open", Event{})
	s.Contains(s.rec.HTML("app"), "Logged")
	s.Contains(s.rec.HTML("app"), "The log")
}

func (s *ProgramSuite) TestFocusEndsBesideAnAnswerInTheOrderShown() {
	s.mount(strings.Replace(captionsSource, `asks = pine\given("asks") != null`, `asks = true`, 1))
	s.Require().NoError(s.rec.Dispatch("app", "#ask", "input", Event{Value: "kettle"}))
	s.hit("act-ask-Go to Line 6", Event{})
	s.hit("cancel", Event{})
	s.Equal([]string{"ask", "act-ask-Go to Line 5", "act-stage-Previous Line"}, s.rec.FocusedElse()[:3])
}

// arrive mounts the arrivals demo, whose timer brings show, and starts that
// timer, which rings after 900 milliseconds.
func (s *ProgramSuite) arrive(show string) {
	s.mountWith(arrivalsSource, map[string]string{"show": show})
	s.hit("act-top-Start Timer", Event{})
}

// jot types a note while 100 milliseconds pass for each letter.
func (s *ProgramSuite) jot(note string) {
	for i := range note {
		s.Require().NoError(s.rec.Dispatch("app", "#field-note", "input", Event{Value: note[:i+1]}))
		s.rec.Advance(100)
	}
}

func (s *ProgramSuite) focus() string { return s.rec.Active(s.rec.roots["app"]) }

func (s *ProgramSuite) TestATimersSheetWaitsWhileAPersonTypes() {
	s.arrive("break")
	s.jot("milk and eggs")
	page := s.page()
	s.Equal("field-note", s.focus())
	s.Contains(page, `value="milk and eggs"`)
	s.NotContains(page, `role="dialog"`)
	s.Regexp(`role="status"><span class="">Time for a Break is waiting\.</span><button[^>]*aria-label="Open Time for a Break"`, page)

	s.rec.Advance(60000)
	s.NotContains(s.page(), `role="dialog"`, "only the person opens it")
}

func (s *ProgramSuite) TestATimersSheetWaitsWhileAPersonReads() {
	s.arrive("break")
	s.rec.Advance(1000)
	s.NotContains(s.page(), `role="dialog"`)
	s.Contains(s.page(), "Time for a Break is waiting.")
	s.NotEqual("cancel", s.focus())
}

func (s *ProgramSuite) TestATimersSheetWaitsWhenNothingHasTheFocus() {
	s.arrive("break")
	s.rec.active = ""
	s.rec.Advance(1000)
	s.Empty(s.focus())
	s.Contains(s.page(), "Time for a Break is waiting.")
}

func (s *ProgramSuite) TestASheetThatWaitsOpensWhenPressed() {
	s.arrive("break")
	s.jot("milk and eggs")
	s.hit("waiting-open", Event{})
	s.Equal("cancel", s.focus())
	s.Contains(s.page(), `aria-modal="true"`)
	s.NotContains(s.page(), "is waiting")

	s.hit("cancel", Event{})
	s.Contains(s.page(), `value="milk and eggs"`, "what was typed is still there")
	s.NotContains(s.page(), "is waiting")
	s.NotEmpty(s.focus())
}

func (s *ProgramSuite) TestAnExportWaitsForAPersonWhoMovedOn() {
	s.mountWith(arrivalsSource, nil)
	s.hit("act-home-Export", Event{})
	s.jot("milk and eggs and tea")
	s.Equal("field-note", s.focus())
	s.Contains(s.page(), `value="milk and eggs and tea"`)
	s.Contains(s.page(), "Export Ready is waiting.")
}

func (s *ProgramSuite) TestAnExportWaitsForAPersonWhoOnlyScrolled() {
	s.mountWith(arrivalsSource, nil)
	s.hit("act-home-Export", Event{})
	s.rec.Advance(200)
	s.rec.Act()
	s.rec.Advance(3000)
	s.Contains(s.page(), "Export Ready is waiting.")
}

func (s *ProgramSuite) TestAnExportComesToAPersonWhoStayed() {
	s.mountWith(arrivalsSource, nil)
	s.hit("act-home-Export", Event{})
	s.rec.active = ""
	s.rec.Advance(1500)
	s.NotContains(s.page(), "aria-modal")
	s.Empty(s.focus(), "it is shown before it takes anything")
	s.rec.Advance(500)
	s.Contains(s.page(), `aria-modal="true"`)
	s.Equal("cancel", s.focus())
}

func (s *ProgramSuite) TestAnAnswerToAPressOpensAtOnce() {
	s.mount(strings.Replace(arrivalsSource, "after(1500", "after(900", 1))
	s.hit("act-home-Export", Event{})
	s.rec.Advance(900)
	s.Contains(s.page(), `aria-modal="true"`)
	s.Equal("cancel", s.focus())
}

func (s *ProgramSuite) TestAnUrgentSheetShowsAtOnceAndTakesNoKey() {
	s.arrive("lost")
	s.jot("milk and eggs")
	page := s.page()
	s.Contains(page, `role="alertdialog" aria-label="Connection Lost" aria-describedby="sheet-about"`)
	s.Contains(page, `role="alert"><h2 class="title">Connection Lost</h2>`)
	s.NotContains(page, "inert")
	s.Equal("field-note", s.focus())
	s.Contains(page, `value="milk and eggs"`)

	s.hit("act-sheet-Sign In", Event{})
	s.False(s.press(KeyPress{Key: "Enter", Typing: true, Area: "sheet"}))
	s.press(KeyPress{Key: "Escape"})
	s.Contains(s.page(), "Connection Lost", "nothing on its way answers it")
}

func (s *ProgramSuite) TestAnUrgentSheetTakesTheFocusOnceAPersonStops() {
	s.arrive("lost")
	s.jot("milk and eggs")
	s.rec.Advance(1000)
	s.Equal("cancel", s.focus())
	s.Contains(s.page(), `aria-modal="true"`)
	s.NotContains(s.page(), `role="alert"`)

	s.hit("cancel", Event{})
	s.Equal("field-note", s.focus(), "it goes back where they were")
	s.Contains(s.page(), `value="milk and eggs"`)
}

func (s *ProgramSuite) TestFocusLeavesAButtonThatWentByItself() {
	s.arrive("gone")
	s.rec.active = "act-top-Stop Timer"
	s.rec.Advance(1000)
	s.Equal("field-note", s.focus())
}

func (s *ProgramSuite) TestFocusEndsBesideAButtonThatWent() {
	source := strings.Replace(sheetsSource, `controls = [pine\action("Open", does: Msg.log, asks: true)]`,
		`controls = if (model.at < 0) [pine\action("Before", does: Msg.back)] else [pine\action("Before", does: Msg.back), pine\action("Open", does: Msg.log, asks: true)]`, 1)
	source = strings.Replace(source, ".back -> model.at - 1", ".back -> -1", 1)
	source = strings.Replace(source, "if (model.at == 0) null", "if (model.at < 1) null", 1)
	s.mount(source)
	s.hit("act-stage-Open", Event{})
	s.hit("cancel", Event{})
	s.NotContains(s.rec.HTML("app"), "act-stage-Open")
	s.Equal("act-stage-Open", s.rec.Focused()[0])
	others := s.rec.FocusedElse()
	s.Equal("act-stage-Before", others[0], "what was beside it")
	s.Equal("title", others[len(others)-1], "and never nothing")
	s.Contains(s.rec.HTML("app"), `id="title"`)
}

func (s *ProgramSuite) TestViewsRefuseAnUnaskedSheet() {
	source := strings.Replace(gallerySource, "does: Do.other, asks: true", "does: Do.other", 1)
	s.Require().NotEqual(gallerySource, source)
	s.mountWith(source, map[string]string{"selected": "K7Q2"})
	s.hit("act--Something Else", Event{})
	s.Contains(s.rec.HTML("app"), "does not say that it asks")
}

func (s *ProgramSuite) TestGalleryEditStagesUntilApplied() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.NotContains(s.page(), `id="field-ask"`)
	s.hit("change", Event{})
	s.Contains(s.page(), ">Editing<")
	s.NotContains(s.page(), `id="act--Delete"`)
	s.NotContains(s.page(), ">Take Down…<")
	s.change("field-ask", "129")
	s.hit("keep", Event{})
	s.Contains(s.page(), "down $11, 8%")
	s.Contains(s.page(), ">1 change not applied<")
	s.Contains(s.page(), "Asking $140", "the row keeps what is stored")
	s.hit("review", Event{})
	s.Contains(s.page(), "Apply 1 Change?")
	s.NotContains(s.page(), "line long", "a price stays on one line")
	s.Contains(s.page(), "Also changes the live listing on eBay.")
	s.hit("apply", Event{})
	s.Contains(s.page(), "Applied 1 change.")
	s.Contains(s.page(), "Asking $129")
	s.NotContains(s.page(), `id="review"`)
}

func (s *ProgramSuite) TestGalleryCancelDropsOnlyThisRound() {
	s.mountGallery(map[string]string{"selected": "G5ZK", "staged": "two"})
	s.Contains(s.page(), ">3 changes not applied<", "they outlive the page")
	s.hit("change", Event{})
	s.change("field-brand", "Dickies")
	s.hit("drop", Event{})
	s.Contains(s.page(), ">3 changes not applied<")
	s.NotContains(s.page(), "Dickies")
}

func (s *ProgramSuite) TestGalleryLeavingAnItemKeepsItsEdits() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.hit("change", Event{})
	s.change("field-ask", "129")
	s.hit("row-H1RS", Event{})
	s.Equal([]string{"H1RS"}, s.selected())
	s.Contains(s.page(), ">1 change not applied<")
}

func (s *ProgramSuite) TestGalleryEditsSeveralItems() {
	s.mountGallery(map[string]string{"selected": "M3XD,B4HW,G5ZK"})
	s.hit("change", Event{})
	s.change("field-own", "Nora")
	s.hit("keep", Event{})
	s.Contains(s.page(), ">2 changes not applied<", "the sold item keeps its owner")
}

func (s *ProgramSuite) TestGalleryOffersEditOnlyWhenSomethingTickedCanChange() {
	s.mountGallery(nil)
	s.hit("select", Event{})
	offers := func() []bool {
		return []bool{strings.Contains(s.page(), `id="edit"`), strings.Contains(s.page(), `id="change"`)}
	}
	s.Equal([]bool{false, false}, offers(), "nothing is ticked")

	s.hit("row-K7Q2", Event{})
	s.hit("row-R9TA", Event{})
	s.Contains(s.page(), "2 Selected")
	s.Equal([]bool{false, false}, offers(), "both are sold")
	s.Contains(s.page(), "Print 1 Label", "the other is not packed")

	s.hit("row-B4HW", Event{})
	s.Equal([]bool{true, true}, offers(), "one can change")
	for _, label := range []string{"Edit 1<", "Mark 1 as Shipped", "Print 2 Labels", "Delete 3<"} {
		s.Contains(s.page(), label)
	}
	s.hit("act--Mark 1 as Shipped", Event{})
	s.Contains(s.page(), "R9TA is shipped.", "the action reaches only the row it counted")
}

func (s *ProgramSuite) TestViewsRefuseACountOfRowsAnActionDoesNotTouch() {
	several := strings.NewReplacer(
		`else [row]`, `else [row, pine\Row{ id = "b", name = "Bill" }]`,
		`else ["a"]`, `else ["a", "b"]`,
		`"Archive"`, `"Archive 1"`,
	).Replace(rulesSource)
	s.mount(several)
	s.Contains(s.rec.HTML("app"), "Archive 1 counts 1 and acts on 2.")
	s.mount(strings.Replace(several, `does: Msg.two)`, `does: Msg.two, rows: ["b"])`, 1))
	s.NotContains(s.rec.HTML("app"), "Archive 1 counts")
}

func (s *ProgramSuite) TestGalleryCallsAFieldOneThingEverywhere() {
	s.mountGallery(map[string]string{"selected": "H1RS", "staged": "two"})
	s.Contains(s.page(), `<span class="floor">Minimum</span>`)
	s.Contains(s.page(), `<span class="of">Minimum</span>`)
	s.hit("review", Event{})
	s.Contains(s.page(), "Undo the change to Minimum")
	s.NotContains(s.page(), "Floor")
}

func (s *ProgramSuite) TestGalleryAnEmptyListSaysWhy() {
	s.mountGallery(map[string]string{"empty": "all"})
	s.Contains(s.page(), "Nothing here yet.")
	s.Contains(s.page(), `id="act-top-New Item"`)
	s.NotContains(s.page(), "Select Multiple", "there is nothing to select")
	s.NotContains(s.page(), "Pick from the list")
	s.NotContains(s.page(), `role="listbox"`)
	s.mountGallery(map[string]string{"empty": "ready"})
	s.Contains(s.page(), "Nothing waiting. Every item is listed.")
}

func (s *ProgramSuite) TestViewsRefuseAnEmptyListWithNoReason() {
	s.mount(strings.NewReplacer(`empty = pine\Empty{ why = "No post." },`, "", "gone: bool = false", "gone: bool = true").Replace(rulesSource))
	s.Contains(s.rec.HTML("app"), "The list Post is empty and does not say why.")
}

func (s *ProgramSuite) TestGalleryAddingAnItemEndsWithItsCode() {
	s.mountGallery(map[string]string{})
	s.hit("act-top-New Item", Event{})
	s.hit("act-sheet-Add", Event{})
	s.Contains(s.page(), "Give it a name first.")
	s.change("field-sheet-title", "Wool coat")
	s.hit("act-sheet-Add", Event{})
	s.Contains(s.page(), "Write This on the Bag")
	s.Contains(s.page(), "Q, 8, T, N", "a screen reader spells it")
	s.NotContains(s.page(), `id="cancel"`)
	s.Equal([]string{"act-sheet-Done"}, s.rec.Focused())
	s.hit("act-sheet-Done", Event{})
	s.NotContains(s.page(), `role="dialog"`)
	s.Equal([]string{"Q8TN"}, s.selected())
}

func (s *ProgramSuite) TestViewsRefuseAQuestionWithNoWayOut() {
	s.mount(strings.Replace(rulesSource, `title = "Post",`, `title = "Post", sheet = pine\Sheet{ title = "Who?", blocks = [pine\field("name", value: "")], answer = pine\action("Send It", does: Msg.three) },`, 1))
	s.Contains(s.rec.HTML("app"), "The sheet Who? asks something and cannot be cancelled.")
}

func (s *ProgramSuite) TestGalleryWarnsWhileANameIsTooLong() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.NotContains(s.page(), "too long for")
	s.hit("change", Event{})
	s.change("field-title", strings.Repeat("a", 81))
	s.hit("keep", Event{})
	s.Contains(s.page(), "The name is 1 character too long for eBay.")
}

func (s *ProgramSuite) TestGalleryAPageOpensInTheBrowser() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.Contains(s.page(), `href="https://example.com/G5ZK"`)
	s.Contains(s.page(), ", opens in the browser")
}

func (s *ProgramSuite) TestViewsRefuseAPageWithNoWebAddress() {
	s.mount(strings.Replace(rulesSource, `                actions = [`, `                groups = [pine\Group{ heading = "", blocks = [pine\reading("Site", value: "Open", page: pine\Page{ name = "Open", address = "javascript:alert(1)" })] }],
                actions = [`, 1))
	s.Contains(s.rec.HTML("app"), "The page Open has no address starting with https:// or http://.")
}

func (s *ProgramSuite) TestGalleryHomeOpensWhatNeedsAPerson() {
	s.mountGallery(map[string]string{"at": "home"})
	s.Contains(s.page(), "things to do")
	s.NotContains(s.page(), `class="detail"`)
	s.hit("home-supplies-Padded envelope, 6 x 9", Event{})
	s.Contains(s.page(), `<h1 class="" id="title" tabindex="-1">Supplies</h1>`)
	s.hit("return", Event{})
	s.Contains(s.page(), `<h1 class="" id="title" tabindex="-1">Home</h1>`)
	s.Equal("home-supplies-Padded envelope, 6 x 9", s.rec.Focused()[0])
	s.hit("job-K7Q2-act", Event{})
	s.Equal([]string{"K7Q2"}, s.selected())
	s.hit("return", Event{})
	s.Equal("job-K7Q2-act", s.rec.Focused()[0])
}

// todo mounts the demo of things to do with flags.
func (s *ProgramSuite) todo(flags map[string]string) { s.mountWith(jobsSource, flags) }

// cards is how many things to do are on the page.
func (s *ProgramSuite) cards() int { return strings.Count(s.page(), `<li class="job">`) }

func (s *ProgramSuite) TestAThingToDoIsACardWithOneMainButton() {
	s.todo(map[string]string{"show": "three"})
	s.Equal(3, s.cards())
	s.Contains(s.page(), ">3 things to do</h2>")
	s.Equal(1, strings.Count(s.page(), `class="b main"`), "only the first leads")
	s.Contains(s.page(), `aria-label="Take Down from Depop, J.Crew cashmere crewneck sweater"`)
	s.False(s.press(KeyPress{Key: "Enter"}), "Enter on the page does none of them")
}

func (s *ProgramSuite) TestHomeWithNothingToDoSaysSo() {
	s.todo(map[string]string{"show": "none"})
	s.Zero(s.cards())
	s.Contains(s.page(), "Nothing needs you now.")
}

func (s *ProgramSuite) TestManyThingsToDoShowThreeUntilAsked() {
	s.todo(map[string]string{"show": "many"})
	s.Equal(3, s.cards())
	s.Contains(s.page(), ">9 things to do</h2>")
	s.Contains(s.page(), ">Show 6 More<")
	s.hit("jobs-more", Event{})
	s.Equal(9, s.cards())
	s.Equal("job-ship-M3TX-name", s.focus())
	s.hit("jobs-more", Event{})
	s.Equal(3, s.cards())
	s.Equal("jobs-more", s.focus())
}

func (s *ProgramSuite) TestAThingDoneMovesTheFocusToTheNext() {
	s.todo(nil)
	s.hit("job-down-K7Q2-act", Event{})
	s.rec.Advance(700)
	s.Equal(2, s.cards())
	s.Contains(s.page(), "Taken down.")
	s.Equal("job-sign-poshmark-act", s.focus())

	s.hit("job-sign-poshmark-act", Event{})
	s.Equal(2, s.cards(), "a second press on its way does not do the next one")
	s.Contains(s.page(), "The list moved just then. Press again.")
	s.rec.Advance(500)
	s.hit("job-sign-poshmark-act", Event{})
	s.Equal(1, s.cards())
	s.Equal("job-ship-K7Q2-act", s.focus())
}

func (s *ProgramSuite) TestTheLastThingDoneLeavesTheFocusOnTheTitle() {
	s.todo(map[string]string{"show": "one"})
	s.hit("job-down-K7Q2-act", Event{})
	s.rec.Advance(700)
	s.Zero(s.cards())
	s.Equal("title", s.focus())
}

func (s *ProgramSuite) TestAThingThatFailedStaysAndSaysWhy() {
	s.todo(map[string]string{"fails": "yes"})
	s.hit("job-down-K7Q2-act", Event{})
	s.rec.Advance(700)
	s.Equal(3, s.cards())
	s.Contains(s.page(), `role="status">Depop did not answer, so it may still be up.</p>`)
	s.Equal("job-down-K7Q2-act", s.focus())
	s.hit("job-down-K7Q2-act", Event{})
	s.rec.Advance(700)
	s.Equal(2, s.cards())
}

func (s *ProgramSuite) TestAThingNotNeededAnyMorePassesTheFocusOn() {
	s.todo(map[string]string{"turns": "sold"})
	s.rec.active = "job-down-K7Q2-act"
	s.rec.Advance(1500)
	s.Equal("job-sign-poshmark-act", s.focus())
	s.Contains(s.page(), "J.Crew cashmere crewneck sweater is off the list.")
}

func (s *ProgramSuite) TestANewThingToDoIsToldAndTakesNoFocus() {
	s.todo(map[string]string{"turns": "new"})
	s.rec.active = "job-ship-K7Q2-act"
	s.rec.Advance(1500)
	s.Equal(4, s.cards())
	s.Equal("job-ship-K7Q2-act", s.focus())
	s.Contains(s.page(), "New to do: Filson tote.")
	s.hit("job-ship-K7Q2-act", Event{})
	s.Equal(4, s.cards(), "it slid under the press")
}

func (s *ProgramSuite) TestTheCardAPersonIsOnStaysShown() {
	s.todo(map[string]string{"show": "many", "turns": "new"})
	s.rec.active = "job-ship-K7Q2-act"
	s.rec.Advance(1500)
	s.Equal(4, s.cards())
	s.Equal("job-ship-K7Q2-act", s.focus())
}

// refusesTodo mounts the demo with one line of it changed, and wants says in
// place of the page.
func (s *ProgramSuite) refusesTodo(line, changed, says string) {
	s.Require().Contains(jobsSource, line)
	s.mount(strings.Replace(jobsSource, line, changed, 1))
	s.Contains(s.rec.HTML("app"), says)
}

func (s *ProgramSuite) TestAThingToDoIsShownNoOtherWay() {
	s.refusesTodo(`jobs = model.needs.map(job),`, `next = pine\action("Pack", does: Msg.ship),`, "Pack is a thing to do on Home. Make it a Job")
	s.refusesTodo(`said = model.said,`, `said = model.said, actions = [pine\needed("Pack", does: Msg.ship)],`, "Pack is a thing to do on Home. Make it a Job")
	s.refusesTodo(`next = "Sold on eBay",`, `next = "Has to be sent", due = true,`, "The row Woolrich wool blanket on Home waits on a person. Make it a Job")
}

func (s *ProgramSuite) TestAThingToDoIsWhole() {
	s.refusesTodo(`jobs = model.needs.map(job),`, `jobs = model.needs.map(job), next = pine\action("Pack", does: Msg.ship),`, "Home has things to do and something else")
	s.refusesTodo(`act = pine\action(n.label`, `act = pine\needed(n.label`, "pine picks the main button among things to do")
	s.refusesTodo(`why = n.why, problem`, `why = "", problem`, "does not say why it needs a person now")
	s.refusesTodo("        id = n.id, name", "        id = \"one\", name", "Two Jobs on Home have the id one.")
	s.refusesTodo(`place = n.place,`, `place = "attic",`, "opens attic, which is not one of this Screen")
}

func (s *ProgramSuite) TestGalleryGuideIsLeftAndPickedUpAgain() {
	s.mountGallery(map[string]string{"at": "home", "guide": "1"})
	s.NotContains(s.page(), `role="dialog"`, "it stands in the page and covers nothing")
	s.hit("guide-next", Event{})
	s.Contains(s.page(), "Type a name first")
	s.change("field-person", "Ines")
	s.hit("guide-leave", Event{})
	s.Contains(s.page(), "Getting started, step 1 of 4: People")
	s.Equal("guide-step", s.rec.Focused()[0])
	s.hit("guide-open", Event{})
	s.Contains(s.page(), `value="Ines"`, "leaving kept what was typed")
	s.True(s.press(KeyPress{Key: "Enter", Typing: true, Area: "guide"}))
	s.Contains(s.page(), "Add one thing to sell")
	s.Contains(s.page(), ">Skip<")
	s.hit("act-guide-New Item", Event{})
	s.change("field-sheet-title", "Wool coat")
	s.hit("act-sheet-Add", Event{})
	s.hit("act-sheet-Done", Event{})
	s.NotContains(s.page(), ">Skip<")
	s.hit("guide-next", Event{})
	s.hit("guide-next", Event{})
	s.Contains(s.page(), ">Finish<")
	s.hit("guide-next", Event{})
	s.Contains(s.page(), "You are set up.")
	s.NotContains(s.page(), "Getting started")
}

// onHome is the rules program with a Home in place of its list.
func (s *ProgramSuite) onHome(home string) string {
	start, end := strings.Index(rulesSource, "        list = "), strings.LastIndex(rulesSource, "        },\n    };")
	s.Require().Positive(start)
	s.Require().Greater(end, start)
	placed := strings.NewReplacer(`pine\Row{ `, `pine\Row{ place = "all", `, ", due = true", "").Replace(rulesSource[:start])
	s.mount(placed + "        home = pine\\Home{ " + home + rulesSource[end+len("        "):])
	return s.rec.HTML("app")
}

func (s *ProgramSuite) TestViewsRefuseAHomeRowThatNeedsNothing() {
	s.Contains(s.onHome(`says = "Hello.", parts = [pine\Part{ heading = "Now", rows = [pine\Row{ id = "b", name = "Bill", next = "To pay" }, row] }] `), "The row Bill on Home has no place to open.")
	s.Contains(s.onHome(`says = "Hello.", parts = [pine\Part{ heading = "Now", rows = [pine\Row{ id = "a", name = "Bill", place = "all" }, row] }] `), "The row Bill is on Home and does not say why.")
}

func (s *ProgramSuite) TestViewsRefuseAGuideStepWithTwoThingsToDo() {
	s.Contains(s.onHome(`says = "Hello.", parts = [pine\Part{ heading = "Now", rows = [row] }], guide = pine\Guide{ title = "Start", steps = ["One"], at = 0, asks = "Who?", blocks = [pine\field("name", value: "")], act = pine\action("Send", does: Msg.one), goes = Msg.two, leaves = Msg.three, returns = Msg.four } `), "The step One has fields and Send. Give each step one thing to do.")
}

func (s *ProgramSuite) TestGalleryConnectsAPhone() {
	s.mountGallery(map[string]string{"at": "connections", "selected": "eBay"})
	s.hit("act-top-Connect a Phone", Event{})
	s.Contains(s.page(), `<p class="way">http://studio.local:8420</p>`)
	s.Contains(s.page(), `class="scan" src="data:image/svg+xml,`)
	s.Contains(s.page(), "If it does not connect")
	s.Contains(s.page(), `<p class="joined" role="status"></p>`, "it is there to be heard before the phone arrives")
	s.hit("act-sheet-Done", Event{})
	s.NotContains(s.page(), `role="dialog"`)

	s.mountGallery(map[string]string{"at": "connections", "selected": "eBay", "phone": "joined"})
	s.Contains(s.page(), "The phone is connected.")
	s.NotContains(s.page(), `class="scan"`)
}

func (s *ProgramSuite) TestGalleryAPageWithOneJobTakesACode() {
	s.mountGallery(map[string]string{"at": "code"})
	s.Contains(s.page(), `autocomplete="one-time-code" autocapitalize="characters"`)
	s.change("field-pin", "ABCD")
	s.hit("act-needed", Event{})
	s.Contains(s.page(), "That is not the code on the computer.")
	s.Contains(s.page(), `value="ABCD"`, "a refused code stays to be mended")
	s.change("field-pin", "K7Q2")
	s.True(s.press(KeyPress{Key: "Enter", Typing: true, Area: "home"}))
	s.Contains(s.page(), "Bag G5ZK needs 3 more pictures.")
}

func (s *ProgramSuite) pick(id string, files ...device.File) {
	s.Require().NoError(s.rec.Dispatch("app", "#"+id, "change", Event{Files: files}))
	s.Require().Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestGalleryShowsEachPictureBeforeItIsSent() {
	s.mountGallery(map[string]string{"at": "phone"})
	s.Contains(s.page(), `id="take-front" type="file" accept="image/*" data-again="" aria-label="Take Picture, Front" capture="environment"`)
	s.pick("take-front")
	s.NotContains(s.page(), "Not sent yet", "closing the camera takes nothing")

	s.pick("take-front", device.File{ID: 1, Name: "a.jpg"})
	s.Contains(s.page(), `alt="Front, as taken"`)
	s.Equal([]string{"resend-front", "untake-front"}, s.rec.Focused()[:2])
	s.pick("choose-", device.File{ID: 2, Name: "b.jpg"}, device.File{ID: 3, Name: "c.jpg"}, device.File{ID: 4, Name: "d.jpg"})
	s.Contains(s.page(), `alt="Tag, as taken"`, "several chosen together fill what is wanted first")
	s.Contains(s.page(), "Picture 4")
	s.Contains(s.page(), "Send 4 Pictures")

	s.hit("untake-more-3", Event{})
	s.NotContains(s.page(), "Picture 4")
	s.hit("act-needed", Event{})
	s.Contains(s.page(), `<progress value="41" max="100" aria-label="Front, sent so far">`)
	s.NotContains(s.page(), "Remove", "a picture on its way is not taken back")
}

func (s *ProgramSuite) TestGalleryAPictureThatFailedIsTriedAgain() {
	s.mountGallery(map[string]string{"at": "phone", "shots": "failed"})
	s.Contains(s.page(), "The computer did not answer, so this picture is still here.")
	s.hit("resend-back", Event{})
	s.Contains(s.page(), `aria-label="Back, sent so far"`)
}

func (s *ProgramSuite) TestGalleryTakesPicturesWithoutTheLiveCamera() {
	s.mountGallery(map[string]string{"at": "camera"})
	s.Contains(s.page(), `<canvas id="camera" width="960" height="480"`)
	s.rec.Ops()
	s.pick("choose-", device.File{ID: 1, Name: "a.jpg"})
	s.Contains(s.page(), "Not sent yet")
	s.NotContains(strings.Join(s.rec.Ops(), "\n"), "canvas", "a redraw leaves the live picture alone")
	s.mountGallery(map[string]string{"at": "camera", "camera": "refused"})
	s.NotContains(s.page(), "<canvas")
	s.Contains(s.page(), "This browser did not allow the camera.")
	s.Contains(s.page(), `id="take-"`)
}

func (s *ProgramSuite) TestViewsDrawTheLiveCameraFirst() {
	page := s.onHome(`says = "Hello.", parts = [pine\Part{ heading = "Now", rows = [row] }], blocks = [pine\shots(pine\Shots{ all = [], takes = Msg.one, removes = Msg.two, retries = Msg.three, more = true }), pine\live(pine\Live{})] `)
	s.Require().Contains(page, "<canvas")
	s.Less(strings.Index(page, "<canvas"), strings.Index(page, `id="take-"`))
}

func (s *ProgramSuite) TestViewsOfferOneWayToChooseForEverySlot() {
	page := s.onHome(`says = "Hello.", parts = [pine\Part{ heading = "Now", rows = [row] }], blocks = [pine\shots(pine\Shots{ all = [pine\Shot{ id = "a", name = "Front" }], takes = Msg.one, removes = Msg.two, retries = Msg.three })] `)
	s.Contains(page, `aria-label="Choose Pictures"`)
	s.NotContains(page, `id="take-"`, "nothing more is asked for")
}

func (s *ProgramSuite) TestViewsRefuseAPlaceWithNoSymbol() {
	s.Contains(s.broken(`        list = `, `        places = [pine\Place{ id = "all", title = "Exports", symbol = pine\Symbol.none }], list = `), "The place Exports has no picture beside its name.")
}

func (s *ProgramSuite) TestViewsDrawEverySymbol() {
	line := regexp.MustCompile(`enum<str> Symbol \{([^}]*)\}`).FindStringSubmatch(Source)
	s.Require().Len(line, 2)
	drawn := regexp.MustCompile(`enum<str> DrawSymbol \{([^}]*)\}`).FindStringSubmatch(Draw)
	s.Require().Len(drawn, 2)
	for _, name := range regexp.MustCompile(`"(\w+)"`).FindAllStringSubmatch(line[1], -1) {
		s.Contains(look, ".ic."+name[1]+" {")
		s.Contains(drawn[1], `"`+name[1]+`"`)
	}
}

func (s *ProgramSuite) TestViewsRefuseAPairingWithOneWayIn() {
	home := `says = "Hello.", parts = [pine\Part{ heading = "Now", rows = [row] }], blocks = [pine\pairing(pine\Pairing{ device = "phone", scans = "%s", address = "%s", checks = [%s] })] `
	s.Contains(s.onHome(fmt.Sprintf(home, "http://a", "", `"Is it on?"`)), "The phone needs a code to scan and an address to type")
	s.Contains(s.onHome(fmt.Sprintf(home, "http://a", "a", "")), "does not say what to try")
	s.Contains(s.onHome(fmt.Sprintf(home, strings.Repeat("a", 214), "a", `"Is it on?"`)), "a code holds 213")
}

func (s *ProgramSuite) TestViewsRefuseAFailedPictureWithNoReason() {
	s.Contains(s.onHome(`says = "Hello.", parts = [pine\Part{ heading = "Now", rows = [row] }], blocks = [pine\shots(pine\Shots{ all = [pine\Shot{ id = "a", name = "Front", stage = pine\ShotStage.failed }], takes = Msg.one, removes = Msg.two, retries = Msg.three })] `), "The picture Front failed and does not say why.")
}

func (s *ProgramSuite) TestGalleryDrawsEachPerson() {
	s.mountGallery(map[string]string{"at": "money"})
	drawn := regexp.MustCompile(`class="pic face" src="([^"]+)"|src="([^"]+)" class="pic face"`).FindAllString(s.page(), -1)
	s.Require().Len(drawn, 4, "three rows and the detail")
	s.Equal(drawn[0], drawn[3], "a person looks the same in both")
	s.NotEqual(drawn[0], drawn[2], "two people named Nora")
}

func (s *ProgramSuite) TestGalleryLeavesNoRoomForPicturesThingsNeverHave() {
	s.mountGallery(map[string]string{"at": "supplies"})
	s.Contains(s.page(), `class="table bare"`)
	s.NotContains(s.page(), "pic face")
}

func (s *ProgramSuite) TestGalleryTakesOnePersonAtATime() {
	s.mountGallery(map[string]string{"at": "people", "selected": "Nora"})
	s.NotContains(s.page(), "Select Multiple")
	s.hit("row-Ines", Event{Shift: true})
	s.Equal([]string{"Ines"}, s.selected())
	s.hit("row-Sam", Event{Command: true})
	s.Equal([]string{"Sam"}, s.selected())
	s.False(s.press(KeyPress{Key: "a", Area: "rows", Modified: true, Command: true}))
}

func (s *ProgramSuite) TestGalleryNamesHomesGroupsAfterTheirPlaces() {
	s.mountGallery(map[string]string{"at": "home"})
	s.Contains(s.page(), `<h3 class="grp">Getting Ready</h3>`)
	s.NotContains(s.page(), `<h3 class="grp">Sold</h3>`)
}

func (s *ProgramSuite) TestGalleryMovesBetweenMonths() {
	s.mountGallery(map[string]string{"at": "money"})
	s.Contains(s.page(), `role="status">December 2026</span>`)
	s.hit("earlier", Event{})
	s.Contains(s.page(), "November 2026")
	s.Equal([]string{"Nora"}, s.selected())
	s.Equal("earlier", s.rec.Focused()[0])
	s.hit("earlier", Event{})
	s.Contains(s.page(), "Nothing sold in October 2026.")
	s.Equal("later", s.rec.Focused()[0], "there is nothing earlier to press")
	s.hit("later", Event{})
	s.hit("later", Event{})
	s.Equal("earlier", s.rec.Focused()[0])
}

func (s *ProgramSuite) TestGalleryAsksInStepsAndKeepsEarlierAnswers() {
	s.mountGallery(map[string]string{"at": "connections", "selected": "Poshmark"})
	s.hit("act-needed", Event{})
	s.Equal("option-sheet-sends-new", s.rec.Focused()[0])
	s.Require().NoError(s.rec.Dispatch("app", "#option-sheet-sends-new", "change", Event{}))
	s.hit("act-sheet-Next", Event{})
	s.Contains(s.page(), "Tick at least one.")
	s.Require().NoError(s.rec.Dispatch("app", "#option-sheet-sends-down", "change", Event{Checked: true}))
	s.Require().NoError(s.rec.Dispatch("app", "#option-sheet-sends-price", "change", Event{Checked: true}))
	s.hit("act-sheet-Next", Event{})
	s.Contains(s.page(), `type="password"`)
	s.Contains(s.page(), `accept=".json"`)
	s.hit("sheet-back", Event{})
	s.Equal(2, strings.Count(s.page(), ` checked=""`), "Back kept both ticks")
	s.hit("act-sheet-Next", Event{})
	s.change("field-sheet-key", "hunter2")
	s.Require().NoError(s.rec.Dispatch("app", "#field-sheet-settings", "change", Event{Files: []device.File{backPhoto}}))
	s.hit("act-sheet-Next", Event{})
	s.Contains(s.page(), "It will not see your minimum price")
	s.NotContains(s.page(), "hunter2")
	s.hit("act-sheet-Agree", Event{})
	s.Contains(s.page(), "Poshmark is connected.")
	s.NotContains(s.page(), `role="dialog"`)
}

func (s *ProgramSuite) TestViewsRefuseAFieldWithNoLabel() {
	s.mount(strings.Replace(rulesSource, `"next": "Next"`, `"later": "Next"`, 1))
	s.Contains(s.rec.HTML("app"), "The column next has no label on this Screen.")
}

func (s *ProgramSuite) TestGalleryReviewShowsALongTextTwice() {
	s.mountGallery(map[string]string{"selected": "G5ZK", "staged": "two"})
	s.hit("review", Event{})
	_, line, found := strings.Cut(s.page()[strings.Index(s.page(), `role="dialog"`):], `<div class="line long">`)
	s.Require().True(found)
	s.Less(strings.Index(line, `id="unstage-G5ZK-about"`), strings.Index(line, "Blanket lined."), "Undo stands with the label")
	was, now, found := strings.Cut(line, `<span class="version">`)
	s.Require().True(found)
	s.Contains(was, "Frayed at <del")
	s.NotContains(was, "both cuffs")
	s.Contains(now, "Frayed at <ins")
}

func (s *ProgramSuite) TestGalleryReviewUndoesOneOrAll() {
	s.mountGallery(map[string]string{"selected": "G5ZK", "staged": "two"})
	s.hit("review", Event{})
	s.hit("unstage-G5ZK-ask", Event{})
	s.Contains(s.page(), "Apply 2 Changes?")
	s.hit("discard", Event{})
	s.Contains(s.page(), "Discarded 2 changes.")
	s.hit("undo", Event{})
	s.Contains(s.page(), ">2 changes not applied<")
}

func (s *ProgramSuite) TestGalleryAFailedChangeStaysAndSaysWhy() {
	s.mountGallery(map[string]string{"selected": "G5ZK", "staged": "two", "write": "fails"})
	s.hit("review", Event{})
	s.hit("apply", Event{})
	s.Contains(s.page(), "Apply 2 Changes?", "the one on no listing went through")
	s.Contains(s.page(), "Asking was not changed. eBay did not answer.")
}

func (s *ProgramSuite) TestGalleryAsksAboutAValueThatMoved() {
	s.mountGallery(map[string]string{"selected": "G5ZK", "staged": "moved"})
	s.hit("review", Event{})
	s.Contains(s.page(), "Asking became $140 after you changed it.")
	s.Contains(s.page(), `id="apply" disabled`)
	s.hit("mine-G5ZK-ask", Event{})
	s.NotContains(s.page(), "after you changed it")
	s.NotContains(s.page(), `id="apply" disabled`)
	s.Contains(s.page(), "down $11, 8%")
}

// reopen closes the gallery and opens it again on the same device.
func (s *ProgramSuite) reopen(flags map[string]string) {
	kept := s.rec.kept
	s.SetupTest()
	for name, text := range kept {
		s.rec.Keep(name, text)
	}
	s.mountGallery(flags)
}

func (s *ProgramSuite) TestGalleryBringsBackAnUnfinishedEdit() {
	open := map[string]string{"selected": "G5ZK"}
	s.mountGallery(open)
	s.hit("change", Event{})
	s.change("field-ask", "129")
	s.reopen(open)
	s.Contains(s.page(), "Brought back 1 change you had not applied.")
	s.Contains(s.page(), "1 change not applied")
	s.hit("review", Event{})
	s.hit("apply", Event{})
	s.Empty(s.rec.kept, "an applied change is forgotten")
	s.reopen(open)
	s.NotContains(s.page(), "not applied")
}

func (s *ProgramSuite) TestGalleryForgetsADiscardedChange() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.hit("change", Event{})
	s.change("field-ask", "129")
	s.hit("keep", Event{})
	s.Len(s.rec.kept, 1)
	s.hit("review", Event{})
	s.hit("discard", Event{})
	s.Empty(s.rec.kept)
}

func (s *ProgramSuite) TestGalleryKeepsEachPersonsChangesApart() {
	s.mountGallery(map[string]string{"selected": "G5ZK", "who": "Ann"})
	s.hit("change", Event{})
	s.change("field-ask", "129")
	s.reopen(map[string]string{"selected": "G5ZK", "who": "Nora"})
	s.NotContains(s.page(), "not applied")
	s.Len(s.rec.kept, 1)
	s.reopen(map[string]string{"selected": "G5ZK", "who": "Ann"})
	s.Contains(s.page(), "1 change not applied")
}

func (s *ProgramSuite) TestGalleryShowsAKeptChangeThatNoLongerFits() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.hit("change", Event{})
	s.change("field-ask", "129")
	s.Require().Len(s.rec.kept, 1)
	for name, text := range maps.Clone(s.rec.kept) {
		s.rec.Keep(name, strings.Replace(text, "$140", "$150", 1))
		s.rec.Keep(strings.Replace(name, "G5ZK", "GONE", 1), strings.Replace(text, "G5ZK", "GONE", 1))
	}
	s.reopen(map[string]string{"selected": "G5ZK"})
	s.hit("review", Event{})
	s.Contains(s.page(), "Asking became $140 after you changed it.")
	s.Contains(s.page(), "Asking can no longer be changed here.")
	s.Contains(s.page(), `id="apply" disabled`)
}

func (s *ProgramSuite) TestChangesFollowWhoIsSignedIn() {
	s.mount(peopleSource)
	s.NotContains(s.page(), `id="change"`, "nobody is known yet")
	s.hit("act--Ann", Event{})
	s.hit("change", Event{})
	s.change("field-price", "5")
	s.hit("keep", Event{})
	s.hit("act--Leave", Event{})
	s.NotContains(s.page(), "not applied")
	s.hit("act--Nora", Event{})
	s.NotContains(s.page(), "not applied")
	s.hit("act--Ann", Event{})
	s.Contains(s.page(), "Brought back 1 change you had not applied.")
	s.hit("act--Take", Event{})
	s.Contains(s.rec.HTML("app"), "The Edits are for someone else and still have 1 change of the last person's.")
	s.Len(s.rec.kept, 1)
}

func (s *ProgramSuite) TestASheetsAnswerNeverMovesThePageUnderIt() {
	s.mount(strings.Replace(peopleSource, `picked: [str] = ["a"]`, `picked: [str] = []`, 1))
	s.hit("row-a", Event{})
	open := `class="screen open"`
	s.Contains(s.rec.HTML("app"), open)
	s.hit("act--Thin", Event{})
	s.hit("act-sheet-Toss", Event{})
	s.Contains(s.page(), "Pick an egg first.")
	s.Contains(s.rec.HTML("app"), open, "a refused answer leaves the record open")
	s.hit("act-sheet-Toss", Event{})
	s.NotContains(s.page(), "Toss One?")
	s.Contains(s.rec.HTML("app"), open, "the record is still there")
	s.hit("act--Thin", Event{})
	s.hit("act-sheet-Toss", Event{})
	s.NotContains(s.rec.HTML("app"), open, "the program has nothing picked")
}

func (s *ProgramSuite) TestADestroyingButtonHasWordsAndNoSymbol() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	_, after, found := strings.Cut(s.page(), `id="act--Delete"`)
	s.Require().True(found)
	button, _, _ := strings.Cut(after, "</button>")
	s.Contains(button, "Delete")
	s.NotContains(button, `class="ic`)
}

func (s *ProgramSuite) TestTheTimeHasADate() {
	told := strings.Replace(clockSource, "{model.ticks} at {model.at}", "{model.date.year}-{model.date.month}-{model.date.day}", 1)
	told = strings.Replace(told, "at: int = 0,", "at: int = 0, date: pine\\Date = pine\\Date{ year = 0, month = 0, day = 0 },", 1)
	s.mount(strings.Replace(told, "model.at = event.at;", "model.at = event.at; model.date = event.time.date();", 1))
	late := time.FixedZone("", -5*60*60)
	// 37 days at a time meets every month, leap years and years before 1970.
	for day := time.Date(1899, time.December, 31, 23, 59, 59, 0, late); day.Year() < 2101; day = day.AddDate(0, 0, 37) {
		for _, at := range []time.Time{day, day.Add(time.Second)} {
			s.rec.Jump(at)
			s.click("button[0]")
			s.Require().Contains(s.rec.HTML("app"), at.Format("2006-1-2,"))
		}
	}
}

// signIn opens people.buzz again on the same device and signs Ann in. old is
// the price her app's server had waiting.
func (s *ProgramSuite) signIn(old string) {
	before := s.rec
	s.SetupTest()
	s.rec.full, s.rec.unread = before.full, before.unread
	for name, text := range before.kept {
		s.rec.Keep(name, text)
	}
	s.mountWith(peopleSource, map[string]string{"old": old})
	s.hit("act--Ann", Event{})
}

// price has Ann change the price.
func (s *ProgramSuite) price(now string) {
	s.hit("change", Event{})
	s.change("field-price", now)
	s.hit("keep", Event{})
}

// heard is what saves has told the app so far.
func (s *ProgramSuite) heard() string {
	_, after, found := strings.Cut(s.rec.HTML("app"), "Heard: ")
	s.Require().True(found)
	says, _, _ := strings.Cut(after, ".<")
	return says
}

// device is the one change it has.
func (s *ProgramSuite) device() string {
	s.Require().Len(s.rec.kept, 1)
	for _, text := range s.rec.kept {
		return text
	}
	return ""
}

const keptNewer = "Kept your change to Price of A dozen, to 5. An older one, to 6, was left out."

func (s *ProgramSuite) TestAnAppHearsWhenItsChangesAreSaved() {
	s.signIn("6")
	s.Equal("saved [6]", s.heard())
	s.Contains(s.device(), `"now":"6"`)
	s.signIn("")
	s.Contains(s.page(), "Brought back 1 change you had not applied.", "the device has it from then on")

	s.SetupTest()
	s.signIn("")
	s.Equal("saved []", s.heard(), "the device was read and had nothing")
	s.Require().NoError(s.rec.DispatchPage("old", "6"))
	s.Equal("saved [], saved [6]", s.heard())
	s.Require().NoError(s.rec.DispatchPage("old", "6"))
	s.Equal("saved [], saved [6], saved [6]", s.heard(), "one handed over twice is answered twice")
	s.Empty(s.rec.Errors())
}

func (s *ProgramSuite) TestAnAppHearsThatItsChangesAreNotSaved() {
	s.rec.Fill(&device.Failure{Says: "the disk is full"})
	s.signIn("6")
	s.Equal("not saved, the disk is full", s.heard())
	s.Empty(s.rec.kept)
	s.hit("row-a", Event{})
	s.Equal("not saved, the disk is full", s.heard(), "nothing is different, so it is not tried again")

	s.rec.Fill(nil)
	s.price("7")
	s.Equal("not saved, the disk is full, saved [7]", s.heard())
	s.Contains(s.device(), `"now":"7"`)
}

func (s *ProgramSuite) TestADeviceThatCannotBeReadKeepsWhatItHas() {
	s.signIn("")
	s.price("5")
	s.rec.Lock(&device.Failure{Says: "this browser blocks it"})
	s.signIn("6")
	s.Equal("not saved, this browser blocks it", s.heard())
	s.Contains(s.page(), "1 change not applied")
	s.Contains(s.device(), `"now":"5"`, "the newer one is still there")
}

func (s *ProgramSuite) TestTheDevicesChangeWinsWhenItIsReadLast() {
	s.signIn("")
	s.price("5")
	s.signIn("6")
	s.Contains(s.page(), keptNewer)
	s.Contains(s.page(), "1 change not applied")
	s.Equal("saved [5]", s.heard())
	s.Contains(s.device(), `"now":"5"`)
}

func (s *ProgramSuite) TestTheDevicesChangeWinsWhenItIsReadFirst() {
	s.signIn("")
	s.price("5")
	s.signIn("")
	s.Equal("saved [5]", s.heard())
	s.Require().NoError(s.rec.DispatchPage("old", "6"))
	s.Contains(s.page(), keptNewer)
	s.Equal("saved [5], saved [5]", s.heard())
	s.Contains(s.device(), `"now":"5"`)
}

func (s *ProgramSuite) TestWhatAPersonIsTypingWins() {
	s.signIn("")
	s.hit("change", Event{})
	s.change("field-price", "5")
	s.Require().NoError(s.rec.DispatchPage("old", "6"))
	s.Contains(s.page(), keptNewer)
	s.Equal("saved []", s.heard(), "the 6 is not on the device while the 5 is")
	s.hit("keep", Event{})
	s.Equal("saved [], saved [5]", s.heard())
	s.Contains(s.device(), `"now":"5"`)
}

func (s *ProgramSuite) TestACrashBeforeTheServerForgetsLosesNothing() {
	s.signIn("6")
	s.signIn("6")
	s.Contains(s.page(), "1 change not applied")
	s.NotContains(s.page(), "left out", "both are the same change")
	s.Equal("saved [6]", s.heard(), "the app can have its server forget it now")
	s.price("5")
	s.signIn("6")
	s.Contains(s.page(), keptNewer)
	s.Contains(s.device(), `"now":"5"`)
}

func (s *ProgramSuite) TestNamesOfPinesOwnAreRefused() {
	s.mount(peopleSource)
	s.hit("act--Mine", Event{})
	s.Contains(s.rec.HTML("app"), "Names that start with pine: are for pine.")
	s.Empty(s.rec.kept)
}

func (s *ProgramSuite) TestAFullDeviceSaysAChangeWasNotKept() {
	s.mount(peopleSource)
	s.hit("act--Ann", Event{})
	s.rec.Fill(&device.Failure{Says: "the disk is full"})
	s.hit("change", Event{})
	s.change("field-price", "5")
	s.Contains(s.page(), "The disk is full.")
	s.Contains(s.page(), `value="5"`)
}

func (s *ProgramSuite) TestGallerySaysWhatItCannotBringBack() {
	s.rec.Keep(`pine:waiting:"":"G5ZK":"ask"`, "{")
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.Contains(s.page(), "A change kept on this device could not be read.")
	s.NotContains(s.page(), "not applied")
}

func (s *ProgramSuite) TestGalleryPutBackStagesTheOldValue() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.NotContains(s.page(), `class="log"`, "history is never open by itself")
	s.hit("history", Event{})
	first := strings.Index(s.page(), "Dec 28, 2:14 PM")
	s.Require().Positive(first)
	s.Less(first, strings.Index(s.page(), "Dec 22, 9:40 AM"), "the newest is first")
	s.hit("show-Raw", Event{})
	s.Contains(s.page(), `&quot;ask&quot;: 14000`)
	s.hit("put-back-3", Event{})
	s.Contains(s.page(), ">1 change not applied<")
	s.Contains(s.page(), "up $15, 11%")
	s.Contains(s.page(), "Asking $140", "nothing was applied")
}

func (s *ProgramSuite) TestGalleryALinkOpensItsRecordAndReturns() {
	s.mountGallery(map[string]string{"selected": "G5ZK"})
	s.hit("link-Owner", Event{})
	s.Equal([]string{"Sam"}, s.selected())
	s.Equal([]string{"return"}, s.rec.Focused())
	s.hit("return", Event{})
	s.Equal([]string{"G5ZK"}, s.selected())
	s.Equal("link-Owner", s.rec.Focused()[0])
}

func (s *ProgramSuite) TestGalleryCopiesACode() {
	s.mountGallery(nil)
	s.hit("copy", Event{})
	s.Equal([]string{"D2VJ"}, s.rec.Copied())
	s.Contains(s.page(), ">Copied D2VJ.<")
}

// broken runs a one-action Screen with one part of it swapped, and returns
// the page.
func (s *ProgramSuite) broken(part, with string) string {
	source := strings.Replace(rulesSource, part, with, 1)
	s.Require().NotEqual(rulesSource, source)
	s.mount(source)
	return s.rec.HTML("app")
}

func (s *ProgramSuite) TestViewsRefuseAnEllipsisTheProgramWrote() {
	s.Contains(s.broken(`"Archive"`, `"Archive…"`), "pine adds the ellipsis")
}

func (s *ProgramSuite) TestViewsRefuseASecondNeededAction() {
	s.Contains(s.broken(`pine\action("Archive"`, `pine\needed("Archive"`), "at most one needed action")
}

func (s *ProgramSuite) TestViewsRefuseTheSameActionTwice() {
	s.Contains(s.broken(`"Archive"`, `"Send"`), "on this Screen twice")
}

func (s *ProgramSuite) TestViewsRefuseANeededActionWhenNobodyIsNeeded() {
	s.Contains(s.broken(`actions = [`, `progress = pine\Progress{ steps = ["Send"], at = 0 }, actions = [`), "waits on nobody")
}

func (s *ProgramSuite) TestViewsRefuseTwoWordsForOneAct() {
	s.Contains(s.broken(`does: Msg.two`, `does: Msg.one`), "start both with the same word")
}

func (s *ProgramSuite) TestViewsRefuseAnActionNamedAsTheirOwn() {
	s.Contains(s.broken(`"Archive"`, `"History"`), "pine draws History itself")
}

func (s *ProgramSuite) TestViewsRefuseADueRowWithoutWords() {
	s.Contains(s.broken(`next = "To send"`, `next = ""`), "does not say what for")
}

func (s *ProgramSuite) TestViewsAskBeforeWhatCannotBeUndone() {
	s.mount(rulesSource)
	s.hit("act--Delete", Event{})
	s.Contains(s.rec.HTML("app"), "This cannot be undone.")
	s.Contains(s.rec.HTML("app"), `id="row-a"`)
	s.Equal([]string{"cancel"}, s.rec.Focused())
	s.hit("act-sheet-Delete", Event{})
	s.NotContains(s.rec.HTML("app"), `id="row-a"`)
}

func (s *ProgramSuite) TestLoaderSendsAPhotoAsTheWholeBody() {
	s.mountLoaded()

	s.Require().NoError(s.rec.Dispatch("app", "input[1]", "change", Event{Files: []device.File{frontPhoto}}))

	s.Equal(device.Request{
		Method: "POST",
		URL:    "/v1/items/1/photos?shot=front",
		Body:   device.Body{Kind: device.BodyFile, FileID: 9},
	}, s.rec.Requests()[1])
	s.Require().NoError(s.rec.Progress(1, 40, 100))
	s.Contains(s.rec.HTML("app"), `<p role="status">Sending 40 of 100.</p>`)
	s.Require().NoError(s.rec.Respond(1, device.Response{Status: 201}))
	s.Contains(s.rec.HTML("app"), `<p role="status">Sent.</p>`)
}
