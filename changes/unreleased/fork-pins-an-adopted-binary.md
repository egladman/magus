### Changed

- **`magus job fork` pins the `./magus` of a checkout it adopts** when that binary was built
  from the checkout's contract and is a clean build at the checkout's base. Otherwise the
  fork says which failed and prints the `job pin` line. Only a caller `job pin` accepts,
  the root or the row's own integrator, pins it.
- **A binary that reports `"dirty": true` is no longer a clean build** when a fork places
  or pins one, even if its version lacks the `-dirty` suffix.
