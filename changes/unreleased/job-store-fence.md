### Changed

- **Breaking: only a magus built on the base migrates the shared job store.** A binary
  not built on a clean commit the base contains is refused before anything is read or
  written: rebuild it from the base, or run it under its own `XDG_STATE_HOME`.
- **The job store names its writer.** Every write and migration stamps the writing
  magus's version and commit in the header, and a refusal of a newer or off-base store
  names the magus that wrote it last.
- **A job store whose header was lost is refused, not replayed.** A headerless file whose
  rows are enveloped is refused as damaged, naming the command that moves it aside.

### Fixed

- **An upgrade over a live job names the magus that finishes it.** A job store upgrade
  refused while a job is still running named "the original magus". It now names the
  build the store's header records as its last writer, by version and commit, with one
  line to get it: install that release, or run the workspace's `checkout.bootstrap`
  script at that commit. A header that records no writer says so.
- **A stale magus appends to no job log.** The contract check that refused a stale
  binary's row write now runs before every write to the job store, so recording an
  attempt, a grant, a revocation or a grade is refused too, with every file unchanged.
