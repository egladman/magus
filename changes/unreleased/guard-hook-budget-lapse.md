### Changed

- **Breaking: the guard's hook budget is the host's declared hook timeout, and every
  lapse is refused as not judged.** Claude Code and Cursor declare 60s on judging hooks;
  a host that declares none gets the dry-run budget. A judgment that runs out denies with
  rule `guard-unfinished` and names the `magus shell --dry-run` line that finishes it.
