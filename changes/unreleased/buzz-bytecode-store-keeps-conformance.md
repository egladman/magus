### Fixed

- **An object read back from the bytecode store keeps its declared conformance.** The
  chunk codec dropped the `object<P>` list, so `is P` and `as? P` answered false for an
  object of a module loaded from the store.
