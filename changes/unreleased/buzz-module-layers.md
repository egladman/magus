### Changed

- **Breaking: disk scripts use one module.** Use `import "magus/io" as disk;` in place of `diskwatch`,
  `magus/diskwatch` or `magus/reclaimdisk`. Preview with `disk\plan` and pass that
  plan to `disk\apply` in the same process. The reclaim script prints JSON that now lists
  `worktrees` and `branches` separately. Each worktree carries its protections,
  cache measurements and outcome. Use `disk\history` to read recorded samples.
