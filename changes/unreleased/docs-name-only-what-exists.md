### Added

- **The conventions lint denies a docs page that names something that does not exist.**
  That covers a repository path, a `magus <cmd>` command, a diagnostic code and a
  `magus.yaml` key. It reports the page, the line and the nearest real name.
  `docs/analyzers.yaml` holds the exemptions and a falling baseline of the dead
  references pages already hold. A doc node in the graph lists them as `unknown_refs`.
