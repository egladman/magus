---
title: "ADR 0071: a spell decides its slots and passes them as flags"
order: 71
description: On 2026-12-03 the person decided how magus sizes and delivers concurrency for every spell. No spell sets a width today; core seats GOMAXPROCS and GOFLAGS -p on every process and a make jobserver at two or more slots, so vitest, cargo test, golangci-lint, dprint and others take every core while the broker counts one. A step now claims a floor and a ceiling of slots from a slot policy, ordinary Buzz the repository owns and resolves most specific first. The built-in default never starts a step at one slot. Each spell op passes the grant as the tool's own flag, falling back to an environment variable only where no flag exists, and core's Go-only goEnviron moves into the go spell. The grant never enters a cache key. Every run ends with a slots report of each step's grant, cores used and duration. The vocabulary stays slots. Nothing is built yet.
tags: [adr, decision, concurrency, slots, spells, broker, jobserver, report]
status: accepted (not built)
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

### The grant and the cache key

The go ops key on `GO_PLATFORM_ENV`, which includes `GOFLAGS` because it carries `-tags`
(spells/golang/spell.buzz:242-243). Core writes `-p=<grant>` into the `GOFLAGS` it seats.
A grant that varies with the queue must not make two otherwise identical runs miss each
other's cache.

### Prior art

Nx prints a resource-utilization report of CPU and memory per task. Cargo `--timings`,
Bazel trace profiles and compiletools' parallelism factor report width after the fact.

## Decision

The person decided every item on 2026-12-03. Nothing is built.

| item                                                                                                 | State   |
| ---------------------------------------------------------------------------------------------------- | ------- |
| The vocabulary stays slots: `SlotMeasures`, `slotPolicy`, `SlotClaim`, `ctx.slots`, a `slots` report | planned |
| The built-in default claims a floor of max(2, cores / 4) and a ceiling of the budget                 | planned |
| Every spell takes part; core measures and enforces, and holds no language                            | planned |
| The slot policy is declared Buzz, resolved most specific first                                       | planned |
| A spell op passes the grant as the tool's own flag                                                   | planned |
| `goEnviron` moves into the go spell; core keeps the jobserver                                        | planned |
| The grant never enters a cache key                                                                   | planned |
| Every run ends with a slots report                                                                   | planned |

### The vocabulary stays slots

The budget already counts slots, the broker grants them and a magusfile declares them, so
the new parts take the same word:

- `SlotMeasures`, the record core hands a policy;
- `slotPolicy`, a Buzz function from `SlotMeasures` to `SlotClaim{floor, ceiling}`;
- `ctx.slots`, the read-only grant inside a target body;
- `slots`, the heading of the end-of-run report.

The types live in `types/`, since a magusfile reads them.

### The built-in default never starts a step at one slot

With no history, a step claims a floor of 2 or a quarter of the cores, whichever is larger,
and a ceiling of the budget. With history, the measured width rule of ADR 0031 sizes the
ceiling, never below the floor. A tool that is truly serial claims exactly 1, through its
spell's policy. A magusfile `slots` pin stays exact.

Core clamps both ends to the budget, so a machine with fewer slots than the floor seats
the whole budget. The fair share with waiters never grants below a claim's floor; a claim
whose floor does not fit waits, as a claim whose memory does not fit does now.

### Every spell takes part, and core holds no language

Core supplies the measures and enforces the limits; spells hold what a tool needs.

- Measures: the host's cores, the budget's slots, the declared `slots`, and history (run
  count, p75 CPU time over wall time, whether the last run was saturated, the last grant).
  Live load is never a measure ([refusals](../design/refusals.md), the pressure brake row).
- Enforced whatever a policy returns: the ceiling is clamped to the budget; the fair share
  with waiters holds; memory admission and MGS3053 are unchanged; a seated step's grant
  never changes mid-run.
- A claim that is invalid, a floor or ceiling of zero or less or a floor above its ceiling,
  fails the step with a diagnostic code, assigned when this is built.

### The slot policy is declared Buzz, resolved most specific first

A policy is ordinary Buzz the repository owns. It is declared rather than set on ctx,
because the claim is taken before the body runs. The first layer that answers wins:

1. a magusfile `slots` pin, exact;
2. an op's own policy;
3. the spell's default policy;
4. a workspace-wide default policy;
5. the built-in default above.

