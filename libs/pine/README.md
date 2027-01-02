# pine

pine runs Buzz programs in a browser. A program keeps its state in a model.
When a person presses a button, `update` changes the model and `view` says what
is on screen. pine draws it.

```buzz
import "pine";

enum Msg { fewer, more }

object Model { count: int = 0 }

fun update(model: Model, msg: Msg) > void {
    match (msg) {
        .fewer -> { model.count = model.count - 1; },
        .more -> { model.count = model.count + 1; },
    }
}

fun view(model: Model) > pine\Screen {
    return pine\Screen{
        title = "Counter",
        stage = pine\Stage{
            says = "{model.count}",
            controls = [pine\action("Fewer", does: Msg.fewer), pine\action("More", does: Msg.more)],
        },
    };
}

fun main() > void { pine\run(mut Model{}, messages: Msg, update: update, view: view); }
```

`messages` is the enum the messages are in. pine compares every message on a
screen with it, so a button that sends another app's message is named in place of
the page. A message carries no data. An action says what it is about in `with`,
which holds any value. `with: View.money` is read as `event.with as? View`, which is
null for a value of another type. `(event.with as? str)!` stops with an error there,
where `?? ""` would hide the mistake.

When a program needs the event, or has work to hand back, its `update` is
`fun update(model: Model, msg: Msg, event: pine\Event) > [pine\Work]?`. Work is
anything slow or outside the program: `pine\get("/books", then: Msg.loaded)`. Its
answer arrives as the message in `then`. `event.json()` and `event.text()` read it,
and fail when there was no network or the server answered with an error.
`event.refusal()` is the JSON the server sent with that error. `first` on `run` is the
work to do at the start. `pine\after(0, then: Msg.began)` there starts what is not a
request. `pine\given("key")` reads the page's
`data-key`.

Run `magus run build libs/pine` and serve the resulting `gen/` directory with a
static web server. The page loads gopherbuzz as WebAssembly.

A page starts pine with `<script src="pine.js"></script>` in its head, served
beside `pine.wasm` and `wasm_exec.js`. A page that starts `pine.wasm` by itself
says so and runs nothing. Until the first view is ready it shows
the loading screen every pine page has: a tree that grows with the download,
and a small game. It goes the moment the app is ready. For half a second after
that, a tap is taken as meant for the game and does nothing. A load that is
slow or fails says so. A Go host that embeds pine loads no page, so it never
shows this.

A program can span files. A page names each extra file with
`<script type="text/buzz" data-module="feed" src="feed.buzz">`, and the
program writes `import "feed";`.

`pine\after` sends a message once some milliseconds have passed. Every event
carries the page's clock as `event.at`, in milliseconds since it started, and the
time of day as `event.time`: `milliseconds` since 1970 in UTC, and `zone`, the minutes
east of UTC where the person is. `event.time.date()` is that day there, as a `year`,
a `month` and a `day`. To know the time as the page opens, give `run`
`first: [pine\after(0, then: Msg.told)]`. In a Go test, `Recorder.Jump` sets it.

A Screen lists the work that goes on for as long as it is shown in `during`:
`pine\every(1000, then: Msg.ticked)` for a clock, `pine\awake()` to keep the
screen on, `pine\front(Msg.returned)` for a person coming back to the app. pine
starts each one when a view first lists it and ends it when a view leaves it out.

`pine\speak("What is a maple?", then: Msg.spoken)` says words, and
`pine\listen(then: Msg.heard)` answers each phrase a person says, in
`event.value`. Both go in `during`, one at a time, so an app never hears itself.
While the microphone is on, pine says "Listening" over everything and in the
page's title. Neither sends anything off the device: where a browser cannot
promise that, `event.error` says so once, and the app needs another way to
answer. `event.never` is true when trying again cannot help, so take the button
away. It is false for what may pass, such as a language still to download. Chrome and Firefox on a computer say they can promise it for `listen`.
Safari and Android browsers cannot. `event.confidence` is how sure the recognizer was, between 0 and 1, or null when
nobody knows. Chrome never says for speech it hears on the device, so an app that
needs a sure answer has to ask another way there. In a Go test, `Recorder.Say` is the person and
`Recorder.EndSpeech` ends the voice.

An app's own script may use the microphone too, through `getUserMedia`. pine sees
that by itself, and says "Microphone On" in the same place until every sound
track has ended, copies included. The script tells pine nothing. `hears` on the
Screen is why, in 40 letters or fewer, such as `"to hear you move"`, and is shown under
the sign. In a Go test, `Recorder.UseMicrophone` is the script.
`pine.js` has to be the first script on the page. A script that sets out to
hide can: pine sees no microphone opened from a frame inside the page, moved to a
worker, or used by a script's own speech recognition.

`pine\keep("note", text: text)` keeps text on the device, and
`pine\recall("note", then: Msg.recalled)` reads it the next time the program
runs. An app that recalls in `first` has no view to draw until that is answered:
pine keeps its loading screen up, and asks `view` only then. A Go host hears
when from `WithShown`. `pine\open(atMost: 1000000, then: Msg.opened)` lets a person pick a file.
`event.text()` is then what the file says and `event.file` its name. Work with no
`then` needs no answer, and pine tells the person itself when it fails.

