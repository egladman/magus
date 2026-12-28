### Changed

- **Breaking: the worktree bootstrap takes a job on a diverged base.**
  `bootstrap-worktree.buzz` prints the base and the checkpoint instead of
  refusing; `job exec` records the verdict.
- **Breaking: `bootstrap-checkout.buzz` builds a dirty tree.** It builds through
  `go-relink`, installs no harness in that step and prints how many uncommitted
  changes the binary carries. `--onto` still refuses a dirty tree.
- **The Go input digest covers the toolchain.** Go version, target, CPU tuning,
  `GOFLAGS`, `GOEXPERIMENT` and `CGO_ENABLED` count, so each existing `./magus`
  mismatches once and is rebuilt once.
