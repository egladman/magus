### Changed

- **Breaking for SDK callers: construct spells with `spells.New`.** Pass
  `spells.Options{Sources: sources, Operations: ops}` in place of
  `WithSources` and `WithOps`. Command previews, explanations and conflicts
  now use the same operations. Remove the three command callbacks.
