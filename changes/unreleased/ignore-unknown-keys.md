### Added

- **`--ignore-unknown-keys` loads a magus.yaml a newer magus wrote.** With the flag, or
  `MAGUS_IGNORE_UNKNOWN_KEYS=1`, each unknown key is skipped and warned about once. Strict
  stays the default; a bad value or a `user:` key in a repository still stops the load.
  [MGS1040](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1040/) now names the
  magus build that read the file.
