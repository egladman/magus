---
title: "ADR 0071: a spell decides its slots and passes them as flags"
order: 71
description: On 2026-12-03 the person decided how magus sizes and delivers concurrency for every spell, and on 2026-12-04 settled how it is built. No spell sets a width today; core seats GOMAXPROCS and GOFLAGS -p on every process and a make jobserver at two or more slots, so vitest, cargo test, golangci-lint, dprint and others take every core while the broker counts one. A step now claims a floor and a ceiling of slots from a slot policy, a pure Buzz function the repository owns, declared by each spell's required mgs_getSlotPolicy hook, overridden per op by a project magusfile's slotPolicy option, and workspace-wide in the root magusfile. With no history a step claims max(2, cores/4) as both floor and ceiling, and measured runs widen the ceiling. A target claims once, folding the policies of the ops its body reaches by the larger floor and ceiling. Each spell op passes the grant as the tool's own flag, or as $MAGUS_SLOTS or a named variable where no flag exists. The step's seat becomes one Lease in libs/safetyscissors/budget that splits among concurrent calls, and every lease gets a jobserver. Core's goEnviron and RestoreGoWidth are deleted, and the broker's job-id fields and their JSON key are renamed. The grant never enters a cache key. Every run ends with a slots report. Most of it shipped in #1097; core still sets the Go width, cmdAll calls take no split share, and no run ends with a slots report.
tags: [adr, decision, concurrency, slots, spells, broker, jobserver, report, lease]
status: accepted (partly implemented)
date: 2026-12-03
supersedes: "ADR 0031, Decision: a step's slots are elastic, its floor of 1 and its Go-only delivery"
---

# ADR 0071: a spell decides its slots and passes them as flags

## Context

### Width reaches a tool only through core

ADR 0031 made a step's slots elastic: a claim carries a floor of 1 and a ceiling of its
declared or measured width, and the broker grants what is free, at most a fair share while
others wait. How the grant reaches the tool was left where it was:

- Every process a step starts gets `GOMAXPROCS` and `GOFLAGS -p` equal to its grant
  (`goEnviron`, internal/proc/spawn/jobserver.go:193-203, called from
  internal/proc/spawn/exec.go:438). This is Go-specific code in core.
- A step holding two or more slots gets a GNU make jobserver (`MAKEFLAGS`,
  `CARGO_MAKEFLAGS`). A step holding one gets none, so `cargo build` at one slot runs on
  every core.
- No spell sets a width. A tool that schedules its own workers and reads neither
  `GOMAXPROCS` nor a jobserver ignores the grant.

A target that declares nothing claims one slot until it has three measured runs
(docs/concepts/concurrency.md, the budget section). So a new step starts at one slot, and
a step whose tool ignores the grant measures wide while the broker counted it narrow.

### Audit

Researched on 2026-12-03 on row `go-test-parallelism`, read-only. The last column gives
each tool's own knob as the researcher recalled it; it was not checked against the tools'
documentation, and each spell op checks its own when it is built.

| Spell                                         | Op                                 | Tool            | Today                                       | Should learn it by                                 |
| --------------------------------------------- | ---------------------------------- | --------------- | ------------------------------------------- | -------------------------------------------------- |
| go                                            | go-build, go-test, go-vet, go-fuzz | go              | core `GOMAXPROCS` and `-p`                  | the same pair, passed by the go spell              |
| go                                            | golangci-lint                      | golangci-lint   | inherits `GOMAXPROCS`                       | `--concurrency <grant>`                            |
| go                                            | gofmt                              | gofmt           | serial                                      | exactly 1                                          |
| rust                                          | build, clippy                      | cargo           | jobserver at 2+ slots; every core at 1 slot | jobserver or `--jobs <grant>`                      |
| rust                                          | test                               | cargo test      | test threads ignore the grant               | `--test-threads <grant>`                           |
| typescript                                    | vitest                             | vitest          | ignores the grant                           | `--maxWorkers <grant>`                             |
| typescript                                    | tsc                                | tsc             | serial                                      | exactly 1                                          |
| typescript                                    | npm, pnpm, yarn, bun scripts       | user script     | unknown                                     | the grant as an environment variable               |
| python                                        | test                               | pytest          | serial without xdist                        | 1 unless the repository's policy says `-n <grant>` |
| experimental/nx                               | build, test, lint                  | nx              | schedules itself                            | `--parallel=<grant>`                               |
| docker, podman                                | build                              | daemon or VM    | runs outside the step's process tree        | reported as unmeasured                             |
| buf, trivy, esbuild, scip-go                  |                                    | Go binaries     | inherit `GOMAXPROCS` by accident            | the same, declared                                 |
| cosign, shellcheck, markdownlint, latex tools |                                    | serial          | serial                                      | exactly 1                                          |
| markdown                                      | dprint, typos                      | Rust tools      | take every core                             | a thread-count flag or environment variable        |
| buzz                                          | buzz-test                          | `magus buzz -t` | one per slot held                           | already follows the grant                          |

Of 15 rows, one follows the grant by design (buzz-test), one follows it because core
writes Go's variables (the go ops), and the rest ignore it, inherit it by accident, or are
serial and may claim more than they use.

### A claim is taken before the body runs

A step's slots are seated in `admit` (internal/cache/cache.go:1446-1456) before its body
starts. A policy carried on ctx could only size the `ctx.needs` calls below the point it
was set, and a member two parents need would get two answers. `proc\withSlots(n, cb)`
(std/os.go:640-660) already reseats a pool of `n` for a callback inside a body.

### A target body runs several ops

