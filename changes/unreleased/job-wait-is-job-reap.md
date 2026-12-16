### Changed

- **Breaking: `magus job wait` is now `magus job reap`.** The command collects and grades the
  result a job was exited with and never waits for anything. There is no alias: a script,
  brief or hook naming `job wait` fails with the usage error.
