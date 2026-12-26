### Fixed

- **A job can delete what its `paths.remove` names.** `splice\remove`, `splice\move`,
  `fs.remove`, `fs.removeAll` and `fs.rename` take a held path away. Editing a file there
  or adding one is still refused.
