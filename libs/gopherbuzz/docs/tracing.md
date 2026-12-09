# Tracing what runs between two lines

A line trace reports what a Buzz program ran between two source lines. It reports
at three depths: the VM's opcodes, the machine code the JIT emitted, and the system
calls the process made. The package is `libs/gopherbuzz/trace`.

A program that is not traced pays nothing for it. The interpreter tests one flag
per instruction, the same flag it already tested for the debugger.

## From the command line

```sh
buzz --trace app.buzz:12-40 app.buzz
buzz --trace 12-40 --trace lib/parse.buzz:7 --trace-output trace.jsonl app.buzz
```

`--trace` takes `FILE:START-END`. Lines count from 1 and both ends are included.
`FILE:LINE` is one line. `START-END` with no file means the script being run.
The flag repeats, up to 64 ranges, and ranges may overlap.

Without `--trace-output` the JSON lines go to standard error. With it they go to
the file, and a short summary goes to standard error. The record is written
however the script ends, so a script that fails still reports what ran first.
`--check` runs nothing, so it traces nothing.

## From Go

```go
tracer, err := trace.New(trace.Options{
    Ranges: []trace.Range{{File: "app.buzz", Start: 12, End: 40}},
})
sess := buzz.NewSession(ctx, buzz.WithLineTrace(tracer))
sess.SetSourceFile("app.buzz")
err = sess.Exec(ctx, source)
report := tracer.Finish()
err = report.WriteJSONL(os.Stderr)
fmt.Fprint(os.Stderr, report.Summary())
```

Use one tracer for one run. `Finish` stops the measurement and returns the same
report each time it is called.

`WithLineTrace` takes the session's call interceptor slot and passes each call on
to the interceptor set before it. Put it after `WithCallInterceptor`.

`Options.NoSyscalls` leaves the Go execution tracer alone, for a host that runs
its own. `Options.NoCounters` skips the counters.

## How a range is matched

A range names a file and lines. A chunk belongs to the range when its source file
is that file, or a longer path that ends in it at a path separator. A range with
no file matches every chunk. Only the file a session was told about with
`SetSourceFile` carries a name, so name the entry script, or leave the file out
to reach imported code by line.

A range is entered when an instruction on its lines runs. It is left when the
frame that entered it runs an instruction off those lines. A function called
from the range runs inside it, and its opcodes are counted apart, as
`in_callees`.

A chunk's closing return carries the line of its last statement. A range over
the last statement counts that one `ReturnNull`.

## The record

The output is JSON lines: one `header` line, then one `range` line for each
range, in the order they were given. Every field is always present and no list
is ever null. Tallies are sorted by count, largest first, then by name.

```json
{"type":"header","version":1,"goos":"linux","goarch":"arm64","jit":{"available":true,"enabled":true},"syscalls":{"backend":"go-runtime-trace","available":true,"reason":"..."},"counters":{"backend":"none","available":false,"reason":"...","scope":"","overhead":[]}}
{"type":"range","file":"app.buzz","start":3,"end":5,"matched":true,"entries":2,"ops":{"total":7,"in_range":[{"name":"Add","count":4}],"in_callees":[{"name":"Return","count":1}]},"natives":[{"name":"std.print","count":2}],"jit":[],"syscalls":{"total":2,"calls":[{"name":"syscall.write","count":2}]},"counters":[]}
```

| field                           | holds                                                                         |
| ------------------------------- | ----------------------------------------------------------------------------- |
| `version`                       | the record's version, 1; a change of shape raises it                          |
| `jit`                           | whether this build has a JIT backend, and whether it is switched on           |
| `syscalls`, `counters` (header) | the backend, whether it measured, and why not when it did not                 |
| `counters.scope`                | `thread` or `process`: what the counter values cover                          |
| `counters.overhead`             | what one pair of counter reads costs, already subtracted                      |
| `matched`                       | false when no code that ran holds the range's lines                           |
| `entries`                       | how many times execution entered the range                                    |
| `ops`                           | opcodes dispatched on the range's lines and in the functions they call        |
| `natives`                       | Go functions called from inside the range, by name                            |
| `jit`                           | one entry for each chunk that ran as machine code and holds the range's lines |
| `syscalls`                      | system calls made inside the range, by name                                   |
| `counters`                      | counter totals over the time inside the range                                 |

A `jit` entry holds the chunk's name, how often it was entered, how often it gave
up to the interpreter (`deopts`, with the lines in `deopt_lines`) and how often it
stopped for a safepoint (`polls`). `code` lists the machine instructions emitted
for the range's lines: the offset `pc`, the bytecode offset `ip`, the line, the
opcode, the bytes in hex and the assembler's text for the instruction.
`code_bytes` is the size of the whole chunk's code. `cached` is true when the
listing is byte for byte the code that ran.

## What each layer covers

| layer        | where it works                                        | what it leaves out                                                 |
| ------------ | ----------------------------------------------------- | ------------------------------------------------------------------ |
| opcodes      | every platform gopherbuzz builds on                   | code that ran as machine code dispatches no opcode                 |
| JIT code     | amd64 and arm64, without `buzz_safe` or `buzz_unsafe` | functions: the JIT compiles call-free top-level chunks only        |
| natives      | every platform                                        | natives the VM calls directly, which no interceptor sees           |
| system calls | every platform with Go's execution tracer             | calls the Go runtime is not told of, and calls on other goroutines |
| counters     | Linux and macOS, behind a build tag                   | see below                                                          |

A range inside a chunk that ran as machine code reports `entries` 0 and no
opcodes. Run with `BUZZ_JIT=0` to see the opcodes of the same lines. The JIT's
counters cover each whole native run of the chunk, not the range's lines alone.

The `code` listing is the assembler's own listing of what it emitted, joined to
the bytes by offset. It is not a disassembly of the bytes.

### System calls

The default backend is `go-runtime-trace`. It runs Go's execution tracer for the
length of the trace and reads the stream as it is written. It needs no privilege
and no build tag. It counts a call when the Go runtime is told of it and the call
was made under the interpreter. Each call is named by the Go function that made
it, such as `syscall.Stat`.

A process runs one execution trace at a time. When another is running, the
header says so and the trace goes on without system calls. The reader knows the
trace formats of Go 1.22 to 1.26. On another format the header says which one
the runtime wrote.

### Counters

The default build has no counter backend and no cgo. The header names the build
tag that adds one.

| tag                 | platform | reads                                                                                                     | scope   |
| ------------------- | -------- | --------------------------------------------------------------------------------------------------------- | ------- |
| `buzz_trace_perf`   | Linux    | `perf_event_open`: instructions, cycles, branch misses, and system calls where the tracepoint is readable | thread  |
| `buzz_trace_rusage` | macOS    | `proc_pid_rusage` and `task_info`: instructions, cycles, Unix and Mach system calls                       | process |

On Linux, `/proc/sys/kernel/perf_event_paranoid` above 2 refuses the counters,
and a virtual machine may expose none. The header says which. The macOS counters
cover every thread, so the Go runtime's own work is in the numbers. Compare runs
of the same program; do not read one number alone.

Windows and the other platforms have no counter backend, and the header says so.

## The flags `magus buzz` would take

`magus buzz` does not have these flags yet. The same two would do:

| flag                     | meaning                                           |
| ------------------------ | ------------------------------------------------- |
| `--trace FILE:START-END` | repeatable; `START-END` alone means the script    |
| `--trace-output FILE`    | JSON lines to the file, summary to standard error |

They map onto `trace.ParseRange`, `trace.New` and `buzz.WithLineTrace`, as
`cmd/buzz/trace.go` does.
