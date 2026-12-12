### Fixed

- **A committed workspace script runs unjudged from a job checkout.** `magus buzz` over a
  script tracked and unchanged in another checkout of the session's repository, such as
  a job's worktree, is no longer read and refused. Another repository's script still is.
