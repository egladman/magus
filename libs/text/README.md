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
The playground embeds these modules in its WebAssembly build.

## plural

| Function       | Answers                                                       |
| -------------- | ------------------------------------------------------------- |
| `plural.Word`  | `one` when the count is 1, else `many`; 0 is plural           |
| `plural.Count` | the count, a space, then `plural.Word`: `1 target`, `3 targets` |

The caller spells both forms. No rule derives `es` or `ies` from a noun, so
`branch` and `branches` are written out at each call site. Buzz reaches them as
`strings\plural` and `strings\pluralCount`.
