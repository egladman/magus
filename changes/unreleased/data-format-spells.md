### Added

- **Built-in `yaml`, `json` and `toml` spells.** Each describes its language and the `ident` and `string` encodings `emit` writes it with, and runs no tool. YAML's ident avoids `null`, `true`, `false` and the YAML 1.1 words `yes`, `no`, `on`, `off`, `y` and `n`. Markdown declares no encodings, as it has neither.
