### Fixed

- **The guard ignores a legacy `guard-policy.json`.** An old policy memo left in the cache dir
  by rc.1 to rc.3 no longer makes the guard rerun its policy on every call and log MGS3049 twice.
  The guard reads only `guard-policy.jsonl` and leaves the old file on disk.
