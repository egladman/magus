### Added

- **`buzzpack` packages a gopherbuzz program as one executable.** It embeds the
  Buzz sources, assets and bytecode compiled at build time, links the program's
  Go natives, and writes a signed `.app` on macOS or an executable with a desktop
  entry on Linux. The manifest's `launcher` key names the directory the generated
  Go launcher is written to. `Session.Precompile` and `PrecompiledStore` are the
  API under it.
