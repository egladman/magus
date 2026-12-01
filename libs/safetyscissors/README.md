# libs/safetyscissors

Magus records a worker's write paths and required check in the job store before
handing the worker a job. The store records attempts and grades postconditions.
The host decides what to run and supplies the evidence. To use the same store
from Go, import `github.com/egladman/magus/libs/safetyscissors` and choose a
directory for its JSON Lines files.

## Open the store

Set every field in `safetyscissors.Config`. Supply an invocation ID and start
record, an actor for job writes, and a callback for store notices. The caller's
`job.CheckSpec` validates, compares and renders checks. The store keeps each
check as opaque JSON.

```go
check, err := job.NewCheck([]string{"go", "test", "./auth/..."})
if err != nil {
    return err
}
_, err = ss.Jobs().Update(ctx, "fix-login", func(j *job.Job) {
    j.Parent = "root"
    j.Paths = job.Paths{Write: []string{"auth/**"}}
    j.Check = check
})
if err != nil {
    return err
}
```

[ExampleNew](safety_scissors_test.go) shows the full example, including
`keptChecks`, which compares checks as written. Supply the actual actor and
notice handler for your host.

The default layout is `jobs/`, `sessions/` and `activity/` under `Dir`. Override
those paths with `WithDirs`. On open, the session writer prunes files based on
the age of their newest record. A prune failure goes to `PruneErrors`, and the
store still opens.

## Record an outcome

Use `Store.RecordAttempt` when your program manages the start and end of its
own attempts. The store checks that the actor holds the job, the attempt number
is next and the record describes a finished attempt. The store can grade a
postcondition from a run it witnessed, a signed attestation or a run the
caller reports. See the [job package](job/) for these APIs.

## Add optional capabilities

| Option | Use | Accessors |
| --- | --- | --- |
| `WithSlots` | Limit concurrent work | `Slots` |
| `WithMachine` | Share a machine-wide memory and slot budget | `Machine` |
| `WithTiers` | Set model tiers and a spawn ceiling | `Tiers`, `SpawnCeiling` |
| `WithSandbox` | Confine child processes to their lease | `Sandbox`, `Command` |

An accessor whose option is absent returns an `*UnconfiguredError` naming
that option. For a confined child on Linux, call `sandbox.Relaunch(os.Args)`
at the start of `main`. The sandbox starts the same binary to apply confinement
before it starts the requested command.

See [ADR 0050](../../docs/decisions/0050-the-harness-is-a-module-named-safetyscissors.md)
for the module boundaries and the responsibilities the host retains.

Magus uses the following packages for its file tools.
The [tool package](tool/) describes a handler's input and effects. The host
authorizes and records calls. The [code package](tool/code/) renders literal
text or a template for its destination and passes create and patch requests
to a planner. Magus supplies the planner that checks paths and applies the
batch.
