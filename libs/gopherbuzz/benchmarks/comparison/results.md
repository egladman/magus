# Benchmark results for comparison

## Representative results

benchstat median, n=6, Go 1.26.0, linux/amd64, Intel Xeon @ 2.10 GHz (4 cores),
2026-10-01, at magus commit 7472f16. All four engines (gopherbuzz, gopher-lua,
tengo, goja) were measured in this one run on this one host, so the columns are
directly comparable. Variance on this 4-core cloud host is wider than on a quiet
machine (several cells carry ±10-30% CIs), so read single-digit-percent gaps as
ties.

### Scripting microbenchmarks

**Warm: steady-state execution time** on a reused VM (ms/op, lower is better):

| Engine     | LoopSum | Fib(30) |    Call | ForeachList | ForeachMap | StringInterp |
| ---------- | ------: | ------: | ------: | ----------: | ---------: | -----------: |
| gopherbuzz | **5.2** | **164** |     105 |      **32** |     **44** |         23.2 |
| gopher-lua |    41.9 |     202 | **100** |         116 |        144 |     **21.4** |
| tengo      |    73.3 |     199 |     122 |          53 |        124 |         26.5 |
| goja (JS)  |     366 |     353 |     534 |         493 |        867 |         46.5 |

The LoopSum figure is what a gopherbuzz run does (the JIT is always on); the old
interpreter-only number for it was 40.6. gopherbuzz leads LoopSum, Fib(30),
ForeachList and ForeachMap outright. Call is a tie: gopher-lua's 100 (±12%) and
gopherbuzz's 105 (±10%) are within noise. On `StringInterp` gopher-lua edges it
(21.4 vs 23.2, ±7% and ±8%, so nearly within noise), while gopherbuzz now beats
tengo (26.5) and goja (46.5); disclosed, not hidden.

**Warm: allocation** (B/op, lower is better):

| Engine     | LoopSum | Fib(30) |   Call | ForeachList | ForeachMap | StringInterp |
| ---------- | ------: | ------: | -----: | ----------: | ---------: | -----------: |
| gopherbuzz |   ~1 KB |  4.1 KB | 2.6 KB |      ~25 KB |    ~1.7 KB |      ~1.5 MB |
| gopher-lua |   15 MB |   88 KB |  31 MB |       23 MB |     9.2 MB |       5.3 MB |
| tengo      |   15 MB |   27 MB |  23 MB |      7.9 MB |      60 MB |        14 MB |
| goja (JS)  |  107 MB |   40 KB | 114 MB |      118 MB |     394 MB |        15 MB |

gopherbuzz's NaN-boxed `[]uint64` stack keeps the numeric/call paths at KB (or,
for warm `LoopSum`, ~1 KB), and `foreach` reuses a per-slot iterator object, so
map/list iteration is nearly allocation-free too (`ForeachMap`'s 1e6 visits cost
~2 KB, not megabytes). `StringInterp` is still gopherbuzz's heaviest scripting
allocation (~1.5 MB), but it is now the lowest of the four engines, and it is
GC-sensitive: its time can still vary from run to run.

### String/text workloads

Two text-processing workloads added to probe gopherbuzz's string handling head-on
(its structural soft spot: every string is content-interned, and substrings churn
the heap). Both are split-free and produce identical results across engines,
guarded by a cross-engine agreement test (`TestExtraStringWorkloadsAgree` in `comparison_test.go`).

- `KmerCount`: slide a 6-wide window over a ~1 KB string, tally the k-mers in a
  map, 50x. Substring extraction + map churn.
- `SubstringSearch`: slide over the same string counting a short pattern by
  extracting each window and comparing, 100x. Substring extraction, no map.

**Warm: execution time** (ms/op) | **allocation** (B/op), lower is better:

| Engine     | KmerCount | KmerCount B/op | SubstringSearch | SubstringSearch B/op |
| ---------- | --------: | -------------: | --------------: | -------------------: |
| gopherbuzz |  **13.0** |     **542 KB** |        **15.5** |             **1 KB** |
| gopher-lua |      18.2 |         2.7 MB |            17.6 |               3.7 MB |
| tengo      |      13.3 |         4.4 MB |            18.4 |               7.2 MB |
| goja (JS)  |        57 |          13 MB |              63 |                12 MB |

These started ~10-18x _behind_ gopher-lua and tengo, and profiling that gap was
the point. It turned up two real bugs and one structural cost, all since fixed:
`str.sub` rebuilt a `[]rune` of the whole string on every call (O(n) per call,
O(n²) over a sliding window); each `s.sub(...)` allocated a fresh bound-method
closure; and every substring appended a new entry to the never-freed global
string-intern heap. With those addressed (an ASCII fast path in `sub`, caching
string-method dispatch in the inline cache, and one cached heap index per
interned string), gopherbuzz now leads the pure-Go field on `SubstringSearch`
(15.5 vs 17.6-18.4), is level with tengo on `KmerCount` (13.0 vs 13.3; tengo's CI
is ±71%), and allocates several times (`KmerCount`) to several thousand times
(`SubstringSearch`) less than every peer. `StringInterp` above is the string
workload where gopher-lua still edges it, by a margin near the noise (21.4 vs
23.2): its strings are all unique, so interning can never amortize them.

