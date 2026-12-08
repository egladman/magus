### Added

- **`magus queue gate` and `magus queue validate` take a repeatable `--setup`.** Each
  runs in order in the gate's box before the gate command, so CI installs there what a
  fresh checkout lacks; a failing step fails the gate by name. `queue gate --stdin-file`
  hands a file, such as a saved shard plan, to the gate command's stdin.
