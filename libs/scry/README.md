# Scry

Scry reports memory totals, ranks visible processes by footprint and
shows details for one process. It masks likely credentials in arguments,
but other sensitive text may remain. Trimming never removes files,
processes or containers.

Scry builds without magus. `TestStandalone` verifies that a bare copy of
the modules listed in `go.mod` suffices.

To find a container engine, Scry reads `DOCKER_HOST`. A `unix://` value
selects that socket, and an unset value selects `/var/run/docker.sock`.
Any other value is refused by name, never replaced by the default.
`scry doctor` says which socket it selected and where the choice came from.
magus's own container API binds a different rule
([refusals](../../docs/design/refusals.md), row 93); this one is Scry's.
