### Added

- **`splice\replace_across` replaces one text in every file you name.** It plans each path as
  `replace` does, with the same literal, regex and count rules per file. A file holding neither
  old nor new is skipped; the plan refuses when every file was, naming each path and its nearest
  line. A path outside the workspace or named twice refuses, and a regex whose output matches
  again refuses in every file, as it does in one.
