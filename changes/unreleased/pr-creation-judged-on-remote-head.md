### Fixed

- **`gh pr create --head <branch>` is judged at the commit the remote holds.** When a
  remote-tracking ref names the branch, `req.push` reads that commit, not a stale local
  branch. Disagreeing remotes, or a local branch shadowing the ref, leave it unknown. No
  fetch runs, so the ref can lag. A driver without remote-tracking refs still judges the
  local revision.
