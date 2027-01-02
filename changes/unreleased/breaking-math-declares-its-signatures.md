### Changed

- **Breaking: the checker knows the parameter types of `math`.** A call such as
  `math\abs(-5)` is refused, as in upstream Buzz: write `math\abs(-5.0)`. A host that
  declares more `math` members no longer hides `math\sin`, `math\pow` and the rest, so
  a `magus buzz` script reaches them.
