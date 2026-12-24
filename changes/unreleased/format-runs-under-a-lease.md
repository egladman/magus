### Fixed

- **A job may format the files it wrote.** A formatter declares its files as updates,
  so the guard refused it unless it was the job's check. A leased worker may now run it,
  held to the write paths under `rw`, as in `magus run format:rw . -- a.go`.
