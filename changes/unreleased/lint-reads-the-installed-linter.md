### Changed

- **Breaking: in this repo, `magus run install .` links `gen/custom-gcl/custom-gcl`, and no lint does.**
  The root `install-linter` and `project-analyzer-check` targets are gone. Each project's
  `lint` and `golangci-lint` run the linked binary and refuse with `magus run install .`
  when it is missing or stale. The install relinks the binary only when the linter
  sources moved.
