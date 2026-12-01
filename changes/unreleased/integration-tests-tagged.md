### Added

- **`test:integration` includes `TestIntegration*` tests behind `//go:build integration`.** The pull request workflow and merge queue run them as part of the normal test suite.
- **`testpair` holds integration tests to their tag.** A function or suite method named
  `TestIntegration*` in a file without the tag is reported, and so is any other top-level
  test in a file behind it. A tagged `X_integration_test.go` pairs with `X.go`.
