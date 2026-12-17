### Fixed

- **A cancelled target is never recorded as passed.** The session store now
  records it as `cancelled`, so the push check and owed checks no longer count a cancelled
  run as a verified file.