A consumer, or their agents, replaces or wraps any layer from their own Buzz: a policy
may call the layer below it and adjust the answer. Inside a body, `proc\withSlots` stays
the scoped override.

A sketch, with the declaration site still open:

```buzz
import "spells/golang/spell" as go;

fun goSlots(m: SlotMeasures) > SlotClaim {
    if (m.op == "go-test") {
        return SlotClaim{floor = 4, ceiling = m.cores};
    }
    return go\slotPolicy(m);
}
```

### A spell op passes the grant as the tool's own flag

Each spell op turns the grant into the tool's own flag wherever the tool has one: `-p` or
`-parallel`, `--concurrency`, `--maxWorkers`, `--test-threads`, `--jobs`, `--parallel`.
It falls back to an environment variable only when the tool has no flag. A flag shows on
the command line the run prints, so a person reaches the tool at the same width by
copying it.

### goEnviron moves into the go spell; core keeps the jobserver

`GOMAXPROCS` and `-p` are what the go tool reads, so the go spell passes them. Core
deletes `goEnviron` and stops writing Go's variables into every process. The make
jobserver stays in core: it is a protocol any tool may speak, not one tool's flags.

### The grant never enters a cache key

The grant decides how long a step runs, never what it produces. Building this keeps the
seated value out of every key. The known risk is `GOFLAGS`: it is in the go ops' key list
(spells/golang/spell.buzz:242-243) while core writes `-p` into it today, so the build
proves, with a test, that two runs granted different slots share a key.

### Every run ends with a slots report

At its end, every run prints each step's slots granted, cores used (CPU time over wall
time, both already recorded) and duration. It warns when a step used more cores than its
grant, because its tool was never told its width, and when it used far less than it
claimed.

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
  on. A grant changes a duration, never a key.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): relied on. The
  report puts each step's cores used beside its grant on every run.
- [No news is good news](../design/principles/no-news-is-good-news.md): bends. A passing
  run prints the slots report. The person decided this on 2026-12-03: a tool that ignores
  its grant is invisible otherwise, and the warning rows are the news.
- [No silent defaults](../design/judgment/no-silent-defaults.md): relied on. An invalid
  claim fails with a code, and a step that outran its grant is named.
- [Determinism at chosen points](../design/judgment/determinism-at-chosen-points.md):
  unchanged from ADR 0031. The grant depends on the queue at admission; the claim depends
  only on declarations and history.
- [A record of refusals](../design/refusals.md): relied on. Live load stays out of the
  policy's inputs.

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

### Carry the policy on ctx

- Why it lost: the claim is seated in `admit` before the body runs, so a policy on ctx
  sizes only the needs below it, and a member two parents need gets two answers.
- Evidence: internal/cache/cache.go:1446-1456.
- Reopen if claims are taken lazily, after a body starts.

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

- A step with no history starts at two slots or more, so its first runs are wider and the
  budget fills sooner. A serial tool's spell must claim exactly 1 or it holds slots it
  never uses; the report names it.
- Every step with two or more slots gets a jobserver, so a cargo step no longer runs on
  every core at one slot.
- `goEnviron` and its test leave internal/proc/spawn; the go spell's ops gain the flags.
  `RestoreGoWidth`, which undoes an inherited `GOMAXPROCS` in a nested magus, is rechecked
  when they move.
- Each spell in the audit gains a policy and a delivery when built: rust, typescript,
  python, experimental/nx, markdown, and the serial tools' exact 1.
- The slot glossary no longer says most targets take one slot, and the concurrency concept
  points here from the budget and jobserver sections.
- `changes/unreleased/measured-claims-go-width.md` describes the Go-only delivery this
  replaces; it is rewritten when the go spell takes delivery over.
- ADR 0031 carries an amendment pointing here, and its elastic-slots row names what is
  superseded.

## Open questions

- Where a step's granted slots are recorded, so the report and history read one value.
- Where the measured-width and saturation code lives after the move; the concept page
  cites it, and `sizeSlotClaim` (libs/safetyscissors/budget/limiter.go) names a claim
  close to `SlotClaim`.
- Where a workspace-wide and a per-op policy are declared: the magusfile or project
  configuration.
- Which [ADR 0007](0007-verbosity-decides-which-parts-print.md) verbosity part the report
  belongs to.
- How docker and podman steps, whose work runs outside the process tree, read in the report.
