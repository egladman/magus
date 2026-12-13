### Fixed

- **A leased checkout merges main without a fast-forward.** A worker's merge of its
  base, an integrator's merge of a branch it integrates, and `git merge --continue` are
  graded by `lease-vcs` instead of refused MGS3067. An unleased session is still refused.
