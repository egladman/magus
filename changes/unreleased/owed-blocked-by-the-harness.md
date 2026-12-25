### Changed

- **`magus job exit` takes a check the guard blocked as owed `blocked: <ref>`.** The ref
  names the guard verdict, and `job exit` and `job reap --stdin` refuse one no trail
  stores. Verification never passes the check. The row stays exited and raises attention
  until the root grades its own run with `magus job reap <job> --evidence <postcondition>=<ref>`.
- **Verification accepts a check owed as `remote CI runs it`.** `job exit` filed it, and
  verification then failed the job for it.
