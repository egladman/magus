### Fixed

- **A committed Buzz script passes in a job's worktree.** A worker running an unedited, tracked script from a linked worktree is no longer refused for a computed argv, as a script in the repository already is. An edited or untracked script there stays refused.
