### Changed

- **The hook glue no longer falls back to the ./magus of the checkout a call runs in.**
  When the session's binary cannot load the tree, the glue tries the checkouts above it,
  then `__MAGUS_BIN` and PATH; a cd never reaches a planted ./magus. A session whose
  own binary is stale is refused until its repair line runs.
