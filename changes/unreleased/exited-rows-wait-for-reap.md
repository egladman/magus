### Fixed

- **An exited job waits for its reap.** Prune, and so every top-level fork, keeps an
  exited job until it sits idle for `jobs.stale_after`, and says why; naming it still
  ends it. A checkout moves aside before its registration goes, so a failed removal
  never leaves a dangling `.git`, and a checkout a magus run holds is kept, naming the run.
