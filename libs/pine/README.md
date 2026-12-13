# pine

pine runs Buzz programs in a browser. A page stores its state in a model.
When a user clicks a button, `update` changes the model and `view` describes
the resulting HTML.

Start with the [photo capture demo](demo/capture.buzz). Run
`magus run build libs/pine` and serve the resulting `gen/` directory with a
static web server. The page loads gopherbuzz as WebAssembly.

For a change to event handling, start with [module_test.go](module_test.go).
The [recorder](recorder.go) lets a test dispatch events, answer requests,
and compare the rendered HTML without a browser.
