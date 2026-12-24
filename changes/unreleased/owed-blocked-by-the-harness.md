### Changed

- **`magus job exit` takes a check the harness blocked as owed `blocked: <ref>`.** The ref
  is the guard verdict or diagnostic code that blocked it, and exit refuses one that does
  not resolve. Verification never passes it. The row stays exited, without rework, until
  the root grades its own run with `magus job reap <job> --evidence <postcondition>=<ref>`.

### Fixed

- **Verification accepts a check owed as `remote CI runs it`.** `job exit` filed it, and
  verification then failed the job for it.
