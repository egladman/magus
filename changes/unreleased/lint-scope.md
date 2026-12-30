### Fixed

- **Job commands agree on which files to lint.** `magus describe job` and Buzz now use
  the same inputs as `magus job exit`. The suggested command includes only the files
  the project's lint target reads.
