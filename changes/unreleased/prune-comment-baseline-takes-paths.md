### Added

- **`prune-comment-baseline` takes paths.** `-- [--apply] [<path>...]` judges and touches only
  the rows keyed by those paths, plus the row of a file moved to or from one. A path outside
  the workspace is refused by name. With no paths it behaves as before.