### Compute kernels

**Warm: execution time** (ms/op, lower is better):

| Engine     | Mandelbrot | MatMul | BinaryTrees |   NBody |
| ---------- | ---------: | -----: | ----------: | ------: |
| gopherbuzz |     **24** |     62 |         119 | **118** |
| gopher-lua |        228 | **45** |         138 |     132 |
| tengo      |        355 |     67 |      **96** |     123 |
| goja (JS)  |       1863 |    306 |         235 |     592 |

**Warm: allocation** (lower is better):

| Engine     | Mandelbrot |     MatMul | BinaryTrees |     NBody |
| ---------- | ---------: | ---------: | ----------: | --------: |
| gopherbuzz | **~10 KB** | **338 KB** |       32 MB | **27 KB** |
| gopher-lua |      93 MB |     8.5 MB |       45 MB |     25 MB |
| tengo      |     103 MB |      13 MB |   **24 MB** |     27 MB |
| goja (JS)  |     453 MB |      56 MB |      146 MB |     98 MB |

The compute kernels are where the field is most honest. **On Mandelbrot
gopherbuzz leads outright: 24 ms vs gopher-lua's 228, an ~9.5x lead**: the kernel
compiles, because the baseline JIT learned the `and` short-circuit and int->float
promotion, so its nested float loop becomes native SSE code. An earlier run without
compilation measured ~370 ms; that figure was not re-measured (an interpreter-only
configuration is no longer selectable) and is kept only to say what the compiler
is worth. On the other kernels the picture is mixed. gopher-lua keeps MatMul (45
vs 62), though gopherbuzz is now slightly ahead of tengo (67). tengo leads
BinaryTrees (96); gopherbuzz's 119 median is ahead of gopher-lua's 138 but carries
wide variance (±37%: the first three of six samples were slow, the last three
settled at 104-110 ms, and the Fresh protocol measured 104 ±6%). On NBody
gopherbuzz narrowly leads (118 vs tengo's 123, within noise, and gopher-lua's
132).

gopherbuzz's _allocation_ is in a different class on most kernels, and it leads on
Mandelbrot (~10 KB vs 93-453 MB), MatMul (338 KB vs 8.5-56 MB) and NBody (27 KB
vs 25-98 MB), a tiny, GC-quiet footprint. BinaryTrees is the exception: tengo
allocates less (24 MB vs gopherbuzz's 32 MB median, or 27.5 MB / 492,895 allocs
in the steady-state samples; the slow early samples allocated up to 62 MB),
though gopherbuzz is still below gopher-lua (45 MB) and goja (146 MB). An
earlier run recorded 18 MB here; that does not reproduce at this commit, and the
commit before sessions released their heap values on close measured ~40 MB /
~738k allocs, so 32 MB is not a fresh regression.

### Extended tier (opt-in)

This tier is **off by default**, enabled with a build tag:

```sh
# LuaJIT needs libluajit-5.1-dev (Debian/Ubuntu: apt install libluajit-5.1-dev).
# Umka's C source is vendored (internal/umka, v1.5.6, BSD-2-Clause), built by cgo.
GOWORK=off CGO_ENABLED=1 go test -tags cgo_engines -run='^$' -bench=. -benchmem .
```

- **LuaJIT 2.1** (cgo): a tracing JIT; reuses the Lua sources verbatim.
- **Umka** (cgo): a statically typed C interpreter (its own dialect; `workload.umka`).

**Memory:** Go's `-benchmem` counts only Go-heap allocation, so LuaJIT's and
Umka's C-heap usage reads ~0 and is _not_ comparable; read their times only.

Indicative warm times (ms/op). The LuaJIT and Umka columns were NOT re-measured in
the run above (no cgo toolchain on this host); they are from an earlier run on
different hardware and are indicative only. The "best pure-Go" and gopherbuzz
columns are from the new run:

| Workload   | LuaJIT | Umka |     best pure-Go | gopherbuzz |
| ---------- | -----: | ---: | ---------------: | ---------: |
| LoopSum    |    1.5 |   35 | 5.2 (gopherbuzz) |        5.2 |
| Fib(30)    |     24 |  140 | 164 (gopherbuzz) |        164 |
| Call       |    1.2 |   70 | 100 (gopher-lua) |        105 |
| Mandelbrot |    4.9 |  152 |  24 (gopherbuzz) |         24 |
| MatMul     |    0.9 |   37 |  45 (gopher-lua) |         62 |
| NBody      |    1.7 |   60 | 118 (gopherbuzz) |        118 |

These are microbenchmarks across languages with different semantics, type
systems, and safety models; read them as order-of-magnitude, not a verdict.
The point of keeping the harness in-tree is that it's easy to add your own
workload and re-measure.
