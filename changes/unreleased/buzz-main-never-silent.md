### Fixed

- **A namespaced script's unexported main now runs.** `magus buzz` used to exit 0 having
  called nothing; it calls that main, as upstream Buzz does. `--check` now prints the reason
  of an unterminated interpolation, not only its position.
