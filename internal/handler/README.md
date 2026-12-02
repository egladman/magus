# internal/handler

The presentation layer: the code that turns a request (an HTTP call from a browser,
or an MCP tool call from an agent) into a domain call and maps the result onto a
versioned wire contract. Transport (the loopback HTTP server, its bind, and the
CORS / loopback / DNS-rebind / bearer middleware) does NOT live here; it lives in
`internal/httpx`. Data access does NOT live here; handlers call the repositories.

## The rule: a handler subpackage mirrors its proto package

A wire-mapping subpackage `internal/handler/<name>` owns the over-the-wire concerns
of the protobuf package `magus.<name>.v1alpha1` and is NAMED to match it, so the two are
trivially correlated:

| handler subpackage        | proto package     | owns                                                                                         |
| ------------------------- | ----------------- | -------------------------------------------------------------------------------------------- |
| `internal/handler/viewer` | `magus.viewer.v1alpha1` | ViewerService (the run browser and one run's journal), domain-event -> proto mapping, fragment/SSE encode, the live SSE server |
| `internal/handler/status` | `magus.status.v1alpha1` | status-report -> proto mapping + encoder, the GET /api/v1/status and /api/v1/events handlers    |
| `internal/handler/graph`  | `magus.graph.v1alpha1`  | knowledge-graph -> proto mapping, the GET /api/v1/graph handler                              |

When you add a new wire contract `proto/magus/foo/v1alpha1`, its mapping goes in a new
`internal/handler/foo` package, same name, no exceptions for the wire packages.

Each console handler is an `http.Handler` receiver type holding a NARROW
consumer interface that is satisfied by the pure-logic `internal/service/console` service. The
service returns DOMAIN values; the handler owns the wire encoding.

Name that interface `<name>Source` and keep it UNEXPORTED: `graphSource`, `statusSource`,
`insightSource`. It is the consumer's statement of what it needs, not a type any caller has to
name; Go satisfies it structurally, so the service that implements it never mentions it. Export
it only when the composition root genuinely has to write the type down, which today is true of
exactly one (`plan.Source`, named in five places outside its package).

A handler that needs no service takes a concrete dependency instead and declares no interface at
all; `attention` is the example. Do not invent a one-implementation interface to match the shape
of its neighbours.

MCP is always compiled in; there are no build tags. Test files use the SAME package
as the code they test (`package status`, never `package status_test`).

## Packages that mirror a route instead of a proto

Some console data rides plain JSON `/api/v1/*` routes rather than a Connect service. Those
handlers have no proto package to be named after, so they are named after the route namespace
they serve, and the rule is otherwise the same: one package per namespace, and it owns that
namespace outright.

| handler subpackage           | serves                                            |
| ---------------------------- | ------------------------------------------------- |
| `internal/handler/diff`      | `/api/v1/diff` and everything under it            |
| `internal/handler/plan`      | `/api/v1/plan`                                    |
| `internal/handler/attention` | `/api/v1/attention`                               |

A route package is NOT a place to put whatever has no home yet. `handler/status` accumulated
five of these before they were split out, while its own doc still described one thing: mapping
the status report onto StatusService's two RPCs. The tell was in the constructor names: every
one of them read `NewDiff*` inside `package status`.

## Deliberate non-mirror packages

Two subpackages mirror neither a proto package nor a route:

- `internal/handler/mcp`: the MCP request handlers (the tool implementations, the
  descriptor catalog in `registry.go`, the dispatch pipeline in `mcp.go`, and the
  transports in `transport.go`: the streamable-HTTP handler builder + stdio). It
  mirrors the agent-facing MCP tools. Its bearer
  token store lives in `internal/auth`; the guards in `internal/httpx`. The
  handlers adapt existing Magus operations; they do not own copies of the graph,
  runner or stores. The `buzz` tool forks a JSON transform worker, while other MCP
  tools own workspace access. See the
  [MCP boundary](../../docs/guides/integrations/mcp.md#the-boundary-and-the-fallback).
- `internal/handler/activityrpc`: the audit interceptor for the Connect services, which
  records mutating unary RPCs to the activity log by construction.

## Naming a handler package against its domain twin

Mirroring a proto or a route means a handler often shares its name with the domain package it
calls: `handler/graph` and `internal/graph`, `handler/ledger` and `internal/ledger`, and the same
for `memory` and `notes`. Go resolves that with an alias, and this tree spells it two ways
consistently:

- INSIDE a handler, the domain import is aliased `store`:
  `store "github.com/egladman/magus/internal/notes"`.
- In `internal/server`, which imports every handler at once, each is aliased `<name>handler`:
  `noteshandler "github.com/egladman/magus/internal/handler/notes"`.

Sharing the name with the domain package is expected and fine. Two packages sharing a name with
NO such relationship is not: `internal/diff` and `internal/interactive/diff` were peers claiming
one word, and callers invented a third name for one of them to tell them apart. That is what the
alias is telling you when it appears anywhere other than the two spellings above.

## Layering

The layers are declared in the root `magusfile.buzz`, under `"layers"` in its
`magus\project` call: transport (`internal/httpx`, one loopback server and its middleware),
handler (this package: request to domain to wire), service (pure application logic, no
http or proto), repository (data access) and composition (`internal/server`, which
assembles the server). `magus\graph().layer("handler")` answers what each one covers, and the
docs diagrams group by them.

Keep the arrows pointing down that list: a handler imports its service, httpx (to mount
routes), and the repositories; nothing in a repository or in httpx imports a handler.

## Console contracts

The graph route emits snake_case protojson for browser compatibility. Its target-graph
variant emits domain JSON because it has no proto message.

The metrics handler maps OpenTelemetry data to the dashboard wire contract and keeps a
rolling sample ring for backfill. The observability provider stays independent of the
metrics proto.

The job handler submits maintenance through the same coalescing mechanism as the CLI.
The server mounts it behind bearer authentication. The notes handler is read-only because
the author is the note's provenance. Clients render the body as text.
