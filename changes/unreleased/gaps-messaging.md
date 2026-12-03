### Changed

- **magus never refuses, holds or delays a message.** A message between any two
  sessions or agents, in either direction, passes. A rule that would refuse one is
  lowered to advice that carries its reason, and a guard check that runs out of time
  never holds one. A message is data: the receiver's own guard judges what it then
  does.
- **A message to a session that holds a row resolves to that row.** A session another
  session started has no spawn record, so the guard finds its row by the session's
  binding, and a message to one whose row exited says so.
- **`stop-unfiled` judges any lease holder, not only a subagent.** A session that took
  a row with `job exec` is refused once when it stops with nothing filed. A stop that
  waits on its own `magus job exec --timeout` run passes with advice naming the run and
  its deadline, and the row is not stamped stopped.

### Removed

- **The cold-continuation prompt.** A message to a worker whose cache warmth or cost
  was unknown asked for approval, and a leased worker's message was refused. Both are
  gone, with the `continue-once-` approval token `magus job grant` took.
