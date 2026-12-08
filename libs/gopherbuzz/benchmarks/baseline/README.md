# baseline

Workloads written twice, in Go and in Buzz, timed against each other on the same inputs. The question is how gopherbuzz
compares with native Go on realistic workloads.

The result so far: Buzz is faster on one workload against Go that formats with
`fmt`. Rendering 1000 diagnostic lines into one string takes 6% less time in
Buzz and 24% less CPU. Go that writes each field by hand is about three times
faster than Buzz on that workload. On the other workloads here, Go is faster.

## Rules of the comparison

1. Both sides run the same algorithm.
2. The Go side is idiomatic Go, of the kind buzzgen takes as input. It is
   never slowed on purpose.
3. Both sides compute the same answer. `TestAgree` checks that, and every
   benchmark checks it again before it times anything.
4. The difference is tested with the Mann-Whitney U test benchstat uses, over
   enough `-count` that the result excludes a tie. A difference inside the noise
   is not reported as one.
5. The write-up says what the result does not cover.

## Workloads

| workload        | what it does                                                                       | Buzz                                                           | Go                                         |
| --------------- | ---------------------------------------------------------------------------------- | -------------------------------------------------------------- | ------------------------------------------ |
| Render          | formats one `file:line:col: severity: message` line per diagnostic onto one string | `page = "{page}{d.file}:{d.line}..."`                          | `fmt.Fprintf` into a `strings.Builder`     |
| Render, by hand | the same output                                                                    | no Buzz spelling: an interpolation is the one way Buzz formats | `WriteString` and `strconv.Itoa` per field |
| Gutter          | builds a line-number label per line and sums the widths                            | interpolation and `len()`                                      | `fmt.Sprintf` and `len`                    |
| LineStarts      | splits a page on newlines and records each line's offset                           | `split`, `len()`, `append`                                     | `strings.Split`, `len`, `append`           |

The Buzz side is `workloads.buzz` and the Go side is `workloads.go`. The Buzz
side runs in a session made with `WithCollection`, with its inputs pinned, the
way a long-lived host runs it. A default session keeps every string until it
closes, so it is not measured.

## Run

```sh
magus run go::go-test libs/gopherbuzz -- -run 'Agree|Twice' -bench . -benchmem -count=10 ./benchmarks/baseline/
```

Save the output and compare the two sides with `benchstat -col /impl`.
`cpu-ns/op` is the user and system CPU time the process spent per call. Go's
collector marks on a second thread, so its clock time hides work that its CPU
time shows.

## Results

Median of 10 runs, darwin/arm64, Apple M5, `GOMAXPROCS=2`, on a machine that
was running other work. The p-value is the two-sided Mann-Whitney
U test on the 10 samples of each side. A ratio below 1 means Buzz is faster.

| workload                            | Go       | Buzz     | Buzz / Go | p        | verdict     |
| ----------------------------------- | -------- | -------- | --------- | -------- | ----------- |
| Render, 1000 lines, sec/op          | 196.5 µs | 183.9 µs | 0.94      | 0.0004   | Buzz faster |
| Render, 1000 lines, cpu/op          | 254.5 µs | 194.4 µs | 0.76      | < 0.0001 | Buzz faster |
| Render, 10000 lines, sec/op         | 2.061 ms | 2.028 ms | 0.98      | > 0.5    | tie         |
| Render, 10000 lines, cpu/op         | 2.695 ms | 2.063 ms | 0.77      | < 0.0001 | Buzz faster |
| Render, 50 lines, sec/op            | 8.63 µs  | 8.93 µs  | 1.03      | > 0.5    | tie         |
| Render, 50 lines, cpu/op            | 10.39 µs | 9.98 µs  | 0.96      | 0.14     | tie         |
| Render by hand, 1000 lines, sec/op  | 60.7 µs  | 183.9 µs | 3.0       | < 0.0001 | Go faster   |
| Render by hand, 10000 lines, sec/op | 591 µs   | 2.028 ms | 3.4       | < 0.0001 | Go faster   |
| Gutter, 10000 lines, sec/op         | 505 µs   | 1.696 ms | 3.4       | < 0.0001 | Go faster   |
| LineStarts, 10000 lines, sec/op     | 179 µs   | 2.071 ms | 11.6      | < 0.0001 | Go faster   |

