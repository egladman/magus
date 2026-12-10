### Fixed

- **`gh pr create --head <branch>` is judged at the commit the remote holds.** When a
  remote-tracking ref names the branch, `req.push` reads that commit, not a stale local
  branch. Remotes that disagree leave it unknown. No fetch runs, so the ref can lag.
