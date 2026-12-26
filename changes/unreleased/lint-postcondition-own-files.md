### Fixed

- **A lint postcondition is forked and graded over only the files that lint reads.** These
  are written files its declared inputs match, or project sources when none are declared. A
  nested project's lint takes files it reads. The fork says what it omits and why. Without the
  workspace, lint covers every changed file under its project and says so.
