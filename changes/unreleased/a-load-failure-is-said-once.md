### Fixed

- **A guard load failure is told once a session.** The notice that a magusfile failed to load named
  its error three times and repeated on every call. It now names the judging binary and prints the
  error once for both sides, then shortens to a line pointing at the first notice. A current
  `./magus` is told so, and is no longer sent to the main session. The judge note is said once too.
