### Fixed

- **A run a signal stopped records how it ended.** Its journal now closes with a
  `cancelled` line naming the signal, where a stop read like a crash. `job exec` notes
  the end when cancelled or when a signal kills its command. SIGKILL still leaves no
  record.
