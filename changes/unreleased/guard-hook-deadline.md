### Changed

- **A guard check answers within its harness's declared hook timeout, less 1.5s.** When
  time runs out a write, spawn or state-changing command is denied and a read goes
  through with a note. A dry run gets two minutes. The next check reports ones the host
  abandoned (`guard-unfinished`).
