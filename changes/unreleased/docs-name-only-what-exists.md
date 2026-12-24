### Added

- **The conventions lint denies a docs page naming something that does not exist:**
  a repository path, `magus <cmd>` command, diagnostic code or `magus.yaml` key.
  It reports page, line and nearest real name. `docs/analyzers.yaml` holds
  exemptions and a falling baseline of existing dead references; a doc's graph node
  lists them as `unknown_ref.N`.
