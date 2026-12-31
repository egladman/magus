### Changed

- **Breaking: a `from { ... }` block is refused inside a Buzz string interpolation.**
  Upstream Buzz refuses it too. Bind the block to a variable first and interpolate that.
