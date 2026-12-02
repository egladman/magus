### Changed

- **Breaking: `splice\replaceAll`, `splice\replaceRegex` and `splice\blocks` are removed.**
  Pass `opts: splice\ReplaceOptions{ count = splice\ReplaceCount.every }` to
  `splice\replace`, with `syntax` for a regex. `splice\diff` takes
  `opts: splice\DiffOptions{ context = 1 }`. The types are `Change`, `Plan`, `Refusal`
  and `Applied`. The MCP `splice` tool still reads a block document.
- **Breaking: the unreleased `emit` module is folded into `splice`.** A script that
  imports `emit` no longer loads. ADR 0061 lists each call's new name.
- **`splice\replaceAcross`, `move`, `patch` and `jsonPatch` are declared and not built yet.**
  A plan that holds one refuses and names what to plan instead.
