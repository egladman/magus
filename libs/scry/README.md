# Scry

Scry is a standalone command that shows what is using a machine's memory:
the machine's totals, every visible process by footprint, and one process in
detail. It masks likely credentials in process arguments, though other
sensitive text can remain.

Scry shows and trims. It never deletes: no command removes a file, a process
or a container.

Scry needs no magus binary and no magus module. Its `go.mod` names every
module it builds from, and `TestStandalone` builds it from a bare copy of
those modules alone.

To find a container engine, Scry reads `DOCKER_HOST`. A `unix://` value
selects that socket, and an unset value selects `/var/run/docker.sock`.
Any other value is refused by name, never replaced by the default.
`scry doctor` says which socket it selected and where the choice came from.
magus's own container API binds a different rule
([refusals](../../docs/design/refusals.md), row 93); this one is Scry's.
