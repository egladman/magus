### Changed

- **A check the remote CI runs is shown, not permitted.** When `ci.remote_gate` names an
  owner, a gate the owner runs raises no MGS3045 and a dry run lists it. Lint stays the
  worker's. A record that still carries a deviation for an owned gate is refused with a fix
  line saying to delete it.
