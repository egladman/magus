### Changed

- **A guard check answers within its harness's declared hook timeout, less 1.5s.** When
  time runs out a write, spawn or state-changing command is denied and a read goes
  through with a note. A dry run gets two minutes. The next check reports ones the host
  abandoned (`guard-unfinished`).
- **The guard waits 180 seconds before a tool call.** Claude Code and Cursor allow 180
  seconds, not 60, for that check and the spawn check, so a push on a busy machine is
  judged, not refused. Run `magus agent harness install` to update.
