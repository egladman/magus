### Added

- **The `integration` and `e2e` test kinds.** `magus run test:integration`,
  `test:e2e` or `test:integration,e2e` widens a test target by kind. The go spell
  joins the kinds and a caller's tags into one `-tags` list. A plain `pytest` now
  deselects both markers, and each kind's charm includes its tests again.
- **Breaking: the `integration-test` target is gone.** The `integration` charm on
  `test` replaces it: run `magus run test:integration`, and CI asks for
  `ci:gha,integration`.
