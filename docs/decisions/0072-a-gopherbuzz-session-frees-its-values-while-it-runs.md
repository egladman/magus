---
title: "ADR 0072: a gopherbuzz session frees its values while it runs"
order: 72
description: The default gopherbuzz build frees a value only when its session closes, so a session that stays open grows without bound. Each session gains a mark-and-sweep collector that runs at the interpreter's existing instruction tick, strings built at run time become owned by their session, and a host pins any value it keeps across calls.
tags: [adr, decision, buzz, gopherbuzz, memory, collector]
status: proposed
date: 2026-12-05
---

# ADR 0072: a gopherbuzz session frees its values while it runs

## Context

The default gopherbuzz build keeps Buzz values out of Go's collector. A value is an
index into one process-wide table, so the interpreter's stack holds no pointers and
pays no write barriers (`libs/gopherbuzz/README.md`, "Value representation"). That
choice was deliberate and this record keeps it.

What was never decided is when a table slot is freed. A slot has one free event:
`Owner.Release`, which only `Session.Close` calls (`libs/gopherbuzz/vm/owner.go`). The original
comment calls this a staged trade-off: "M3 trade-off; M4 can compact"
(`libs/gopherbuzz/vm/value_nanbox.go`). No decision record, design page or refusal covers value
lifetime. Session ownership arrived later as a fix for a daemon that grew across many
short sessions (pull requests 511 and 747). A session that stays open and is called
again and again was not considered.

Three hosts keep a session open:

- a pine page, which calls `update` and `view` on one session for as long as the tab
  lives;
- a pooled daemon worker, which reuses one warm session for target after target and
  closes it at shutdown (`libs/gopherbuzz/pool.go`);
- any embedder that follows the README and holds a `Session`.

Measured on this branch on 2026-12-05 with `libs/gopherbuzz/session_test.go`, one
session, 5,000 calls after a 200-call warm-up:

| build       | call                                  | growth                                 |
| ----------- | ------------------------------------- | -------------------------------------- |
| default     | allocates 50 small objects per call   | 260,000 live objects, 28,031,008 bytes |
| default     | returns one new string per call       | 5,000 interned strings                 |
| `buzz_safe` | allocates 50 small objects per call   | none                                   |
| `buzz_safe` | returns one new string per call       | 5,000 interned strings                 |
| default     | builds one 2,400-byte string per call | fails the built-string bound of 500    |
| `buzz_safe` | builds one 2,400-byte string per call | 115,000 built strings counted          |

In a browser the same build took a 1,000-row pine page from 1 GB to 2.5 GB of wasm
memory in about 1,400 events, with stalls of up to 1,160 ms.

A read of every store that can grow found 27 of them, and they reduce to six causes:

| cause | what holds the memory                                                    | examples                                                                                                                      |
| ----- | ------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------- |
| R1    | A slot is freed only at `Close`.                                         | session objects, a cell per captured loop iteration, iterator state, host arguments, constants of dead chunks, dropped fibers |
| R2    | A value can be born with no owner, and a string always is.               | interned strings on all three builds, built strings of 1,024 bytes or more, host values never adopted                         |
| R3    | Bookkeeping that belongs to the session lives on one call's interpreter. | the collectables registry, the parent chain a host re-entry breaks, the method-call cache                                     |
| R4    | Foreign memory is freed only when the script asks.                       | FFI allocations, `buffer`                                                                                                     |
| R5    | A process-wide table has no bound.                                       | the disk bytecode store, FFI layouts                                                                                          |
| R6    | A session accumulator grows with distinct source text, not with calls.   | compiled chunks, the import cache                                                                                             |

The JIT cache, the parse cache, the token pool and the heap attribution table are
already bounded.

Two things make a collector cheaper than it sounds. The interpreter already stops
every 4,096 instructions to check for cancellation, and at that stop every operand is
on the interpreter's own stack. Two reachability walks already exist: one backs
`Close` and one backs `collect()` for collectable instances. Each misses roots the
other covers, and the second frees nothing.

## Decision

A session frees its own unreachable values while it runs. The stack stays pointerless
and the instruction loop gains no barrier.

