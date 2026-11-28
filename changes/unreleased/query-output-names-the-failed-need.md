### Added

- **A failed composed target's output names every `ctx.needs` member that failed.** The
  descriptor records `failed_needs`, each with its `target` and `ref`, and `magus query output
  <ref>` (text, `--identity`, `--stdin`) and the unchanged-inputs hint print `magus query
  output` for each member's ref, where the findings are. The error text is unchanged.
