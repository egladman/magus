### Added

- **The built-in `markdown` spell declares its language.** It claims `.md` and `.markdown` and
  reads `<!-- -->` as a comment, so `emit` and the comment scanner know a Markdown file. It
  declares no `ident` or `string` encoding: Markdown has neither, and a `.md` template uses
  `raw` and `block`.
