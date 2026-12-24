### Fixed

- **A fork's derived lint postcondition names only the files that lint reads.** A project
  below the root is handed the files it owns that its lint sources match, never its
  magusfile or a nested project's files. A project left with none gets no lint
  postcondition, and the fork says so.
