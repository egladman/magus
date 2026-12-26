### Changed

- **A checkout removal is judged by the reached rule.** The guard now permits
  `git worktree remove` or `prune` when merging the commits onto your HEAD changes
  nothing, or one commit there reads as their tip. The Go `LandingReporter`
  interface is gone. Paths with edge whitespace are now compared by exact name.
