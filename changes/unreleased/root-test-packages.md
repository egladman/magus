### Changed

- **GitHub Actions can schedule the CLI, race-enabled and Buzz tests separately.**
  The planner places each suite using the same target declarations it uses for
  every language. Local test and coverage commands still run the full suite.