A slot policy belongs to a spell op, but the broker seats a step, which is a target, and
one target body can run several ops: in sequence, concurrently through `os\cmdAll` or
`magus\cmdAll`, or conditionally. The extractor already walks each body for the ops it
reaches (`Project.TargetSpellOps`, read at run.go:2351), and the cache key narrows by the
same walk. The walk follows a bare call into a same-file helper
(internal/describe/extract.go:335-342) and records `handle.op(...)` and
`handle["literal"]` (extract.go:330-334, 344-350). It misses a computed index, a handle
held in a variable or passed as an argument, a helper in another file, and an op another
spell's op calls. It records the import handle, not the spell name, so every reader skips
an aliased import (run.go:2352-2355, the caveat at run.go:2417-2421). Every branch is
walked, so a conditional op counts as reached.

### The seat is four values

Researched on 2026-12-04 on rows `slots-0071-multi-op` and `slots-0071-seat-shape`,
read-only. A step's seat is held in four context values: `budget.seat{slots,
machineClaim, hold}` (libs/safetyscissors/budget/seat.go:11-21), `spawn.seatKey` and
`spawn.jobserverKey` (internal/proc/spawn/jobserver.go:170-186), and
`cache.machineHold.slots` (internal/cache/machine_gate.go:285-293). Only
`cache.runSeated` sets the first three together (internal/cache/grant.go:42-50). The rest
are paired by hand:

- Inside `proc\withSlots(n)` the limiter holds `n` while `budget.SlotsHeld` still says
  the old count (std/os.go:640-655). `Limiter.Yield` releases `SlotsHeld`
  (libs/safetyscissors/budget/limiter.go:184-232), so a `ctx.needs`, `magus\run` or
  archive call inside the callback releases the old count and can free a peer's slots.
  Found by reading, not reproduced.
- `os\cmdAll` runs as many calls at once as the step holds slots, each on the full ctx
  (std/os.go:680-720), so k calls each read the whole grant.
- `SeatJobserver` withdraws the jobserver below two slots
  (internal/proc/spawn/jobserver.go:171-174), so a make or cargo child of a one-slot
  share runs on every core.
- The broker's grant is greedy when nobody is parked: with no waiter a claim takes up to
  its ceiling of what is free (libs/safetyscissors/budget/machine.go:152-161).

### The grant and the cache key

The go ops key on `GO_PLATFORM_ENV`, which includes `GOFLAGS` because it carries `-tags`
(spells/golang/spell.buzz:242-243). Core writes `-p=<grant>` into the `GOFLAGS` it seats.
A grant that varies with the queue must not make two otherwise identical runs miss each
other's cache. A nested magus inherits that `GOFLAGS`, so its go ops key on the parent's
grant too.

### Prior art

Nx prints a resource-utilization report of CPU and memory per task. Cargo `--timings`,
Bazel trace profiles and compiletools' parallelism factor report width after the fact.

## Decision

The person decided every item on 2026-12-03 and amended the record with ten rulings on
2026-12-04 (see Amendments). Most of it shipped in #1097; each State below was set
against the code on 2026-12-25.

| item                                                                                                      | State                                                                                                                        |
| --------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| The vocabulary stays slots: `SlotMeasures`, `slotPolicy`, `SlotClaim`, `ctx.slots`, a `slots` report      | in progress (types/slots.go and `ctx.slots` exist; no slots report)                                                          |
| The built-in default claims max(2, cores / 4) as floor and ceiling until history widens the ceiling       | done (limiter.go `slotMeasures`; magusfiles/build/slots.buzz)                                                                |
| Every spell takes part; core measures and enforces, and holds no language                                 | in progress (core still sets `GOMAXPROCS` and `-p` through `goEnviron`)                                                      |
| The slot policy is declared Buzz, resolved most specific first                                            | done (limiter.go `claimSlots`: project, spell, workspace, built-in)                                                          |
| The workspace policy is declared once in the root magusfile; an op's policy in its project's magusfile    | done (magusfile.buzz `magus\slotPolicy`)                                                                                     |
| A spell's default policy is its required `mgs_getSlotPolicy` hook; a spell without one is refused         | in progress (the hook is read; a spell without one answers nothing and is not refused)                                       |
| A project magusfile overrides op policies with one `slotPolicy` option in `magus\project`                 | done (internal/interp/bindings/slot_policy.go)                                                                               |
| The broker's job-id fields and their JSON key `lease` are renamed, a recorded wire-format break           | done (`broker.Seat.Job`, `broker.Group.Job`, `jobWeight`)                                                                    |
| A policy runs in a pure Buzz session with no host modules                                                 | done (internal/spell/slot_policy.go `LoadSlotPolicy`, MGS1082)                                                               |
| A target claims once, folding its reachable ops' policies by the larger floor and the larger ceiling      | done (limiter.go `claimSlots`)                                                                                               |
| An op the fold cannot read is flagged, its target falls to the workspace policy, and the report says so   | in progress (it falls to the workspace policy and the step records `SlotFoldUnread`; no report reads it)                     |
| A spell op passes the grant as the tool's own flag                                                        | done (`$MAGUS_SLOTS` in spell args, as the go spell's `-p=$MAGUS_SLOTS`)                                                     |
| A tool with no flag reads the grant from `$MAGUS_SLOTS` or a spell's `slotsEnv` names                     | done (internal/interp/bindings/command.go `slotsEnv`)                                                                        |
| `goEnviron` moves into the go spell; core keeps the jobserver                                             | in progress (the go spell sets `GOMAXPROCS` and `-p`; core's `goEnviron` in internal/proc/spawn/jobserver.go still does too) |
| `RestoreGoWidth` is deleted with `goEnviron`                                                              | planned (still called from cmd/magus/main.go)                                                                                |
| A step's seat is one `Lease` in libs/safetyscissors/budget                                                | done (libs/safetyscissors/budget/lease.go)                                                                                   |
| Each concurrent `cmdAll` call holds a `Split` share, and every lease of one slot or more gets a jobserver | in progress (`Lease.Split` exists, but each `cmdAll` call reads the whole grant; a one-slot lease gets no jobserver)         |
| The grant never enters a cache key                                                                        | done (`$MAGUS_SLOTS` and `slotsEnv` expand only inside a held seat; `Step.SlotOps` is unhashed)                              |
| Every run ends with a slots report                                                                        | planned                                                                                                                      |

### The vocabulary stays slots

The budget already counts slots, the broker grants them and a magusfile declares them, so
the new parts take the same word:

- `SlotMeasures`, the record core hands a policy;
- `slotPolicy`, a Buzz function from `SlotMeasures` to `SlotClaim{floor, ceiling}`;
- `ctx.slots`, the read-only grant inside a target body;
- `slots`, the heading of the end-of-run report.

The types live in `types/`, since a magusfile reads them.

### The built-in default never starts a step at one slot

With no history, a step claims a floor of 2 or a quarter of the cores, whichever is
larger, and a ceiling equal to that floor. With history, the measured width rule of ADR
0031 widens the ceiling, never below the floor. A tool that is truly serial claims exactly
1, through its spell's policy. A magusfile `slots` pin stays exact.

The ceiling starts at the floor because the broker's grant is greedy when nobody is
parked (libs/safetyscissors/budget/machine.go:152-161): a new step with a ceiling of the
budget takes every free slot, and the steps behind it wait for it. With the ceiling at the
floor, undeclared steps run about cores / floor at once, and one at a time on two cores.
The person accepted that on 2026-12-04.

Core clamps both ends to the budget, so a machine with fewer slots than the floor seats
the whole budget. The fair share with waiters never grants below a claim's floor; a claim
whose floor does not fit waits, as a claim whose memory does not fit does now.

### Every spell takes part, and core holds no language

Core supplies the measures and enforces the limits; spells hold what a tool needs.

- Measures: the host's cores, the budget's slots, the declared `slots`, the target and
  the ops its claim folds, and history (run count, p75 CPU time over wall time, whether
  the last run was saturated, the last grant). Live load is never a measure
  ([refusals](../design/refusals.md), the pressure brake row).
- Enforced whatever a policy returns: the ceiling is clamped to the budget; the fair share
  with waiters holds; memory admission and MGS3053 are unchanged; a seated step's grant
  never changes mid-run.
- A claim that is invalid, a floor or ceiling of zero or less or a floor above its ceiling,
  fails the step with a diagnostic code, assigned when this is built.

### The slot policy is declared Buzz, resolved most specific first

A policy is ordinary Buzz the repository owns. It is declared rather than set on ctx,
because the claim is taken before the body runs. For each op a target reaches, the first
layer that answers wins:

1. a magusfile `slots` pin, exact, which answers for the whole target;
2. the project magusfile's `slotPolicy` option, which branches on `m.op`;
3. the spell's default policy, its `mgs_getSlotPolicy` hook;
4. a workspace-wide default policy;
5. the built-in default above.

A consumer, or their agents, replaces or wraps any layer from their own Buzz: a policy
may call the layer below it and adjust the answer. Inside a body, `proc\withSlots` stays
the scoped override.

Every layer is one function shape, `fun(m: SlotMeasures) > SlotClaim`. Since every spell
must declare a policy, layer 3 answers every op a fold holds; layers 4 and 5 answer a
target that reaches no op or whose fold could not be read, and any policy that calls down
to them.

### Where a policy is declared

The workspace-wide policy is declared in the root magusfile with `magus\slotPolicy`,
once, and only there, the pattern `magus\modelTiers` already follows (magusfile.buzz:120).
A second call, or a call outside the root magusfile, fails at load.

A spell's default policy is the spell-contract hook `mgs_getSlotPolicy`, beside the other
`mgs_get*` hooks. It returns the policy function, `fun() > fun(SlotMeasures) > SlotClaim`,
and it is required: the spell contract refuses a spell without it, with a diagnostic, so a
serial tool's author decides 1 on purpose rather than inheriting a default. Every shipped
spell gains one in the pull request that builds this.

A project magusfile overrides op policies with one `slotPolicy` option in
`magus\project`, a function of the same shape that branches on `m.op`. Like the workspace
policy, it lives in a module of its own beside the magusfile, which imports only `magus`:

```buzz
// slots.buzz
import "magus";

