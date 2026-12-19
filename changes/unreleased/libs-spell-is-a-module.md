### Changed

- **Breaking: `libs/spell` is its own Go module.**
  An outside importer requires `github.com/egladman/magus/libs/spell`.
  The import paths stay the same, and the module joins the root through a
  `replace` directive. magus is pre-1.0, so the root module keeps no copy.