`event.error` is always words a person can read. What the browser itself said goes
to the console. A Go host's own device answers with a `*device.Failure`, whose
`Says` is for the person and `Raw` for the console. Any other error is shown
as "something on this device did not work".

A Screen lists the outside events it answers in `hosted`. A script on the
page sends one with `document.dispatchEvent(new CustomEvent(name, { detail }))`.
A Go host sends one with `App.Deliver`, which it gets from `WithMounted`.
`pine\announce` dispatches a custom event the other way.

Work that is not pine's, such as making a sound, comes from another package. The package declares an `object<pine\Runner>` for each thing it can do,
and its `run` calls `answer` once with a `Result`. The program returns
`pine\start(runner, then: ...)` and reads the answer with `event.text()`. Pine
never learns what the work was. A Runner that goes on until it is stopped is an
`object<pine\Runner, pine\StoppableWork>`, and a Screen lists it in `during`. One that
failed starts again when a person comes back to the page. A package
that reaches the browser through a Go module must pin `answer` until it calls
it, and must be built into the WebAssembly the page loads: `cmd/pine` holds a
fixed set of modules. `shelfSource` in
[module_test.go](module_test.go) is a small one.

An update that raises, or that runs past the host's `WithEventLimit`, is
reported and not drawn. The last view stays on the page and the next event is
answered.

A Go host outside a browser shows the same program with `WindowModule` and a
`draw.Renderer`, which draws one program's Screen and sends back what a person uses.
An app with a loop of its own opens one for each program, side by side, and ends one
with `App.Close`. An app without one also needs a `draw.Looper`. pine has no
Renderer of its own yet.

`run` takes `commands: [pine\command("New Item", does: Msg.add, asks: true, key: "n")]`
for the menus of such an app. A command does what the button on screen with the
same message does, and can be used only while that button can. In a browser,
commands do nothing, so every one needs its button anyway.

A page no Screen fits can draw its own HTML. Its `view` returns a Node from
`import "pine/element"` to the same `run`, as the
[photo capture demo](gallery/capture.buzz) does. pine checks such a page's messages
only when they arrive.

A Screen is a list, the detail of what is selected and a sheet that asks one
question. The program says what each thing is, and
pine decides the look, the window forms and the keyboard. A Screen that breaks
a rule, such as two needed actions, a button that counts rows it does not touch
or a label that ends in its own ellipsis, shows the rule in place of the page. The [gallery](gallery/gallery.buzz) uses all
of it: build, serve `gen/` and open `gallery.html`. Add
`?selected=K7Q2,M3XD` to start with those rows, or
`?selected=K7Q2&sheet=pack` for the sheet.

A Screen's `labels` names each field and column once, by id. The list's
headings, the detail, Edit, Review and History all read it, so one field cannot
have two names. A field or column with no label shows that in place of the page.

A list that can have no rows takes an `Empty`, which says why it has none, and
a `Part` says the same in `why`. A Sheet without `cancels` asks nothing: a
person reads it and presses its answer. Give it a `code` when they copy one by
hand, and a `word` when they type or say one, which a screen reader then says
whole. To have them pick one of many lines, give a Sheet `lines` and `picks`,
with the id of the line it opens at as `at`. One tap sends `picks` with the
line's id as `event.with`. A Detail's `warnings` are sentences a person has to act on. A `Page` on a
reading opens a web page outside the app.

pine follows the device, light or dark. An app used beside a bed or a film says
so once, with `room: pine\Room.dark` on `run`. It is then dark whatever the
device says, with soft, warm words and nothing filled with light. An app picks
no color. Its page needs `<meta name="color-scheme" content="dark">` in the head,
or it is white until the program starts, and the console says that. The loading
screen follows that line too, with dim words and a dim tree. A code to
scan keeps its white, because a camera has to read it.

A press never loses the keyboard focus. It goes where pine says, such as into a
sheet or back to the button that opened it. When that button has gone, it goes to
what was beside it, or to the screen's title. The same holds when a control goes
by itself, such as a button a timer took away. A control that only moved keeps
the focus.

A program never asks for the focus. It sets `sheet`, and pine decides from what
is going on:

- A sheet that answers a press, within a second of it, opens at once.
- One that a person started and that ends later, such as an export, comes to them
  if they have done nothing since. pine shows it, and half a second later it
  takes the focus.
- One with `urgent: true` is shown at once, even while a person types. Their keys
  still go where they were typing, and nothing in the sheet can be pressed. It takes
  the focus once they have done nothing for half a second. Use it only when work, a
  connection or someone's safety is lost without an answer.
- Any other waits. The line at the foot says "Time for a Break is waiting." with an
  Open button, and a screen reader says the same. It never opens by itself.

