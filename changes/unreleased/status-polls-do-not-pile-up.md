### Fixed

- **An idle Claude Code session no longer runs `magus server status` on a timer.** Each open
  session started about 270 an hour, and slow ones piled up. The mod now asks at session
  start, when `/magus` opens, after a magus command, and when a turn ends two minutes or more
  after the last check, one at a time.
