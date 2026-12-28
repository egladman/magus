### Fixed

- **A migrated job store keeps its file mode.** Only builds from `main` had the bug: a
  migration left the private `jobs.jsonl` readable by other users. `chmod 600` on
  `jobs.jsonl`, under magus's state directory, fixes a file already changed.
