### Changed

- **Symbol occurrence results.** Go callers that name `magus.SymbolOccurrenceRead` must use
  `types.SymbolOccurrenceRead` alongside `types.SymbolOccurrenceFile`. The fields are unchanged.

- **Buzz engine import.** Go programs that link Buzz must change their blank import from
  `github.com/egladman/magus/buzzengine` to `github.com/egladman/magus/engine/buzz`.

- **Typed graph reads.** Go callers can open a knowledge graph reader with `graph.Open(ctx, workspace)`.
  Buzz callers pass `magus\Query` to `graph.query` and `magus\Focus` with
  optional `magus\RelatedOptions` to `graph.related`. This breaks calls that
  passed a string or a positional limit. The CLI query grammar stays available
  through the query's `expression` field.
