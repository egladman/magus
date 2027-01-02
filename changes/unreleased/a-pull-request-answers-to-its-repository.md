### Fixed

- **A pull request that names a repository its checkout is not a clone of is refused.** Run
  it from a checkout of that repository.
- **A worker keeps its lease when its host's directory moves into another repository.** The
  lease was looked up in that repository, so the worker was judged as holding none.
- **`gh pr create --head <branch>` needs a gate at that branch's commit.** `push-unverified`
  read the commit checked out instead, so an unchecked branch could pass and a checked one
  could be refused. A branch this checkout cannot resolve is refused: fetch it first. So
  is one opened after a push of another branch on the same line.
