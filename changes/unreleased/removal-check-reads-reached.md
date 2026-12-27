### Changed

- **A checkout removal is judged by the reached rule.** The guard now permits
  `git worktree remove` or `prune` when merging the commits onto your HEAD changes
  nothing, or one commit there reads as their tip. The Go `LandingReporter`
  interface is gone. Paths with edge whitespace are now compared by exact name.
- **Removal checks and capture pruning cover more backends.** `rm -r` judges jj
  workspaces and refuses an hg share, which hg cannot list. Preserved captures
  are pruned on hg as on git; sl and jj say why they cannot.
- **Breaking: `types.LandingReporter` and `UnlandedPaths` are removed.** Callers use `vcs.Reached`. On hg, sl and jj, a job no rule can prove now reads as unread, not unmerged with a count.

