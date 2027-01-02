### Changed

- **Breaking: a workspace's `magus\guard.command` and `magus\guard.write` no longer judge
  calls into other repositories.** Move a rule that must follow your sessions to
  `magus\guard.session`. Until then it is silent there, and the guard says so once per
  session.
- **Breaking: a commit, push, pull request or file write into another repository is judged
  by that repository's rules.** List it under `user.knowledge_workspaces` first. An unlisted
  one with a magusfile, one that does not load, or one your magus version does not meet
  refuses the call.
- **Breaking: a version control change or pull request whose directory only running the line
  reveals is refused.** That covers a merge or `git add` as well as a commit; a fetch
  passes. Spell the
  directory as a literal path. `~/` and `$HOME/` are read. A workspace sets it as
  `change-unplaced`.