| behavior                                                                                                                                                                                          | enforcement                                                                                        | State       |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------- | ----------- |
| A stress switch collects at every tick. It runs over the whole suite under `-race`, where a freed slot is never reused and a read of one panics.                                                  | a third leg of the gopherbuzz `test` target                                                        | done        |
| The same switch runs without `-race`, where a freed slot is reused at once, and the conformance suite's output is compared with `buzz_safe`.                                                      | a fourth leg of the gopherbuzz `test` target                                                       | done        |
| `ReadCollectStats` counts collections, slots swept, collections deferred and time spent marking.                                                                                                  | `libs/gopherbuzz/vm/collector.go`                                                                  | in progress |
| The `Owner` holds the list of its executing interpreters and the collectables registry.                                                                                                           | `libs/gopherbuzz/vm/owner.go`                                                                      | in progress |
| One marker covers every root. `Release` uses it first, so `Close` and the collector cannot disagree about what is reachable.                                                                      | `vm`                                                                                               | in progress |
| A session collects at the tick of whichever interpreter is running, and when a call returns, to the host or to a native. It sweeps only its own slots and marks without the table lock.           | `vm`, behind a construction option                                                                 | in progress |
| A collection is due when the session has allocated at least max(floor, live after the last collection) slots since that collection.                                                               | `vm`                                                                                               | in progress |
| The method-call cache of every surviving interpreter is cleared after a sweep.                                                                                                                    | `libs/gopherbuzz/vm/vm.go`                                                                         | in progress |
| A host that keeps a value across calls pins it: `Session.Pin(v)` returns a `Pin` with `Value()` and `Release()`. A call's result is valid until the session's next call.                          | `libs/gopherbuzz` session API                                                                      | in progress |
| Only compile-time constants stay interned process-wide. A string built at run time takes a slot its session owns.                                                                                 | `libs/gopherbuzz/vm/value.go`, `libs/gopherbuzz/vm/owner.go`                                       | in progress |
| A built string of 1,024 bytes or more and a host-made value, a str included, are claimed by a session at the first boundary they cross. No host constructor takes an owner.                       | `libs/gopherbuzz/vm/value.go`, `libs/gopherbuzz/vm/value_nanbox.go`                                | in progress |
| Each interpreter keeps a scratch root list for the results of callbacks and re-entrant calls, so nested interpreters collect too.                                                                 | `libs/gopherbuzz/vm/collector.go`, `libs/gopherbuzz/vm/operators.go`, `libs/gopherbuzz/session.go` | in progress |
| pine opts in and returns to the default build.                                                                                                                                                    | `libs/pine`                                                                                        | proposed    |
| A daemon pool worker's session opts in. Its bindings pin what they keep, and an encoder's results stay held until the call that takes them returns.                                               | `internal/interp/runtime.go`, `internal/interp/bindings`, `libs/gopherbuzz/vm/owner.go`            | in progress |
| A `magus buzz` script's session and a target run with no pool opt in. Each can be one call that runs for hours.                                                                                    | `internal/interp/script_run.go`, `internal/interp/runtime.go`                                      | in progress |
| Collection is on for every session, with the floor set above the peak object count of one magusfile evaluation.                                                                                   | `libs/gopherbuzz`                                                                                  | proposed    |
| The long-session test covers small objects, built strings, long built strings, the unowned count, a suspended fiber, a pinned value, a collectable dropped in a later call, and a pooled session. | `libs/gopherbuzz/session_e2e_test.go`, behind the `e2e` tag                                        | in progress |
| pine builds with `buzz_safe` until it can opt in, and the README says so.                                                                                                                         | `libs/pine/magusfile.buzz`                                                                         | in progress |

### It does not wait for a quiet moment

The collector runs between two instructions of a running program. A host that never
goes idle still reaches the tick every 4,096 instructions.

A collection waits only while `collect()` callbacks run. The collection stays due, the
table grows, and the next tick or call return after the callbacks collects. A deferred
collection is counted in `CollectStats`, so a host that never collects is visible.

### What a collection must not free

- Every interpreter of the session that is executing or suspended: stacks, frames,
  open upvalues, fibers and iterator state.
