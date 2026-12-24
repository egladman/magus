### Changed

- **Breaking: clikit's `command.Command` declares a closed group with `Closed`.** A
  command whose children are the only words it takes sets `Closed: true`, and
  `command.Resolve` refuses any other word under it. Before, the guard read a closed
  group from a `<a|b>` alternation in `Usage`; that text no longer decides anything.
  `Execute` now refuses an operand no child names under a `Closed` command that has a
  `Run`, where it used to pass the word to `Run`.
- **`command.Resolve` is the one walk of a command line over a clikit tree.** `Execute`
  dispatches through it, and the guard's unknown-command check calls it in place of its
  own copy.
