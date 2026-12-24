### Fixed

- **A lint postcondition is forked and graded over only the files that lint reads.** Those
  are the written files its declared inputs match, or its project's sources when it declares
  none. Below the root, a nested project whose own lint reads a file takes it. The fork says
  how many written files it left out and why. Without the workspace, a lint answers for every
  changed file under its project, and the grade says so.
