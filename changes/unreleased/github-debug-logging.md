### Changed

- GitHub Actions reruns with debug logging enabled now include magus debug records
  from setup, workflow steps and merge queue hooks. Diagnostics go to stderr in
  JSON by default so multi-line arguments stay within one log record.