- Globals, native modules, targets, tests, the import cache and host types.
- Constants of every chunk a live frame or function can still run.
- Object-definition statics, enum definitions and enum cases.
- The environments of sub-sessions that share the `Owner`.
- Scratch roots and pinned values.
- Any slot the session does not own. The marker walks through another session's
  slots and unowned slots and frees none of them.

The sweep does not move a value, so reference identity holds across a collection.

### The order of work

Each step merges green by itself, smallest blast radius first.

1. The tests that pin what a host relies on, and the long-session cases. Nothing changes
   behavior.
2. The collectables registry and the executing-interpreter list move to the `Owner`,
   together with the roots a host holds between calls: each session's environment,
   the last result at each depth, and pins. They move as one change, because a
   registry that outlives a call would otherwise run `collect()` on a value only
   the host still holds.
3. One complete marker, used first by `Release`.
4. The collector, opt-in, with pins, the stress switch and its two test legs, the
   `HeapStats` counters and the panic text for a collected value. pine opts in. The
   switch and the counters arrive here because nothing can collect before this step,
   so nothing earlier could exercise them.
5. Session-owned run-time strings on all three builds.
6. Long built strings and host values claimed at the boundary; the bindings updated.
7. Scratch roots and nested collection. The pool opts in.
8. Collection on by default, with a measured floor.

Step 1 is the value lifetime suite in `libs/gopherbuzz/session_test.go`. Run on 2026-12-05 on the default
build, on `buzz_safe`, and on the default build under `-race`:

| test                                                                            | result on all three                     |
| ------------------------------------------------------------------------------- | --------------------------------------- |
| a value the host keeps reads the same after 2,000 later calls                   | passes                                  |
| another session reads a kept session's values while it runs and after it closes | passes                                  |
| a host-driven fiber resumes after later calls                                   | passes                                  |
| a session answers while 200 others open and close                               | passes                                  |
| collectables dropped across calls are collected                                 | fails: 0 of 1,000 `collect()` calls ran |

The last row is cause R3 confirmed by a run. Step 2 is built and turns it green,
with a pinned value kept and an unpinned result collected after later calls. pine
pins its program and its view tree, and the target runner pins its fiber. Step 2
adds one append and one truncation per `Exec`. `BenchmarkMapCallback`, 12 runs each
on 2026-12-05 on an Apple M5 with other work running: median 52.8 µs without it and
54.2 µs with it, inside the spread of the runs without it (48.2 to 66.7 µs). A
quiet benchstat run is owed before it merges. The
method-call cache under slot reuse has no test yet, because no slot is reused inside
a session until step 4.

Step 3 is built. `appendEdges` in `libs/gopherbuzz/vm/collectable.go` is the one list
of what a value holds; the sweep's mark and the owner's claim and release walk both
read it. Before it, each walk kept its own list and each missed edges the other had:

| edge                                               | mark before | claim and release before | now       |
| -------------------------------------------------- | ----------- | ------------------------ | --------- |
| a type's static fields, an enum's values and cases | missed      | walked                   | both      |
| a fiber's stack and result, a loop's collection    | walked      | missed                   | both      |
| a function's or a type's declaring environment     | missed      | missed                   | mark only |
| an instance's type and that type's methods         | missed      | missed                   | mark only |

The last two rows are scopes. The mark follows them. A claim does not, because a
session may hold a function another session declared, and taking that scope would
free values the other session still reads. A test pins that a claim leaves a
function's scope alone. The switch from a value's tag to its object is exhaustive
and the `closedswitch` lint holds it so, which is the enforcement: a new kind of
value cannot be added without saying whether it holds others.

Run on 2026-12-05 on all three configurations: every `libs/gopherbuzz` test passes
except the three long-session cases that wait for step 4. `BenchmarkClaimIntList`, 8 runs
each on an Apple M5 with other work running: median 1.84 µs before and 1.37 µs
after, 3 allocations either way, and the two spreads overlap (1.09 to 2.23 µs
before). It shows no cost; it does not show a gain.

Step 4 is built. A session made with `WithCollection` frees its own unreachable
slots at the tick while one of its interpreters runs, and when `CallValue` or
`CallMethod` returns to the host. The floor is 4,096 slots. A session without the
option frees nothing until `Close`, as before. `Session.Pin` is the host's hold; a
session's globals, imports, native modules, tests and chunk constants are roots
without one.

