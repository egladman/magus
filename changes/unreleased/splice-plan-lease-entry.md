### Fixed

- **Splice previews preserve a one-write lease entry.** Applying the edit checks
  the current lease. If two writers try to use the entry, only one can spend it.
