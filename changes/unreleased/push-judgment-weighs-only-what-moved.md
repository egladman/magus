### Fixed

- **A push is judged in seconds.** The read remembers each revision it found fully
  verified, so a later push weighs only the files changed since a proven ancestor. Runs are
  grouped by footprint, and git is asked only about the files still weighed. An unknown
  answer is never remembered, and a timeout still refuses.