export fun goSlots(m: magus\SlotMeasures) > magus\SlotClaim {
    if (m.op == "go-test") {
        return magus\SlotClaim{floor = 4, ceiling = m.cores};
    }
    return magus\SlotClaim{floor = 2, ceiling = m.cores};
}
```

```buzz
// magusfile.buzz
import "magus";
import "./slots" as slots;

magus\project({
    "slotPolicy": slots\goSlots,
});
```

### A policy is a function of its measures alone

A policy runs in a pure Buzz session with no host modules, so its answer is a function of
`SlotMeasures` and nothing else. It cannot read live load, the file system or the clock,
which keeps the pressure brake refusal true by construction rather than by review.

The check covers the whole module the policy is defined in, not only the code the policy
reaches. A module that imports a host module fails at load with MGS1082, even when the
policy itself reads none. So a policy lives in a module of its own that imports only
`magus`, or `magus/spell` for a spell's, and a policy the magusfile defines is refused,
since a magusfile imports host modules. This workspace's own policy is
magusfiles/build/slots.buzz. A policy calls down to another layer only when that layer's
module is pure too.

### A target claims once, from the ops it reaches

The step is the one claimant. Its claim is the policies of the ops its body statically
reaches (`Project.TargetSpellOps`) folded by the larger floor and the larger ceiling.
Claims never add: a body that runs `go-vet` then `go-test` in sequence needs the wider of
the two at any moment, not their sum. A target that reaches no op is answered by the
workspace policy, then the built-in default. `SlotMeasures` carries the target and the
ops folded, so a policy can tell which body it is sizing.

An op named only as a `ctx.needs` argument is a member, a step with its own claim, and
does not enter the composer's fold; the composer's claim is lent while the member runs,
as ADR 0031 decided. Nothing claims after `admit`: the grant is divided inside the body by
the operations of the lease below, never widened by a second claim.

### An op the fold cannot read is named, never guessed

Two kinds of op escape the fold today, and the build closes both:

- An aliased import. The walk records the import handle, so `import "spells/golang/spell"
  as g` drops every `g.` op from the fold, and from the cache key as well
  (run.go:2417-2421). The build resolves the handle to the spell name.
- An op the walk cannot read: a computed handle, a handle held in a variable, a helper in
  another file. Extraction flags it as `flagDynamic` already flags calls it cannot follow
  (internal/describe/extract.go:199-232). A flagged target falls to the workspace policy
  and says so in the slots report.

At the end of a run, the slots report warns when an op ran outside its target's fold, so
a miss the walk did not flag is still named.

### A spell op passes the grant as the tool's own flag

Each spell op turns the grant into the tool's own flag wherever the tool has one: `-p` or
`-parallel`, `--concurrency`, `--maxWorkers`, `--test-threads`, `--jobs`, `--parallel`.
It falls back to an environment variable only when the tool has no flag. A flag shows on
the command line the run prints, so a person reaches the tool at the same width by
copying it.

### A tool with no flag reads `$MAGUS_SLOTS`

The grant reaches a command as `$MAGUS_SLOTS`, a runner reference expanded at exec time
from the lease the step holds. It is an `Internal` row in internal/config/config.go beside
`MAGUS_SYMBOL_INDEX`, so its name and help come from the one config source. It is set
only while the step holds a lease; outside one the reference is absent, and an absent
reference already fails loudly. It is stripped from a child's inherited environment, as
`MAGUS_INVOCATION_ANCESTORS` is (internal/proc/spawn/exec.go:591), so a nested magus
sizes its own steps rather than inheriting its parent's grant.

A tool that reads its width from an environment variable of its own gets the grant
through `Command.slotsEnv`, a list of variable names a spell op sets to the grant in the
child only. `GOMAXPROCS` is the go spell's case.

### goEnviron moves into the go spell; core keeps the jobserver

`GOMAXPROCS` and `-p` are what the go tool reads, so the go spell passes them. Core
deletes `goEnviron` and stops writing Go's variables into every process. The make
jobserver stays in core: it is a protocol any tool may speak, not one tool's flags.

### RestoreGoWidth is deleted with goEnviron

`RestoreGoWidth` (internal/proc/spawn/jobserver.go:213) undoes, in a nested magus, the
`GOMAXPROCS` its parent's `goEnviron` wrote. With `goEnviron` gone there is nothing to
undo, so it is deleted with its call at cmd/magus/main.go:61, and ADR 0066's Go width row
changes with it. Deleting `goEnviron` also removes a cache-key leak: a nested magus
inherits `GOFLAGS -p=N` today, and its go ops key on `GOFLAGS`.

### A step's seat is one `Lease`

The four seat values become one value, `Lease`, in libs/safetyscissors/budget. It is the
slots one step borrowed from a limiter, and `$MAGUS_SLOTS`, `ctx.slots`, the jobserver and
history all read it.

The word lease already names job rows. The two are different layers and both keep the
word: a job lease is permission over a job's paths, held in the job store across a
session; a slot lease is slots borrowed from a limiter for one step, held in a context
and never stored. A reader tells them apart by the package, `budget.Lease` against the
job store, and prose says slot lease or job lease wherever both are near. Fields that mean
the job id where they sit beside a slot lease (`broker.Seat.Lease`, `broker.Group.Lease`,
`leaseWeight`; broker/owner.go:117, 127 and internal/cache/machine_gate.go:698-718) are
renamed so their names say job, and their JSON key `lease` is renamed with them. That key
is the wire format between a broker and its clients, so the rename is a recorded break: a
broker and a client from different builds disagree on it. The person accepted the break
on 2026-12-04 rather than keep the old key.

A lease is acquired with its release, `Done func(error)`, the shape the person picked
after `database/sql`'s release and `context.WithCancel`'s cancel. Calling `Done` hands
every slot back and records the error as the lease's outcome, the seat-layer record the
slots report reads beside the grant: nil for a body that finished, the error for one that
failed or was cancelled. A slot is fungible, so the analogy stops there: no error drops a
slot as `database/sql` drops a bad connection, and nothing retries once. Every slot goes
back to the pool whatever the error is.

The lease has three operations:

- `Split(k)` divides the lease's slots into k sub-leases that take nothing from the pool
  and sum to the grant. The remainder goes to the first shares, so no slot is stranded.
- `Lend(fn)` hands every slot back, runs `fn` with no lease, and retakes the same width,
  returning the retake's error. `ctx.needs`, `magus\run` and cross-project dispatch lend.
- `Reseat(n, fn)` hands every slot back, takes `n`, runs `fn`, and restores the old
  width. `proc\withSlots(n)` reseats, so the recorded count is the count held.

None of them can deadlock on its own holder (MGS3013): `Split` never touches the pool, and
`Lend` and `Reseat` release before they acquire.

A sketch; the names below the type are the build's to pick:

```go
type Lease struct{ /* slots, machine claim, jobserver */ }

