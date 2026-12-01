### Added

- **`user.guard_policy`: your own guard rules.** The key in your user-level
  `magus.yaml` names a Buzz module registering `magus\guard.command`, `spawn`,
  `write` and `stop` rules, applied by `magus shell` in every
  workspace. They only add to the built-in and workspace rules, and report as
  `user:<name>`. A module that does not load refuses each call with the line
  that stops applying it.
