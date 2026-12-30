### Changed

- **Go lint now runs workspace checks through the native analyzer runner.**
  The runner reads each project's `analyzers.yaml`. The installed golangci-lint
  runs stock checks. This removes the `custom-gcl` target from `libs/proofread`
  and both Go plugin packages.
