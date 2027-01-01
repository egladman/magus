### Fixed

- **A pull request opened in another repository answers to that repository's policy.** From
  a session in one workspace, `cd <other> && gh pr create --repo <name>` was held to the
  session's house style alone. Now the other repository's command rule judges it, and a
  workspace that does not load refuses it. A rule reads the other root in
  `req.otherWorkspace`.
- **A pull request whose branch is not here names the way out.** The refusal says to run it
  from a checkout of the repository `--repo` names.
