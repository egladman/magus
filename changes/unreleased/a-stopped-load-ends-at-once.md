### Fixed

- **One SIGTERM or Ctrl+C now stops a command that is still loading the workspace.** `magus ls`
  and other read commands ran on until every magusfile had been evaluated, so a program that
  gave up on them left them running.
