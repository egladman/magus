### Changed

- **Breaking: the `buzz_unsafe` build tag is removed.** It swapped in unchecked instruction fetch and value access and turned the JIT off, and no target built it. `buzz_safe` and the default build are unchanged. Drop `-tags buzz_unsafe` from any build line.
