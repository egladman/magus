### Changed

- **Breaking: the "go" spell runs every op with GOWORK=off.** A go.work file, or an
  exported GOWORK, no longer joins modules for an op. Modules that use each other need
  local replace lines, which this repository now keeps as its only committed join:
  go.work and go.work.sum are ignored. GOWORK also keys the build, test, vet, fuzz
  and lint ops.
