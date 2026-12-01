### Changed

- **`MAGUS_IGNORE_UNKNOWN_KEYS=1` also unblocks the guard.** A magus older than its
  `magus.yaml` refused every hook call; with the variable set where the agent host runs,
  the guard judges with the keys it knows and names each skipped key on its stderr. A bad
  value, a `user:` key in a repository or a parse error still refuses.
  [MGS1040](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1040/).
