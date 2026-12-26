### Fixed

- **A job with no checkout is judged where it was forked.** A session binary that
  could not load the job's authority refused every call its holder made. The hook now
  hands the call to the `./magus` of the checkout the job was forked in while a
  live job pins it. Otherwise the denial names
  `magus job fork <job> --checkout <dir>`.
