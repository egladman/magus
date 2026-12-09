---
title: "ADR 0073: buzz debugging is one stop loop, a trace level and named profile regions"
order: 73
description: Buzz had a line tracer, a REPL, a breakpoint REPL with stepping and a pause before each subprocess, each built alone. They become one experience. A run stops at a line or at a command and every stop opens the same pry prompt. Tracing is the trace log level and nothing else switches it on. A profile is an aggregate over regions that the code names with a typed call. Stepping from pry is repaired first.
tags: [adr, decision, buzz, gopherbuzz, debugging, repl, pry, trace, profile, step]
status: proposed
date: 2026-12-07
---

# ADR 0073: buzz debugging is one stop loop, a trace level and named profile regions

Evidence marks: **read** is source read at `7e2f26852` on `main`, and the tracer on
branch `gopherbuzz-line-trace`, pull request 1126, not merged. **ran** is a run made
for this record on 2026-12-07 with the magus built from that checkout.

## Context

A person debugging a Buzz program has four tools. Each was built alone.

| layer                   | door                                                          | what it does                                                                              | where it lives                                                                                   |
| ----------------------- | ------------------------------------------------------------- | ----------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------ |
| line tracer             | `buzz --trace FILE:START-END`, on the branch only             | after the run, one JSON line per range: opcode tallies, natives, JIT code, system calls   | the `trace` package and the VM tracer, on the branch                                             |
| REPL                    | `magus buzz` on a terminal                                    | evaluates entries against the magusfile runtime                                           | `internal/interp/repl.go` (`Repl`)                                                               |
| breakpoint and stepping | `magus\pry()` written into the source                         | the same REPL on the running session, plus `.where .whereami .locals .step .next .finish` | `internal/interp/repl.go` (`Pry`), `internal/interp/bindings/pry.go`, `libs/gopherbuzz/debug.go` |
| subprocess pause        | `magus run --step`, `magus affected --step`, `magus x --step` | before each subprocess: `[s]tep [c]ontinue s[k]ip [r]epl [a]bort`                         | `internal/interp/step_gate.go`, `internal/proc/spawn/exec.go`                                    |

Two more records sit beside them. `magus buzz --record` appends every call from Buzz
into a Go native to `calls.jsonl` (ADR 0063). `magus buzz --profile` prints the compile
phases and import resolutions of a run, slowest first (`libs/gopherbuzz/profile.go`),
and `-vvv` already attaches the same profile (`cmd/magus/buzz.go`).

### Stepping from pry did not stop

A script with `magus\pry()` on line 11 of `main`, a call on line 12 and two prints
after it, run with `.whereami`, `.step`, `.whereami`, `.step`, `.locals`, `.continue`
on standard input, printed (**ran**, before this change):

```text
*** magus.pry at main:11 in main
pry> From: main:11 in main
  (cannot read source: open main: no such file or directory)
pry> (stepping into next line)
y=3
done
```

Four defects were found. The first three are repaired by the change that lands this
record, each behind a test that failed first.

1. **A hook armed during a run never fired.** The dispatch loop read
   `vm.stepHook != nil` into a local once per `Exec`. pry arms its hook from inside
   a native call, in the middle of that `Exec`, so the loop never saw it. This was
   the whole cause: `TestStepHookInstalledByNative` and
   `TestStepHookInstalledByMethodNative` in `libs/gopherbuzz/debug_test.go` saw no
   line event before the fix (run `outc2510f6bf65a`) and pass after it. A script's
   `main` runs on a fresh VM that `Session.enter` hands the pending hook, so no
   nested-VM path needed widening.
2. **The JIT ran hooked chunks as native code.** `jitRun` did not test the hook, and
   native code fires no line event. `TestStepHookDeclinesJIT` counted four native
   entries under a line hook in the same run.
3. **A frame named its function, not its file.** The script runner called
   `SetSourceFile` only under `--coverprofile`, so `.whereami` tried to open `main`
   (run `outc054c6e32d63`).