The lifetime, collecting and long-session suites sit in `libs/gopherbuzz/session_e2e_test.go`
behind `//go:build e2e` and run with `magus run go-test:e2e libs/gopherbuzz`
([ADR 0065](0065-a-test-kind-is-a-charm.md)). The `testpair` lint pairs an `_e2e`
segment the way it pairs `_integration`, and no longer reads a test's name. Run on
2026-12-05:

| run                                                  | result                                                |
| ---------------------------------------------------- | ----------------------------------------------------- |
| default build, `buzz_safe`, default under `-race`    | every test passes                                     |
| `go-test:e2e`, default build, before step 5          | passes except the two long-session string cases       |
| small objects, 5,000 calls                           | under the floor plus 500; it was 260,000 live objects |
| stress switch under `-race`, the tests it had failed | pass, after each test host pinned what it keeps       |
| stress switch under `-race`, whole root package      | passes in 557 s, under the 10-minute test timeout     |
| stress switch without `-race`                        | passes; conformance verdicts match `buzz_safe`        |

The switch is the `buzz_collect_eager` build tag; `libs/gopherbuzz/vm/collector_eager.go` and `collector_other.go` hold its constant. It collects at every VM tick (4,096 instructions)
and every return to the host or a native, for every session whether or not it opted in.
Collecting at every instruction repeatedly scanned growing stacks and lists and
timed out five packages under the race detector. Using the regular tick keeps
the stress run independent of the allocation threshold. A short callback still
collects on return. The original stress run's
failures were all test hosts keeping a value across calls with no pin, and one
collector defect: an object declaration's constant was marked by its payload, not
by what its slot holds. The mark now keys on the slot's own object.

pine's session opts in. It pins a message while it waits in the queue and an upload
effect until the transfer ends. Its wasm build keeps `buzz_safe` until step 5,
because a string built at run time is still never freed on the default build.

Step 5 is built for the interpreter's own strings. A session that frees values owns
each str its code builds: concatenation, interpolation, the str methods and pattern
replacement. Such a str is not interned, so the next collection frees it. Two
exceptions keep interning:

- A str of at most one byte. There are 257 of them, so the set is bounded.
- Every str of a session that does not free. Interning gives a loop that builds the
  same str again and again one slot, and nothing else would free a slot per result
  before `Close`. This second mode goes when collection is on for every session.

A str built past 1,024 bytes was never interned and had no owner, so not even
`Close` freed it. It now takes a slot its session owns, on every session.
`BufferedStrings` and `BufferedBytes` were counts of every such str ever built.
They are now what is live: freeing a slot uncounts its str, and on `buzz_safe` a cleanup uncounts it when Go's collector frees it. `BufferedBytes`
falls when the last str over a buffer goes, so it can run high while one survives.

Run on 2026-12-05, 5,000 calls after a 200-call warm-up, with `go-test:e2e`:

| case                                | before step 5       | default build | `buzz_safe` |
| ----------------------------------- | ------------------- | ------------- | ----------- |
| returns one new str per call        | 5,000 interned strs | under 500     | under 500   |
| builds one 2,400-byte str per call  | 115,000 built strs  | under 500     | under 500   |
| allocates 50 small objects per call | passes since step 4 | passes        | passes      |

The default suite passes on the default build, on `buzz_safe` and under `-race`.
The tagged suites pass under `-race` too. Strs equal by content
compare equal whether or not they share a slot; equality already fell back to
content. No benchmark was run for this step.

Step 6 is built. `vm.StringValue` now makes a str with no owner, as `vm.ListValue`
and `vm.NewMap` always have. The session it is first handed to claims it: a native's
result, a call argument, a global, or a member stored into a map the session owns.
`vm.InternedString` is the constructor for a constant, and the compiler and the
bytecode decoder use it. A str of at most one byte stays interned.

Every walk now visits strs. The claim turns an interned str away at its slot, where
the cached index says it is interned.

This step also fixes a defect in step 5. The marker skipped every str, so a
collection freed a session-owned str that was still on the stack or in a live list.
No test held one across a collection. `TestFreeKeepsAStrTheInterpreterReaches` in
`libs/gopherbuzz/vm/collector_test.go` failed before the fix and passes now.

