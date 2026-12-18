### Fixed

- **A failed fork keeps a branch holding work nothing else reaches.** Removing the checkout of a
  fork that failed deleted its branch whenever it sat at the fork's base, even when only that
  branch reached the commit. It now deletes the branch only while another branch, tag or
  remote reaches the commit.
