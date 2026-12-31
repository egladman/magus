### Fixed

- **A Buzz string interpolates an `if` expression without parentheses.**
  `"{if (n == 0) "zero" else "some"}"` failed to parse, and a backtick string printed it
  as text. Each `{...}` now holds one expression, as in upstream Buzz.
