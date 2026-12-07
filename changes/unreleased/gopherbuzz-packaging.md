### Added

- **`buzzpack` packages a gopherbuzz program as one executable.** It embeds the
  Buzz sources, assets and precompiled bytecode, links the program's Go natives,
  and writes a signed `.app` on macOS or an executable with a desktop entry on
  Linux. `Session.Precompile` and `PrecompiledStore` are the API under it.
