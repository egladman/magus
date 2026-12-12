### Fixed

- **A dependency install is no longer blamed (MGS4011) for a file another target declares.**
  The install step now carries the same declared outputs, nested project dirs and write
  paths as any other step, so a peer restoring its output beside an install no longer
  fails it. A file no target declares is still refused, and no cache key moves.
