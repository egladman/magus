### Added

- **The `magus-architecture-review` skill shows what each import of a Go package brings
  in.** `script/import_report.buzz -- <package>` prints one row per import: how many
  packages arrive only through it, how many of its names are used, and the only user.
  The counts are packages, not sizes.