An event from a script, an agent or a Go host is something nobody asked for, so a
sheet it leads to waits too. A phrase a person says is their own act, as a press is.
In a Go test, `Recorder.Act` is a person who scrolls or presses a key, and
`Recorder.Advance` lets time pass. [arrivals.buzz](gallery/arrivals.buzz) shows each.

Every Place has a `symbol`, drawn beside its name. One without is refused.

A place that is no list is a `Home`. What waits on a person goes in its `jobs`,
most urgent first, and pine draws each `Job` as a card: what it is about, why it
needs them now, and the button that ends it. Use one when somebody else waits, or
leaving it makes things worse. pine writes how many there are, fills the first
card's button alone, and shows three until the person asks for the rest. `says`
is what Home says when there are none. Its rows are for what happened or is under
way. A Home among places that offers a thing to do any other way is refused.

Leave a Job out once it is done, and the focus goes to the next card. Set its
`problem` when it failed, and it stays. A card can go while a person is on it: pine
says so and moves them to the next. A card that comes never takes the focus. A
press within half a second of its card moving does nothing, and pine says to
press again, since it may have been meant for the card that was there.
[jobs.buzz](gallery/jobs.buzz) shows each.

A Home that is a page for one job, such as typing a code, has `blocks` and a
`next` that sends them. A `Guide` takes
Home's space with numbered steps, one thing to do in each. A person can leave
it at any step, and Home then offers to continue. The program keeps the step.

A Row or a Detail that stands for a person takes a `person` instead of a
picture. pine draws them one from it, the same on every machine. Pass an id that
never changes, not a name, so two people named Nora differ. An empty `picture`
keeps room for one still to be taken, and a Row without either leaves no room.

A List that is `one` offers no Select Multiple, because there is nothing to do
to several rows together. A `Part` whose rows are one of the Screen's places
gives that `place` instead of a heading, so the two always share a name.

A `Period` puts the month on a Screen, with a button each way. Both send `moves`,
with `earlier` or `later` as the month to show. A Sheet can
ask for `several` options, a `secret` or a `file`, and show a long `text` to
read first. Nothing in a sheet is cut while the window has room. One that cannot
fit scrolls whole, and an arrow says there is more. When one question follows another, give each Sheet its `progress`,
and `backs` to return. Keep the earlier answers in the model and pass them in
again. A secret is never shown back.

A Home can hold blocks too, so a page can have one job and no list, such as
typing a code. Three blocks go in a sheet, a guide or a Home. A `pairing` brings
in another device: pine draws `scans` as a code for its camera, with the address
and code to type beside it and what to try when it does not connect. Set
`joined` and it says the device is connected. `shots` are pictures to take or
choose, each seen before it is sent, with its progress and a way to try again.
The empty box of a wanted picture is the button that takes it. Several chosen at
once arrive with `Event.shot` empty, and the program fills the wanted ones in order.
Taking one needs no permission, so it works when the browser refuses a live
camera. `live` is that live camera: the module that reads it draws into the
canvas whose id is `camera`, which stays through every redraw.

A detail is plain text until a person presses Edit. Give the Screen an `Edits`
and pine draws the fields, the waiting changes, Review and History. The program
puts `Event.staged` in its model when `stages` arrives. It writes the changes when
`applies` arrives, and leaves a failed one in `staged` with its `problem`.

pine keeps the waiting changes on the device, also what a person is still typing.
When the app opens again they arrive through `stages` and wait as they did. None
is applied by itself: Review asks about a value that moved, and says when a record
is gone. Applying, undoing or discarding a change forgets it.

`Edits.who` is the person signed in, or `""` where nobody signs in. Each person
gets only their own changes back. Leave `edits` null until `who` and the records
are known, and empty `staged` when `who` changes. Two windows keep each other's
changes, and the last one typed wins where both changed one value.

An app that kept changes itself hands them over by putting them in `staged`.
`Edits.saves` arrives once pine has read the device and everything in
`Event.staged` is saved there. Only then may the app forget its own copies. With
`event.error` they are not saved, so it keeps them. `saves` comes again each time
`staged` is set. Where the device or the person already has a change to the same
value, that one stays, and pine says which was left out.

The gallery starts with changes waiting at `?selected=G5ZK&staged=two`, with a value
that moved at `?staged=moved`, and with writes that fail at `&write=fails`.

`./magus run screens libs/pine` measures every gallery screen in Chrome. Set
`PINE_ONLY=reviewing` to measure only the screens whose names hold that word, and
`PINE_PICTURES` to a folder to get a picture of each, at both text sizes. For an
app, name the folder its pages are in and its own list of screens:
`./magus run screens libs/pine -- <pages> <list>`.
It also opens [device.buzz](gallery/device.buzz), which copies, waits, sends and
uploads, and [lasting.buzz](gallery/lasting.buzz), which keeps text, opens a file
and holds the screen on. It reads how each one ended.

For a change to event handling, start with [module_test.go](module_test.go).
The [recorder](recorder.go) lets a test dispatch events, answer requests,
and compare the rendered HTML without a browser.
