### Added

- **`integration-test` runs the `TestIntegration*` tests behind `//go:build integration`.**
  It races them and writes `.magus/integration-coverage.out`, and `ci` needs it beside
  `test`, so the planner can give it a shard of its own.
- **`testpair` holds integration tests to their tag.** A function or suite method named
  `TestIntegration*` in a file without the tag is reported, and so is any other top-level
  test in a file behind it. A tagged `X_integration_test.go` pairs with `X.go`.

### Changed

- **The default `test` target no longer runs `TestIntegration*`.** The thirteen such tests
  moved into `_integration_test.go` files behind the tag; run them with
  `magus run integration-test`.
