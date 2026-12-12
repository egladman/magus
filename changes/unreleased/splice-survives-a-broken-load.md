### Fixed

- **Splice can fix a workspace that does not load.** One bad magusfile edit used to refuse
  every splice edit, the fix included. Splice now writes the files the load reads, and
  refuses any other path with the file and line to fix first.
  See [fixing a tree that does not load](docs/reference/guard-command.md#fixing-a-tree-that-does-not-load).