4. **Every prompt opens its own scanner over standard input.** Off a terminal the
   first prompt's scanner reads ahead and takes the commands meant for later
   prompts (**read**, `internal/interp/repl.go`, `Pry`). On a terminal a read
   returns one line, so a person does not see it. A piped session does. Not
   repaired here; row 16.

Once the hook fired, a second fault showed. The VM fires the caller's line again
when a call on it returns, so `.next` over a call stopped twice on one line. The
pry hook now skips a line event on the line being left at the same depth, which is
the rule gdb's `step` and `next` follow.

### The dispatch loop when no hook is set

The loop still reads the hook into a local. It is read again only after a native
call returns, at the two sites that call `vm.interceptCall`, and never per
instruction. Medians of ten runs each, `go test -bench` on an Apple M5 with two
procs, on a machine other jobs were using:

| benchmark             | reads the hook after a native | before (`out37c5c179109f`) | after (`out54548d4d287a`) | change |
| --------------------- | ----------------------------- | -------------------------- | ------------------------- | ------ |
| `Fib`                 | no                            | 92.8 ms                    | 93.1 ms                   | +0.3%  |
| `LoopSum`             | no                            | 2.48 ms                    | 2.24 ms                   | -9.7%  |
| `Call`                | no                            | 562 ns                     | 567 ns                    | +0.9%  |
| `MethodCall`          | no                            | 9.84 ms                    | 10.18 ms                  | +3.5%  |
| `DirectCall`          | yes                           | 39.99 ms                   | 37.06 ms                  | -7.3%  |
| `MutListAppend`       | yes                           | 675 µs                     | 604 µs                    | -10.6% |
| `CallInterceptorNone` | yes                           | 391 µs                     | 422 µs                    | +7.8%  |

Each benchmark's ten runs spread by 15% to 40% in both columns, and the changes point
both ways, including on benchmarks the change does not touch. The table shows no
slowdown outside that noise. It does not show a difference smaller than the noise;
a quiet machine and `benchstat` would.

### What the owner asked

**Can tracing be switched on inside the REPL and stepped through? No.** (**read**) The
branch's tracer is fixed when the session is built, tallies per range and writes once
at the end. Neither REPL has a trace command, and `magus buzz` has no `--trace` flag.

**Is there a step flag for a script outside the REPL? No.** (**read**) `--step` pauses
before a subprocess, never at a Buzz line, and `magus buzz <file>` does not take it.
A line stop needs `magus\pry()` edited into the file.

Three more gaps, all **read**:

- The records of a command do not join. A replay `Call` holds a name and an
  `args_digest`, with no source line (`internal/interp/replay/types.go`).
- The gate's `[r]epl` opens a fresh session on purpose (`stepRepl`), so at a paused
  command a person cannot see the Buzz line or the locals that produced it.
- `magus\pry()` lives in the magus host module. A plain Buzz script that imports
  only the standard modules cannot stop.

### Two words that were one

The branch calls its region tally a trace. Go keeps two tools apart, and this record
follows it. `runtime/trace` is a live, ordered stream of what ran. `pprof` is an
aggregate written at the end. The branch's `--trace FILE:START-END` counts opcodes,
JIT code and system calls over a region and writes totals once, so it is a profile.

### What gopherbuzz can type

A region is a call that takes a function, so its type decides what a caller keeps.
Three scripts were checked and run (**ran**):

- `fun region::<T>(name: str, body: fun () > T) > T` checks and runs, with `T` as
  `int` and as `void`.
- That form accepts a body typed `fun () > int !> str`, and the raise reaches the
  caller at run time. The signature does not declare it, so the checker cannot tell a
  caller that the region raises.
- `fun region::<T, E>(name: str, body: fun () > T !> E) > T !> E` checks and runs. A
  caller catches the body's `str` as a `str`.

Not run: whether a caller may leave out `::<int, str>`, and what `E` is for a body
that raises nothing.

No earlier decision or refusal covers a debugger, stepping, a trace level for the VM
or profile regions (`docs/design/refusals.md` and the decisions, searched
2026-12-07).

