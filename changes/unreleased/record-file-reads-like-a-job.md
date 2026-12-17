### Added

- **A job record reads like a job.** `magus describe job --stdin < job.json` prints a
  record that was never forked the way a live job reads, then what a fork would refuse.
  A long path list shows five and a count. The guard refuses `jq`, `cat`, `grep` and a
  read tool over such a record, known by its content, and names that command.
