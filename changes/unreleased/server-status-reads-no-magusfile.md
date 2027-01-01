### Changed

- **`magus server status` no longer evaluates your magusfiles.** It opened the whole workspace
  to list held locks, which took hundreds of megabytes in a large one. It now also lists the
  locks when a magusfile does not parse. `--symbols` still opens the workspace.
