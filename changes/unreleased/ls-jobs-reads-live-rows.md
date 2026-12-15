### Changed

- **`magus ls jobs` no longer reads ended jobs.** The store filters them out, the notice
  says they were not read, and it no longer counts them. An ended job's unmerged work
  prints only with `--all`. `jobs.Store.Report` takes `job.IncludingEnded()` to read
  every row.
