### Fixed

- **A job may format the files it wrote.** The guard refused a formatter unless it was
  the job's check. A leased worker may now run one, a target whose ops take forwarded
  files through `path_scope`, held to its write paths under `rw`, as in
  `magus run format:rw . -- a.go`.
