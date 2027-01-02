### Added

- **`testdata-holds-no-code` refuses source files under a `testdata/` folder.** It joins
  the `magus/analyzer/*` catalog. A project that reads code as its input names the folder,
  the extensions and a reason in its own `analyzers.yaml`; with no entry it gets none.
