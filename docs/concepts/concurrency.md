---
title: Concurrency
order: 8
description: "How magus coordinates parallel work: the intra-process scheduler that parallelizes a single run, the cross-process workspace lock that keeps two separate magus invocations from clobbering each other's outputs and cache, the broker-held machine budget that keeps every magus on the host from oversubscribing it, the validation seat and job limits that bound a job tree, and what takes a seat."
tags:
  [
    concurrency,
    parallelism,
    workspace-lock,
    scheduler,
    broker,
    needs,
    machine budget,
    seat,
    validation seat,
    max_validations,
    exit 75,
    admission,
    memory_mb,
    jobserver,
  ]
---

# Concurrency

magus coordinates parallel work at several scopes, and it helps to keep them
apart:

- Within one run, the scheduler fans a single invocation out across projects
  and targets, ordered by the dependency graph. This is [dependencies](dependencies.md)
  and per-target policy (`slots`, `exclusive`) doing their job.
- Across separate runs, the **workspace lock** stops two _independent_ `magus`
  processes from mutating the same project at the same time.
- Across the whole machine, the **machine budget** stops every magus on the
  host, in every worktree, from starting more work than the machine can carry.
- Across one job tree, the **validation seat** caps how many runs its leased
  workers have going at once, and the **job limits** cap how many rows it holds.

The first is about _ordering and fan-out_, the second about _mutual exclusion_, the
third about _capacity_, the last about _delegated work_. They solve different problems
and none replaces the others.

## What takes a seat

A **seat** is what running work holds. Four mechanisms decide whether work may start,
and each answers a different question:

