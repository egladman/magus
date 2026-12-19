### Fixed

- **`merge-job-branches.buzz --apply` merges in place into the checked-out branch.** When
  `--into` is the branch this checkout has checked out and its tracked files are clean, no
  scratch worktree is made and earlier commits on the branch stay untouched. A dirty tree
  refuses naming its paths. A branch that exists but is not checked out names both routes.
