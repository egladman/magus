### Fixed

- **A lint postcondition is forked and graded over only the files that lint reads.** A
  project below the root answers for the files it owns that its lint sources match, never
  its magusfile or a nested project's files. A project left with none gets no lint
  postcondition and no unrun lint gate, and the fork says so.