## Decision

Three things, each with one switch.

**A stop.** A run stops at a line or at a command. Every stop opens pry on the running
session. From pry a person looks (`.where`, `.whereami`, `.locals`, `.ops`) and leaves
by a line (`.step`, `.next`, `.finish`) or to the end (`.continue`). A flag only
chooses the first stop.

**A trace.** Tracing is the trace log level. `-vvv`, or `log.level: trace`, turns VM
line tracing on, and its records go through the same log stream, in the same format,
as every other level. Nothing else turns it on. A line range is a filter that narrows
what the trace level records and never enables it. In the REPL and in pry, setting
the level does the same. The reason is one convention and no second knob: a person
who knows `-vvv` already knows how to trace a Buzz program, and a second switch would
have to say what it does when the level disagrees with it.

**A profile.** A profile is aggregate totals over a region, written when the run
ends. The code names a region with a typed call:

```buzz
import "debug";

final rows = debug\region::<[Row], str>("parse", body: fun () > [Row] !> str {
    return parse(text);
});
```

`--profile parse` profiles that region and repeats for more. A bare `--profile`
profiles every region. A region costs close to nothing while profiling is off, so
regions stay in committed code. The reason for a name in place of a line range is
that a name does not go stale as code moves, and a typed call can be checked.

```text
magus buzz --break 12 app.buzz          stop at line 12 of the script
magus buzz --step app.buzz              stop before each subprocess, as run --step does
magus buzz -vvv app.buzz                trace: one log record per line as it runs
magus buzz --profile parse app.buzz     totals for the region named parse, at the end
```

Rows are ranked by value to a person debugging first and cost second. Each merges
green alone.

