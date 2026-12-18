### Fixed

- **A Go rename refuses only a name in the same scope.** `magus refs --rename` reads the
  scope from each symbol's id. A package-level name collides only within its package,
  where an external `_test` package is another package. A method or field collides only
  with a member of its own receiver, so another type's method no longer refuses.
