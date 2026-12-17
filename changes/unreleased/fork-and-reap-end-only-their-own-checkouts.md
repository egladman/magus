### Fixed

- **`job fork` and `job reap` end only the checkouts they name.** Each used to load the
  workspace of every ended job's checkout on the machine, which took minutes. `job prune`
  still sweeps them all. A checkout that will not load is kept and named once with its
  load error.
