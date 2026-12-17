### Changed

- **A lint narrowed to files skips the three workspace statistics.** `magus run lint . -- <files>`
  declines new-names-follow-the-workspace-convention, file-name-words-tell-siblings-apart and
  code-follows-mined-precedents, and prints each with its reason before the findings. They judge a
  majority over the workspace, so only the whole lint, which CI runs, can.
