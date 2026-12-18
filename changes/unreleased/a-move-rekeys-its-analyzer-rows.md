### Fixed

- **A job may fix the path-keyed rows of files it moved or deleted.** The workspace declares
  such files under `jobs.path_keyed_files`, with a glob and whether row keys are relative to
  the `file` or the `workspace`. Re-keying a moved file's row or dropping a deleted one's
  passes; anything else is refused, naming the rows the job may touch.
