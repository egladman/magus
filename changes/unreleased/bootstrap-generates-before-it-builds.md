### Fixed

- **Bootstrap generates the contract files before it builds.** `bootstrap-checkout.buzz` and
  `bootstrap-worktree.buzz` (`--into` and `--build-from`) run the `//go:generate` lines first, so
  the binary embeds the load contract the tree ends with and no longer reads `-dirty` against
  files its own generators rewrote. `bootstrap-checkout.buzz` also declares the `--recover`
  situation, so the guard names that line.
