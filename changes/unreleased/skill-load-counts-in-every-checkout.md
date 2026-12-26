### Fixed

- **A skill load counts in every checkout of the repository.** The guard marked it under
  the checkout's cache directory, so an agent that moved to another worktree was told to
  load a skill it already held. The markers now sit in the repository's state directory.
