### Fixed

- **A claim on a target covers the function it runs.** A fork or a claim record naming
  `<file>#project.targets.<name>` now also claims the function of that name in the file, and
  a fork says so. Before, `job reap` refused an edit to the function's body as outside every
  claim.
