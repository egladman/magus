### Fixed

- **CI's coverage job replays the shards' test runs instead of repeating them.**
  `race-test` now writes a Go coverage profile, and `coverage-measure` merges it
  with the CLI suite's. Run it with `gha,integration` to share CI's cache entries.