| #  | behavior                                                                                                                                                                                                            | where                                                                                             | State                       |
| -- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------- | --------------------------- |
| 1  | `.step`, `.next` and `.finish` stop at the next line. A hook armed during a run takes effect when the native that armed it returns. The JIT declines a chunk while a step hook is set.                              | `libs/gopherbuzz/vm/vm.go`, `libs/gopherbuzz/vm/jit_shared.go`, `internal/interp/bindings/pry.go` | done                        |
| 2  | A frame of a script names its file. `magus buzz <file>` always stamps the entry file, and `.whereami` prints its lines.                                                                                             | `internal/interp/script_run.go`, `internal/interp/engine/buzz/debug.go`                           | done                        |
| 3  | A frame of a magusfile and of an imported module names its file.                                                                                                                                                    | `internal/interp/runtime.go`, `libs/gopherbuzz/session.go` (`execImport`)                         | proposed                    |
| 4  | At the trace log level the VM logs one record per line as it runs: file, line and function.                                                                                                                         | `libs/gopherbuzz/session.go`, `internal/interp/script_run.go`, `internal/interp/runtime.go`       | proposed                    |
| 5  | A trace record also carries the opcodes the line ran, in order, and the natives it called.                                                                                                                          | `libs/gopherbuzz/vm`                                                                              | proposed (after row 14)     |
| 6  | `--trace-lines [FILE:]START-END`, repeatable, narrows what the trace level records. Without the trace level it records nothing, and says so once.                                                                   | `internal/commands/registry.go`, `cmd/magus/buzz.go`                                              | proposed                    |
| 7  | `.level <name>` in the REPL and in pry sets the log level for the session. `.level trace` is how a person traces the next step.                                                                                     | `internal/interp/repl.go`                                                                         | proposed                    |
| 8  | `magus buzz --break [FILE:]LINE`, repeatable, opens pry before that line runs, with no edit to the source.                                                                                                          | `cmd/magus/buzz.go`, `internal/interp/script_run.go`, `internal/interp/bindings/pry.go`           | proposed                    |
| 9  | `magus buzz --step <file>` installs the subprocess gate. Its prompt names the Buzz line that made the call, and `[r]` opens pry on the script's session.                                                            | `cmd/magus/buzz.go`, `internal/interp/step_gate.go`                                               | proposed                    |
| 10 | `.ops` in pry prints the bytecode of the selected frame's current line.                                                                                                                                             | `libs/gopherbuzz/vm`, `internal/interp/repl.go`                                                   | proposed                    |
| 11 | `.break [FILE:]LINE`, `.breaks` and `.unbreak N` in pry.                                                                                                                                                            | `internal/interp/repl.go`, `internal/interp/bindings/pry.go`                                      | proposed (after row 8)      |
| 12 | `debug\region::<T, E>(name: str, body: fun () > T !> E) > T !> E` runs `body` as the region `name`. It returns what the body returns and raises what the body raises. It is in gopherbuzz's `debug` module only.    | `libs/gopherbuzz/std/debug.go`                                                                    | proposed                    |
| 13 | `--profile <name>`, repeatable, profiles the named region, and a bare `--profile` profiles all of them. The report is totals per region, opcodes, JIT code, system calls and time, printed with the compile phases. | `libs/gopherbuzz/profile.go`, `internal/commands/registry.go`, `cmd/magus/buzz.go`                | proposed (after row 14)     |
| 14 | Follow-up on pull request 1126, branch `gopherbuzz-line-trace`: `--trace FILE:START-END` is dropped, and the range tally becomes the engine under named regions. The branch is reworked there, not by this record.  | that branch                                                                                       | proposed                    |
| 15 | Two lint rules: a region's name is a string literal, and a `pry()` left in committed code is flagged.                                                                                                               | `hack/lint`                                                                                       | proposed                    |
| 16 | One reader serves every prompt of a run, so commands piped to a stepping session reach the prompt they were typed for.                                                                                              | `internal/interp/repl.go`                                                                         | proposed                    |
| 17 | `magus\pry()` moves to `debug\pry()`, with no shim, so any Buzz script can stop.                                                                                                                                    | `libs/gopherbuzz/std/debug.go`, `internal/interp/bindings`                                        | proposed (owner to confirm) |
| 18 | A replay `Call` records the `file` and `line` that made it, and `magus query output <ref>` prints them.                                                                                                             | `internal/interp/replay`, `cmd/magus/query.go`                                                    | proposed                    |
| 19 | `docs/guides/debugging.md` becomes one ladder: print, `-vvv`, `--break` and pry, `--step`, `--profile`, `--record`.                                                                                                 | `docs/guides/debugging.md`                                                                        | proposed                    |
| 20 | Stop where an uncaught error is raised, with the frames still standing.                                                                                                                                             | open, see Open questions                                                                          | not built                   |

### `--step` keeps one meaning

`--step` pauses before a subprocess on every verb that takes it. A line stop is
`--break`.

### A region is one function body

`debug\region` has one form, the closure. It ends when the body returns or raises, so
no path leaves it open. It returns no Result, because starting and ending a region
cannot fail: profiling off only makes them cheap. It is never typed `any`.

The exact type is the two-parameter one in row 12, since the one-parameter form loses
the body's raise from the signature. If call-site inference cannot fill `E`, or a
body that raises nothing has no `E` to name, the fallback is two declarations,
`region::<T>` for a body that cannot raise and `tryRegion::<T, E>` for one that can.
Row 12's first test settles which.

Upstream Buzz's `debug` module holds `dump` and `ast`. `region` and `pry` exist only
in gopherbuzz, and the module's page says so.

### How rows 1 and 2 were built

`VM.Exec` keeps `debug` as a local and assigns it again after each
`vm.interceptCall` returns. `jitRun` returns "fall back" while `vm.stepHook` is set.
`buzzInstallStepHook` remembers the line and depth it was armed on and skips an event
that repeats both. `ScriptRunner` stamps the entry file on every run, and
`engine.Frame.ShortSrc` is the file's base name while `Source` stays the path
`.whereami` opens.

- `libs/gopherbuzz/debug_test.go`: `TestStepHookInstalledByNative`,
  `TestStepHookInstalledByMethodNative`, `TestStepHookDeclinesJIT`.
