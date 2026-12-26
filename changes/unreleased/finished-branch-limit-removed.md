### Removed

- **A fork is no longer refused for finished branches waiting off the base.** This
  repository's spawn policy drops `finishedBranchLimit` and the refusal that read it. Ending a
  job now pins and places its work instead, so a waiting branch loses nothing.
