### Changed

- **Breaking: a failed `splice\apply` now fails its `magus buzz` run.** The script exits non-zero
  even when it ignores or only prints the `Result`'s error. `test` blocks are exempt.
  A script that only asks whether a change would be refused reads
  `splice\plan(...).refused`, which writes nothing.
