### Added

- **`stop-unpushed` refuses a root session's first stop on a revision no remote has.**
  It asks only when the checkout is clean, a remote is configured and the push rules
  would admit the revision. A lease holder and a subagent are never asked. The second
  stop passes. Set it to `advise` or `off` through `magus\guard.builtins`.
