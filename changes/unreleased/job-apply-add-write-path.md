### Changed

- **Breaking: edit write permissions with `magus job write-paths <id>`.**
  Replace `job apply <id> --add-write-path` with `job write-paths <id> --add`
  and `job apply <id> --release-write-path` with `job write-paths <id> --remove`.
  Combine both flags to exchange paths in one update. Removing a path
  releases permission and leaves the file intact.
- **Worker briefs label the requested work as task.** Job records still use
  `agent.instructions`.
