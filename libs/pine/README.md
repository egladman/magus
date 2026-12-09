# pine

pine runs browser pages written in Buzz. A page is one Buzz program with a
model, an `update` function and a `view` function, in the style of
[Elm](https://elm-lang.org). The name is the old joke: Pine Is Not Elm.

The interpreter is gopherbuzz compiled to WebAssembly with stock Go. A page
needs the wasm file, Go's `wasm_exec.js`, and its `.buzz` program. It needs no
other JavaScript.

## A counter

```buzz
import "pine";

enum Tag { increment, decrement }

object Msg {
    tag: Tag,
}

object Model {
    count: int = 0,
}

fun init(flags: {str: str}) > Model {
    return mut Model{};
}

fun update(model: Model, msg: Msg, event: pine\Event) > [pine\Effect::<Msg>] {
    match (msg.tag) {
        .increment -> {
            model.count = model.count + 1;
        },
        .decrement -> {
            model.count = model.count - 1;
        },
    }
    return [];
}

fun label(content: str) > pine\Node::<Msg> {
    return pine\text::<Msg>(content);
}

fun view(model: Model) > pine\Node::<Msg> {
    return pine\div::<Msg>([], children: [
        pine\button::<Msg>([], click: Msg{ tag = .decrement }, children: [label("-")]),
        label("{model.count}"),
        pine\button::<Msg>([], click: Msg{ tag = .increment }, children: [label("+")]),
    ]);
}

fun main(args: [str]) > void !> str {
    final mounted = pine\mount::<Model, Msg>("app", program: pine\Program::<Model, Msg>{ init = init, update = update, view = view });
    if (mounted.error -> err) {
        throw err.message;
    }
}
```

This is `testdata/counter.buzz`, which the tests run.

## What pine keeps

- One model, changed only in `update`.
- A message for every event. A handler holds a message value, never a function.
- `view` returns a description of the page, and pine changes only what differs.
- Requests, uploads and image previews are effects: `update` or `start`
  returns them, and each answers with a message.

## Requests

Build a `pine\Request`, then `send` it. `query` is encoded into the URL, and
the body is `pine\json(text)`, `pine\file(picked)` or nothing. Requests go to
the page's own origin, with its cookies.

```buzz
final req = pine\Request{ method = .patch, url = "/v1/items/1", query = {"request_id": id}, body = pine\json(text) };
return [pine\send::<Msg>(req, done: Msg{ tag = .saved }, failed: Msg{ tag = .offline })];
```

`done` arrives with `event.response` for any status, a 404 or 500 included:
the program decides what a status means. `response.json()` decodes the body
into a `result\Result::<serialize\Boxed>`. `failed` arrives with
`event.error` only when no response came. `pine\withProgress(effect,
progress: msg)` reports a file body's upload in `event.loaded` and
`event.total`.

## Loading and keys

`Program.start` returns the effects to run once the first view is on the
page, such as the request that loads its data. `Program.keys` returns the
page-wide keys the model answers, as `pine\key::<Msg>("Enter", msg: ...)`.
A press while focus is in a text field, or with Control, Alt or Meta held,
is left to the page unless the Key sets `typing`. An element answers its own
keys with `pine\on(node, event: pine\On.keydown, msg: ...)`, and
`event.key` names the key. Both default to nothing, so the counter above
needs neither.

`testdata/loader.buzz` loads, saves, skips on a key and sends a photo.

## Where pine departs

- `update` changes the model in place and returns its effects.
- `update` takes a third argument, the event's value: the typed text, the
  checked state or the picked files.
- A message is an object with a tag enum, since Buzz has no sum types.
- There are no subscriptions.
- Children match by position. There are no keyed lists.

## Styling

Primitives render semantic HTML and take no styling. Labels are required on
inputs. The demo uses one classless stylesheet.

## Build and try

```sh
magus run build libs/pine
```

That writes `gen/`: `pine.wasm`, the loader, and the photo capture demo. Any
static file server can serve it.

## Test without a browser

`Recorder` is a DOM that records what a program draws. Mount a program on it,
dispatch events and key presses, answer its requests with `Handle` or
`Respond`, and compare the HTML. `module_test.go` shows how.
