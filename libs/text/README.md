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

Run `MISE_TRUSTED_CONFIG_PATHS=/Users/eli.gladman/.codex/worktrees/queue-1199/magus ./magus run buzz-wasm .` at the repository root to build
`cmd/buzz-wasm/gen/buzz.wasm` and its matching Go loader, `wasm_exec.js`.
The docs and console builds copy both files into `docs/gen/playground/`
and `console/gen/wasm/` respectively.

Both interfaces use `@magus/textsearch` to decode the ranked results and
render query previews. The [console integration test](../../console/src/apps/graph/diagrams/wasm-real.test.ts)
exercises the Go binding with the built binary.

## buf

[buf](buf/buffer.go) is a text buffer for an editor: a rope of bytes with
anchors, positions that move with edits. A `Text` has one writer and is not
safe for concurrent use.

```go
b := buf.New(src)
mark, err := b.NewAnchor(10, buf.After)
err = b.Replace(0, 4, "func")
off, err := b.Resolve(mark)
```

The bias decides which side of text inserted at an anchor's exact position the
anchor keeps to: `Before` stays before it, `After` moves past it. Text deleted
around an anchor collapses it to the deletion's edge. Release an anchor once it
is unused. A copy of a released anchor stays released, even after a new anchor
reuses its slot.

Errors are values, and nothing panics. A position outside the text wraps
`ErrRange`, and a released or zero `Anchor` returns `ErrReleased`. A `Replace`
or `ApplyDiff` that fails changes nothing.

## plural

Use [plural](plural/plural.go) when a count changes the wording of a message.

```go
plural.Count(1, "target", "targets") // "1 target"
plural.Count(0, "target", "targets") // "0 targets"
```

Use `plural.Word` when the message already includes the number.
Supply both forms so irregular plurals work too.