Render allocates 22 times per call in Buzz at every size, against 206, 3968
and 39547 in Go. Its bytes per call are 7.4 KB, 70 KB and 635 KB against
12 KB, 342 KB and 3.8 MB.

benchstat itself was not run for this table: the workspace guard refuses a
program it cannot classify. The medians and U statistics were computed from
the 10 samples by hand. Run the command above and benchstat to check them.

## What the result does not cover

- The result is against `fmt`. `RenderByHand` is also idiomatic Go and
  is three times faster than the Buzz side. Go pays for `fmt` in four boxed
  operands and a parsed format per line, and that is the whole margin.
- It holds at 1000 lines on the clock. At 50 and at 10000 lines the clock
  shows a tie, and only CPU time separates the two.
- It needs the accumulator to be a local of a function that nothing else
  reads: no closure captures it, and it is read only by the assignment that
  extends it and by `return`. Any other read takes the older path, which
  makes a string per step.
- It needs a collecting session. A default session leaks each page.
- It was measured on one machine, under load, with two threads. With one
  thread Go's collector work lands on the clock and the gap should widen. On
  Linux the cost of fresh memory differs and the gap may move either way.
- The JIT plays no part. It compiles top-level numeric loops only.

## What changed in gopherbuzz to get here

Each change carries an `optimization:` comment with its own measurement.

| change                                                                 | where                                                               | evidence                                                                                                                  |
| ---------------------------------------------------------------------- | ------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- |
| A local built onto itself grows one string in place                    | `compileAccumulate` in `compiler.go`, `accumulate` in `vm/value.go` | `BenchmarkStringAccumulate/1e4`: proved against copied, 0.87 ms against 1.42 ms, 17 allocations against 10067             |
| A string buffer starts at the length its site last reached             | `startBuffer` in `vm/value.go`                                      | `BenchmarkStringAccumulate/1e4/proved`: 0.77 MB/op against 2.05 MB/op; time inside the noise                              |
| A collection marks with a bit per slot, and reuses its marker          | `free` in `vm/collector.go`                                         | `BenchmarkCollectPinned`: 2.0 ms to 0.57 ms, 2.1 MB to 0.33 MB                                                            |
| A free is due after 4 MiB of new string buffer, not only by slot count | `freeDue` in `vm/collector.go`                                      | `TestAFreeIsDueOnceLongStrsHoldEnoughBytes`; without it a page is one slot, and 324 MB of pages stayed live between frees |
| An int part of an interpolation is formatted into the scratch buffer   | `OpBuildStr` in `vm/vm.go`                                          | `BenchmarkStringInterp`: 7.55 µs to 6.53 µs                                                                               |
| A member read that hits its cache does not look up the member's name   | `OpGetMember` in `vm/vm.go`                                         | `BenchmarkFieldAccess`: 37.9 ms to 35.7 ms                                                                                |

## Why it cannot do better yet

A rendered line costs Buzz about 180 ns and costs hand-written Go about 60 ns.
The Buzz line runs 17 instructions: five local reads, five member reads, four
constant loads, the accumulator read, the build and the store. Each of the
dozen strings and objects it touches is one lookup in the process-wide heap
table.
Nothing is left to remove from the string itself: the page is allocated once,
at its final size, and never copied.

Gutter and LineStarts are slower for a different reason. Each calls `len()` on a
string made a moment before. A method call on a value the inline cache has
not seen allocates a bound closure, about 150 ns, and each short string takes
a heap slot.

The next lead is the build instruction. If it read its parts straight from
locals and cached members, with no push and pop per part, a line would run 3
instructions in place of 17. A cached `len()` on strings is the lead for the
two losing workloads.
