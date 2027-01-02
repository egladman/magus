### Fixed

- **A pull request that names a repository its checkout is not a clone of is refused.** Run
  it from a checkout of that repository.
- **A worker keeps its lease when its host's directory moves into another repository.** The
  lease was looked up in that repository, so the worker was judged as holding none.
