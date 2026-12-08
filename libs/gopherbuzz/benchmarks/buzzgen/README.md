# Go against its buzzgen translation

Times programs written in Go against the same programs lowered to Buzz by
[buzzgen](../../docs/buzzgen.md) and run on gopherbuzz from precompiled chunks.
Both sides run in one Go process, on one input, and check one answer.

## What is measured

Each workload is a Go package under `workloads/` with a `Prepare` that builds
its input and a `Run` that works over it and returns a checksum. The
`buzzgen-bench-generate` target lowers every package to a Buzz module. The
harness registers those modules by import path, as a packaged app's launcher
does, and loads them from chunks `Session.Precompile` wrote. A session over
the chunks compiles nothing; `TestAgreeSuite` counts the compile phases and
requires zero.

Sub-benchmarks are named `Workload/Protocol/Side`.

| protocol     | Go side                         | Buzz side                                                   |
| ------------ | ------------------------------- | ----------------------------------------------------------- |
| `Warm`       | `Run` over an input built once  | `Run` called on one session loaded from precompiled chunks  |
| `Fresh`      | `Prepare` and `Run`, every time | a new session from the chunks, `Prepare` and `Run`          |
| `Source`     | none                            | `Fresh`, with every module compiled from source             |
| `Load`       | none                            | a new session from the chunks that imports and runs nothing |
| `LoadSource` | none                            | `Load`, compiled from source                                |

`Warm` is the number for a hot path. `Load` against `LoadSource` is what
precompiling saves. `Fresh` and `Source` hold the same saving, under the cost
of `Prepare` and `Run`.

Where buzzgen refuses the Go a programmer would write, the workload has two
packages. `workloads/natural/` keeps that Go unchanged. `workloads/bent/` is
the same program inside what buzzgen lowers today. The harness runs the
natural module once buzzgen lowers its `Run` and it precompiles, and the bent
one until then. The `Go` side is always the Go source of the module Buzz runs.
`GoNatural` is the natural Go, timed only while Buzz runs the bent variant.

## The workloads

| workload     | what it does                                                                    |
| ------------ | ------------------------------------------------------------------------------- |
| `Ledger`     | the sample program: posts 4,000 entries to accounts in maps, renders a report   |
| `GapBuffer`  | applies 3,000 inserts and deletes to text held in a gap buffer                  |
| `PieceTable` | applies the same 3,000 edits to the same text held in a piece table             |
| `Lines`      | indexes line starts, maps 4,000 offsets to lines, measures every line           |
| `Fuzzy`      | ranks 3,000 file paths against six typed patterns, keeps the best 20 of each    |
| `Search`     | finds every occurrence of eight words in a document                             |
| `Replace`    | replaces eight words throughout a document, changes case, reindents             |
| `Tokenizer`  | scans 1,500 lines of source into tokens and counts identifiers                  |

`workloads/natural/sample` builds the inputs: source-like text, file paths and
an edit script shaped like typing. It is lowered too, so `Fresh` prepares the
input in Buzz.

## Running it

```sh
magus run buzzgen-bench-generate libs/gopherbuzz
go test ./benchmarks/buzzgen/ -run '^$' -bench Buzzgen -benchmem -count 10 > out.txt
benchstat out.txt
```

`-bench 'Buzzgen/Fuzzy/Warm'` runs one cell. `TestAgreeSuite` runs with the
module's tests. It requires every side of every workload to return the pinned
answer: natural Go, bent Go, each lowered module compiled from source, and the
precompiled session called twice. Fix it first when this suite goes red.

## Results

Apple M5, darwin/arm64, Go 1.26.11, `GOMAXPROCS=2`, gopherbuzz at `ccc461dd1`,
`-benchtime 500ms -count 10`. Each figure is the median of ten samples. The
baseline JIT is amd64 only, so every Buzz figure here is the interpreter.

Read the ratios, not the microseconds. Other builds shared the machine during
this run, and a sample sat as far as 39% from its median. Treat anything inside
25% as a tie.

### Warm: the hot path

Ranked by the ratio of Buzz to Go on the same program. Above 1, Go is faster.

| workload     | Go µs | Buzz µs |     ratio | natural Go µs | ratio to natural Go |
| ------------ | ----: | ------: | --------: | ------------: | ------------------: |
| `Replace`    |   893 |     872 |  **1.0x** |             - |                   - |
| `Search`     |    95 |   1,265 |       13x |             - |                   - |
| `Ledger`     |   210 |   2,791 |       13x |           206 |                 14x |
| `Tokenizer`  |   363 |  11,748 |       32x |           300 |                 39x |
| `Lines`      |   212 |  17,694 |       84x |           283 |                 63x |
| `PieceTable` |   458 |  45,851 |      100x |           351 |                131x |
| `GapBuffer`  | 1,103 | 187,500 |      170x |           166 |              1,130x |
| `Fuzzy`      |   694 | 169,871 |  **245x** |         1,665 |                102x |

