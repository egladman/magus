### Changed

- **A check the remote CI runs is shown, not permitted.** When `ci.remote_gate` names an
  owner, a gate over a job's write paths that the owner runs (`race-test .`, `test .`,
  `security .`) raises no MGS3045. A dry run lists it as `github-actions runs it: test .`.
  Lint stays the worker's: only a postcondition naming it meets it. With no owner declared,
  MGS3045 stays a problem and its hint names the postcondition alone. A record that still
  carries a deviation for an owned gate is refused with a fix line saying to delete it.