Run on 2026-12-05:

| check                                                                                                                                                       | result                                          |
| ----------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------- |
| default suite: default build, `buzz_safe`, `-race`                                                                                                          | passes                                          |
| `go-test:e2e`: default build, `buzz_safe`, `-race`                                                                                                          | passes                                          |
| a native returns two new strs per call, 5,000 calls                                                                                                         | under 500 interned, live slots within the floor |
| hosts that make strs (`libs/pine`, `libs/diagram`, `internal/interp`, `internal/dry`, `internal/queue`, `internal/spell`, `std`), default build and `-race` | passes                                          |

Two costs are accepted:

- A session that does not free takes one slot per str a host hands it, until
  `Close`. Before, equal content shared one slot and distinct content was never
  freed. Step 8 ends this.
- A str a host makes and hands to no session keeps its slot. A host-made list
  always has.

Step 7 is built in gopherbuzz. A collection no longer waits for one interpreter to be
alone. Before, a tick with two interpreters inside `Exec` put the collection off, so
a call that did its work inside `map` or `sort` callbacks freed nothing until it
returned.

A native sits between the two interpreters and keeps values in Go locals, where no
mark reaches. Each interpreter now has scratch roots for them, dropped when its
native returns:

- A callback builtin holds the array it walks, the array or map it fills, and its
  last result. `list.sort` holds its snapshot; `map.sort` holds a copy of the keys
  and values its pairs name. The array is held by reference, so a result written
  into it later is covered and nothing is appended per callback.
- `Session.CallValue` and `Session.CallMethod` called from a native hold the callee,
  the arguments and the result for that native. `ResumeFiber` holds its result. The
  native is found on the context it passes down. A call from the host keeps the
  step 4 rule: the last result until the next call.
- A native called with no interpreter inside `Exec`, as `CallValue` on a host
  function does, puts its interpreter on the running list for the call and holds
  its arguments.

A collection also runs when a call returns to a native, not only to the host. A
native that makes many short calls never reaches a tick, and would free nothing
until it returned. After a sweep every running interpreter drops its method-call
cache.

Run on 2026-12-05:

| check                                                                             | result                                                 |
| --------------------------------------------------------------------------------- | ------------------------------------------------------ |
| default suite: default build, `buzz_safe`, `-race`                                | passes                                                 |
| `go-test:e2e`: default build, `buzz_safe`, `-race`                                | passes                                                 |
| one call of `map` over 2,000 rows, each callback making 50 objects                | more than two collections during the call; it was none |
| each of the eight callback builtins, 300 rows, against a session that never frees | same answer                                            |
| a native that makes 200 calls and keeps every result                              | every result intact                                    |
| the three nested cases, eager switch under `-race`, with the scratch roots off    | fail: a freed value is read                            |
| the same with the scratch roots on                                                | pass                                                   |
| eager switch under `-race`, `libs/gopherbuzz/vm` and `libs/gopherbuzz/std`        | passes                                                 |

The scratch roots cover what gopherbuzz's own natives hold. A host native that reads
a value out of a container, calls back into the session, and uses the value after
the callee dropped it from the container is not covered. Its arguments and its
earlier results are.

The pool did not opt in with this step's first build. A pool worker's session is the one `execBuzzSource` in
`internal/interp/runtime.go` builds for every magusfile, with every host binding
installed, so opting it in turns collection on for the bindings. The eager switch
turns it on for every session, and under `-race` on 2026-12-05 it failed there:

| package                                                  | result                                                                                                                    |
| -------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| `internal/interp/bindings`                               | fails: `TestBuzzAudit`, the four `TestGoFmt` cases and `TestRunCommandScopesAChildToItsProjectsSpells` read a freed value |
| `internal/interp/replay`                                 | fails: `TestCodec/TestDecodeWithRebuildsAnInstance` reads a freed value                                                   |
| `internal/interp/bindings/ffi`, `mcpclient`, `transform` | pass                                                                                                                      |

Each failure is a binding or a test host that keeps a value in Go across calls with
no pin. The pool opts in once those pin or root what they keep and this run passes.
Without the switch, on the default build and under `-race`, the same packages pass.

