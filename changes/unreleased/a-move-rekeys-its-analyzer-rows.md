### Fixed

- **A job that moves or deletes a file may fix that file's analyzer rows.** A change to a
  project's `analyzers.yaml` passes the leased write and both `job wait` checks when it only
  re-keys the row of a file the job's diff moved, or drops the row of a file it deleted. Any
  other change there is refused, and the refusal names the rows the diff lets the job touch.
  The file stays out of every job's write paths.
