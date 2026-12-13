### Changed

- **GitHub Actions debug reruns include magus debug logs.** Setup, workflow steps
  and merge queue hooks write diagnostics to stderr in JSON by default, so a
  multiline argument stays in one log record.
