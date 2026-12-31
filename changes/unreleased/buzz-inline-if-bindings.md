### Added

- **A Buzz inline `if` binds its condition.** `if (opt -> v) v else 0` and
  `if (x as v: int) v else 0` work wherever an expression does, `else if` and string
  interpolations included, as in upstream Buzz. The name is in scope in the first
  branch only.
