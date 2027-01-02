# conventions

These Go analyzers check magus source during `magus run lint`. For example,
[clikitmain](clikitmain/) flags a command that parses arguments by hand
instead of using the shared command tree.

`internalalias` rejects public aliases of internal types. Define the shared
contract in a public package so the SDK and implementation can both use it.
For example, both use `types.SymbolOccurrenceRead` directly.

## Add a habit

A habit is one page under [docs](docs/), with a wrong and a right example.

1. Copy a page and change its words and both examples. Write `caught: []` when you
   think that nothing reports the wrong example.
2. Run `magus run pages-check libs/conventions -- <page>`. It fails when a check does
   report it, and prints the lines to quote.
3. Run `magus run habits-generate:rw libs/conventions`. It writes the
   [rules table](rules.md) and the Go skill.

## Add a Go analyzer

1. Put the analyzer and its tests in a package named for the rule.
   Check the [catalog](rules.md) for an existing rule first.
2. Register the analyzer in the [Go runner](../analyzer/golang/registry.go)
   and select it in [the workspace checks](../../magusfiles/quality/go-checks.buzz).
   Put project settings in that project's `analyzers.yaml`.
3. Run `magus run test libs/conventions`, then run `magus run lint` for the project.

Use [the Buzz analyzer library](../analyzer/) for checks across files or
projects and [proofread](../proofread/) for prose. [How the linters work](../../docs/concepts/linters.md)
explains how the project settings affect a finding.
