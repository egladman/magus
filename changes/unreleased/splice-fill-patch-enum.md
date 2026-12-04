### Changed

- **Breaking: `spells.PatchOpKind` and its `Op*` constants moved to `libs/codec/json/patch` as `patch.OpKind`.**
  The Buzz mirror `PatchOpKind` is `OpKind`, so `PatchOpKind.add` in a spell is `OpKind.add`.
  `patch.Apply` and `patch.ParsePointer` return a not-built error until their bodies land.
