### Added

- **A clikit `command.Command` declares a closed group with `Closed`.** Its children are
  the only words it takes. `command.Resolve` refuses any other word, `Execute` refuses one
  even when the command has a `Run`, and `Check` holds a `Usage` `<a|b>` alternation to
  exactly the children.
- **`command.Resolve` walks a command line over a clikit tree.** magus's dispatch and its
  guard both call it. The guard used to read a `Usage` alternation as a closed group.
