### Fixed

- **A job that deletes a package no longer owes a test or lint over it.** `job fork` reads
  the row's own `paths` postconditions that expect absent. It derives no lint over a file
  they cover and no test over a package whose every file they cover, and notes the
  postcondition that said so.