**Precompiled Buzz ties Go on `Replace` and loses everywhere else, by 13x to
245x.**

What makes the closest three close:

- **`Replace` (1.0x)** never loops over the text in Buzz. Each step is one
  call that Go's own string code answers over the whole document: `replace`,
  `upper`, `lower`, `indexOf`, `split`, `join`. The interpreter runs a few
  hundred instructions a run, and both sides copy the same megabyte. Buzz
  allocates 161 times to Go's 27.
- **`Search` (13x)** hands the scan to `indexOf`, but returns to the
  interpreter for every match: a `sub`, an `indexOf` and an `append`. Those
  returns are the cost, not the scan.
- **`Ledger` (13x)** spends its time in map lookups, sorting and string
  interpolation, which are Go underneath. The 4,000 calls to `Post` still run
  as bytecode.

The rest loop over bytes or list slots in bytecode, and the ratio follows the
count of those steps. `Tokenizer` reads each byte once. `GapBuffer` moves the
gap one slot at a time, where the natural Go calls `copy`: the bend alone
costs Go 6.6x, and Buzz pays for it 170 times over. `Fuzzy` scores 18,000
candidate strings a byte at a time through three small functions.

`Fuzzy` is the one workload whose bent Go is faster than its natural Go. The
natural version decodes runes and calls `unicode`; the bent one compares
bytes.

### Loading: what precompiling saves

Milliseconds. `Load` and `LoadSource` import the module and run nothing.

| workload     | `Load` | `LoadSource` | saved | `Fresh` Go | `Fresh` Buzz | `Source` Buzz |
| ------------ | -----: | -----------: | ----: | ---------: | -----------: | ------------: |
| `Ledger`     |   0.54 |         1.02 |   47% |       0.55 |         7.19 |          7.63 |
| `GapBuffer`  |   0.55 |         0.87 |   37% |       1.28 |       189.02 |        206.11 |
| `PieceTable` |   0.54 |         0.88 |   38% |       0.54 |        45.32 |         44.49 |
| `Lines`      |   0.51 |         0.90 |   43% |       0.73 |        20.92 |         21.51 |
| `Fuzzy`      |   0.52 |         0.98 |   47% |       1.18 |       168.85 |        166.47 |
| `Search`     |   0.38 |         0.62 |   38% |       0.40 |         3.95 |          5.18 |
| `Replace`    |   0.40 |         0.66 |   39% |       1.33 |         3.81 |          3.73 |
| `Tokenizer`  |   0.59 |         0.93 |   36% |       0.65 |        15.55 |         14.20 |

Precompiling takes 0.24 to 0.48 ms off a load, 36% to 47% of it. These
modules are small: each workload loads two or three short ones. The half
millisecond that remains is the session itself, std's modules and the chunk
decode. Under `Fresh` the saving is smaller than the noise for every workload
that runs longer than a few milliseconds.

`Fresh` Buzz is far above `Warm` Buzz for the short workloads because
`Prepare` runs in Buzz too. Building 1,500 lines of text there costs about
2.5 ms.

### Allocations

`Warm`, per run.

| workload     | Go allocs | Buzz allocs | Go KB | Buzz KB |
| ------------ | --------: | ----------: | ----: | ------: |
| `Ledger`     |     1,852 |       6,370 |    87 |     311 |
| `GapBuffer`  |        32 |      18,398 |   239 |   2,991 |
| `PieceTable` |        43 |      48,047 |   244 |   2,559 |
| `Lines`      |        14 |      35,524 |   101 |   1,728 |
| `Fuzzy`      |        52 |      82,575 |    91 |   3,702 |
| `Search`     |        73 |       3,153 |    37 |     177 |
| `Replace`    |        27 |         161 |   942 |   1,035 |
| `Tokenizer`  |        35 |      31,571 | 1,164 |   2,494 |

Allocation counts are the stable figures here. Two runs of the suite gave the
same counts.

## What this does not show

- A packaged app's whole launch. The harness has no window, no natives and no
  process start.
- The JIT. On amd64 the eligible numeric loops would change.
- Go at its best. The bent Go is written for buzzgen, not for speed, and
  `GapBuffer` shows the difference.
- A quiet machine. Rerun before quoting a figure closer than 25%.

## Refusals hit, by workload

