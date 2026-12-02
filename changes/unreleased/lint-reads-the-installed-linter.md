### Changed

- **Breaking: in this repo, `magus run install .` links `.magus/custom-gcl`, and no lint does.**
  The root `install-linter` and `project-analyzer-check` targets are gone. The root `install`
  downloads the module, links the custom golangci-lint and parses the shared analyzer scripts.
  Every project's `lint` and `golangci-lint` only run the binary, and refuse with
  `magus run install .` when it is missing or was linked from other linter sources. Run it
  once per checkout and again after a linter source moves; `magus run install --all` covers it.
