### Fixed

- **Session replay keeps requests closed when one process opens and closes them in the
  same millisecond.** Magus now pads the counter in new invocation IDs so replay keeps
  those events in order when the counter gains a digit.