Those seven were fixed the same day. `internal/spell/resolve.go` pins the two maps
`callHandlers` walks. The guard's command and function rules and the job model tier
rule pin the function they keep for the session's life. The test hosts pin what
they call twice. One cause was in gopherbuzz: a binding that calls back on a context
it saved before its call names no interpreter, so its results went to the host's one
slot. `HoldResult` and `HoldArgs` now give such a value to every running interpreter.

The run then got further and failed again, in `internal/interp/bindings` only:

| tests                                                                                                                                        | what reads a freed value                           |
| -------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------- |
| five `TestGHACacheBackend` tests, `TestS3Prune`, two `TestS3CacheBackend` tests                                                              | a spell's remote cache backend, called from Go     |
| `TestSpellSecretProviderFailsFastWithoutATerminal`                                                                                           | a spell's secret provider                          |
| `TestUpstreamOsEnvHonorsTheAllowlist`, `TestUpstreamFsIsChecked`, `TestUpstreamFileOpenIsChecked`, `TestUpstreamOsExecuteGoesThroughRunExec` | the guarded upstream std modules                   |
| `TestFunctionRuleLoadSuite/TestClosedRootPoolWorkerReleasesItsSession`                                                                       | a pool worker's session                            |
| `TestNeedsCycleThroughEntryTargetErrors`                                                                                                     | a pool goroutine; this one panics and ends the run |

That is 23 reads of a freed value. They had three causes:

- The guard replaces functions of `fs`, `os` and `io` and kept each original only in a
  Go closure. `internal/interp/bindings/stdlib_guard.go` now pins it.
- An encoder builds one call's arguments over several constructor calls, and the host
  kept only its last result, so building the second argument freed the first. Every
  spell provider call goes through one. `vm.WithBuiltResults` marks the encoder's
  context, and a result of a call on it stays held until a call on an unmarked context
  returns. `internal/interp/bindings/ffi/enums.go` marks its context.
- One test handed the same list to two sessions. It builds one per session now.

The third run, the same day, went through the whole package and read no freed value.
One test failed: `TestSpellSecretProviderFailsFastWithoutATerminal` asserts a provider
fails in under a second, and took 1.27 s under the switch and `-race`. It passes
without the switch. The pool worker's session opts in: `NewBuzzWorkerFunc` passes
`buzz.WithCollection()`.

Scripts and unpooled targets opt in too. The bindings were already audited for the
pool, so the check was for what only a script reaches or what no test had held across
a collection. Reading every native that keeps a value found four, each with a test
that read a freed value before its fix:

| what kept a value no mark reached                                      | now                                             |
| ---------------------------------------------------------------------- | ----------------------------------------------- |
| a throw a native returns after later calls, as `ctx.uses` does         | held as the call's result is                    |
| the throw a finished fiber raises again at `resolve`                   | an edge of the fiber                            |
| a built-in method read and called later, as `final pop = points.pop`   | the method names its receiver                   |
| the function behind `ffi\callback`, and a saved `ctx.withEnv`          | pinned for the session; captured by the closure |

`buffer` leaked for another reason. `Buffer` set `readZAt` twice, and the first
function left the map before any session claimed it, so each buffer kept one slot for
the life of the process. A value a host overwrites before handing it over has no owner.

Running the repository's own Buzz tests with `buzz_collect_eager` found one more.
`WithCollection` replaces a session's owner, and `NewSession` applied it after the
session had registered its test queue and claimed its builtins with the first one. The
queue was a root of an owner nobody marked, so a script's second `test` block was freed
before it ran, and the builtins outlived `Close`. Options now apply before anything
registers.

### Principles checked

- [Measured, not asserted](../design/principles/measured-not-asserted.md): the long-session
  test is the artifact for the defect, and each step carries a benchstat comparison
  for a short session before it merges.
- [Built for the largest monorepos](../design/principles/built-for-the-largest-monorepos.md):
  the instruction loop is the hot path. A short session pays one compare at a tick
  that already exists, and the floor keeps a magusfile evaluation from collecting.
- [No silent defaults](../design/judgment/no-silent-defaults.md): a heap value
  carries its slot's generation, so reading a dangling one panics in every build.
  Only a read after an exact multiple of 65,536 reuses of its slot goes unseen. The
  stress legs exist to find a missed root before a user does, and a deferred
  collection is counted.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  "a value stays valid until `Close`" becomes "until the session's next call, unless
  pinned". Every host that keeps a value in a Go field changes in the step that turns
  collection on for it.
