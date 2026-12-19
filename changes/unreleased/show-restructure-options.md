### Added

- **`hack/dev/show-restructure-options.buzz` shows restructure options for a directory.**
  Given `--scope`, it reads the import graph and prints fold, move and break-cycles
  proposals with before and after trees, importers rewritten, a cycle check, and
  alternatives with one line for and against. `-o json` gives stable ids.
