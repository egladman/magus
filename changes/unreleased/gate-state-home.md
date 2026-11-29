### Fixed

- **A nested magus under a sandbox keeps its own state.** A magus started by
  `magus\cmd` under a sandbox on a Linux host could neither open its sealing key nor
  write its session store or guard policy snapshot, and no broker could bind beside it:
  its policy granted the cache and store but never magus's state or socket directory.
  The nested magus process alone now gets read and write on both. Its own Buzz and the
  steps it runs are still denied them.