- `internal/interp/bindings/pry_test.go` runs a script through `ScriptRunner` with
  the real host modules and commands typed at each prompt:
  `TestPryStepStopsAtEachLine`, `TestPryNextStepsOverACall`,
  `TestPryWhereamiPrintsTheSource`.

### How the remaining rows are built

A flag is declared once in `buzzCommand` (`internal/commands/registry.go`) and its
generated files are committed with it.

**Row 3.** The magusfile loader calls `SetSourceFile` before each file's `Exec`.
`execImport` clears the stamp so a coverprofile does not blame the entry file
(`libs/gopherbuzz/session.go`); it sets the import's own path in its place and
coverage keeps counting only the file under test. The bytecode cache key holds the
stamp, so measure the magusfile cache's hit rate across two checkouts before and
after.

**Row 4.** When the session's logger admits the trace level, the host installs a line
hook that logs one record per line event. Row 1 keeps such a run in the interpreter.
The session has one hook slot, which line coverage and pry stepping also use, so the
session gains a fan-out: each of the three registers its own callback. Tests: a run at
`-vvv` logs the script's lines in order; a run at `-vv` logs none; a traced run that
stops at `magus\pry()` still steps.

**Row 6.** The filter is parsed with the grammar the branch's `trace.ParseRange` uses.
Tests: the filter drops records outside the range; the filter without the trace level
prints one note and no records.

**Rows 8 and 11.** Before `Exec`, the runner installs a line hook that opens
`interp.Pry` when the frame's file and line match a breakpoint, then hands over to
the hook `buzzInstallStepHook` builds. A breakpoint on a line that holds no
instruction is reported when the run ends, naming the nearest lines that do. Tests:
stop in the entry file; stop in an imported file, which needs row 3; the no-code
report; `--break` off a terminal is a usage error.

**Row 9.** `--step` requires a terminal as `run --step` does. `WithStepGate` gains a
variant that takes the running session: `[r]` calls `interp.Pry` on it, and the
prompt ends with `at <file>:<line>`. Targets keep the fresh-session REPL.

**Row 12.** `region` is declared in Buzz over two natives the module does not export,
because it must call a Buzz function. With profiling off the natives return at once.
Tests: the three scripts from Context as fixtures; a region with profiling off runs
its body once and allocates nothing more than the call.

**Row 13.** `--profile` is a boolean today. It becomes a list that may be empty. The
report adds one block per region under the compile phases `Profile.Report` prints.
A name no region carried is reported when the run ends.

**Row 15.** Both rules read the checker's call nodes: a `debug\region` whose first
argument is not a string literal, and any call to `pry` in a file the commit holds.

**Row 17.** `debug\pry()` takes the session from the call's context
(`buzz.SessionFromContext`). The magus host module stops registering `pry`, and a
magusfile that calls `magus\pry()` fails its load naming the new call, as a removed
call does today (`facts.RemovedCall`).

### Principles checked

- [One source, every door](../design/principles/one-source-every-door.md): the stop
  loop is `interp.Pry`. `pry()`, `--break` and `[r]` at a paused command are doors
  onto it. The trace has one switch, the log level.
- [A selector does one thing, spelled one way](../design/principles/a-selector-does-one-thing.md):
  `--step` means a pause before a subprocess on every verb. `--trace-lines` filters
  and never switches.
- [Flags, config and help from one source](../design/principles/flags-config-help-one-source.md):
  each new flag is declared in `buzzCommand` and generated from there.
- [Delete before you add](../design/principles/delete-before-you-add.md): rows 1 and 2
  repair what is documented before anything is added, and row 14 removes a flag
  before it ships.
- [Capability is not a reason](../design/principles/capability-is-not-a-reason.md):
  each row removes a failure named in Context. The refusals below remove none.
- [The checker catches it](../design/principles/the-checker-catches-it.md): a region
  is a typed call, so a misspelled call or a wrong body type fails the check. A line
  range or a comment marker fails nowhere.
- [Built for the largest monorepos](../design/principles/built-for-the-largest-monorepos.md):
  the instruction loop gains nothing per instruction.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): the
  stepping defects rest on tests that failed first, and the loop's cost on the table
  in Context, which says what it does not show.
