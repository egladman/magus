### Changed

- **magus never refuses, holds or delays a message.** A message between any two
  sessions or agents passes. A rule that would refuse one lowers to advice carrying its
  reason, and a guard check out of time never holds one. The cold-continuation prompt is
  gone, with the `continue-once-` token `magus job grant` took.
- **A message to a session that holds a row resolves to that row.** A session another
  session started has no spawn record, so the guard finds its row by the session's
  binding, and a message to one whose row exited says so.
- **`stop-unfiled` judges any lease holder, not only a subagent.** A session that took
  a row with `job exec` is refused once when it stops with nothing filed. A stop that
  waits on its own `magus job exec --timeout` run passes with advice naming the run and
  its deadline, and the row is not stamped stopped.
