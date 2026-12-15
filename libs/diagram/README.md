# diagram

`magus/diagram` draws architecture diagrams from the workspace graph.
The [server socket diagram](../../docs/site/diagrams/server-socket.buzz)
shows how a local command reaches the server.

To change what a diagram shows, edit its [definition](../../docs/site/diagrams/).
Select packages with `magus\graph().dir(...)` and let `edgesFromGraph()`
draw their dependencies. If a package falls outside the picture, document
the reason in `except`.

To change how diagrams look, edit [diagram.buzz](diagram.buzz).
The magus binary embeds the renderer, so rebuild it before checking the output.

```sh
magus run go-build .
./magus run diagrams-generate:rw docs
```

Review the SVG and JSON changes together. CI checks that the committed
diagrams match the graph and renderer.
