### Fixed

- **`magus vcs resolve --against` no longer calls a merge clean while a regeneration is owed.**
  When the merge driver kept one side of a generated file without a conflict, the command
  returned before running the regeneration, so a merge script committed the stale file. It now
  runs what the merge owes and stages the result, or names it under `--dry-run`.
- **A resolve that settles conflicts stages the `.gitattributes` it re-derives.** The merge
  commit used to leave that file modified, and the next bootstrap refused the dirty tree.
