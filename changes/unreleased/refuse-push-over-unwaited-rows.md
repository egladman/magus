### Added

- **A push or a fork is refused while a row you forked sits exited with no `job wait`.**
  The denial names up to three such rows with the `./magus job wait` line that clears each.
  A re-fork of the same row, `--dry-run`, `--schema` and other sessions' rows pass.
