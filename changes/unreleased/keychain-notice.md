### Added

- **The person sees who asked before a call that may read the keychain.** Before an
  agent runs `gh`, `security`, `op` or a git fetch, pull, push, ls-remote or clone,
  the guard's verdict carries a `notice` naming the session, the job, the command and
  the tool the dialog will name. The hook glue shows it as the person's
  `systemMessage`; the decision and the agent's text are unchanged.
