# pine

pine runs Buzz programs in a browser. A page stores its state in a model.
When a user clicks a button, `update` changes the model and `view` describes
the resulting HTML.

Start with the [photo capture demo](demo/capture.buzz). Run
`magus run build libs/pine` and serve the resulting `gen/` directory with a
static web server. The page loads gopherbuzz as WebAssembly.

A page starts pine with `<script src="pine.js"></script>` in its head, served
beside `pine.wasm` and `wasm_exec.js`. Until the first view is ready it shows
the loading screen every pine page has: a tree that grows with the download,
and a small game. It goes the moment the app is ready. For half a second after
that, a tap is taken as meant for the game and does nothing. A load that is
slow or fails says so. A Go host that embeds pine loads no page, so it never
shows this.

A program can span files. A page names each extra file with
`<script type="text/buzz" data-module="feed" src="feed.buzz">`, and the
program writes `import "feed";`.

`pine\after` sends a message once some milliseconds have passed, and every
event carries the page's clock as `event.at`.

A program lists the outside events it answers in `hosted`. A script on the
page sends one with `document.dispatchEvent(new CustomEvent(name, { detail }))`.
A Go host sends one with `App.Deliver`, which it gets from `WithMounted`.
`pine\announce` dispatches a custom event the other way.

An update that raises, or that runs past the host's `WithEventLimit`, is
reported and not drawn. The last view stays on the page and the next event is
answered.

For a change to event handling, start with [module_test.go](module_test.go).
The [recorder](recorder.go) lets a test dispatch events, answer requests,
and compare the rendered HTML without a browser.
