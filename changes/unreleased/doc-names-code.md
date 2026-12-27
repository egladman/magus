### Added

- **A doc that names code is linked to it.** A code span naming a workspace path is a
  `documents` edge from its section, so `magus explain <file>` lists that section. A
  path with a symbol, as in `internal/hint.Nearest`, links to the symbol once the index
  loads. A name matching nothing, or several symbols, is `absent` or `unknown` and never
  linked.
- **`Graph.Cite` answers `present`, `absent` or `unknown` for one cited name,** with the
  node, the candidates or the reason. It reads a path and a path-qualified symbol; it has
  no command or config-key kind and no Buzz door yet.