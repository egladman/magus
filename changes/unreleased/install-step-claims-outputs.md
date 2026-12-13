### Fixed

- **A dependency install is no longer blamed (MGS4011) for a file another target declares.**
  The cache now holds the workspace's declared outputs, nested project dirs and write
  paths, so a peer restoring its output beside an install no longer fails it. A file no
  target declares is still refused, and no cache key moves.
