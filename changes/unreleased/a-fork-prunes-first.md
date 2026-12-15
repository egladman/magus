### Changed

- **A top-level `magus job fork` ends the jobs nobody is working before it adds one.** It
  runs what `magus job prune` runs and prints each job it ended. A prune that refuses says
  why and the fork goes on. A bound worker's fork prunes nothing.
