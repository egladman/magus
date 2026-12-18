### Added

- **`magus\graph(projects: [...])` loads only those projects' symbols.** `dir`, `dirs`
  and `symbols` answer inside them, and a path in another project raises. A member that
  can need another project's symbols, such as `refs`, raises and names the unscoped call.
  Two analyzers now ask only for the projects of the files they judge.

