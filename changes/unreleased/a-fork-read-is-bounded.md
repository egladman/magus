### Fixed

- **A fork no longer times out on a store of ended jobs.** The read of finished work
  cost a git process per pair of waiting heads; it now costs one per head and is bounded
  at 20s. A row it did not reach is named as unread, never counted as placed.