- [Break now, hold still later](../design/principles/break-now-hold-still-later.md):
  the pin rule is made before 1.0 and before pine's API is frozen, with no dual mode
  kept afterward.
- [Delete before you add](../design/principles/delete-before-you-add.md): one marker
  replaces two partial walks, and owned strings remove the need for a weak intern
  table.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  the fix is in the library every embedder imports. pine and the daemon pool get
  nothing an outside host could not.

## Alternatives

### Ship long-lived hosts on `buzz_safe`

Values are Go pointers there and Go's collector frees them. It lost because the
default build stays unusable for the same hosts, and the README labels `buzz_safe` as
the build for CI and differential testing, "verification, not speed". Evidence: the
growth table above; it still grows by 5,000 strings, and a 1,000-row pine page on it
allocates about 3.5 MB in about 45,000 allocations per draw. It stays as pine's
stopgap. A benchmark showing `buzz_safe` within noise of the default build on the
suite in `libs/gopherbuzz/benchmarks` would reopen it.

### Give default-build values back to Go's collector

Store pointers in the value so Go traces them. It lost because it reverses the one
decision that was made on purpose: a pointerless stack with no write barriers.
Evidence: `libs/gopherbuzz/README.md`. A measurement that write barriers cost nothing
on the interpreter loop would reopen it.

### Count references

Free a slot when its last reference goes. It lost because every stack push, pop and
field store would touch a count, which puts a cost on the hot path this build exists
to keep clear, and cycles would still need a marker. Evidence: none measured here;
this is the known cost of the technique. Nothing short of a measured prototype
reopens it.

### Collect only when the host is idle

Run the collector between host calls and never during one. It lost because a call
that runs for a long time, or a host that is never idle, would never collect.
Evidence: the tick already gives a safe stop inside a running call
(`libs/gopherbuzz/vm/vm.go`). The outermost return remains one of the collection points.

### Keep process-wide interning and make the table weak

Hold interned strings weakly so Go frees them. It lost because the default build
caches a table slot on each interned string, so a weak table does not free the slot,
and a per-session sweep cannot free a process-wide one. Evidence: `libs/gopherbuzz/vm/value.go`
states that no entry is ever removed, on all three builds; equality already falls
back to content for an uninterned string. A benchmark showing owned strings slower
than a per-session intern table on `BenchmarkStringConcatLoop` would choose that
variant instead, which keeps pointer equality.

### Close and rebuild the session on a schedule

Let the host throw the session away and start over. It lost because the host's
state lives in the session: a pine page's model, a pool worker's loaded workspace.
It also leaves strings and unowned values, which no `Close` frees. Evidence: cause R2
above.

### Take the session from the context for a host-made str

`vm.NewString(ctx, s)` would read the calling session and keep interning for a
session that does not free. It lost for four reasons found in this tree on
2026-12-05:

- Every other host constructor is ownerless and claimed at a boundary. Strs alone
  would differ.
- The generated converters are pure functions of a Go value, such as
  `ObjectPath(v types.Path) vm.Value`. They hold 1,483 of the calls and take no
  context.
- `vm.FromContext` documents itself as for the rare operation about the interpreter
  itself; `gc\collect()` is its one caller.
- `StringValue` would still compile and still leak, with no error.

A measured cost of the claim walk on strs that the context variant avoids would
reopen it.

### Compact the table

Move live values together and reuse the tail. It lost because a moved value changes
its index, and reference identity and the method-call cache both compare indexes.
A sweep that frees in place needs neither rewritten. Table fragmentation measured as
a cost in a long session would reopen it.

## Consequences

- A host that keeps a `vm.Value` in a Go field across calls must pin it. Forty
  directories import gopherbuzz; the three `Keep` callers in
  `internal/interp/bindings` and the host-driven fiber in `internal/interp/runtime.go`
  are the known cases.
- A session whose values other sessions read cannot see those readers' roots. It pins
  what it exports or stays opted out.
- The interning counters change meaning. Tests that assert on `InternedStrings` and
  on unowned slots "but strings" are rewritten in the string step.
