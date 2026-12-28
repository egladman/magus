### Changed

- **Breaking: the Claude Code marketplace is now a local installation.**
  Build and bootstrap skip the optional mod. For its status line, `/magus`
  pane and prompt-cache warnings, replace the GitHub marketplace registration
  with `magus agent harness install --id claude-code-mod`, then run
  `claude plugin marketplace add . --scope local` and
  `claude plugin install magus@magus --scope local`.
