### Fixed

- **A guard load failure is told once a session.** The notice now names the judging binary,
  prints the error once, then shortens to a line pointing at the first notice. A current
  `./magus` is told so and is no longer sent to the main session.