`gen/refusals.jsonl`, beside this file, holds every declaration buzzgen left
out, one line each, regenerated with the modules. buzzgen records the first gap in a declaration,
so the gaps behind it surfaced only as each bend removed the one in front.
Every row below was observed in a run.

| workload     | natural Go                                 | refusal                                                        | lacks    | the bend                                         |
| ------------ | ------------------------------------------ | -------------------------------------------------------------- | -------- | ------------------------------------------------ |
| `GapBuffer`  | `make([]byte, n)`                          | make with a length: a Buzz list starts empty                   | buzzgen  | append `n` zeros in a loop                       |
| `GapBuffer`  | `copy(dst, src)`, `copy(dst, text)`        | builtin copy as a statement                                    | buzzgen  | move each byte in a loop                         |
| `GapBuffer`  | `string(data[:n])`                         | `[]byte` to string: needs a byte buffer type Buzz lacks        | buzzgen  | fold the checksum over the bytes in place        |
| `PieceTable` | `slices.Insert`                            | no rule for this call yet                                      | buzzgen  | append, then shift the tail up by hand           |
| `PieceTable` | `slices.Replace`, `slices.Delete`          | no rule for this call yet                                      | buzzgen  | two inserts; shift the tail down and reslice     |
| `PieceTable` | `min(n, p.length-within)`                  | min of other than two plain operands: each is read twice       | buzzgen  | an `if`                                          |
| `Lines`      | `sort.Search`                              | no rule for this call yet                                      | buzzgen  | a binary search written out                      |
| `Lines`      | `max(s.Longest, len(line))`                | max of other than two plain operands: each is read twice       | buzzgen  | an `if`                                          |
| `Lines`      | `strings.Fields`                           | no rule for this call yet                                      | buzzgen  | count words a byte at a time                     |
| `Lines`      | `strings.TrimLeft`                         | no rule for this call yet                                      | buzzgen  | count leading tabs a byte at a time              |
| `Fuzzy`      | `[]rune(pattern)`                          | string to `[]rune`: needs a byte buffer type Buzz lacks        | buzzgen  | index bytes; the candidates are ASCII            |
| `Fuzzy`      | `for i, c := range candidate`              | range over a string walks runes; Buzz strings expose bytes     | buzz     | a counted loop over bytes                        |
| `Fuzzy`      | `unicode.ToLower`, `unicode.IsUpper`       | no rule for this call yet                                      | buzzgen  | ASCII range checks                               |
| `Fuzzy`      | `sort.Slice`                               | no rule for this call yet                                      | buzzgen  | `slices.SortFunc`, which lowers                  |
| `Tokenizer`  | `make([]int, Punct+1)`                     | make with a length: a Buzz list starts empty                   | buzzgen  | append the zeros in a loop                       |
| `Ledger`     | methods on `Book` that read a map of `*T`  | none from buzzgen; the module does not precompile (see below)  | gopherbuzz | `Post` and `Report` as functions over `*Book`  |

`Search`, `Replace` and `sample` lowered as written.

## Findings beside the timings

- **A lowered method that unwraps a nullable does not precompile.**
  `Session.Precompile` fails on the natural `Ledger` module with
  `buzz: marshal: unknown AST node type *ast.ForceExpr`. The module compiles
  and runs from source, and `TestAgreeSuite` checks that it does. buzzgen
  writes `x!` for every use of a `*T` that came from a map or a constructor,
  so most Go methods meet this. The chunk codec in `vm/marshal.go` has no
  case for `ForceExpr`.
- **buzzgen lowered a struct copy as a shared object without refusing it.**
  In the bent `PieceTable`, `p := t.pieces[i]` copies in Go and aliases in
  Buzz, and `t.pieces[i].length = within` then writes through it. The answers
  agree only because no branch reads `p` after its write. The doc lists this
  shape as refused.
- **buzzgen writes absolute paths into `refusals.jsonl`.** The target rewrites
  each to a path from the module root, so the committed file does not name the
  machine that ran it.
- **`strings.Split` lowers to `split` then `cloneMutable`**, a second copy of
  the list that Go does not make.

## Adding a workload

Write the Go a programmer would write into `workloads/natural/<name>/`, with
`Prepare` and `Run`. Keep every product under 2^47: a Buzz int is 48 bits. Run
`magus run buzzgen-bench-generate libs/gopherbuzz`. It writes the module to
`workloads/<side>/<name>/gen/<name>.buzz`, beside the package. Read
`gen/refusals.jsonl`. If `Run` was refused, copy the package to
`workloads/bent/<name>/` and bend it until it lowers, leaving the natural one
alone. Add a row to `workloads` in `bench.go` with the answer, and a method to
`agreeSuite`.