- String equality between two run-time strings compares content unless the
  per-session intern variant is chosen.
- A collectable instance that outlives the call that made it gets its `collect()`
  call, which today it may never get.
- The test target gains two legs and takes longer.
- Not covered here: eviction for the disk bytecode store, the lifetime of FFI
  callbacks, and session accumulators that grow with distinct source. Each needs its
  own change.

## Open questions

- The floor. The peak object count of one magusfile evaluation is not recorded;
  `ReadHeapStats().Peak` over this repository's own evaluation sets it.
- Mark cost and the cost of uninterned strings. No measurement exists.
- Owned strings or a per-session intern table. Owned strings are built; the
  benchmark that would choose between them is not run.
- Whether an owned str costs a short session anything. It skips the intern table's
  lookup and gives up pointer equality. Not measured.
- A map key is still interned. A session that parses maps with distinct keys
  without end keeps every key. The key's str is made inside `mapObj.set`, which has
  no owner to give it.
- The claim walk now takes the table lock for every native that returns a str, and
  the marker visits every str. `BenchmarkClaimIntList` was measured for the walk
  that skipped them; the cost on strs is not recorded.
- Tests that hold a str across a collection are two unit tests. No conformance
  fixture does.
- A str of a session that frees is rooted only by the interpreter's stack between
  the native that made it and the push of its result. No native may reach a tick
  with one in a Go local; the stress switch is the check, and it has not run over
  this step.
- The pooled long-session case, `TestAPooledSessionFreesEachRunsValues`, runs a
  session that frees through a pool of one worker. It does not load the daemon's bindings.
- Which bindings keep a value with no pin. The second eager run names the spell
  cache backends, the spell secret provider, the guarded upstream std modules and
  the pool worker. It ends at a panic, so tests after it did not run.
- A context that names no interpreter makes every running interpreter hold the
  value. Each keeps it until its own native returns, which can be later than needed.
- A host's built results are one list per owner. A session that judges calls on
  several goroutines can have one goroutine's ordinary call return while another is
  still building, which drops what the second built. No test runs that pair.
- The eager run over `internal/interp/bindings` takes about 36 minutes and is in no
  target, so nothing reruns it when a binding changes.
- A callback builtin's cost on a session that frees: one slot per builtin call and
  one array header per array held. `BenchmarkMapCallback` ran once after the change
  with other work on the machine, 90 to 168 µs over six runs and 21 allocations, and
  there is no run from before to compare.
- A native running in a callback's interpreter that re-enters the session is covered
  only because every interpreter inside `Exec` is on the running list. No test
  exercises that pair through a real native.
- Whether any native in `internal/interp/bindings` keeps an owned value in a Go local
  across a re-entrant call. The stress leg over that package settles it.
- Whether a stale slot inside a live frame's window can name a freed slot.
- A function's compiled constants are not in the edge list. A session roots every
  chunk's constants for its whole life, so a session that compiles distinct source
  without end keeps them all. Step 5 decides who owns them.
- The stress leg under `-race` runs the root package in about 9 minutes, close to the
  10-minute test timeout. A package that grows past it fails the `test` target.
- The two long-session string cases fail behind `e2e` until step 5. Nothing runs `e2e` in
  CI, so they do not merge red, and nothing in CI runs the cases that pass either.
- The counters are their own `CollectStats` record, not fields of `HeapStats`. Whether
  they fold in is not decided.
- An embedder's target callables and the three `Keep` callers in
  `internal/interp/bindings` hold values with no pin. They are safe only while their
  sessions stay opted out.
- A frame's environment is a scope, so a release still misses an unowned value held
  only through a suspended fiber's frame environment. The collector's mark reaches it.
- A session that holds another session's fiber or list takes that value's unowned
  contents at close. The edge list widens that to a fiber's stack. Owned allocation
  in steps 5 and 6 removes the case.
- Whether the option that turns collection on survives step 8 or is deleted with it.
- The number. 0072 is the next free one on this branch; it is taken again at merge.

Amended 2026-12-19: the `buzz_unsafe` build tag was removed. It was an opt-in mode with unchecked instruction fetch and value access, no target built it, and nothing checked it.
