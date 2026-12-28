### Changed

- **Breaking: a contract mismatch alone no longer refuses a change.** The guard
  refused every changing shell line when the binary's contract differed from the
  tree's, even while the binary loaded that tree. It now refuses only when the
  policy fails to load. The job store still refuses such a binary's writes.
