### Changed

- **Breaking**. The root Claude Code marketplace is now a local installation.
  Replace `claude plugin marketplace add egladman/magus` with
  `magus agent harness install --id claude-code-mod` followed by
  `claude plugin marketplace add . --scope local`. The default build and
  bootstrap leave the mod out.

### Added

- **A Claude Code mod.**
  `claude plugin install magus@magus --scope local` adds a status line and band
  naming magus problems, a `/magus` pane of jobs, runs and subagents read over the
  daemon's Connect API, and prompt-cache expiry warnings priced from an editable rates
  table.
