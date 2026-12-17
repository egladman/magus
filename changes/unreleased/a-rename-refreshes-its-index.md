### Fixed

- **A rename refreshes its stale index, and its refusal names what changed.**
  `magus refs <symbol> --rename <new> --refresh` now refreshes the symbol indexes before
  it grades the rename, as a plain `--refresh` read does. A rename refused for a stale
  index lists the files changed since that index was built.
