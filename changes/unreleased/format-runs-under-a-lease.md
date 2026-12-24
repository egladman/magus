### Fixed

- **A job may format the files it wrote.** The guard refused a formatter unless it was
  the job's check. A leased worker may now run it, held to the write paths under `rw`,
  as in `magus run format:rw . -- a.go`. A refusal names that run only when the
  target's ops take forwarded files through `path_scope`.
