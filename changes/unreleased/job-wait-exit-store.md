### Changed

- **A leased read-only worker can file a clean result.** The job waits for
  the orchestrator to verify it with `magus job reap`. An unbound caller can
  still finish a read-only job on submission when it has no check,
  postcondition or unresolved risk.
