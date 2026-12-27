### Changed

- **Breaking: the worktree bootstrap takes a job on a diverged base.**
  `bootstrap-worktree.buzz` prints the base and the checkpoint instead of
  refusing; `job exec` records the verdict.
