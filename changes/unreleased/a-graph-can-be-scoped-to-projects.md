### Added

- **`magus\graph(projects: [...])` loads only those projects' symbols.** A scoped Graph
  freshens and merges the symbol shards of the named projects. `dir`, `dirs` and `symbols`
  answer inside them, and a path in another project raises. Every member that can need
  another project's symbols, such as `refs` or `precedents`, raises and names the unscoped
  call. A path no project has raises at open. The Graph object carries the scope as
  `scope`. The proofread doc and file-name analyzers ask for the projects of the files
  they judge.

