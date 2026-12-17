### Fixed

- **A push is judged in seconds, not past the guard's deadline.** The read of a push now
  remembers each revision it found fully verified, and a later push weighs only the files
  changed since a proven ancestor. It groups the recorded runs by footprint, so a file is
  matched once per footprint instead of once per run, and asks git about the files still
  weighed rather than the whole branch. An unknown answer is never remembered, and a
  timeout still refuses. Measurements: owed.
