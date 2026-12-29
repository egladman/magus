### Added

- **Buzz tests can call private helpers in a sibling file.** When both files
  declare the same namespace, `magus buzz --check` and `magus buzz -t` let
  `file_test.buzz` call private helpers in `file.buzz`. Importing
  `file.buzz` explicitly keeps the test limited to its exports.
