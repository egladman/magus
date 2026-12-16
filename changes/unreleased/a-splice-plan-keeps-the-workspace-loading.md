### Fixed

- **A splice plan keeps the workspace loading.** `splice\plan` refuses a plan that moves
  or removes a file a magusfile still imports, naming the import and the file to edit in
  the same plan. Such a plan left a workspace no edit could load, so nothing could undo
  it. Moving the file and editing its import together passes.
