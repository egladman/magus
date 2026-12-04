### Changed

- **Breaking: `spells.PatchOpKind` and its `Op*` constants moved to `libs/codec/json/patch` as `patch.OpKind`.**
  The Buzz mirror keeps the name `PatchOpKind`.
  `patch.Apply` and `patch.ParsePointer` return a not-built error until their bodies land.
