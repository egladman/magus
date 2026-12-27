### Fixed

- **`magus job fork` judges again when a related row moves while it works.** The fork used
  to refuse with "fork it again" and discard the checkout it had built. It now checks the
  rows as they stand, up to three rounds, and says which row moved and in which round. A
  problem found on the way refuses the fork and names it. The fork still refuses when its
  own row moved.
