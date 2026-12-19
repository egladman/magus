### Fixed

- **The checkout bootstrap commits the declared outputs its own build regenerated.** A branch
  holding a stale generated output could not be forked or merged anywhere. The bootstrap now
  commits exactly those outputs on the checkout's own branch, never the default one, rebuilds
  once and says what it committed. Any other changed path still refuses.
