### Changed

- **Breaking: Go callers now use the descriptor from `types`.** Replace `magus.OutputDescriptor` with
  `types.OutputDescriptor` from `github.com/egladman/magus/types`. The output
  methods return that type directly. Stored output records keep the same JSON fields.
