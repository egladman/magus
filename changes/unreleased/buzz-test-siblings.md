### Added

- `magus buzz --check` and `magus buzz -t` let `file_test.buzz` call private
  helpers in `file.buzz` when both declare the same namespace. Importing
  `file.buzz` explicitly keeps the test limited to its exports.
