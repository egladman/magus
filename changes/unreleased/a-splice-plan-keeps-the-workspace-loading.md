### Fixed

- **A splice plan keeps the workspace loading.** `splice\plan` and `splice\apply` refuse a
  plan that moves or removes a file a magusfile, or a source one imports, still imports
  after the plan. The refusal names the import, its line and the file to edit in the same
  plan. Applied, such a plan left a workspace `magus buzz` could not load, so no edit
  could undo it. A plan that moves the file and edits its import passes.
