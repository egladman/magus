### Fixed

- **A judge that cannot load the tree names a route for a publish.** The refusal of a `git push`
  of a full commit id, or of `gh pr create --head`, gives the same line run from a job checkout
  whose pinned `./magus` loads its tree. With no such checkout it says that none stands.
