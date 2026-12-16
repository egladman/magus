### Fixed

- **A job may fix the analyzer rows of files it moved or deleted.** A change to a project's
  `analyzers.yaml` passes the leased write and `job wait` when it only re-keys the row of a
  moved file or drops the row of a deleted one. Any other change there is refused, naming
  the rows the job may touch.
