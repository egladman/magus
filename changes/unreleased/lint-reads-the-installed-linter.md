### Changed

- **Breaking: in this repo, `magus run install .` links `.magus/custom-gcl`, and no lint does.**
  The root `install-linter` and `project-analyzer-check` targets are gone. Each project's
  `lint` and `golangci-lint` run the linked binary and refuse with `magus run install .`
  when it is missing or stale. Run it once per checkout and after a linter source moves.
