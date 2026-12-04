### Changed

- **A push whose changed files no passing run read is refused, as `gh pr create` is.**
  push-unverified refused a ready pull request but only advised on the push that carried
  the same commit. A run over uncommitted edits now counts for a commit when its cache key
  recorded the bytes that commit holds, whatever the file's dates say.
