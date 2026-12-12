### Fixed

- **Splice can fix a workspace that does not load.** One bad edit to a magusfile, or to a
  file it imports, used to refuse every splice edit, the fix included. Splice now writes the
  files the load reads, and refuses any other path with the file and line to fix first. The
  commit and `policy-unloaded` refusals name the same file and line.
  ([guard command](docs/reference/guard-command.md#fixing-a-tree-that-does-not-load))
