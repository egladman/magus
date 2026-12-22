### Added

- **Inspect memory with the standalone Scry command.** Run `scry ps` to list
  processes by footprint, then `scry show <pid>` for one process. Scry masks
  likely credentials, but other sensitive text can remain in arguments.
