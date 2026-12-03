### Changed

- **Guard rule `agent-set-aside` refuses an agent's set-aside apply.** An agent's
  `magus job apply` whose record carries `left_unmerged` is denied, naming the apply a
  person runs; so is one whose record the guard cannot read. A person's apply at a
  terminal settles the row and disposes its attention request.
- **A stale change list refuses a fork past the place limit with the command that
  reads it again.** Unread rows print as a count and `./magus job fork --stdin --dry-run`
  instead of one repair line each.
