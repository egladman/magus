### Changed

- **The hook glue no longer falls back to the ./magus of the checkout a call runs in.**
  When the session's own binary cannot load the tree, the glue asks the checkouts above
  the session's, then `__MAGUS_BIN` and PATH. A cd or a workdir no longer reaches a
  planted ./magus, and another checkout's ./magus judges only when `magus shell` hands it
  the call behind its pin check. A session whose own binary is stale is refused until its
  repair line runs.
