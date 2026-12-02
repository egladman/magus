### Changed

- **Breaking: the pytest op's `-m` replaces one in pytest's `addopts`.** pytest
  keeps only the last `-m`, so the op's test kind filter drops a marker expression
  a project configured for pytest. Pass it to the op instead
  (`magus run test -- -m "not slow"`), and the runner joins it into
  `(not integration) and (not e2e) and (not slow)`.
