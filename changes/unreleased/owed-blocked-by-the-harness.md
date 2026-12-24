### Changed

- **`magus job exit` takes a check the harness blocked as owed `blocked: <ref>`.** The ref
  is the guard verdict (`grd…`) or diagnostic code that refused the route or made the
  postcondition unsatisfiable. Exit refuses a code magus and the workspace do not declare,
  and a guard verdict neither checkout's trail stores. Verification never passes it: the
  postcondition stays unmet with a violation naming the ref. The row stays exited with its
  commits and write paths rather than going back for rework, until the root runs the check
  and grades it with `magus job reap <job> --evidence <postcondition>=<ref>`.

### Fixed

- **Verification accepts a check owed as `remote CI runs it`.** `job exit` filed it, and
  verification then failed the job for it.
