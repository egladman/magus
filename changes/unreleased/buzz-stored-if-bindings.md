### Fixed

- **An `if (opt -> v)` inside an object field's default survives the bytecode store.**
  The stored form dropped the bound name, so the default failed when it was next loaded.
