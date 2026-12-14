# text

The Go package `github.com/egladman/magus/libs/text` provides
`text.ContainsSubsequence` for ordered rune matching and `text.UTF16Len` for
JavaScript string offsets.

## search

Prepare each entry once and reuse the index across queries. Treat the input
documents as immutable after indexing.

```go
index := search.New([]search.Document{
    search.Prepare(search.Entry{Title: "Remote cache"}),
})
matches := search.Run(index, search.Compile("title:cache"))
```

The `search-generate` target translates both Go packages to Buzz. Import
`gen/text` for the string functions or `search/gen/search` for queries.

### Browser search

The [browser build](../../magusfile.buzz) compiles this Go package
directly into the existing browser runtime. The [search binding](../../cmd/buzz-wasm/search_wasm.go)
exposes `globalThis.buzz.search(rows, query)`. It reuses the index for the
same array instance. Pass a new array when any entry changes.

Keep the search loop in Go. Running the generated Buzz through the VM for
each query added interpreter overhead on every matching row. The browser
build needs neither the generated modules nor a separate search binary.

Run `./magus run buzz-wasm .` at the repository root to build
`cmd/buzz-wasm/gen/buzz.wasm` and its matching Go loader, `wasm_exec.js`.
The docs and console builds copy both files into `docs/gen/playground/`
and `console/gen/wasm/` respectively.

Both interfaces use `@magus/textsearch` to decode the ranked results and
render query previews. The [console integration test](../../console/src/apps/graph/diagrams/wasm-real.test.ts)
exercises the Go binding with the built binary.

## plural

| Function       | Answers                                                       |
| -------------- | ------------------------------------------------------------- |
| `plural.Word`  | `one` when the count is 1, else `many`; 0 is plural           |
| `plural.Count` | the count, a space, then `plural.Word`: `1 target`, `3 targets` |

The caller spells both forms. No rule derives `es` or `ies` from a noun, so
`branch` and `branches` are written out at each call site. Buzz reaches them as
`strings\plural` and `strings\pluralCount`.