| Mechanism                                                                 | Question it answers                      | Unit                    | Scope                               | Full means                                                                                             |
| ------------------------------------------------------------------------- | ---------------------------------------- | ----------------------- | ----------------------------------- | ------------------------------------------------------------------------------------------------------ |
| Budget seat ([machine budget](#across-the-whole-machine-the-budget))      | Can the machine carry this?              | slots and MiB           | every magus of one user on the host | waits up to `budget_wait` (30 minutes), then [MGS3009](../reference/codes/sandbox/MGS3009.md), exit 75 |
| Validation seat (`jobs.max_validations`)                                  | May this job tree run another check now? | one run                 | one root job's tree                 | waits for a sibling's run to end, with no bound                                                        |
| Project lock ([workspace lock](#across-separate-runs-the-workspace-lock)) | May two runs touch this project?         | one `flock` per project | one cache directory                 | refused at once, exit 75                                                                               |
| Job limits (`jobs.max_live`, `jobs.max_depth`, a model tier's live cap)   | How many rows may exist?                 | job rows                | one root job's tree                 | `magus job fork` refused, [MGS3042](../reference/codes/sandbox/MGS3042.md)                             |

A slot is about executing, not about writing. A fully cached run writes the cache and
takes no budget seat; `magus session --brief` only reads and takes one.

These take a budget seat, each for as long as its work runs:

| Taker                                                                                      | Claim                                                                                                                                                                                                                | Waits for a full budget                                                                         |
| ------------------------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------- |
| A step that executes in `magus run` or `magus affected`                                    | its measured width up to its declared `slots`, else its slot policy's floor up to its ceiling, and its declared or measured memory                                                                                                            | up to `budget_wait`; a leased worker's check runs with `--budget-wait 0` and is refused at once |
| `magus job fork`, for every row, read-only included                                        | 1 slot and 2048 MiB while it validates the row, released before the worktree is provisioned                                                                                                                          | up to `budget_wait`                                                                             |
| `magus graph build`                                                                        | 1 slot and 2400 MiB                                                                                                                                                                                                  | up to `budget_wait`                                                                             |
| `magus session --brief`, which the SessionStart hook runs                                  | 1 slot and 512 MiB while it loads the workspace                                                                                                                                                                      | up to `budget_wait` and the hook's deadline                                                     |
| A symbol refresh, from `--refresh` or started in the background by a read on a stale index | 1 slot and 2048 MiB while it finds which indexes are behind, given back before any indexer runs, and again while it writes the guard and scripts indexes; each indexer is a step and claims what its target declares | up to `budget_wait`                                                                             |

These take none:

- `magus ls`, `describe`, `query`, `explain` and `refs`. A read on a stale symbol index
  starts a refresh in the background and says so in its answer; the refresh takes the
  seats above, and its indexer runs take the project lock as background work that any
  run wanting the lock stops.
- A step replayed from the cache, a dry run, and a plan (`magus affected --plan`).
- An agent, a subagent, a job row and `magus job exec`, with or without a command. A
  `magus job exec --timeout` holds no slots; a magus it starts claims its own seat.
- A guard hook judging a call. It reads the broker's status and claims nothing.
- A `magus buzz` script, unless it runs targets.
- Everything, under `broker: off`.

Nothing holds a budget seat while it waits for one: a holder is running work. The
validation seat is different. A run takes it before it asks the
budget and keeps it until its connection to the broker closes, so a run that waits for
the budget holds its tree's validation seat meanwhile.

The gates a step passes before it executes, in order:

```text
magus run / magus affected, one step
 |
 1  project lock          one flock per project,     held: refused at once, exit 75
 |                        once per run
 |
 2  validation seat       leased runs only,          full: waits for a sibling's run,
 |  (broker)              jobs.max_validations       no bound
 |                        per job tree
 |
 3  machine budget        slots = cores,             full: waits budget_wait, then
 |  (broker)              MiB = RAM less a reserve   MGS3009; bad memory: MGS3053
 |
 4  scheduler pool        --concurrency or the       full: queues; wedged 3 s: MGS3013
 |  (this process)        profile's width
 |
 executes, holding its seat; a replayed step claims neither 2 nor 3
```

`magus job fork`, `magus graph build`, `magus session --brief` and a symbol refresh skip
1 and 4: they claim only 2 (under a lease) and 3. `magus graph build` and a symbol
refresh also wait on the graph build lock, one at a time on the machine.

### The job layer

A job row is a piece of delegated work, and a [lease](../glossary/lease.md) is the
grant over its paths, taken with `magus job exec`. Neither holds a slot. Two limits
count them: `jobs.max_live` caps the live rows under one root and `jobs.max_depth`
the levels below it, both unset by default, and past either `magus job fork` is
refused with [MGS3042](../reference/codes/sandbox/MGS3042.md). A model tier may cap its
own live jobs. Two forks racing can each pass a `max_live` the pair exceeds: the limit
brakes a runaway fan-out and is not a quota. `magus job pause` and a job's `weight`
act on the budget's queue, not on these counts. The
[leases guide](../guides/integrations/agents/leases.md) has the whole job lifecycle.

What an agent starts is what costs:

- Forking a row takes one budget seat, 1 slot and 2048 MiB, and waits up to
  `budget_wait`. A fork from a leased session takes its tree's validation seat first,
  as every claim under a lease does.
- A leased worker's check takes its tree's validation seat first, waiting for it with
  no bound, then a budget seat, which refuses it at once; the check is filed owed.
- A read on a stale index takes nothing itself, then starts a refresh whose indexers
  claim what the workspace declares.
- Starting a session runs `magus session --brief`, 1 slot and 512 MiB, which waits.

### Exit 75

Exit 75 (`EX_TEMPFAIL`) says nothing ran and the same command may succeed later. It has
several causes, and they free on different time scales. Every one but the bare lock
refusal carries a diagnostic code:

| Cause                                                                                            | Code                                             | Frees when                                     |
| ------------------------------------------------------------------------------------------------ | ------------------------------------------------ | ---------------------------------------------- |
| Another magus holds a project's lock                                                             | none: the message names the holder               | the holder's whole invocation ends             |
| The machine budget stayed full past `budget_wait`                                                | [MGS3009](../reference/codes/sandbox/MGS3009.md) | a holder's step ends                           |
| The kernel reports memory in a bad state                                                         | [MGS3053](../reference/codes/sandbox/MGS3053.md) | memory pressure eases                          |
| A `ci` gate deferred as redundant                                                                | [MGS3010](../reference/codes/sandbox/MGS3010.md) | the branch changes, or `--no-redundancy-check` |
| A later gate on the same tree superseded this one, or took the project from a background refresh | [MGS3014](../reference/codes/sandbox/MGS3014.md) | nothing to retry: the later gate is running    |
| `magus job exec` for a paused job                                                                | none: the message names the pause                | `magus job resume`                             |

A declaration larger than the whole budget exits 78 (`EX_CONFIG`) instead, and
`broker: required` with no broker exits 69.

## Within one run: the scheduler

A single `magus run`/`magus affected` invocation builds the dependency graph, then
runs targets concurrently where the graph allows. `magus\needs` edges order the work
([dependencies](dependencies.md)); a target's `slots` and `exclusive` policy tune how
much of it runs at once ([targets](targets.md)). Nested `magus` invocations a magusfile
spawns adopt into this same pool rather than standing up their own
([the broker and the daemon](../guides/integrations/server.md)).

All of this lives inside one process. It orders nothing in a _second_ `magus` you
start in another terminal: the two invocations have separate graphs and separate
schedulers, and neither can see the other's plan. What they DO share is the machine
budget below, which is what stops them from starting more work than the host can
carry.

### How wide the pool is by default

`concurrency` (`-j`) sets the pool width outright; leaving it unset falls back to
`concurrency_profile`: `conservative` (half the cores), `balanced` (`min(cores, 8)`,
the default), or `aggressive` (every core). The default is `balanced` everywhere: magus
reads no environment variable to guess where it is running, so the same command run
the same way behaves the same on a laptop and on any CI provider. `MAGUS_CONCURRENCY`
overrides both. A CI job that wants every core asks for it explicitly: a
`--concurrency-profile aggressive` flag, `MAGUS_CONCURRENCY_PROFILE=aggressive`, or
`concurrency_profile: aggressive` in `magus.yaml`, the same way any other caller would.

`concurrency_profile` sizes the machine budget's memory the same way, not just the
pool's core count: see [below](#across-the-whole-machine-the-budget).

### Tools that run their own jobs: the jobserver

A slot count only helps if the tool inside the target honors it. `make`, `cargo` and
the `cc` crate schedule their own parallel jobs, so a target holding 4 slots can still
start 16 compilers. To close that gap, magus acts as a
[GNU make jobserver](https://www.gnu.org/software/make/manual/html_node/Job-Slots.html)
for every step that runs holding **two or more** slots.

- The step's processes get `MAKEFLAGS` and `CARGO_MAKEFLAGS` naming a pipe preloaded
  with one token per slot beyond the first. The process magus starts holds the
  implicit first one, so a `make` the step runs never has more jobs going than the
  step holds slots. Two processes the step runs side by side each hold an implicit
  token of their own.
- The pool belongs to one step. It is opened when the step's body starts and closed
  when it returns, so a child that dies holding tokens cannot shrink anything else's
  grant. A step replayed from the cache opens none.
- `proc\withSlots(n, callback)` seats a pool of `n` for its callback, replacing the
  step's.
- A step holding one slot gets no pool. A pool of zero tokens would make `cargo build`
  run one `rustc` at a time where it uses every core today. A target that declares
  nothing claims a floor of two slots or a quarter of the cores under the built-in slot
  policy of [ADR 0071](../decisions/0071-a-spell-decides-its-slots-and-passes-them-as-flags.md),
  so it gets a pool. Only a step whose `slots` or slot policy asks for one runs without.

The pipe form (`--jobserver-auth=3,4`) is the only one every GNU make reads: 3.81
(macOS's `/usr/bin/make`) knows only `--jobserver-fds`, and 4.2 and 4.3 exit with an
error on the 4.4 `fifo:` form. The limits follow from the protocol:

- A `-jN` on the tool's own command line starts a pool of its own and ignores this
  one. Run `make` without `-j` to share the step's slots.
- ninja 1.13 reads only the `fifo:` form. It prints a warning and schedules itself as
  it would with no magus above it.
- A target that sets `MAKEFLAGS` in its own environment keeps its value.
- Windows gets no pool. GNU make there shares slots through a named semaphore, and a
  process cannot inherit extra descriptors, so children schedule themselves as before.

## Across separate runs: the workspace lock

That second invocation is the problem the workspace lock exists for. Two `magus`
processes running at once (two terminals, or two agents) can collide: one running
`generate` or `clean` rewrites or deletes a project's declared outputs while the
other is reading or writing them, and work is lost. Both also write the project's
[cache](cache.md). Serializing that is **mutual exclusion**, which is why `needs`
cannot solve it: `needs` orders targets _inside one run_ and has no visibility into a
separate process. Only a lock does.

So before a non-dry run begins mutating, magus takes a **per-project advisory lock**
for every project the run touches, holds it for the whole invocation, and releases
it at the end. **magus never waits on another magus invocation**: a second `magus` that
wants the same project is refused immediately rather than queued behind the first.

Key properties:

- **Per project, not per workspace.** Runs on _different_ projects proceed in
  parallel; only runs on the _same_ project contend. The lock is not directory- or
  target-scoped: a project's outputs and cache are the unit being protected, and
  that is exactly a project.
- **Advisory.** It serializes _magus_ processes and nothing else. A raw `git clean`,
  an `rm`, or any other tool ignores it. The guarantee is "no two magus invocations
  mutate the same project at once," not "the tree is untouchable."
- **Crash-safe.** It is an OS file lock (`flock`), which the kernel releases when the
  holding process exits or crashes, never a stale PID file that would wedge a project
  after a `Ctrl-C`.
- **Taken by every real run**, not just `generate`/`clean`. Even `magus run test` writes
  the project's cache and run log, so two concurrent runs on one project contend
  regardless of whether either touches the source tree.

### When a run is contended

If another magus holds the lock, your run fails fast rather than blocking or hanging
silently. It names the holder and exits **75** (`EX_TEMPFAIL`) rather than 1:

```text
magus: project web is locked by another magus process (pid 4821 (magus run ci .),
running 12s, in /Users/me/src/acme); not waiting
```

75 is the transient-failure convention, so a caller can branch on "the machine is
busy, retry later" without treating a genuinely broken build the same way. Nothing
ran, and the same invocation succeeds once the holder finishes. A lock is held for the
holder's whole invocation, while a budget seat frees step by step; [Exit 75](#exit-75)
lists every cause that shares the status.

Two exceptions queue instead, because the holder shares something with the run that
wants the lock:

- **The same process.** The daemon runs adopted nested runs, background jobs and its
  own symbol indexer in one process. Those queue for a project rather than refusing
  each other.
- **The same run.** A `ci` target whose parallel steps each run `magus run build
  libs/shared` starts two nested magus processes under one root invocation. They are
  one run, so the second waits for its sibling rather than failing the parent.

### When the contender is a newer gate

One contention is not fail-fast. A **gate** is the whole `ci` target, run through
`magus affected ci` or `magus run ci`. A gate that contends for a lock held by an
**earlier gate on the same workspace root** does not refuse: it asks the earlier
run to stop, which it does
with [MGS3014](../reference/codes/sandbox/MGS3014.md), and takes the lock, usually within
a second:

```text
magus: superseded the earlier gate on project . (held by pid 40118 (magus affected ci .),
running 4m12s, in /Users/me/src/acme); its verdict would have described a tree that has
since changed.
```

The older run's verdict is about files that have already changed, so the machine spends
its time on the newer one instead. The ordering comes from the tree and never from the
caller: one resolved root, both invocations the whole `ci` target, later start wins.
There is no priority to set for this ordering; a job's pause and weight, under the
machine budget below, never move it. A sibling worktree is a different tree and still refuses, a
`run build` behind a `run test` still refuses, and a lock held by one of the run's own
ancestors is still refused as [MGS3007](../reference/codes/sandbox/MGS3007.md). A holder
that does not answer within thirty seconds is refused exactly like any other contention.

### Piping one magus into another

A shell pipe between two magus runs is supported, including when both need the same
project:

```sh
magus run generate:rw . | magus run test .
```

The two stages start together, so without help one of them reaches the lock first and
the other is refused. Instead, a run whose standard input is written by another magus
process takes no lock while that upstream stage holds, or has yet to take, a project it
needs. It drains the pipe while it waits, so the upstream never blocks writing, and
its targets read the same bytes afterwards. When the wait is for a real conflict,
the run says so:

```text
magus: waiting for pid 40118 (magus run generate:rw .), upstream
of this run in a pipe, to finish with the projects this run needs before taking their locks.
```

`magus server status` lists such a run under "waiting on a pipe upstream".

Stages on different projects run at once and stream. A downstream run waits only until
the upstream has taken its locks, then starts as soon as it sees they do not overlap
with its own. A read-only upstream, like `magus ls` or `magus server status --watch`, never
holds a reader back. Three or more magus stages work the same way: each stage
considers every magus stage upstream of it.

Magus stages also pass each other typed records rather than text. A run, an
`affected` run or a `magus buzz` script whose stdout another magus reads writes the
records [`-o jsonl`](../reference/manpage/magus-run.md) writes there, and prints its
usual prose on stderr, so a person still reads the run. Nothing changes when the reader
is a terminal, a file or another tool, and an explicit `-o` always wins.
Projects flow forward: a run that names no projects runs on the projects its upstream
ran on, the way `xargs` takes its arguments, and one that names projects runs exactly
those.

```sh
magus run format libs/x | magus run lint | magus run test
```

runs all three on `libs/x`, each after the one before it. Bytes a target writes to its
stdout still reach the targets of the stage downstream, beside the records.

A `magus buzz` script can sit anywhere in the pipeline. The
[`pipe`](../reference/buzz/pipe.md) module reads the records of the stage before it as
typed values and emits records for the stage after it, and while a magus reads the
script's stdout, what it prints goes to stderr. This one, `docs/concepts/failures.buzz`
in the magus repository, replaces `| grep FAIL`:

```buzz
import "std";
import "pipe";

fun main(args: [str]) > void !> any {
    while (pipe\more()) {
        final rec = pipe\next();
        if (rec.@"type" == "run.target.result" and rec.status == "failed") {
            std\print("FAIL {rec.project}:{rec.target}  magus query output {rec.ref}");
        }
    }
}
```

```sh
magus run test . | magus buzz failures.buzz
```

A script that emits a `run.scope` record chooses the projects the run after it runs on,
so `magus run test . | magus buzz retry.buzz | magus run test` reruns only what failed.
A stage whose stdout is its product, like `magus affected ci --plan`, writes no
records; a script reads it from stdin as it is. A script's exit status counts in the
pipeline like any stage's.

A pipeline of runs stops at its first failed stage, and the last stage exits with it,
so `magus run generate:rw . | magus run test .` is a chain you can trust without
`set -o pipefail`: several targets on one line, concurrent where their projects are
disjoint and ordered where they overlap. A run starts nothing once a magus stage
upstream of it has failed, and a run that succeeded waits for every magus stage
upstream of it to end, then fails if one did. Both refusals are
[MGS3030](../reference/codes/sandbox/MGS3030.md), exiting with the failed stage's own
status. A read-only upstream like `magus ls` counts too. A stage that prints or reads a
shard plan, like `magus affected ci --plan` or `magus run --stdin`, takes no lock, but
it waits for every magus stage upstream of it to end and prints nothing if one failed,
so `magus affected generate --no-default-charms | magus affected ci --plan` starts no
shard from a drifted tree.

The upstream is proven from the kernel, never taken on trust: the run follows its stdin
back to the processes writing it, and counts one as a magus stage only when it runs the
same magus executable. The run follows intermediate processes such as `tee log` by reading which pipes they hold,
never their arguments. Input that no magus feeds, like `echo x | cat | magus run ...`,
proves nothing, so a lock held elsewhere is refused as above. Two different magus
binaries also meet as strangers, and so does everything on Windows, where no kernel
interface proves who writes an anonymous pipe. A run nested in
another never waits on its own ancestor, which is still
[MGS3007](../reference/codes/sandbox/MGS3007.md). A pipe that loops back into the run
reading it is refused with [MGS3023](../reference/codes/sandbox/MGS3023.md).

## Across the whole machine: the budget

The lock protects a project's outputs. Nothing in it protects the machine: two runs
on _different_ projects proceed in parallel by design, and so do runs in different
worktrees, so N agents each running `magus affected ci` start N budgets' worth of
work against one host. Measured on a ten-core workstation: four concurrent gates,
load average 13.7, and tests failing because they were starved rather than wrong.

So before a step starts, magus takes its concurrency slots and its memory from a budget
shared by every magus on the machine: the host's capacity.
It lives in the [broker](../guides/integrations/server.md): one broker per user means
one budget per machine, and a run starts one if none is up.

Key properties:

- **Per machine, not per workspace.** The whole point is the worktree this run
  cannot see. The budget is a share of the memory the broker may commit, and the
  machine's cores, both sized by the same `concurrency_profile` that
  decided the pool's width above: `balanced`, the default, and `conservative` reserve a
  quarter of memory for the OS, magus's own processes, and everything else sharing the
  machine, so a 24 GiB machine budgets 18 GiB; `aggressive` reserves an eighth, and
  never less than 1 GiB, so the same machine budgets 21 GiB. Its slots are the
  machine's cores whatever the profile, so a ten-core host shows a pool of 8 and a
  budget of 10. No profile budgets the whole
  machine, and `magus server status` names the total, the reserve and the profile that set it.
- **A claim is declared or measured; a failing machine refuses anyway.** The budget
  arbitrates what targets say they need ([`memory_mb`](targets.md) and `slots`) and what
  their recorded runs measured, so on a healthy machine the same command with the same
  history reaches the same verdict whatever else is running. No declaration can see what
  else fills the machine, so a new step is also refused
  ([MGS3053](../reference/codes/sandbox/MGS3053.md), exit **75**) while the kernel says
  memory is in a bad state: on macOS the compressor at 75% of its segment limit or
  critical pressure, on Linux a full memory stall for 25% of the last 10 seconds. It
  never queues, a gate included, and a step that waited for a seat reads memory again
  once seated. Running steps are never stopped, and a run nested under one passes,
  including through a `magus job exec --timeout` between them. A
  missing or partial reading says so once per run. A low-headroom warning still speaks
  separately while a run works. A declaration is a ceiling a measurement only narrows,
  on both axes: `memory_mb` caps the measured peak, and `slots` caps the measured width.
  A target with three successful measured runs claims their highest peak memory, with no
  margin, and the 75th percentile of their CPU time over wall time as slots, rounded up;
  before that, no memory. A target that declares `slots` claims the measured width, never
  above the cap, as its floor and its ceiling, and the cap itself until it has those
  runs. Nothing throttles or stops a run that uses more than its cap: admission charges
  the cap, and [MGS1085](../reference/codes/magusfile/MGS1085.md) reports the rest. Any
  other target asks a slot policy
  ([ADR 0071](../decisions/0071-a-spell-decides-its-slots-and-passes-them-as-flags.md)):
  its project's, then its spell's, then the workspace's, then the built-in default, which
  claims a floor of two slots or a quarter of the cores, whichever is larger, and a
  ceiling equal to it. A target whose body reaches several ops folds their answers by the
  larger floor and the larger ceiling. Measured runs then raise the answer, whichever
  layer gave it: the floor to the width the runs used and the ceiling to the measured
  width, so a spell that decided fewer slots than its tool uses is charged what the tool
  uses. Both ends are clamped to the budget, so a step running alone always seats. The
  broker grants what is free, and the fair share never grants below the floor. A composer's
  claim covers its own body: each inline `ctx.needs` member claims a seat of its own, sized
  from its own runs, while the composer's claim is lent. A run that kept 90% of its slots busy
  is saturated: its claim capped it, so it sits out the percentile and the next claim's
  ceiling doubles, up to the budget and never past a declared `slots`, until a run
  granted more slots comes back unsaturated. The floor never doubles: it is what the
  runs used, so a step never waits for slots it has not been seen to use. A replayed
  step claims nothing. [MGS3009](../reference/codes/sandbox/MGS3009.md) has the whole
  rule, and `magus session -o json` records how each step's slots were sized: `measured`,
  `declared` for a cap with no runs or with runs wider than it, `unmeasured` for a policy's
  or the built-in claim, or `memory`.
- **A step runs Go as wide as the broker grants it.** Every process a step starts gets
  `GOMAXPROCS` and `-p` equal to its granted slots, one included, since `go` reads no
  jobserver and would otherwise take every core the budget counted as free. A grant can
  be narrower than the claim. With nothing queued a step takes up to its ceiling from what
  is free; with waiters it takes at most a fair share, the free slots divided by the
  waiters plus one, and never less than one, so a burst starts narrow instead of queuing
  behind holders that took every slot. A narrow grant runs longer, and its outcome records
  the grant. So a Go target's measured width never exceeds its grant, and saturation above
  is how it widens. [ADR 0071](../decisions/0071-a-spell-decides-its-slots-and-passes-them-as-flags.md)
  moves this out of core, in part so far: spell ops pass the grant as their tool's own
  flag through `$MAGUS_SLOTS`, or as an environment variable the spell names in
  `slotsEnv` (the go spell passes `-p=$MAGUS_SLOTS` and sets `GOMAXPROCS`), and the grant
  never enters a cache key. Core still sets `GOMAXPROCS` and `-p` on every process a step
  starts.
- **It waits for its seat, bounded.** `budget_wait` defaults to 30 minutes, or the run's
  own deadline when that is sooner, so a step kept out by another magus invocation waits in
  the broker's queue. `--budget-wait 0`, `MAGUS_BUDGET_WAIT` or `budget_wait` in
  `magus.yaml` sets the bound. At 0 the step is refused at once, exiting **75**
  ([MGS3009](../reference/codes/sandbox/MGS3009.md)), naming who holds the budget (pid,
  project, target, and directory) and how to wait. While it parks, it says on stderr what
  it waits for, the claim's breakdown and its place in the queue, and again whenever the
  holders change, with the time waited and the time left; nothing repeats on a timer. A
  time to seat is printed as "at least", since recorded durations ran low. At the bound it
  asks once more, then is refused the same way. A step kept out only by its own process or
  its own run waits for them with no bound, on the same terms as the lock. A nested magus
  that waits prints those lines to its parent's step, and they count as that step's
  progress for `stall_timeout`, quiet or not.
- **Refusals and waits are recorded.** The broker appends each refusal, and each claim
  seated after waiting on other runs, to `admissions.jsonl` beside `broker.log`, keeping
  the newest 5000. `server status` still shows the last 20 refusals. `magus doctor` reports
  `budget-admissions`: refusals in the last day, and waits past a quarter of their bound.
  It changes nothing.
- **A leased worker never waits for the budget.** Its check runs with `--budget-wait 0`,
  and the guard denies a worker's run of its check that omits the flag, naming the
  check. A refused check is filed owed, and the integrator runs it. The integrator is
  exempt: its check waits for a seat itself. The flag bounds only the budget's wait,
  not the validation seat's below.
- **A job tree runs one validation at a time by default.** `jobs.max_validations` in
  `magus.yaml` (default 1, 0 for no cap) is how many runs one job tree's leased workers
  may have going at once. The broker counts every claim made under a lease, a leased
  session's `magus job fork` included; a run with no lease, the root's or a person's, is
  never counted. A run past the cap waits for a sibling's run to end and says whose run
  holds the seat. That wait has no bound: `budget_wait` does not time it and
  `--budget-wait 0` does not refuse it. A nested magus under a seated run shares its
  seat, and the seat is held until the run's connection to the broker closes, through
  any wait for the budget in between. `magus job stop` frees the seats of the job it
  stops.
- **A gate goes first.** A gate is `magus affected ci` or `magus run ci`, and every magus
  it runs. Gates queue ahead of every other request, in the order they asked, and while a
  gate's claim waits no other run is seated in the room it waits for. Two gates on
  different roots both finish: each waits in order, every wait is bounded, and a gate's
  nested children take their stalled root's free seat.
- **A person can get one job out of a bind.** `magus job pause <job>...` refuses that
  job's holder its next magus run, through `magus job exec` and the guard, until
  `magus job resume <job>...`; a run already holding the budget finishes, since nothing
  is preempted. A run is charged to the lease its checkout's `magus job exec` binds (every `job exec` does), else
  to the one `BAGGAGE` names, and `magus server status` names it, or says `unleased`. A job's
  `weight`, in (0,1] on its record and 0.5 when omitted, orders the claims the broker
  holds. A gate still goes first, then the heavier job, and equal weights go in the order
  they asked. A run bound to no job weighs 0.5. A heavier request passes one already
  waiting at most four times, so a light job is never starved, and once the head of the
  queue has been passed four times nothing behind it takes its room. Weight decides no
  verdict.
- **`magus job exec --timeout` holds no slots.** The wrapper runs no step, so it claims
  nothing. A magus under the command claims its own seat and waits for it like any run,
  and bad memory refuses it.
- **What a missing broker means is a setting.** `broker: best-effort` (the default)
  leaves a run whose broker does not start, or dies mid-run, unarbitrated and
  finishing, having said once that it is. `broker: required` refuses the step instead
  ([MGS3022](../reference/codes/sandbox/MGS3022.md), exit 69), and `broker: off` never
  asks one. Nothing has to release cleanly: each claim rides the run's one connection
  to the broker, and a run that dies, even to `SIGKILL`, releases it when the kernel
  closes that connection.
- **Runs pay for it, and so does host work that loads a workspace the same way.**
  `magus ls`, `describe`, and `query` cost the same however loaded the machine is, so
  none of them starts a broker. Four non-run verbs do claim, each one slot and a
  measured memory figure, because each loads multiple GiB and parallel agents start
  them together: `magus job fork` while it validates a row, `magus graph build`,
  `magus session --brief` while it Inspects the workspace, and a symbol refresh at its
  two ends. [What takes a seat](#what-takes-a-seat) lists their sizes. A full budget
  makes each wait, bounded by `budget_wait` and, for the session brief, the hook's own
  deadline. The
  broker exits by itself ten minutes after it last held a claim or a service with a
  dependent.

`magus server status` shows the whole budget: what is held, and by whom, across every
worktree on the machine.

## Relationship to the broker and the daemon

The [broker](../guides/integrations/server.md) is the per-user process that holds the host's
capacity and the shared services runs keep warm. It is the natural single point that
knows what is running everywhere, which is why the budget lives there and why a run
starts one. The daemon, which a person starts for MCP and the console, asks the broker
like any run.

Neither runs your work. A top-level `magus run` executes in your own process and
prints to your own terminal; it asks the broker for capacity and nothing else. A
nested `magus` a magusfile spawns still adopts into its parent's pool, which is where
its output belongs.

The workspace lock is the floor underneath both: it holds even with no broker in the
loop, because it is an OS file lock rather than a process anyone has to start. The
three compose: ordering inside a run, exclusion per project, capacity per machine.

## See also

- [Dependencies](dependencies.md): `magus\needs` and `depends_on`, how a single run is ordered.
- [Targets](targets.md): per-target `slots` and `exclusive` policy.
- [ADR 0071](../decisions/0071-a-spell-decides-its-slots-and-passes-them-as-flags.md): how a spell sizes its slots and passes them to its tool.
- [The broker and the daemon](../guides/integrations/server.md): the process that owns the machine budget, and the one a person starts.
- [Cache](cache.md): what a run writes, and why concurrent writers are serialized.
- [MGS3009](../reference/codes/sandbox/MGS3009.md): the machine budget, its bounded wait, and the ways it refuses.
- [Leases](../guides/integrations/agents/leases.md): job rows, leases, and the job limits.
- [Seat](../glossary/seat.md) and [machine budget](../glossary/machine-budget.md): the glossary entries.
