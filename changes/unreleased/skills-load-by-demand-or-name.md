### Changed

- **Breaking: no host offers an installed magus skill to the model on its own.**
  Install writes `disable-model-invocation: true` into each skill's front matter for
  Claude Code, OpenCode and Cursor, and `agents/openai.yaml` with
  `policy.allow_implicit_invocation: false` for Codex. A skill loads when a guard demand
  names it or a person opens it by name. Reinstall your skills.
- **Harness spells declare those switches.** `HarnessSkills` gains `frontmatter` and
  `files`; install writes the union over every harness spell the binary embeds, and two
  spells giving one key different values fail the install.
- **`magus doctor` reports an installed skill missing a switch.** The `agent-skills`
  check names the missing key or file and the reinstall that restores it.
