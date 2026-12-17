### Fixed

- **`job fork` and `job reap` end only the checkouts they name.** A fork ends the
  checkouts of the rows its prune just ended, and a reap the reaped job's, where each
  before loaded the workspace of every ended job's checkout on the machine and took
  minutes. `job prune` still sweeps them all. A checkout that will not load is kept,
  named once with its load error and the command that removes it by hand.
