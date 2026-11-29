### Changed

- **A nested magus is handed what it needs, never magus's state.** Its parent hands
  down the broker policy it resolved, `--broker off` included, as `MAGUS_BROKER`,
  written over the child's own; a child the kernel confines gets `off`. A nested
  magus starts no broker, records no session, and is granted neither the state
  nor the socket directory.
