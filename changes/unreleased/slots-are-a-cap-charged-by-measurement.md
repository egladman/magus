### Changed

- **Breaking: a target's `slots` is a cap, and admission charges what its runs measured.**
  A capped target claims its measured width, never above the cap. An undeclared one is
  never charged below what its runs used. `magus doctor` gains `slots-declarations`
  (MGS1085). Delete a `slots` that only matched the measurement.
