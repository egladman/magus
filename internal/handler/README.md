# Request handlers

Handlers translate HTTP and MCP requests into domain calls and map the
results back to clients. The [HTTP server](../httpx/) handles binding and
authentication. Repositories handle storage.

## Where to add a handler

- For a protobuf service, match the package name. For example,
  [viewer](viewer/) serves `magus.viewer.v1alpha1`.
- For a route without a protobuf service, use the route name.
  [diff](diff/) handles `/api/v1/diff` and its subpaths.
- For a tool call, start in [mcp](mcp/).

Keep decisions that apply to multiple clients in the domain package.
Test the request and response mapping beside the handler.
