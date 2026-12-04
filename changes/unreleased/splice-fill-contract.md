### Added

- **splice plans report moves, removals, pruned directories and kept files.** A
  `splice\Plan` carries `moves`, `removes`, `pruned` and `kept`, and each file it writes
  carries the `mode` its creation set. Moves, pruning and kept files stay empty until
  their kinds are built; `removes` lists every file the plan removes.
