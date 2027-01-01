### Added

- **`magus\guard.session` judges this workspace's sessions in every repository.** One rule
  sees each command and each file write. Put who may act there, and house style in
  `magus\guard.command` and `magus\guard.write`.
- **Only a person changes `user.` settings.** `consent-is-a-persons` refuses an agent
  that writes, moves or links that file, from a tool, a shell line or a Buzz program, in
  every role.

### Changed

- **Breaking: a workspace's `magus\guard.command` and `magus\guard.write` no longer judge
  calls into other repositories.** Move a rule that must follow your sessions to
  `magus\guard.session`. Until then it is silent there, and the guard says so once per
  session.
- **Breaking: a commit, push, pull request or file write into another repository is judged
  by that repository's rules.** List it under `user.knowledge_workspaces` first. An unlisted
  one with a magusfile, one that does not load, or one your magus version does not meet
  refuses the call.

### Fixed

- **A pull request that names a repository its checkout is not a clone of is refused.** Run
  it from a checkout of that repository.
