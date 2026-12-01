### Added

- **`--ignore-unknown-keys` loads a magus.yaml a newer magus wrote.** With the flag, or
  `MAGUS_IGNORE_UNKNOWN_KEYS=1`, each key this magus does not know is skipped and
  warned about once, naming its file, line and key. Strict stays the default, and the
  flag loosens unknown keys only: a known key with a bad value, and a `user:` key in a
  repository, still stop the load. MGS1040 now names the magus build that read the
  file (version and commit) and lists the fixes.
  [MGS1040](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1040/).
