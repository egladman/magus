### Fixed

- **A job may fix the path-keyed rows of files it moved or deleted.** The workspace declares
  such files under `jobs.path_keyed_files`, each with a glob and whether row keys are relative
  to the `file` or the `workspace`. A change there passes the leased write and `job wait` when
  it only re-keys the row of a moved file or drops the row of a deleted one. Anything else is
  refused, naming the rows the job may touch.
