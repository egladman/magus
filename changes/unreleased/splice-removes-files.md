### Added

- **Splice removes files.** `splice\remove(path)` and an empty `remove` block delete a
  file under the same lease and edit grading as any other write, and a failed apply
  restores it. An agent the guard refuses an `rm` now has a route through splice.
