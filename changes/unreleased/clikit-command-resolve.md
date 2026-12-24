### Changed

- **Breaking: a clikit `command.Command` declares a closed group with `Closed`.** A
  command whose children are the only words it takes sets `Closed: true`, and
  `command.Resolve` refuses any other word under it. The `<a|b>` alternation in `Usage` no
  longer decides anything. `Execute` refuses an operand no child names under a `Closed`
  command that has a `Run`.
- **`command.Resolve` is the one walk of a command line over a clikit tree.** `Execute`
  dispatches through it, and the unknown-command check in the guard calls it in place of
  its own copy.