- [No news is good news](../design/principles/no-news-is-good-news.md): a run with no
  debugging flag prints what it printed before.
- [Break now, hold still later](../design/principles/break-now-hold-still-later.md):
  `engine.Frame.Source` changes from a chunk name to a path, `--profile` changes from
  a boolean to a list, and `pry` changes module, each before 1.0 and with no shim.

## Alternatives

### A switch of its own for tracing

`--trace`, and `.trace on` and `.trace off` in the REPL and pry. It lost because the
log level already says how much a run reports. A second switch needs a rule for every
case where the two disagree, and a person has to learn both. Reopen never; a need to
trace less is a filter, row 6.

### A line range that turns tracing on

It lost for the same reason: the range would be a second switch. A range narrows.

### A profile over a line range, `--profile FILE:START-END`

It lost because a line range goes stale when a line is added above it, and nothing
checks it. A comment marker in the source lost the same way: it is a name the checker
cannot see. Reopen when a person must profile code they cannot edit.

### A region with a start and an end

`final r = debug\startRegion("parse"); ... r.end();`, as Go's `trace.StartRegion`
has. It lost because Buzz has no defer, so an early return or a raise leaves the
region open, and a lint rule that pairs every start with an end on every path is a
second checker. Reopen only when a segment provably cannot be one function body, for
example one that spans two callbacks.

### A region that returns a result object, or takes `any`

Starting and ending a region cannot fail, so a Result would make every caller unwrap
an error that never comes. `any` would cost the caller the body's type. Both refused.

### A debug adapter so an editor drives stepping

It lost because no row needs it and it is a second stop loop: a protocol server, a
threads model and a variables tree beside pry. Reopen when rows 1 to 11 are done and
someone shows a debugging task pry cannot do from a terminal.

### A REPL in the standalone `buzz` binary

It lost because the REPL, pry and their line editor live in `internal/interp`, and
`libs/gopherbuzz` imports none of it. Reopen when an embedder of gopherbuzz that does
not ship magus asks to step its program.

### Reuse `--step` for line stepping on `magus buzz`

It lost because `--step` already means a pause before a subprocess on three verbs.
Reopen never; the word is taken.

### Conditional breakpoints and watch expressions

Not built. `if (x > 3) { pry(); }` in the source is a conditional breakpoint today,
and at a stop any expression can be evaluated. Reopen with a case where the source
cannot be edited and the stop count makes `.continue` impractical.

### Record argument text in the replay log

It lost because the log keeps a digest on purpose: an argv can carry a token. Row 18
adds only where the call came from.

## Consequences

- Stepping and tracing cost the JIT. Such a run executes under the interpreter, so
  its timings are not the plain run's. Row 19's page says so.
- `-vvv` on a Buzz program becomes much louder: one record per line. Row 6 is the
  way to narrow it.
- A frame's `Source` is a path for a script. `magus buzz <file>` also names the file
  in the "unknown method" error, where it said `line N` before.
- The stamp is part of the bytecode cache key, so a script's cached bytecode is keyed
  by its path from now on.
- A piped pry session still loses commands after the first stop until row 16.
- Rows 5 and 13 wait on the rework of pull request 1126.

## Open questions

- `-vvv` attaches the compile-phase profile today and prints it at exit. That is the
  one place the trace level still implies a profile. Whether it stays is the owner's.
- Does stepping work inside a `magus run` target? The mechanism is the same and row 1
  has no target case yet.
- What does one log record per line cost at the trace level on a long loop? Not
  measured. If it is too slow to use, the record is built only when the filter
  admits the line.
- Row 12's two questions: call-site inference for `E`, and `E` for a body that raises
  nothing.
- Row 20: `vm.SetFaultHook` fires on a fault kind. Whether the frames and locals are
  still readable when it fires, before the unwind, was not read.
- Should `magus run` take `--break`? A run has many sessions and a daemon pool. Left
  out until rows 8 and 9 are in use.

## Amendments
