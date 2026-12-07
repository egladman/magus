### Changed

- **`magus job apply` grades every postcondition check it adds to a live job.** A check the job did not already carry is held to the guard as a forked one is, so a `needs_approval` target cannot enter a row through apply; a check the row already held is not graded again.
