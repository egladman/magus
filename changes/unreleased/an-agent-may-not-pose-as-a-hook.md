### Added

- **The `hook-impersonation` guard rule refuses an agent that poses as a host's hook.** An
  agent may not pipe a call to `magus shell`, name its caller with a flag, or run a
  harness glue script. `magus shell '<command>'` and every `--dry-run` stay allowed.