func (l *Limiter) Acquire(ctx context.Context, n int) (Lease, func(error), error)
func (s Lease) Slots() int
func (s Lease) Split(k int) []Lease
func (s Lease) Lend(ctx context.Context, fn func(context.Context) error) error
func (s Lease) Reseat(ctx context.Context, n int, fn func(context.Context) error) error
```

It deletes:

- `spawn.seatKey` and `seatedSlots`;
- the exported `WithSlotsHeld`, `WithSlotHeld` and `WithoutSlotHeld`, and their eight
  hand pairings;
- `RunChildSync` (internal/proc/client.go:133);
- the release and acquire bodies in `ProcWithSlots` (std/os.go:639) and
  `archiveHoldThreads` (std/archive.go:411);
- `limiterSlots.Yield`;
- the separate yield inside `LendMachineClaim` (internal/cache/machine_gate.go:313).

`poolSlots.Yield` (magus.go:2213) stays, as a one-line adapter over `Lend`, because
`gopherbuzz.Semaphore` requires `Yield` (libs/gopherbuzz/pool.go:26, called at
pool.go:396).

It fixes the drift under `proc\withSlots(n)`: today the recorded count stays at the old
width, so a yield inside the callback releases the old count and can free a peer's slots
(libs/safetyscissors/budget/limiter.go:184-232).

### Each concurrent call holds a share, and every lease gets a jobserver

`os\cmdAll` and `magus\cmdAll` seat each concurrent call with a `Split` share, so k calls
read grant / k between them, not the whole grant each. Every lease of at least one slot
gets a jobserver, so a make or cargo child in a one-slot share runs serially rather than
on every core.

### The grant never enters a cache key

The grant decides how long a step runs, never what it produces. Building this keeps the
seated value out of every key. The known risk is `GOFLAGS`: it is in the go ops' key list
(spells/golang/spell.buzz:242-243) while core writes `-p` into it today, so the build
proves, with a test, that two runs granted different slots share a key, and that a nested
magus keys as it would with no magus above it.

### Every run ends with a slots report

At its end, every run prints each step's slots granted, cores used (CPU time over wall
time, both already recorded) and duration. It warns when a step used more cores than its
grant, because its tool was never told its width, when it used far less than it claimed,
and when an op ran outside its target's fold.

The report is part of the run footer, the
[ADR 0007](0007-verbosity-decides-which-parts-print.md) verbosity part, with its own
print condition so a one-step run prints it too. A step's grant is recorded once, on the
step's measured outcome, and the report and history both read that record.

```text
slots
ok    (root) go-test    granted 4 of 10   used 3.6   5m26s
warn  web vitest        granted 2 of 10   used 7.8   1m02s   used more than granted: vitest was not told its slots
warn  docs lint         granted 6 of 10   used 1.1   0m48s   claimed more than it used
```

### Principles checked

- [Measures in, verdicts out](../design/principles/measures-in-verdicts-out.md): relied on.
  Core computes the measures; the claim is the repository's Buzz policy, with a default it
  can replace.
- [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md):
  relied on. The policy is a Buzz function, not a table of numbers in configuration.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  relied on. Go knowledge leaves core for the go spell, so a workspace with no Go gets the
  same mechanism a Go workspace does.
- [Sit next to the tools](../design/principles/sit-next-to-the-tools.md): relied on. The
  grant is the tool's own flag on the printed command line, not a variable the reader
  cannot see.
- [A cache is an accelerator](../design/principles/a-cache-is-an-accelerator.md): relied
  on. A grant changes a duration, never a key, in a nested magus too.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): relied on. The
  report puts each step's cores used beside its grant on every run, and only measured
  runs widen an unmeasured ceiling.
- [No news is good news](../design/principles/no-news-is-good-news.md): bends. A passing
  run prints the slots report. The person decided this on 2026-12-03: a tool that ignores
  its grant is invisible otherwise, and the warning rows are the news.
- [No silent defaults](../design/judgment/no-silent-defaults.md): relied on. An invalid
  claim fails with a code, a step that outran its grant is named, and a target whose fold
  could not be read says it fell to the workspace policy.
- [Told, never guessed](../design/judgment/told-never-guessed.md): relied on. An op the
  walk cannot read is flagged rather than assumed absent from the fold.
- [Determinism at chosen points](../design/judgment/determinism-at-chosen-points.md):
  unchanged from ADR 0031. The grant depends on the queue at admission; the claim depends
  only on declarations and history, and a pure session holds the policy to that.
- [Flags, config and help from one source](../design/principles/flags-config-help-one-source.md):
  relied on. `MAGUS_SLOTS` is a row in internal/config/config.go, not a name bound by hand.
- [Delete before you add](../design/principles/delete-before-you-add.md): relied on. One
  lease replaces four seat values and their hand pairings, and `RestoreGoWidth` goes with
  `goEnviron` rather than staying to undo it.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  relied on. The seat API, the spell contract's required hook and the broker's `lease`
  JSON key break on purpose, and each break is recorded.
- [A record of refusals](../design/refusals.md): relied on. Live load stays out of the
  policy's inputs, and the pure session enforces it.

## Alternatives

### Name it width

- Why it lost: too vague, and a second word for what the budget already calls slots.
- Evidence: the broker, the budget, the magusfile key and the run footer all say slots.
- Reopen if slots stop being the unit the broker counts.

### Name it cores, parallelism or jobs

- Why it lost: cores misleads, since a slot is a share of the budget and not a pinned
  core; parallelism is another second word; jobs clashes with job rows.
- Evidence: the one-vocabulary rule, and `magus job` already naming job rows.
- Reopen if the broker counts something other than slots.

### Keep the floor of 1

- Why it lost: a new step starts at one slot and its first three runs measure a width the
  claim capped. One slot also gives no jobserver, so cargo then takes every core.
- Evidence: ADR 0031's floor of 1 and the jobserver section of the concurrency concept.
- Reopen if steps seated at the floor of 2 are measured using one core across most runs.

### An unmeasured ceiling of the budget

- Why it lost: the broker grants greedily when nobody is parked, so the first new step
  takes every free slot and the steps behind it run one after another. This was the
  2026-12-03 text; the person replaced it on 2026-12-04.
- Evidence: libs/safetyscissors/budget/machine.go:152-161.
- Reopen if the broker reserves a share for steps not yet queued.

### Carry the policy on ctx

- Why it lost: the claim is seated in `admit` before the body runs, so a policy on ctx
  sizes only the needs below it, and a member two parents need gets two answers.
- Evidence: internal/cache/cache.go:1446-1456.
- Reopen if claims are taken lazily, after a body starts.

### A policy with host modules

- Why it lost: a policy that can read the machine can read live load, which the pressure
  brake refusal rules out, and its claim would stop being a function of declarations and
  history.
- Evidence: refusals.md, the pressure brake row; ADR 0031's determinism point.
- Reopen on the terms of that refusal row.

### Each op claims its own slots at run time

- Why it lost: under `os\cmdAll` an op's claim queues behind its own step's claim, the
  MGS3013 shape, and a grant that changes mid-run breaks the enforced rule that it does
  not.
- Evidence: `ctx.needs` members and `proc\withSlots` already lend or reseat for this
  reason (internal/cache/machine_gate.go:313, std/os.go:640-660).
- Reopen if claims are taken lazily, after a body starts.

### Sum the op policies' claims

- Why it lost: a body that runs its ops in sequence needs the widest at any moment, not
  the total, and a summed claim meets a broker that is greedy with nobody parked.
- Evidence: libs/safetyscissors/budget/machine.go:152-161.
- Reopen if bodies that run their ops concurrently are measured saturating the larger of
  their claims.

### Op policies only for single-op targets

- Why it lost: the person rejected it as not solving the whole problem; a hand-written
  body that runs two ops would get no op policy at all.
- Evidence: the 2026-12-04 ruling on row `slots-0071-multi-op`.
- Reopen if no multi-op target exists in any workspace magus reads.

### A separate target policy layer

- Why it lost: it adds a declaration the fixed layer order does not have, and leaves the
  op policies unused in every multi-op target.
- Evidence: the resolution order above; `Project.TargetSpellOps` already names a target's
  ops.
- Reopen if a fold of op policies is measured sizing a target body wrong across most runs.

### Name the step's seat `Seat`, keeping lease for job rows

- Why it lost: the person picked `Lease` for both layers on 2026-12-04. The reviewer's
  reason for `Seat`: the seat layer already says seat (`budget.seat`, `Limiter.Seat`,
  `cache.machineSeat`, `broker.Seat`), broker fields named `Lease` mean the job id, and
  the glossary's generated usage list keys on the name and already files `termkit.Lease`
  under the job entry (docs/glossary/lease.md).
- Evidence: row `slots-0071-seat-shape`; broker/owner.go:117, 127.
- Reopen if the glossary's usage list cannot keep slot leases apart from job leases once
  the job fields are renamed.

### A spell with no policy falls to the built-in default

- Why it lost: a serial tool's spell that forgot a policy would claim two slots or more
  and hold what it never uses; a required hook makes its author decide 1 on purpose.
- Evidence: the audit's serial rows: gofmt, tsc, cosign, shellcheck, markdownlint.
- Reopen if most shipped spells' hooks only return the built-in default.

### Op policies as a map keyed by op

- Why it lost: it is a second shape beside the policy function. One `slotPolicy` function
  that branches on `m.op` is the same shape at every layer and can call the spell's policy.
- Evidence: the 2026-12-04 ruling; the layer order above.
- Reopen if project policies are mostly flat tables that never call the layer below.

### Keep the broker's `lease` JSON key

- Why it lost: the person accepted the wire-format break on 2026-12-04 rather than keep a
  key that says lease where it means the job, beside a slot lease.
- Evidence: broker/owner.go:117, 127.
- Reopen if a released broker must serve clients from an older release.

### Release with a plain func()

- Why it lost: the person picked `Done func(error)` on 2026-12-04. The reviewer's reason
  for `func()`: slots are fungible, so there is no bad one to drop and no retry-once
  analogue, and the measured outcome already belongs to the step record (run.go:3632-3645).
- Evidence: row `slots-0071-seat-shape`.
- Reopen if no caller passes a non-nil error, or the slots report never reads the lease's
  outcome.

### The one-value seat in its own ADR

- Why it lost: the person folded the lease into this record on 2026-12-04, so it ships in
  the same pull request as the fold that needs it. The reviewer's reason for a separate
  ADR: the lease changes libs/safetyscissors/budget's exported API.
- Evidence: row `slots-0071-seat-shape`; the `cmdAll` share and the `withSlots` drift
  both need one seat value.
- Reopen if the lease ships apart from slot policies.

### Keep delivery in core, Go only

- Why it lost: it serves one language and leaves the rest ignoring the grant, and core
  holding Go's variables is a privilege no other spell has.
- Evidence: the audit above: of 15 rows, only the go ops follow the grant through core.
- Reopen if a second protocol every tool speaks, like the jobserver, appears; it may live
  in core.

### An environment variable for every tool

- Why it lost: a variable is invisible on the printed command line, and most tools in the
  audit have a flag. It stays the fallback where no flag exists.
- Evidence: the audit's last column names a flag for every tool that schedules workers,
  except user scripts.
- Reopen if a spell's tool takes a flag that conflicts with one the user passes.

### Size from live load

- Why it lost: the verdict would depend on what else runs, the brake the record of
  refusals refused. MGS3053 stays the only live reading.
- Evidence: refusals.md, the pressure brake row.
- Reopen on the terms of that refusal row.

### Report only on failure

- Why it lost: a tool that ignores its grant passes, so its overrun never prints.
- Evidence: the audit's vitest and dprint rows pass while using every core.
- Reopen if the ok rows are shown to bury the warnings in practice.

## Consequences

- A step with no history claims max(2, cores / 4) as floor and ceiling. Undeclared steps
  run about cores / floor at once, and one at a time on two cores; the person accepted
  that on 2026-12-04, and the floor-of-1 reopen condition above stands. A serial tool's
  spell must claim exactly 1 or it holds slots it never uses; the report names it.
- Every lease of one slot or more gets a jobserver, so a cargo step, or a cargo call in a
  one-slot `cmdAll` share, no longer runs on every core.
- `goEnviron`, its test and `RestoreGoWidth` leave internal/proc/spawn, with the call at
  cmd/magus/main.go:61; the go spell's ops gain the flags. ADR 0066's Go width row
  changes when they go.
- libs/safetyscissors/budget's seat API breaks: `WithSlotsHeld`, `WithSlotHeld` and
  `WithoutSlotHeld` give way to `Lease`. The broker's job-id fields and their `lease` JSON
  key are renamed, so a broker and a client from different builds disagree on the key.
  magus is pre-1.0, so both breaks are deliberate and recorded in the build's change entry.
- Every shipped spell gains `mgs_getSlotPolicy` in this pull request, and the audit's
  spells gain a delivery: rust, typescript, python, experimental/nx, markdown, and the
  serial tools' exact 1. A spell outside this repository without the hook is refused until
  it declares one.
- The root magusfile gains `magus\slotPolicy`; the extractor resolves import handles to
  spell names, which also corrects the cache key for an aliased import.
- The slot glossary no longer says most targets take one slot, the lease glossary gains
  the slot sense, and the concurrency concept points here from the budget and jobserver
  sections.
- `changes/unreleased/measured-claims-go-width.md` describes the Go-only delivery this
  replaces; it is rewritten when the go spell takes delivery over.
- ADR 0031 carries an amendment pointing here, and its elastic-slots row names what is
  superseded.
- Everything here ships in one pull request.

## Open questions

- Where the measured-width and saturation code lives after the move; the concept page
  cites it, and `sizeSlotClaim` (limiter.go:216) names a claim
  close to `SlotClaim`.
- How docker and podman steps, whose work runs outside the process tree, read in the report.
- What history measures when a fold's winner changes: history is keyed on the run's shape
  (run.go:2741), not its op set, so width measured from an old body sizes a new one.
- What hosting the fold's policy calls costs per step: `sizeClaim` has no ctx
  (limiter.go:86), and each policy call needs a pure session.
- Whether `Reseat` above the grant should reach the broker: `proc\withSlots(n)` with `n`
  over the step's grant widens only the in-process limiter, and one lease does not change
  that by itself.

## Amendments

### 2026-12-04: the person's rulings on how it is built

The person made ten rulings on 2026-12-04 from rows `slots-0071-scout`,
`slots-0071-seats-env`, `slots-0071-grill`, `slots-0071-multi-op` and
`slots-0071-seat-shape`. They are written into Decision above; this lists what changed.

1. Three open questions are answered: the workspace policy is declared in the root
   magusfile with `magus\slotPolicy` and an op's in its project magusfile; the report is
   part of the run footer with its own print condition; the grant is recorded once on the
   step's measured outcome.
2. The unmeasured ceiling equals the floor. The 2026-12-03 text said "a ceiling of the
   budget"; that is now an Alternative.
3. A policy runs in a pure Buzz session with no host modules.
4. A target claims once, folding its reachable ops' policies by the larger floor and
   ceiling; `ctx.needs` members keep their own claims.
5. Aliased imports are resolved, unreadable ops are flagged, and the report warns on an op
   outside its target's fold.
6. A tool with no flag reads `$MAGUS_SLOTS` or a spell's `slotsEnv` names.
7. The seat becomes one `Lease`, released by `Done func(error)`, with `Split`, `Lend` and
   `Reseat`.
8. Each concurrent `cmdAll` call holds a `Split` share, and every lease of one slot or
   more gets a jobserver. The Consequence that only steps with two or more slots get one
   is replaced.
9. `RestoreGoWidth` is deleted with `goEnviron`. The 2026-12-03 text said it "is
   rechecked when they move".
10. Everything ships in one pull request.

### 2026-12-04: the spell hook, the project option, the broker's key and `poolSlots.Yield`

The person made four more rulings on 2026-12-04, written into Decision above.

1. A spell's default policy is the required spell-contract hook `mgs_getSlotPolicy`; it
   replaces the sketch's `go\slotPolicy`.
2. A project magusfile overrides op policies with one `slotPolicy` function in
   `magus\project`; a map keyed by op is now an Alternative.
3. The broker's job-id fields and their JSON key `lease` are renamed, a recorded break of
   the wire format between processes.
4. `poolSlots.Yield` stays as an adapter over `Lend`, and leaves the deletion list.

### 2026-12-04: MGS1082 checks the whole module

The person ruled on 2026-12-04, from row `slots-0071-policy`, that MGS1082 checks the
whole module a policy is defined in rather than only what the policy reaches. A
policy therefore lives in a host-free module of its own, and a magusfile-defined policy is
refused. Written into "A policy is a function of its measures alone" and the project
option's example, which no longer calls down to the go spell's policy.

### 2026-12-25: each row's state set against the code

The record still read "not built" three weeks after #1097 shipped most of it. Each State
row is now set from the code, with the file that proves it. Four items stay open:
`goEnviron` still sets `GOMAXPROCS` and `-p` in core beside the go spell's own,
`RestoreGoWidth` is still called, `cmdAll` calls each read the whole grant rather than a
`Split` share, and no run ends with a slots report. A spell without `mgs_getSlotPolicy`
is not refused; it answers nothing and the next policy does.

### 2026-12-26: a declared `slots` is a cap, and admission charges what runs measured

On 2026-12-26 this machine ran out of cores under several concurrent runs. Two read-only
passes over the run history, on rows `admission/scout-width` and `admission/scout-cpu`,
traced it to one line of this record: "A magusfile `slots` pin stays exact", which is
layer 1 of the policy order.

- A declared `slots` was both the most a target could take and the amount admission
  charged. limiter.go `claimSlots` returned a floor and a ceiling of the pin before it
  read history, so the figure had to be tuned by hand for each machine.
- The six targets in this workspace that declare 4 slots used about 2 to 3 cores at the
  75th percentile, so each was charged for slots it left idle.
- A tool that ignores its grant was charged too little. The TypeScript indexer used 2.0
  cores on a 1-slot grant over 100 runs, and the docs playground build used 4.5 cores on a
  grant of 1 to 2. A spell's policy may answer a fixed claim and read no history, as the
  typescript spell's does, so the measured width never reached those targets.

The person decided the items below on 2026-12-26. They replace the pin line and the word
"exact" in layer 1. The rest of the record stands, and the change note records the
break in what a declared `slots` means.

| item                                                                                                                                              | State                                                                                  |
| ------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------- |
| The magusfile keeps one optional `slots` key, and it is a cap; no second key and no config key                                                    | done (limiter.go `slotMeasures`)                                                       |
| A capped target is charged its measured width, never above the cap, and the cap itself until three runs measure it                                | done (limiter.go `slotMeasures`)                                                       |
| A capped claim stays exact, its floor equal to its ceiling, and answers before any policy                                                         | done (limiter.go `claimSlots`)                                                         |
| An undeclared target's claim is raised to its runs whichever policy answered: the floor to the width they used, the ceiling to the measured width | done (limiter.go `slotWidth.widen`; internal/ci/forecast/history.go `UsedWidth`)       |
| Both ends are clamped to the budget, a cap included, so a step running alone always seats                                                         | done (limiter.go `slotMeasures` and `clampClaim`)                                      |
| A cap is never overridden, and a run that uses more than its cap is never throttled or stopped                                                    | done (admission charges the cap; `slots-declarations` reports the rest)                |
| A claim's sizing says which case applied: `measured`, `declared` or `unmeasured`                                                                  | done (limiter.go `slotMeasures`; `magus session -o json`)                              |
| Measurements stay in machine state, and no advice names a figure to commit                                                                        | done (internal/doctor/slots_drift.go)                                                  |
| `magus doctor` gains `slots-declarations`, MGS1085, which is advice and never a failure                                                           | done (internal/doctor/slots_drift.go)                                                  |
| `SlotMeasures.DeclaredSlots` carries the cap                                                                                                      | done (limiter.go `slotMeasures`; a cap answers before any policy, so a policy reads 0) |

The floor and the ceiling take different figures. `MeasuredRuns.Width` doubles a claim
its runs saturated, so a tool held to its grant measures its way wider. That doubled
figure is a probe. As a floor it would make a scaling tool wait for twice what it used,
then four times, until it needed the whole machine free to start. So the floor takes
`MeasuredRuns.UsedWidth`, the 75th percentile of what every run kept busy with nothing
doubled, and only the ceiling takes the probe. The floor is the end that had to move:
while others wait the broker grants a claim its floor, so a tool that ignored its grant
was charged its spell's floor exactly when the machine was full.

Under a cap the claim is exact, so the doubling can only return the charge to the cap,
which is what the target was charged before this amendment. A target charged below its
cap that saturates the narrower grant is charged more on a later run, comes back
unsaturated, and settles. The swing never passes the cap.

A faster target is not a faster build. Slots one target holds are slots every other
target waits for, so what a target costs the machine is its slot-seconds, the slots it
held times how long it held them, and not its wall time alone. `slots-declarations`
prints wall time, cores used and slot-seconds for each grant the history holds, side by
side: 2 slots for 40s is 80 slot-seconds, and 4 slots for 31s is 124. Where the history
holds one width the check says a wider one is untested, and it never predicts a
speed-up. It argues for lowering or removing a cap the runs do not use, and for raising
one only where wider runs were measured and cost no more slot-seconds.

Kubernetes is the comparison that set the shape. It asks for two hand-written numbers
per workload, a request and a limit, and both go stale. A CPU limit throttles a workload
while cores sit idle, so the common advice is to set CPU requests and no CPU limits. A
request below its limit overcommits a node. The autoscaler that derives requests from
measured use came later. magus therefore keeps one optional number a person writes,
measures the charge, never throttles or stops a run for exceeding its cap, and says how
each claim was sized.

Two limits are known and left open:

- The history has no field saying a run waited or ran beside others. A width measured on
  a saturated machine understates what the target uses alone. No field is added for it.
- A capped claim is exact, so under a queue a capped target waits for its whole charge
  where an undeclared one starts at its floor.

Principles this amendment was checked against:

- [Measured, not asserted](../design/principles/measured-not-asserted.md): relied on. The
  charge is the measurement, and the declaration only bounds it.
- [No silent defaults](../design/judgment/no-silent-defaults.md): relied on. Every claim
  names how it was sized, and a cap that holds a wider measurement is reported.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  relied on. The rule reads slots, runs and a cap, and nothing of a language, a tool or
  this repository.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  relied on. What a declared `slots` means breaks on purpose, and the change note says so.
- [A record of refusals](../design/refusals.md): relied on. Live load is still no
  measure: the charge reads declarations and history alone.
