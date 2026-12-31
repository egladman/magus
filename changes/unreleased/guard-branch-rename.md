### Fixed

- **The guard lets an agent rename a branch with `git branch -m`.** It refused the command
  as unclassified, though its own branch-name denial hands it out. A forced rename (`-M`)
  is still refused, and so is any rename by a worker.
